package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	pmodel "nasbot/pkg/model"
)

const (
	// geminiAPIKeyHeader is the header Google documents for passing the API key
	// (https://ai.google.dev/gemini-api/docs/api-key: `-H "x-goog-api-key: …"`).
	// The key must NOT go in the query string: net/http reports transport
	// failures as *url.Error, which embeds the whole request URL, and those
	// errors are logged to var/nasbot.log and echoed into Telegram messages.
	geminiAPIKeyHeader = "x-goog-api-key"

	// redactedSecret replaces a secret in any string bound for a log or a chat.
	redactedSecret = "[REDACTED]"

	// geminiMaxResponseBytes caps the API response (1MB) to keep memory flat on
	// the low-RAM targets NASBot runs on.
	geminiMaxResponseBytes = 1 << 20

	// geminiErrorBodyChars caps how much of an error body is kept for context.
	geminiErrorBodyChars = 200
)

// Pre-compiled regex for Telegram formatting cleanup.
// Compiled once at package init rather than per-call.
var (
	reBold = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reH3   = regexp.MustCompile(`(?m)^###\s+(.*?)\r?$`)
	reH2   = regexp.MustCompile(`(?m)^##\s+(.*?)\r?$`)
	reH1   = regexp.MustCompile(`(?m)^#\s+(.*?)\r?$`)
)

// redactSecret replaces every occurrence of secret in s with a placeholder.
func redactSecret(s, secret string) string {
	if s == "" || secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, redactedSecret)
}

// sanitizeGeminiError strips the API key out of an error before that error can
// reach a log line or a Telegram message.
//
// It is applied at the single exit point of the Gemini layer, so it also covers
// the cases where the key is not in the URL at all: a *url.Error that carries a
// request built elsewhere, a body read failure that quotes the request line, or
// an API error payload that echoes the credential back.
func sanitizeGeminiError(err error, secret string) error {
	if err == nil {
		return nil
	}
	redacted := redactSecret(err.Error(), secret)
	if redacted == err.Error() {
		return err
	}
	return errors.New(redacted)
}

// geminiAPIKey returns the configured key, tolerating a context built without a
// published Config (the Gemini layer is optional and must never panic).
func geminiAPIKey(ctx *AppContext) string {
	if ctx == nil {
		return ""
	}
	cfg := ctx.Cfg()
	if cfg == nil {
		return ""
	}
	return cfg.GeminiAPIKey
}

// generateAIReport triggers an API call yielding a conversational model readout for NAS events.
func generateAIReport(ctx *AppContext, events []ReportEvent, onModelChange func(string)) (string, error) {
	// Optional feature: without a key the report is produced without AI and
	// nothing else in the bot is affected.
	if geminiAPIKey(ctx) == "" {
		return "", nil
	}

	if len(events) == 0 {
		return ctx.Tr("report_no_events"), nil
	}

	var sysContext strings.Builder

	eventsInfo := fmt.Sprintf("%d events recorded:\n", len(events))
	loc := ctx.State.TimeLocation
	for _, e := range events {
		eventsInfo += fmt.Sprintf("- [%s] %s: %s\n", e.Time.In(loc).Format("15:04"), e.Type, pmodel.SanitizeLog(e.Message))
	}
	sysContext.WriteString(fmt.Sprintf("Events:\n%s", eventsInfo))

	lang := aiLanguageName(ctx)

	prompt := fmt.Sprintf(`You are "NasBot", an intelligent home NAS assistant.
A system report is being generated and I need you to summarize the recent system events.

**Events Data:**
%s

**Context:**
- Language: %s

**CRITICAL TELEGRAM FORMATTING RULES:**
1. NO HEADERS (# or ##). Telegram does not support Markdown headers.
2. NO DOUBLE ASTERISKS (**). Use *single asterisks* for bold text.
3. Base formatting: *bold*, _italic_, and `+"`"+`code`+"`"+`.
4. Keep the output as a bullet-point list.

**REQUIRED REPORT STRUCTURE:**
(Do not add a greeting or footer)

⚠️ *Events & Alerts* (translate this title into the requested language)
- Categorize events (e.g., - Critical:, - Network:, - Maintenance:).
- Summarize anomalies accurately. Do not invent details.

**Style:** Bullet-point heavy, scannable, rigorous, direct, and extremely concise.`, sysContext.String(), lang)

	return callGeminiWithFallback(ctx, prompt, onModelChange)
}

// defaultGeminiModels is the fallback chain, cheapest and fastest first. The
// three pinned ids are stable and on the free tier; the trailing alias is moved
// by Google to the current Flash release, so the chain keeps working after the
// pinned models are retired. gemini_models in config.json overrides the list.
var defaultGeminiModels = []string{
	"gemini-3.5-flash-lite",
	"gemini-3.8-flash",
	"gemini-4-hydrogen",
	"gemini-flash-latest",
}

const (
	geminiOverallTimeout = 120 * time.Second
	geminiCallTimeout    = 45 * time.Second
)

var reGeminiModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// geminiModels returns the models to try, in order. Never empty.
func geminiModels(ctx *AppContext) []string {
	if ctx != nil {
		if cfg := ctx.Cfg(); cfg != nil {
			var models []string
			for _, m := range cfg.GeminiModels {
				// The name becomes a URL path segment.
				if m = strings.TrimPrefix(strings.TrimSpace(m), "models/"); reGeminiModel.MatchString(m) {
					models = append(models, m)
				}
			}
			if len(models) > 0 {
				return models
			}
		}
	}
	return append([]string(nil), defaultGeminiModels...)
}

// aiLanguageName is the language the model must answer in, named in English.
func aiLanguageName(ctx *AppContext) string {
	names := map[string]string{"it": "Italian", "es": "Spanish", "de": "German", "zh": "Chinese", "uk": "Ukrainian"}
	if ctx != nil && ctx.Settings != nil {
		if name, ok := names[ctx.Settings.GetLanguage()]; ok {
			return name
		}
	}
	return "English"
}

// errGeminiAuth marks a rejected API key: no other model can succeed with it.
var errGeminiAuth = errors.New("gemini API key rejected")

func callGeminiWithFallback(ctx *AppContext, prompt string, onModelChange func(string)) (string, error) {
	c, cancel := context.WithTimeout(context.Background(), geminiOverallTimeout)
	defer cancel()

	var failures []string
	for _, model := range geminiModels(ctx) {
		if onModelChange != nil {
			onModelChange(model)
		}
		summary, err := callGeminiAPIWithError(ctx, c, prompt, model)
		if err == nil {
			return summary, nil
		}
		// err is already sanitized: it can be logged as-is.
		slog.Warn("Gemini model failed", "model", model, "err", err)
		if errors.Is(err, errGeminiAuth) {
			return "", err
		}
		failures = append(failures, fmt.Sprintf("%s: %v", model, err))
		if c.Err() != nil {
			return "", errors.New("overall timeout")
		}
	}
	return "", errors.New(strings.Join(failures, "; "))
}

// geminiHTTPClient reuses the application transport without its 30s client
// timeout, which would cut a slow model short of geminiCallTimeout.
func geminiHTTPClient(ctx *AppContext) *http.Client {
	if ctx != nil && ctx.HTTP != nil {
		client := *ctx.HTTP
		client.Timeout = geminiCallTimeout
		return &client
	}
	return &http.Client{Timeout: geminiCallTimeout}
}

// callGeminiAPIWithError is the only entry point to the Gemini HTTP layer.
// It sanitizes whatever the underlying call reports, so no caller can leak the
// API key by logging or sending the returned error.
func callGeminiAPIWithError(ctx *AppContext, parentCtx context.Context, prompt string, model string) (string, error) {
	apiKey := geminiAPIKey(ctx)
	text, err := callGeminiAPI(ctx, parentCtx, prompt, model, apiKey)
	if errors.Is(err, errGeminiAuth) {
		// A constant with no secret in it; redaction would lose its identity.
		return "", errGeminiAuth
	}
	if err != nil {
		return "", sanitizeGeminiError(err, apiKey)
	}
	return text, nil
}

// callGeminiAPI performs one generateContent request. The API key travels in the
// x-goog-api-key header, never in the URL.
func callGeminiAPI(ctx *AppContext, parentCtx context.Context, prompt string, model, apiKey string) (string, error) {
	if apiKey == "" {
		// Degrade cleanly: the key is optional, so an unconfigured bot must not
		// burn three model retries on unauthenticated requests.
		return "", errors.New("gemini api key not configured")
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent", model)

	requestBody := map[string]interface{}{
		"contents": []map[string]interface{}{
			{"parts": []map[string]string{{"text": prompt}}},
		},
		"generationConfig": map[string]interface{}{
			// No temperature: current models ignore it. Thinking tokens count
			// against this cap, so it must leave room for the answer.
			"maxOutputTokens": 16384,
		},
	}

	jsonBody, err := json.Marshal(requestBody)
	if err != nil {
		return "", err
	}

	c, cancel := context.WithTimeout(parentCtx, geminiCallTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(c, http.MethodPost, url, bytes.NewBuffer(jsonBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(geminiAPIKeyHeader, apiKey)

	client := geminiHTTPClient(ctx)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	// Limit response body to 1MB to prevent memory exhaustion on low-RAM systems
	body, err := io.ReadAll(io.LimitReader(resp.Body, geminiMaxResponseBytes))
	if err != nil {
		return "", err
	}

	if resp.StatusCode == 429 {
		return "", fmt.Errorf("rate limited (429)")
	}
	if resp.StatusCode == http.StatusUnauthorized || strings.Contains(string(body), "API_KEY_INVALID") {
		return "", errGeminiAuth
	}
	if resp.StatusCode != 200 {
		// Truncate error body to avoid flooding logs
		errBody := string(body)
		if len(errBody) > geminiErrorBodyChars {
			errBody = takeRunePrefix(errBody, geminiErrorBodyChars) + "..."
		}
		return "", fmt.Errorf("API error %d: %s", resp.StatusCode, errBody)
	}

	var result struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	if reason := result.PromptFeedback.BlockReason; reason != "" {
		return "", fmt.Errorf("prompt blocked: %s", reason)
	}
	if len(result.Candidates) == 0 {
		return "", errors.New("empty response")
	}

	// The answer can be split over several parts, and reasoning models put their
	// thoughts in parts of their own: only the answer is for the user.
	var answer strings.Builder
	for _, part := range result.Candidates[0].Content.Parts {
		if !part.Thought {
			answer.WriteString(part.Text)
		}
	}
	text := strings.TrimSpace(answer.String())
	if text == "" {
		if reason := result.Candidates[0].FinishReason; reason != "" && reason != "STOP" {
			return "", fmt.Errorf("empty response (%s)", reason)
		}
		return "", errors.New("empty response")
	}
	return telegramMarkdown(text), nil
}

// telegramMarkdown converts the Markdown of models and release notes to the
// legacy dialect Telegram accepts: single asterisks and no headers.
func telegramMarkdown(text string) string {
	text = reBold.ReplaceAllString(text, "*$1*")
	for _, re := range []*regexp.Regexp{reH3, reH2, reH1} {
		text = re.ReplaceAllString(text, "*$1*")
	}
	return text
}
