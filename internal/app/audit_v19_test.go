package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Every disk button must lead to the mount it was rendered for: the payload
// carries a token, and a mount that is a prefix of another must not catch it.
func TestDiskThresholdButtonsResolveTheirMount(t *testing.T) {
	ctx := newTestAppContext()
	ctx.Config.Notifications.SecondaryDisks = map[string]ResourceConfig{
		"/mnt/data":  {Enabled: true, WarningThreshold: 80, CriticalThreshold: 90},
		"/mnt/data2": {Enabled: true, WarningThreshold: 70, CriticalThreshold: 85},
	}
	_, kb := getThresholdsMenuText(ctx)
	found := map[string]bool{}
	for _, row := range kb.InlineKeyboard {
		for _, b := range row {
			res, ok := strings.CutPrefix(*b.CallbackData, "thresh_edit_")
			if !ok || !strings.HasPrefix(res, "disk:") {
				continue
			}
			canonical, mount, ok := resolveThresholdResource(ctx, res)
			if !ok {
				t.Fatalf("button %q does not resolve", *b.CallbackData)
			}
			found[mount] = true
			_, sub := getThresholdResourceText(ctx, canonical)
			_, stepRes, ok := parseThresholdAction(*sub.InlineKeyboard[0][0].CallbackData, "thresh_dec_")
			if !ok {
				t.Fatalf("bad step payload %q", *sub.InlineKeyboard[0][0].CallbackData)
			}
			if _, got, ok := resolveThresholdResource(ctx, stepRes); !ok || got != mount {
				t.Fatalf("step button of %s resolves to %q", mount, got)
			}
		}
	}
	if !found["/mnt/data"] || !found["/mnt/data2"] {
		t.Fatalf("missing disks: %v", found)
	}
	if _, _, ok := resolveThresholdResource(ctx, "disk:/mnt/data2extra"); ok {
		t.Fatal("a prefix must not match")
	}
}

func TestSplitTextChunksKeepsFencesAndUTF16Limit(t *testing.T) {
	text := "```json\n" + strings.Repeat("\"key\": \"value 😀\",\n", 600) + "```"
	chunks := splitTextChunks(text, telegramMaxTextRunes)
	if len(chunks) < 2 {
		t.Fatal("expected a split")
	}
	for i, c := range chunks {
		if n := utf16Len(c); n > telegramMaxTextRunes {
			t.Errorf("chunk %d has %d UTF-16 units", i, n)
		}
		if strings.Count(c, "```")%2 != 0 {
			t.Errorf("chunk %d has an unbalanced fence", i)
		}
	}
	if got := splitTextChunks(strings.Repeat("😀", 10), 4); strings.Join(got, "") != strings.Repeat("😀", 10) {
		t.Errorf("content lost: %q", got)
	}
}

func TestNotModifiedIsNotRetriedAsPlainText(t *testing.T) {
	bot := &failingBot{err: errors.New("Bad Request: message is not modified: specified new message content")}
	editMessage(bot, 1, 7, "*x*", nil)
	if bot.sends != 1 {
		t.Fatalf("sends = %d, want 1", bot.sends)
	}
}

type failingBot struct {
	err   error
	sends int
}

func (b *failingBot) Send(tgbotapi.Chattable) (tgbotapi.Message, error) {
	b.sends++
	return tgbotapi.Message{}, b.err
}

func (b *failingBot) Request(tgbotapi.Chattable) (*tgbotapi.APIResponse, error) {
	return &tgbotapi.APIResponse{}, nil
}

func geminiCtx(status int, body string, calls *int) *AppContext {
	ctx := newTestAppContext()
	ctx.Config.GeminiAPIKey = "k"
	ctx.HTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		*calls++
		r := errorResponse(status, body)
		return r, nil
	})}
	return ctx
}

func TestGeminiJoinsPartsAndDropsThoughts(t *testing.T) {
	n := 0
	ctx := geminiCtx(200, `{"candidates":[{"content":{"parts":[{"text":"secret plan","thought":true},{"text":"**Hello** "},{"text":"world"}]},"finishReason":"STOP"}]}`, &n)
	got, err := callGeminiWithFallback(ctx, "p", nil)
	if err != nil || got != "*Hello* world" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGeminiReportsWhyTheAnswerIsEmpty(t *testing.T) {
	for body, want := range map[string]string{
		`{"candidates":[{"content":{},"finishReason":"MAX_TOKENS"}]}`: "MAX_TOKENS",
		`{"promptFeedback":{"blockReason":"SAFETY"}}`:                 "SAFETY",
	} {
		n := 0
		if _, err := callGeminiWithFallback(geminiCtx(200, body, &n), "p", nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %s", err, want)
		}
		if n != len(defaultGeminiModels) {
			t.Errorf("%s: %d models tried", want, n)
		}
	}
}

func TestGeminiBadKeyStopsTheChain(t *testing.T) {
	n := 0
	_, err := callGeminiWithFallback(geminiCtx(400, `{"error":{"details":[{"reason":"API_KEY_INVALID"}]}}`, &n), "p", nil)
	if !errors.Is(err, errGeminiAuth) || n != 1 {
		t.Fatalf("err=%v calls=%d", err, n)
	}
}

func TestGeminiModelsOverride(t *testing.T) {
	ctx := newTestAppContext()
	ctx.Config.GeminiModels = []string{"../evil", " models/gemini-x ", ""}
	if got := geminiModels(ctx); !equalStrings(got, []string{"gemini-x"}) {
		t.Fatalf("got %v", got)
	}
	ctx.Config.GeminiModels = nil
	if got := geminiModels(ctx); !equalStrings(got, defaultGeminiModels) {
		t.Fatalf("got %v", got)
	}
}

func sendText(t *testing.T, action, text string) {
	t.Helper()
	app.Bot.SetPendingAction(action)
	handleMessage(&fakeBot{}, &tgbotapi.Message{Text: text, Chat: &tgbotapi.Chat{ID: 1}})
}

func TestQuietHoursInput(t *testing.T) {
	prev := app
	app = newTestAppContext()
	t.Cleanup(func() { app = prev })
	installTempState(t)

	for _, bad := range []string{"", "25:00-07:00", "10:00", "10:00-10:00", "a:b-c:d", "-1:00-2:00"} {
		sendText(t, "set_quiet_hours", bad)
		if app.Settings.GetQuietHours().Enabled {
			t.Fatalf("%q was accepted", bad)
		}
	}
	sendText(t, "set_quiet_hours", "22:15 - 6:30")
	q := app.Settings.GetQuietHours()
	if !q.Enabled || q.Start != (TimePoint{Hour: 22, Minute: 15}) || q.End != (TimePoint{Hour: 6, Minute: 30}) {
		t.Fatalf("got %+v", q)
	}
}

func TestNaNThresholdIsRefused(t *testing.T) {
	prev := app
	app = newTestAppContext()
	t.Cleanup(func() { app = prev })
	for _, bad := range []string{"NaN", "Inf", "85x", "101", "-1"} {
		sendText(t, "thresh_custom_w_cpu", bad)
		if app.Bot.GetPendingAction() == "" {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The reboot-loop guard must survive the reboot it is about.
func TestNetworkRebootGuardIsPersisted(t *testing.T) {
	installTempState(t)
	ctx := newTestAppContext()
	ctx.Monitor.NetForceRebootTriggered = true
	ctx.State.LastRunVersion = "v1.8.1"
	saveState(ctx)
	after := newTestAppContext()
	loadState(after)
	if !after.Monitor.NetForceRebootTriggered || after.State.LastRunVersion != "v1.8.1" {
		t.Fatal("state lost across restart")
	}
}

func TestUpdateIsAnnouncedOnlyWhenTheVersionChanged(t *testing.T) {
	installTempState(t)
	old := Version
	Version = "v1.9.0"
	t.Cleanup(func() { Version = old })
	for prev, want := range map[string]bool{"v1.8.1": true, "v1.9.0": false, "": false} {
		ctx := newTestAppContext()
		ctx.State.LastRunVersion = prev
		ctx.State.LastReleaseNotified = "v1.9.0"
		bot := &fakeBot{}
		sendStartupNotification(ctx, bot)
		text := bot.sent[0].(tgbotapi.MessageConfig).Text
		if got := strings.Contains(text, "Bot updated"); got != want {
			t.Errorf("prev=%q announced=%v want %v", prev, got, want)
		}
	}
}

func TestRewriteInPlace(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rewriteInPlace(p, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "{}" {
		t.Fatalf("got %q", got)
	}
}

func TestRunGuardedSurvivesPanic(t *testing.T) {
	runGuarded("test", func() { panic("boom") })
}

func TestUpdaterRefusesRedirectOffGitHub(t *testing.T) {
	check := updaterHTTPClient(0).CheckRedirect
	for u, ok := range map[string]bool{"https://objects.githubusercontent.com/x": true, "https://evil.example/x": false, "http://github.com/x": false} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
		if err := check(req, nil); productionDownloadHostAllowed(u) != ok || (!ok && downloadHostAllowed(u) == ok && err == nil) {
			t.Errorf("%s: err=%v", u, err)
		}
	}
}

func TestContainerUptimeIsLocalized(t *testing.T) {
	ctx := newTestAppContext()
	ctx.Settings.Language = "it"
	for in, want := range map[string]string{"Up 3 hours (healthy)": "3 ore", "Up 1 second": "1 secondo", "Up About an hour": "in esecuzione", "Up 2 weeks": "14 giorni"} {
		if got := containerUptime(ctx, in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// No screen may show a raw key, a fmt diagnostic or a doubled button icon, in
// any language.
func TestEveryScreenRendersInEveryLanguage(t *testing.T) {
	rawKey := regexp.MustCompile(`\b(cmd|cfg|ev|help|btn|fmt|report|quiet|prune|thresh|level)_[a-z_]+\b`)
	code := regexp.MustCompile("(?s)`[^`]*`")
	doubled := regexp.MustCompile(`^(\S+) +(\S+) `)
	for _, lang := range localizationLangs {
		ctx := newTestAppContext()
		ctx.Settings.Language = lang
		ctx.Settings.ReportsEnabled, ctx.Settings.ReportInterval = true, 1
		ctx.Settings.ReportTimes = []TimePoint{{Hour: 7, Minute: 30}}
		ctx.Settings.QuietHours = QuietSettings{Enabled: true, Start: TimePoint{Hour: 23}, End: TimePoint{Hour: 7}}
		ctx.Settings.DockerPrune = PruneSettings{Enabled: true, Day: "sunday", Hour: 4}
		ctx.Config.Docker.Watchdog.Enabled = true
		ctx.Config.Docker.AutoRestartOnRAMCritical.Enabled = true
		ctx.Config.NetworkWatchdog.Enabled = true
		ctx.Config.NetworkWatchdog.ForceRebootOnDown = true
		texts := map[string]string{"help": getHelpText(ctx), "config": getConfigText(ctx), "status": getStatusText(ctx), "ping": getPingText(ctx), "diskinfo": GetDiskInfoText(ctx)}
		kbs := map[string]tgbotapi.InlineKeyboardMarkup{"main": getMainKeyboard(ctx)}
		for name, fn := range map[string]func(*AppContext) (string, tgbotapi.InlineKeyboardMarkup){
			"settings": getSettingsMenuText, "reports": getReportSettingsText, "quiet": getQuietHoursSettingsText,
			"prune": getDockerPruneSettingsText, "schedule": getPruneScheduleText, "backup": getBackupSettingsText, "thresholds": getThresholdsMenuText,
		} {
			texts[name], kbs[name] = fn(ctx)
		}
		text, dockerKb := getDockerMenuText(ctx)
		texts["docker"], kbs["docker"] = text, *dockerKb
		for _, res := range []string{"cpu", "temp", "disk:/mnt/data"} {
			texts["thresh "+res], kbs["thresh "+res] = getThresholdResourceText(ctx, res)
		}
		for name, text := range texts {
			if m := rawKey.FindString(code.ReplaceAllString(text, "")); m != "" {
				t.Errorf("[%s] %s shows raw key %q", lang, name, m)
			}
			if strings.Contains(text, "%!") || strings.Contains(text, "[fmt:") {
				t.Errorf("[%s] %s has a format mismatch: %s", lang, name, text)
			}
		}
		for name, kb := range kbs {
			for _, row := range kb.InlineKeyboard {
				for _, b := range row {
					if m := doubled.FindStringSubmatch(b.Text); m != nil && isIcon(m[1]) && isIcon(m[2]) {
						t.Errorf("[%s] %s: doubled icon in %q", lang, name, b.Text)
					}
					if rawKey.MatchString(b.Text) || len(*b.CallbackData) > 64 {
						t.Errorf("[%s] %s: bad button %q", lang, name, b.Text)
					}
				}
			}
		}
		if got := fmt.Sprintf(ctx.Tr("docker_ai_prompt"), "c", "l", aiLanguageName(ctx)); strings.Contains(got, "%!") {
			t.Errorf("[%s] docker_ai_prompt: %s", lang, got)
		}
	}
}

func isIcon(s string) bool {
	for _, r := range s {
		if r < 0x2190 || (r >= 0x3000 && r < 0xF000) {
			return false
		}
	}
	return s != ""
}

func TestConfigExampleDecodes(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := decodeConfigMap(m); err != nil {
		t.Fatal(err)
	}
}

func TestLogsToAISwitch(t *testing.T) {
	off := false
	for _, allowed := range []bool{true, false} {
		ctx := newTestAppContext()
		ctx.Config.GeminiAPIKey = "k"
		if !allowed {
			ctx.Config.GeminiSendLogs = &off
		}
		if ctx.Cfg().LogsToAIAllowed() != allowed {
			t.Fatalf("allowed = %v", !allowed)
		}
		_, kb := getSettingsMenuText(ctx)
		want := "ai_logs_on"
		if allowed {
			want = "ai_logs_off"
		}
		last := kb.InlineKeyboard[len(kb.InlineKeyboard)-1][0]
		if *last.CallbackData != want {
			t.Errorf("button %q, want %q", *last.CallbackData, want)
		}
	}
	// With logs off no log may leave: the container path must not call Gemini.
	n := 0
	ctx := geminiCtx(200, "{}", &n)
	ctx.Config.GeminiSendLogs = &off
	showContainerAIAnalysis(ctx, &fakeBot{}, 1, 1, dockerContainerRef{name: "x"})
	if n != 0 {
		t.Fatal("logs were sent although disabled")
	}
	if strings.Contains(fetchSystemContextForAI(false), "Syslog") {
		t.Fatal("syslog collected although disabled")
	}
}
