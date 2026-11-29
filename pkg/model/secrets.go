package model

import (
	"regexp"
	"strings"
)

// secretInText matches credentials that ride along inside transport errors.
//
// tgbotapi builds every request URL as "<endpoint>/bot<TOKEN>/<method>", and the
// *url.Error that http.Client returns embeds that URL verbatim: Error() is
// "Post \"https://api.telegram.org/bot123456:AAF.../getMe\": dial tcp ...". So
// every logged Telegram error carries the bot token, and because logging goes to
// stdout as well the token also lands in the systemd journal.
var secretInText = regexp.MustCompile(`(?i)(/bot\d+:[^/\s"]+)|([?&](?:auth|token|api_key|apikey|password)=)[^&\s"]+`)

// SanitizeSecrets masks the credentials embedded in an error or a text.
//
// It lives in pkg/model rather than in internal/app because internal/app imports
// pkg/commands: a sanitizer only internal/app could reach would force
// pkg/commands to carry a second copy of the pattern, and a pattern that drifts
// between two copies silently re-opens the leak in whichever copy was not
// updated. pkg/model is the lowest package both already import.
func SanitizeSecrets(text string) string {
	if text == "" {
		return text
	}
	return secretInText.ReplaceAllStringFunc(text, func(match string) string {
		switch {
		case len(match) > 0 && match[0] == '/':
			return "/bot<token>:redacted"
		case len(match) > 0 && (match[0] == '?' || match[0] == '&'):
			return match[:strings.IndexByte(match, '=')+1] + "redacted"
		default:
			return "redacted"
		}
	})
}

// The log rules run in order, each on the output of the previous one. They mask
// whole values and prefer to hide too much: the text is only a diagnostic aid.
var secretLogRules = []struct {
	re   *regexp.Regexp
	with string
}{
	// Credential headers, up to the closing quote or bracket, or the end of the
	// line: the scheme is open-ended (Bearer, Digest, ApiKey, AWS4-HMAC-SHA256).
	{regexp.MustCompile(`(?i)((?:authorization|cookie|x-[a-z0-9-]*(?:key|token|secret))\\*["']?\s*[:=]\s*)(?:\\*"(?:\\[^"\n]|[^"\\\n])*\\*"|'[^'\n]*'|\[[^\]\n]*\]|[^\n]+)`), "${1}[redacted]"},
	// scheme://user:password@host. Greedy: a password may contain "@" itself.
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s/"'<>]*@`), "${1}[redacted]@"},
	// The same with a "/" inside the password.
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s:/@"'<>]*:[^\s"'<>]*@`), "${1}[redacted]@"},
	// key=value, key: value and "key": "value", also inside escaped JSON.
	{regexp.MustCompile(`(?i)((?:pass(?:word|wd|phrase|code)?|pwd|secret|token|credentials?|(?:api|access|private|secret|auth)[_-]?key)\\*["']?\s*[:=]\s*)(?:\\+"[^\n]*?\\+"|"(?:\\[^\n]|[^"\\\n])*"|\\+'[^\n]*?\\+'|'(?:\\[^\n]|[^'\\\n])*'|\[[^\]\n]*\]|[^\s]+)`), "${1}[redacted]"},
	// Values recognisable on their own.
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]{8,}`), "${1} [redacted]"},
	{regexp.MustCompile(`(?i)\b\d{6,12}:[a-z0-9_-]{30,}`), "[redacted]"},
	{regexp.MustCompile(`(?i)\bAIza[a-z0-9_-]{30,}`), "[redacted]"},
}

// SanitizeLog masks credentials in log text that is about to leave the NAS. It
// must run on the whole text, before any truncation: a cut can drop the prefix
// that identifies the secret and leave the secret itself behind.
//
// It is best effort: a secret printed with nothing around it that says so cannot
// be told from ordinary text.
func SanitizeLog(text string) string {
	text = SanitizeSecrets(text)
	for _, rule := range secretLogRules {
		text = rule.re.ReplaceAllString(text, rule.with)
	}
	return text
}

// SanitizeErr returns err with any credential masked, keeping the original in
// the chain so errors.Is/errors.As keep working.
func SanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	masked := SanitizeSecrets(text)
	if masked == text {
		return err
	}
	return sanitizedError{msg: masked, err: err}
}

// sanitizedError is an error whose message is scrubbed but whose cause is kept.
type sanitizedError struct {
	msg string
	err error
}

func (e sanitizedError) Error() string { return e.msg }
func (e sanitizedError) Unwrap() error { return e.err }
