package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nasbot/pkg/model"
)

// TestBotLoggerMasksToken pins the tgbotapi logger hook: GetUpdatesChan logs
// every failed poll with the full endpoint URL, so the token must be masked
// before the line reaches the log file or the journal.
func TestBotLoggerMasksToken(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	token := strings.Join([]string{"123456789", strings.Repeat("A", 35) + "-" + strings.Repeat("b", 20)}, ":")
	line := `Post "https://api.telegram.org/bot` + token + `/getUpdates": dial tcp: i/o timeout`

	botLogger{}.Println(line)
	botLogger{}.Printf("Endpoint: %s", line)

	out := buf.String()
	if strings.Contains(out, token) {
		t.Fatalf("bot token leaked into the log: %s", out)
	}
	if strings.Count(out, "i/o timeout") != 2 {
		t.Fatalf("expected both lines logged, got: %s", out)
	}
}

// TestReleaseAlreadyHandled pins the auto-apply guard: a tag that was already
// installed must not be downloaded and announced again on every tick.
func TestReleaseAlreadyHandledLegacy(t *testing.T) {
	ctx := newTestAppContext()
	if releaseAlreadyHandled(ctx, "v9.9.9") {
		t.Fatal("fresh state must not report the tag as handled")
	}
	markReleaseNotified(ctx, "v9.9.9")
	if !releaseAlreadyHandled(ctx, "v9.9.9") {
		t.Fatal("marked tag must be reported as handled")
	}
	if releaseAlreadyHandled(ctx, "v9.9.10") {
		t.Fatal("a newer tag must not be reported as handled")
	}
}

func TestParseMdstatReportsInactiveArray(t *testing.T) {
	in := "Personalities : [raid1]\nmd127 : inactive sdb1[1](S)\n      976630336 blocks super 1.2\nunused devices: <none>\n"
	issues := parseMdstatIssues(in)
	if len(issues) != 1 || !strings.Contains(issues[0], "inactive: md127") {
		t.Fatalf("inactive array not reported: %v", issues)
	}
	active := "md0 : active raid1 sda1[0] sdb1[1]\n      104320 blocks [2/2] [UU]\n"
	if got := parseMdstatIssues(active); len(got) != 0 {
		t.Fatalf("healthy active array reported: %v", got)
	}
}

// TestDiskCooldownPerKind pins the per-kind cooldown: the "removed" slot
// survives the pass that stamped it (so flaps do not spam), while the "added"
// recovery message is never swallowed by the removal's cooldown.
func TestDiskCooldownPerKind(t *testing.T) {
	installTempState(t)
	ctx := setupTestAppContextForDisks()
	bot := &mockBotWithSent{}
	const gone = "/mnt/nasbot-test-never-mounted"

	ctx.Monitor.Mu.Lock()
	ctx.Monitor.DiskMountsInitialized = true
	ctx.Monitor.DiskMountsSnapshot = map[string]DiskMountInfo{
		gone: {Mountpoint: gone, Device: "/dev/sdz1", Fstype: "ext4", Accessible: true},
	}
	ctx.Monitor.DiskMountAlertCooldown["stale|/mnt/x"] = time.Now().Add(-2 * diskErrorAlertCooldown)
	ctx.Monitor.Mu.Unlock()

	checkDiskMounts(ctx, bot)

	ctx.Monitor.Mu.Lock()
	_, removedKept := ctx.Monitor.DiskMountAlertCooldown[diskAlertKey(diskAlertRemoved, gone)]
	_, staleKept := ctx.Monitor.DiskMountAlertCooldown["stale|/mnt/x"]
	ctx.Monitor.Mu.Unlock()
	if !removedKept {
		t.Fatal("cooldown for the just-removed mount was purged in the same pass")
	}
	if staleKept {
		t.Fatal("expired cooldown slots must be purged")
	}

	if !takeDiskAlertCooldown(ctx, diskAlertAdded, gone, false) {
		t.Fatal("the recovery alert must not be blocked by the removal cooldown")
	}
	if takeDiskAlertCooldown(ctx, diskAlertRemoved, gone, false) {
		t.Fatal("a second removal inside the window must be throttled")
	}
}

// TestFSWatchdogEscalationBypassesWarningCooldown pins the escalation fix: a
// warning stamps the cooldown, and the CRITICAL alert (with its deep scan) must
// still go out instead of waiting hours behind it.
func TestFSWatchdogEscalationBypassesWarningCooldown(t *testing.T) {
	w := &FSWatchdog{}
	const p = "/mnt/data"
	if !w.allowAlert(p, time.Hour, false) {
		t.Fatal("first warning must pass")
	}
	if w.allowAlert(p, time.Hour, false) {
		t.Fatal("second warning must be throttled")
	}
	if !w.allowAlert(p, 6*time.Hour, true) {
		t.Fatal("escalation to critical must bypass the warning cooldown")
	}
	if w.allowAlert(p, 6*time.Hour, true) {
		t.Fatal("repeated critical must be throttled")
	}
	if w.allowAlert(p, time.Hour, false) {
		t.Fatal("a warning right after a critical must stay throttled")
	}
}

// TestAutoApplyGuardUsesAppliedNotAnnounced pins the split between the two
// markers: an announced-only tag must still be auto-applied (the user may
// have enabled auto_apply since), an applied one must not be re-applied.
func TestAutoApplyGuardUsesAppliedNotAnnounced(t *testing.T) {
	ctx := newTestAppContext()
	markReleaseNotified(ctx, "v9.9.9")
	if releaseAlreadyApplied(ctx, "v9.9.9") {
		t.Fatal("an announced-only tag must still be auto-applicable")
	}
	ctx.State.LastReleaseApplied = "v9.9.9"
	if !releaseAlreadyApplied(ctx, "v9.9.9") {
		t.Fatal("an applied tag must not be auto-applied again")
	}
}

// TestCheckAppliedReleaseTook pins the boot warning: an applied release that
// is newer than the running binary did not install, the user is told and the
// release is re-announced; a release that did install says nothing.
func TestCheckAppliedReleaseTook(t *testing.T) {
	prev := Version
	Version = "v1.10.0"
	t.Cleanup(func() { Version = prev })
	ctx := newTestAppContext()
	if got := checkAppliedReleaseTook(ctx); got != "" {
		t.Fatalf("no applied release must give no warning, got %q", got)
	}

	ctx.State.LastReleaseApplied = "v999.0.0"
	ctx.State.LastReleaseNotified = "v999.0.0"
	if got := checkAppliedReleaseTook(ctx); !strings.Contains(got, "v999.0.0") {
		t.Fatalf("a failed install must be reported, got %q", got)
	}
	if ctx.State.LastReleaseNotified != "" {
		t.Fatal("a failed install must be re-announced")
	}
	if ctx.State.LastReleaseApplied != "v999.0.0" {
		t.Fatal("the applied marker must stay, or auto-apply would loop")
	}

	ctx.State.LastReleaseApplied = "v0.0.1"
	if got := checkAppliedReleaseTook(ctx); got != "" {
		t.Fatalf("an installed release must give no warning, got %q", got)
	}
}

// TestHostUpLongEnoughForReboot pins the boot grace of the network
// force-reboot: a freshly booted host is never rebooted again.
func TestHostUpLongEnoughForReboot(t *testing.T) {
	prev := hostUptime
	t.Cleanup(func() { hostUptime = prev })

	hostUptime = func() (uint64, error) { return 120, nil }
	if hostUpLongEnoughForReboot() {
		t.Fatal("a host up for 2 minutes must not be force-rebooted")
	}
	hostUptime = func() (uint64, error) { return uint64(2 * time.Hour / time.Second), nil }
	if !hostUpLongEnoughForReboot() {
		t.Fatal("a host up for 2 hours may be force-rebooted")
	}
	hostUptime = func() (uint64, error) { return 0, errors.New("no /proc") }
	if !hostUpLongEnoughForReboot() {
		t.Fatal("an unreadable uptime must not block the reboot")
	}
}

// TestHealthchecksServerErrorIsNotDowntime pins that a 5xx/429 from the
// healthchecks service (the NAS reached it) is not counted as NAS downtime.
func TestHealthchecksServerErrorIsNotDowntime(t *testing.T) {
	installTempState(t)
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		ctx := newTestAppContext()
		cfg := *ctx.Cfg()
		cfg.Healthchecks.PingURL = srv.URL
		ctx.Config = &cfg
		publishConfig(&cfg)
		ctx.HTTP = srv.Client()

		pingHealthchecks(ctx, &mockBotWithSent{}, context.Background())
		srv.Close()

		if got := ctx.Monitor.Healthchecks.FailedPings; got != 0 {
			t.Fatalf("HTTP %d counted as %d failed pings", code, got)
		}
		if ctx.Monitor.Healthchecks.TotalPings != 0 || ctx.Monitor.Healthchecks.LastPingSuccess {
			t.Fatalf("HTTP %d must not be recorded at all", code)
		}
	}

	// Control: a 404 (wrong check URL) is still a failure, which proves the
	// ping actually ran against the test server above.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	ctx := newTestAppContext()
	cfg := *ctx.Cfg()
	cfg.Healthchecks.PingURL = srv.URL
	ctx.Config = &cfg
	publishConfig(&cfg)
	ctx.HTTP = srv.Client()
	pingHealthchecks(ctx, &mockBotWithSent{}, context.Background())
	if ctx.Monitor.Healthchecks.FailedPings != 1 {
		t.Fatalf("HTTP 404 must count as a failure, got %d", ctx.Monitor.Healthchecks.FailedPings)
	}
}

// TestCanAutoRestartSpacing pins the minimum spacing between two automatic
// restarts of the same container.
func TestCanAutoRestartSpacing(t *testing.T) {
	ctx := newTestAppContext()
	ctx.Docker.AutoRestarts = map[string][]time.Time{"web": {time.Now().Add(-2 * time.Minute)}}
	if canAutoRestart(ctx, "web") {
		t.Fatal("a container restarted 2 minutes ago must not be restarted again")
	}
	ctx.Docker.AutoRestarts["web"] = []time.Time{time.Now().Add(-20 * time.Minute)}
	if !canAutoRestart(ctx, "web") {
		t.Fatal("a container restarted 20 minutes ago may be restarted")
	}
}

// TestReadDiskSMARTStandby pins "-n standby": a spun-down disk is reported as
// STANDBY (not UNKNOWN) and shown as such, without being read.
func TestReadDiskSMARTStandby(t *testing.T) {
	restore := setCommandRunner(mockRunner{
		exists: true,
		out:    []byte("smartctl 7.4\nDevice is in STANDBY mode, exit(2)\n"),
		err:    errors.New("exit status 2"),
	})
	defer restore()

	temp, health := readDiskSMART("sda")
	if health != model.SmartHealthStandby || temp != -1 {
		t.Fatalf("got (%d, %q), want (-1, STANDBY)", temp, health)
	}
}

func TestWithoutExcludedDevices(t *testing.T) {
	got := withoutExcludedDevices([]string{"sda", "sdb", "sdc"}, []string{"/dev/sdb", " sdc "})
	if len(got) != 1 || got[0] != "sda" {
		t.Fatalf("got %v, want [sda]", got)
	}
	if got := withoutExcludedDevices([]string{"sda"}, nil); len(got) != 1 {
		t.Fatalf("no exclusion must keep everything, got %v", got)
	}
}

// TestThresholdPatchTouchesOnlyOneMount pins the race fix: the patch for a
// disk threshold carries only that mount, so deepMerge leaves the others as
// they are in the file instead of restoring them from a stale snapshot.
func TestThresholdPatchTouchesOnlyOneMount(t *testing.T) {
	patch := thresholdPatch("disk:/mnt/a", "/mnt/a", "w", 75)
	disks := patch["notifications"].(map[string]interface{})["secondary_disks"].(map[string]interface{})
	if len(disks) != 1 {
		t.Fatalf("patch must carry only the touched mount, got %v", disks)
	}
	node := disks["/mnt/a"].(map[string]interface{})
	if len(node) != 1 || node["warning_threshold"] != 75.0 {
		t.Fatalf("patch must carry only the touched field, got %v", node)
	}

	// The file meanwhile got a newer value for /mnt/b: it must survive.
	file := map[string]interface{}{"notifications": map[string]interface{}{"secondary_disks": map[string]interface{}{
		"/mnt/a": map[string]interface{}{"enabled": true, "warning_threshold": 80.0, "critical_threshold": 90.0},
		"/mnt/b": map[string]interface{}{"enabled": true, "warning_threshold": 60.0, "critical_threshold": 85.0},
	}}}
	deepMerge(file, patch)
	got := file["notifications"].(map[string]interface{})["secondary_disks"].(map[string]interface{})
	if got["/mnt/b"].(map[string]interface{})["warning_threshold"] != 60.0 {
		t.Fatal("a concurrent edit on another mount was overwritten")
	}
	if got["/mnt/a"].(map[string]interface{})["critical_threshold"] != 90.0 {
		t.Fatal("untouched fields of the edited mount were lost")
	}
}

// TestThresholdPatchNewMountKeepsBothEdits: warning then critical on a mount the
// file does not have yet. The second edit must not reset the first one.
func TestThresholdPatchNewMountKeepsBothEdits(t *testing.T) {
	path := writeCompleteConfig(t, []string{"sda"})
	pinConfigPathAndSysfs(t, path, t.TempDir())
	// Both patches are built before either is applied, as in the race.
	w := thresholdPatch("disk:/mnt/new", "/mnt/new", "w", 85)
	c := thresholdPatch("disk:/mnt/new", "/mnt/new", "c", 97)
	for i, patch := range []map[string]interface{}{w, c} {
		if _, err := applyConfigPatch(patch); err != nil {
			t.Fatal(err)
		}
		m, err := readConfigFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg, _, _, err := decodeConfigMap(m)
		if err != nil {
			t.Fatal(err)
		}
		want := ResourceConfig{Enabled: true, WarningThreshold: 85, CriticalThreshold: []float64{95, 97}[i]}
		if got := cfg.Notifications.SecondaryDisks["/mnt/new"]; got != want {
			t.Fatalf("after patch %d: got %+v, want %+v", i, got, want)
		}
	}
}

func TestSmartSaysStandbyModes(t *testing.T) {
	for mode, want := range map[string]bool{
		"STANDBY": true, "STANDBY_Y": true, "SLEEP": true, "ACTIVE or IDLE": false, "IDLE_A": false,
	} {
		if got := smartSaysStandby([]byte("Device is in " + mode + " mode, exit(2)\n")); got != want {
			t.Errorf("%s: got %v, want %v", mode, got, want)
		}
	}
}

func TestGetSmartDevicesHonoursExclusion(t *testing.T) {
	ctx := newTestAppContext()
	smart := &ctx.Config.Notifications.SMART
	smart.Devices, smart.ExcludedDevices = []string{"sdb"}, []string{"sdb"}
	if got := getSmartDevices(ctx); len(got) != 0 {
		t.Errorf("every disk excluded: got %v", got)
	}
	smart.Devices = nil
	if got := getSmartDevices(ctx); !slices.Equal(got, []string{"sda"}) {
		t.Errorf("fallback list: got %v, want [sda]", got)
	}
}

// sleepingDisk answers skipped to a "-n standby" read and health to a waking one.
type sleepingDisk struct {
	mockRunner
	skipped, health string
	waking          int
}

func (d *sleepingDisk) Output(_ context.Context, _ string, args ...string) ([]byte, error) {
	if slices.Contains(args, "standby") {
		return []byte(d.skipped), errors.New("exit status 2")
	}
	if slices.Contains(args, "-H") {
		d.waking++
	}
	return []byte(d.health), nil
}

// TestSMARTMonitorReadsSleepingDiskWhenOverdue: a disk never read since startup
// is woken once, its failure then outlives the cycles it sleeps through, and it
// is read again only after smartMaxUnread.
func TestSMARTMonitorReadsSleepingDiskWhenOverdue(t *testing.T) {
	for name, skipped := range map[string]string{
		"standby":            "Device is in STANDBY mode, exit(2)\n",
		"unknown power mode": "CHECK POWER MODE returned unknown value 0x42\n",
	} {
		t.Run(name, func(t *testing.T) {
			pinConfigPathAndSysfs(t, writeCompleteConfig(t, []string{"sda"}), t.TempDir())
			disk := &sleepingDisk{skipped: skipped, health: "self-assessment test result: FAILED!\n"}
			t.Cleanup(setCommandRunner(disk))
			prev := app
			app = newSMARTSyncContext([]string{"sda"})
			t.Cleanup(func() { app = prev })
			ctx := app

			check := func(step string, wantAlerts, wantWaking int) {
				t.Helper()
				ctx.Monitor.SmartLastCheckTime = time.Time{}
				alerts := (&SMARTMonitor{}).Check(ctx, &Stats{})
				if len(alerts) != wantAlerts || disk.waking != wantWaking {
					t.Fatalf("%s: %d alerts, %d waking reads; want %d, %d", step, len(alerts), disk.waking, wantAlerts, wantWaking)
				}
			}
			check("first check", 1, 1)
			check("still asleep", 1, 1)
			ctx.Monitor.SmartLastFullRead["sda"] = time.Now().Add(-smartMaxUnread)
			disk.health = "self-assessment test result: PASSED\n"
			check("overdue, now healthy", 0, 2)
		})
	}
}

// TestThresholdStepConcurrentTaps: quick taps on the same button all count.
func TestThresholdStepConcurrentTaps(t *testing.T) {
	path := writeCompleteConfig(t, []string{"sda"})
	pinConfigPathAndSysfs(t, path, t.TempDir())
	prev := app
	app = newTestAppContext()
	t.Cleanup(func() { app = prev })
	ctx := app
	if _, err := applyConfigPatch(thresholdPatch("cpu", "", "w", 50)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			handleThresholdStep(ctx, &mockBotWithSent{}, 1, 1, "inc", "w", "cpu")
		}()
	}
	wg.Wait()
	if got := ctx.Cfg().Notifications.CPU.WarningThreshold; got != 70 {
		t.Fatalf("4 taps from 50: got %v, want 70", got)
	}
}

func TestTrimLogToSize(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"under the limit": {"aaaa\nbbbb\n", "aaaa\nbbbb\n"},
		"cuts at a line":  {"aaaa\nbbbb\ncccc\ndddd\neeee\n", "dddd\neeee\n"},
		"no newline":      {strings.Repeat("x", 15) + strings.Repeat("y", 12), strings.Repeat("y", 12)},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "log"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(tc.in); err != nil {
				t.Fatal(err)
			}
			if err := trimLogToSize(f, 12); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(f.Name())
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}
