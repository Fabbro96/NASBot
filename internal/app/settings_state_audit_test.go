package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadStateSetsCorruptFileAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nasbot_state.json")
	t.Setenv("NASBOT_STATE_FILE", path)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	loadState(newTestAppContext())

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt state must be moved away, stat err = %v", err)
	}
	matches, _ := filepath.Glob(path + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("expected one .corrupt-* backup, got %v", matches)
	}
}

func TestSanitizeLoadedStateClampsSchedule(t *testing.T) {
	s := BotState{
		ReportTimes:      []TimePoint{{Hour: 25, Minute: 0}, {Hour: 8, Minute: 99}, {Hour: 9, Minute: 15}},
		ReportDays:       []int{-1, 2, 9, 6},
		ReportInterval:   1000,
		QuietStartHour:   99,
		QuietEndHour:     -3,
		QuietEndMinute:   75,
		DockerPruneHour:  30,
		QuietStartMinute: 10,
	}
	sanitizeLoadedState(&s)
	if len(s.ReportTimes) != 1 || s.ReportTimes[0] != (TimePoint{Hour: 9, Minute: 15}) {
		t.Errorf("report times = %v", s.ReportTimes)
	}
	if len(s.ReportDays) != 2 || s.ReportDays[0] != 2 || s.ReportDays[1] != 6 {
		t.Errorf("report days = %v", s.ReportDays)
	}
	if s.ReportInterval != maxReportIntervalDays {
		t.Errorf("interval = %d", s.ReportInterval)
	}
	if s.QuietStartHour != 23 || s.QuietEndHour != 0 || s.QuietEndMinute != 59 || s.DockerPruneHour != 23 {
		t.Errorf("clamps wrong: %+v", s)
	}

	empty := BotState{QuietHoursEnabled: true, QuietStartHour: 7, QuietEndHour: 7}
	sanitizeLoadedState(&empty)
	if empty.QuietHoursEnabled {
		t.Error("an empty quiet window must be disabled")
	}
}

func TestReportCallbacksRefuseDegenerateSchedules(t *testing.T) {
	installTempState(t)
	ctx := newTestAppContext()
	bot := &mockBotWithSent{}

	// Last report time cannot be removed.
	ctx.Settings.SetReportsSettings(true, 1, []TimePoint{{Hour: 8, Minute: 0}})
	handleSettingsCallback(ctx, bot, 1, 1, "report_del_time_0")
	if _, _, times := ctx.Settings.GetReportsSettings(); len(times) != 1 {
		t.Fatalf("the last report time was removed: %v", times)
	}
	ctx.Settings.SetReportsSettings(true, 1, []TimePoint{{Hour: 8}, {Hour: 18}})
	handleSettingsCallback(ctx, bot, 1, 1, "report_del_time_0")
	if _, _, times := ctx.Settings.GetReportsSettings(); len(times) != 1 || times[0].Hour != 18 {
		t.Fatalf("removing a non-last time failed: %v", times)
	}

	// Last selected day cannot be untoggled.
	ctx.Settings.SetReportsDays([]int{3})
	handleSettingsCallback(ctx, bot, 1, 1, "report_toggle_day_3")
	if days := ctx.Settings.GetReportsDays(); len(days) != 1 || days[0] != 3 {
		t.Fatalf("the last day was untoggled: %v", days)
	}
	handleSettingsCallback(ctx, bot, 1, 1, "report_toggle_day_5")
	if days := ctx.Settings.GetReportsDays(); len(days) != 2 {
		t.Fatalf("adding a day failed: %v", days)
	}

	// Interval is capped.
	ctx.Settings.SetReportInterval(maxReportIntervalDays)
	handleSettingsCallback(ctx, bot, 1, 1, "report_interval_inc")
	if _, interval, _ := ctx.Settings.GetReportsSettings(); interval != maxReportIntervalDays {
		t.Fatalf("interval = %d, want cap %d", interval, maxReportIntervalDays)
	}
}

func TestFilterPatchKeysRejectsDottedAndLockedSubpaths(t *testing.T) {
	patch := map[string]interface{}{
		"shell_command.enabled":       true,
		"update.check_interval_hours": 5,
		"shell_command":               map[string]interface{}{"enabled": true},
		"update":                      map[string]interface{}{"auto_apply": true, "check_interval_hours": 2},
		"quiet_hours":                 map[string]interface{}{"enabled": false},
	}
	allowed, ignored := filterPatchKeys(patch, "")
	joined := strings.Join(ignored, ",")
	for _, want := range []string{"shell_command.enabled", "update.check_interval_hours", "shell_command", "update.auto_apply"} {
		if !strings.Contains(joined, want) {
			t.Errorf("%q must be ignored, ignored = %v", want, ignored)
		}
	}
	if _, ok := allowed["shell_command.enabled"]; ok {
		t.Error("dotted key leaked into the allowed patch")
	}
	upd, _ := allowed["update"].(map[string]interface{})
	if _, ok := upd["auto_apply"]; ok {
		t.Error("update.auto_apply leaked into the allowed patch")
	}
	if _, ok := upd["check_interval_hours"]; !ok {
		t.Error("a legitimate nested key was dropped")
	}
	if !isLockedConfigPath("shell_command.allowed_binaries") {
		t.Error("children of a locked section must be locked")
	}
	if isLockedConfigPath("shell_commandx") {
		t.Error("prefix match must stop at a dot boundary")
	}
}

func TestSyncSettingsFromConfigAppliesOnlyTouchedFields(t *testing.T) {
	installTempState(t)
	ctx := newTestAppContext()
	ctx.Settings.SetQuietHours(QuietSettings{Enabled: true, Start: TimePoint{Hour: 23}, End: TimePoint{Hour: 7}})
	ctx.Settings.SetReportsSettings(true, 2, []TimePoint{{Hour: 8}})
	ctx.Settings.SetDockerPrune(PruneSettings{Enabled: true, Day: "sunday", Hour: 4})

	cfg := *ctx.Cfg()
	cfg.QuietHours = QuietHoursConfig{Enabled: true, StartHour: 1, StartMinute: 30, EndHour: 2}
	cfg.Reports = ReportsConfig{Enabled: false, IntervalDays: 9, Times: []TimeConfig{{Hour: 6, Minute: 45}}}
	cfg.Docker.WeeklyPrune = DockerPruneConfig{Enabled: false, Day: "monday", Hour: 3}
	ctx.SetConfig(&cfg)

	syncSettingsFromConfig(ctx, []string{
		"quiet_hours", "quiet_hours.start_hour", "quiet_hours.start_minute",
		"reports", "reports.times",
		"docker", "docker.weekly_prune", "docker.weekly_prune.hour",
	})

	q := ctx.Settings.GetQuietHours()
	if q.Start != (TimePoint{Hour: 1, Minute: 30}) || q.End != (TimePoint{Hour: 7}) || !q.Enabled {
		t.Errorf("quiet hours = %+v, want only the start changed", q)
	}
	enabled, interval, times := ctx.Settings.GetReportsSettings()
	if !enabled || interval != 2 || len(times) != 1 || times[0] != (TimePoint{Hour: 6, Minute: 45}) {
		t.Errorf("reports = %v %d %v, want only the times changed", enabled, interval, times)
	}
	p := ctx.Settings.GetDockerPrune()
	if p != (PruneSettings{Enabled: true, Day: "sunday", Hour: 3}) {
		t.Errorf("prune = %+v, want only the hour changed", p)
	}
}

func TestApplyConfigPatchReportsTouchedPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	orig := configFile
	configFile = path
	t.Cleanup(func() { configFile = orig })
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := applyConfigPatch(map[string]interface{}{
		"quiet_hours": map[string]interface{}{"start_hour": 2},
	})
	if err != nil || !res.Applied {
		t.Fatalf("patch failed: %v %+v", err, res)
	}
	if strings.Join(res.Touched, ",") != "quiet_hours,quiet_hours.start_hour" {
		t.Fatalf("touched = %v", res.Touched)
	}
}
