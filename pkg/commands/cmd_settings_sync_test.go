package commands

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// TestConfigSetSyncsLiveSettings pins the /configset live sync: a written
// patch hands its touched paths to the settings sync, a refused one does not.
func TestConfigSetSyncsLiveSettings(t *testing.T) {
	var synced [][]string
	applied := true
	BindRuntime(RuntimeDeps{
		ApplyConfigPatch: func(patch map[string]interface{}) (ConfigPatchResult, error) {
			if !applied {
				return ConfigPatchResult{Ignored: []string{"bot_token"}}, nil
			}
			return ConfigPatchResult{Applied: true, Touched: []string{"quiet_hours", "quiet_hours.start_hour"}}, nil
		},
		SyncSettingsFromConfig: func(ctx *AppContext, touched []string) { synced = append(synced, touched) },
		SendMarkdown:           func(bot BotAPI, chatID int64, text string) {},
	})
	t.Cleanup(func() { BindRuntime(RuntimeDeps{}) })

	ctx := newTestAppContext()
	msg := &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}}
	(&ConfigSetCmd{}).Execute(ctx, &recordingBot{}, msg, `{"quiet_hours":{"start_hour":2}}`)
	if len(synced) != 1 || len(synced[0]) != 2 {
		t.Fatalf("applied patch must be synced once with its paths, got %v", synced)
	}

	applied = false
	(&ConfigSetCmd{}).Execute(ctx, &recordingBot{}, msg, `{"bot_token":"x"}`)
	if len(synced) != 1 {
		t.Fatalf("a refused patch must not sync, got %v", synced)
	}
}
