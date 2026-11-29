package commands

import (
	"context"
	"strings"
	"testing"

	"nasbot/pkg/model"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestLogSearchRefusesOptionInjection(t *testing.T) {
	ran := false
	BindRuntime(RuntimeDeps{RunCommandOutput: func(context.Context, string, ...string) ([]byte, error) {
		ran = true
		return nil, nil
	}})
	t.Cleanup(func() { BindRuntime(RuntimeDeps{}) })
	for _, name := range []string{"--follow", "-f", "a/b", "a;b", "$(id)"} {
		getLogSearchText(newTestAppContext(), name+" error")
		if ran {
			t.Fatalf("%q reached docker", name)
		}
	}
}

// An agent CLI can run anything: it must stay off unless the owner listed it.
func TestAgyIsGatedLikeCmd(t *testing.T) {
	ran := 0
	BindRuntime(RuntimeDeps{RunCommandOutput: func(context.Context, string, ...string) ([]byte, error) {
		ran++
		return []byte("ok"), nil
	}})
	t.Cleanup(func() { BindRuntime(RuntimeDeps{}) })
	ctx := newTestAppContext()
	msg := &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}}
	(&AgyCmd{}).Execute(ctx, nil, msg, "do it")
	ctx.Config.ShellCommand = model19Shell("ls")
	(&AgyCmd{}).Execute(ctx, nil, msg, "do it")
	if ran != 0 {
		t.Fatal("agy ran without being allowed")
	}
	ctx.Config.ShellCommand = model19Shell("agy")
	(&AgyCmd{}).Execute(ctx, nil, msg, "do it")
	if ran != 1 {
		t.Fatal("agy did not run although allowed")
	}
}

func TestChangelogTextIsSafeMarkdown(t *testing.T) {
	got := changelogText("## What's **new**\r\n* fix snake_case `x`\n- [a](b)\n" + strings.Repeat("é", 9000))
	if len([]rune(got)) > maxChangelogRunes+50 {
		t.Fatalf("too long: %d", len([]rune(got)))
	}
	if !strings.HasPrefix(got, "▸ What's new\n• fix snake\\_case 'x'\n• \\[a](b)") {
		t.Fatalf("got %q", got[:80])
	}
}

func TestBackupFollowsConfigOverride(t *testing.T) {
	t.Setenv("NASBOT_CONFIG", "/etc/nasbot/config.json")
	t.Setenv("NASBOT_STATE_FILE", "/srv/state.json")
	files := backupSourceFiles()
	if files[0] != "/etc/nasbot/config.json" || files[1] != "/srv/state.json" {
		t.Fatalf("got %v", files)
	}
}

func model19Shell(names ...string) model.ShellCommandConfig {
	return model.ShellCommandConfig{Enabled: true, AllowedBinaries: names}
}

// The cut must not be able to separate a secret from the prefix that marks it.
func TestRecentLogsAreRedactedBeforeTruncation(t *testing.T) {
	secret := strings.Repeat("Ab3", 300)
	BindRuntime(RuntimeDeps{RunCommandOutput: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("password=" + secret + "\n" + strings.Repeat("z", maxLogChars-100)), nil
	}})
	t.Cleanup(func() { BindRuntime(RuntimeDeps{}) })
	got, err := getRecentLogs(nil)
	if err != nil || strings.Contains(got, "Ab3") {
		t.Fatalf("leaked (err=%v)", err)
	}
}
