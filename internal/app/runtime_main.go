package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Global app context (required for handlers.go compatibility)
var app *AppContext

func init() {
	setupLogger()
	loadConfig() // Populates bootCfg
}

func RunBot() {
	slog.Info("NASBot boot sequence started", "pid", os.Getpid())

	defer func() {
		if r := recover(); r != nil {
			slog.Error("PANIC recovered", "err", r, "stack", string(debug.Stack()))
			if app != nil {
				saveState(app)
			}
			closeLogger()
		}
	}()

	acquirePIDLock()
	defer releasePIDLock()

	// Initialize AppContext from the bootstrap configuration
	app = InitApp(currentCfg())

	// Set Timezone
	tz := app.Cfg().Timezone
	if tz == "" {
		tz = "Europe/Rome"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		slog.Warn("Timezone not found, using UTC", "tz", tz)
		loc = time.UTC
	}
	app.State.TimeLocation = loc

	// Load persistent state
	loadState(app)
	addPowerLifecycleEvent(app, "boot", false, "system", "startup", "process-start")
	saveState(app)

	// Start Bot with a custom HTTP client to prevent infinite hangs on stale connections
	botClient := &http.Client{
		Timeout: 75 * time.Second, // Must be larger than long-polling timeout (60s)
	}
	bot, err := tgbotapi.NewBotAPIWithClient(app.Cfg().BotToken, tgbotapi.APIEndpoint, botClient)
	if err != nil {
		// The error is a *url.Error carrying the full endpoint URL, bot token
		// included. Logging goes to stdout as well as to the log file, so an
		// unsanitized error puts the token in the systemd journal.
		slog.Error("Failed to start bot", "err", sanitizeErr(err))
		closeLogger()
		os.Exit(1)
	}
	if httpClient, ok := bot.Client.(*http.Client); ok {
		httpClient.Timeout = 90 * time.Second
	}
	slog.Info("NASBot started", "user", bot.Self.UserName)

	// Clear webhook
	if _, err := bot.Request(tgbotapi.DeleteWebhookConfig{DropPendingUpdates: true}); err != nil {
		slog.Error("Delete webhook failed", "err", sanitizeErr(err))
	}

	// Register Bot Commands
	registerBotCommands(app, bot)

	// Startup Notification
	sendStartupNotification(app, bot)

	rootCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Signal Handling
	sigChan := make(chan os.Signal, 1)
	shutdownDone := make(chan struct{})
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	goSafe("signal-handler", func() {
		<-sigChan
		slog.Info("Shutdown signal received")
		cancel()
		// Mark the shutdown as intentional before the updates channel closes,
		// otherwise the main loop can observe the close first and log it as
		// unexpected.
		close(shutdownDone)
		bot.StopReceivingUpdates()
	})

	// Start Background Tasks
	goTracked(&bgWG, "stats-collector", func() { statsCollector(app, rootCtx) })
	goTracked(&bgWG, "monitor-alerts", func() { monitorAlerts(app, bot, rootCtx) })
	goTracked(&bgWG, "autonomous-manager", func() { autonomousManager(app, bot, rootCtx) })
	// Not tracked by bgWG: goSafeResilient re-runs the function after a panic,
	// which would call Done more than once.
	goSafeResilient("periodic-report", rootCtx, 5*time.Second, func() { periodicReport(app, bot, rootCtx) })
	goTracked(&bgWG, "log-size-guard", func() { logSizeGuard(app, rootCtx) })
	goTracked(&bgWG, "healthchecks-pinger", func() { startHealthchecksPinger(app, bot, rootCtx) })
	goTracked(&bgWG, "release-update-notifier", func() { updaterLoop(app, bot, rootCtx) })

	// The filesystem watchdog is not a goroutine of its own: it is the
	// "fs-space" lane of autonomousManager, so its Timer, its shutdown and its
	// panic recovery are the shared ones. Logged here because the lane is
	// otherwise invisible until its first check, and "nothing in the log" would
	// be indistinguishable from a dead branch again.
	if fsw := app.Cfg().FSWatchdog; fsw.Enabled {
		slog.Info("[FSWatchdog] attached to the autonomous manager",
			"first_check_in", fsWatchdogFirstCheckDelay,
			"check_every", fsw.CheckIntervalMins,
			"warning_pct", fsw.WarningThreshold,
			"critical_pct", fsw.CriticalThreshold)
	}

	// Send /start signal to healthchecks.io
	goSafe("healthchecks-start-ping", func() { pingHealthchecksStart(app) })

	// Wait for the first sample, so the first /status is not built on empty
	// statistics. Selective and bounded: the fixed two second sleep it replaces
	// ignored ctx.Stats entirely and could not be interrupted by rootCtx.
	if !waitForStatsReady(rootCtx, app, 5*time.Second) {
		slog.Warn("Boot continues without initial statistics", "timeout", "5s")
	}

	// Update Loop
	u := tgbotapi.NewUpdate(0)
	u.Timeout = 60
	updates := bot.GetUpdatesChan(u)

	for update := range updates {
		// Panic recovery for update loop
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("Panic in update loop", "err", r)
				}
			}()

			if update.CallbackQuery != nil {
				goSafe("callback-handler", func() { handleCallback(bot, update.CallbackQuery) })
				return
			}

			if update.Message == nil {
				return
			}

			// Both must match: the sender (as the callback path checks) and the
			// chat. Replies go to msg.Chat.ID, so a message from the allowed
			// user in a group must not be answered there.
			if update.Message.From == nil ||
				update.Message.From.ID != app.Cfg().AllowedUserID ||
				update.Message.Chat.ID != app.Cfg().AllowedUserID {
				return
			}

			if update.Message.IsCommand() {
				// handlers.go handleCommand
				goSafe("command-handler", func() { handleCommand(bot, update.Message) })
			} else {
				// Non-command message handler
				goSafe("message-handler", func() { handleMessage(bot, update.Message) })
			}
		}()
	}

	// Let the long-lived loops observe the cancelled context before the final
	// save, so none of them writes state after it. Bounded: a loop stuck in a
	// slow external command must not hold the shutdown.
	waitTimeout(&bgWG, 5*time.Second)
	saveState(app)
	select {
	case <-shutdownDone:
		slog.Info("NASBot shutdown complete")
	default:
		slog.Warn("Updates channel closed unexpectedly")
	}
	closeLogger()
}

// bgWG tracks the long-lived background loops started in Run.
var bgWG sync.WaitGroup

// goTracked is goSafe for a loop that must be waited for at shutdown.
func goTracked(wg *sync.WaitGroup, name string, fn func()) {
	wg.Add(1)
	goSafe(name, func() {
		defer wg.Done()
		fn()
	})
}

// waitTimeout waits for wg, giving up after d. It reports whether it finished.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		slog.Warn("Background loops still running at shutdown", "waited", d)
		return false
	}
}

func goSafe(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("Panic recovered in goroutine", "goroutine", name, "err", r, "stack", string(debug.Stack()))
			}
		}()
		fn()
	}()
}

// runGuarded runs one iteration of a long-lived loop and keeps a panic from
// ending the loop: a monitor that silently stops is worse than one lost check.
func runGuarded(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Panic recovered in loop iteration", "loop", name, "err", r, "stack", string(debug.Stack()))
		}
	}()
	fn()
}

func goSafeResilient(name string, runCtx context.Context, restartDelay time.Duration, fn func()) {
	go func() {
		for {
			panicked := false
			func() {
				defer func() {
					if r := recover(); r != nil {
						panicked = true
						slog.Error("Panic recovered in resilient goroutine", "goroutine", name, "err", r, "stack", string(debug.Stack()))
					}
				}()
				fn()
			}()

			select {
			case <-runCtx.Done():
				return
			default:
			}

			if panicked {
				slog.Warn("Resilient goroutine restarting after panic", "goroutine", name)
			} else {
				slog.Warn("Resilient goroutine exited unexpectedly, restarting", "goroutine", name)
			}

			if !sleepWithContext(runCtx, restartDelay) {
				return
			}
		}
	}()
}

// waitForStatsReady blocks until the stats collector has published its first
// sample, the context is cancelled or the timeout expires, whichever comes
// first. It reports whether the statistics are ready.
func waitForStatsReady(runCtx context.Context, appCtx *AppContext, timeout time.Duration) bool {
	if appCtx == nil || appCtx.Stats == nil {
		return false
	}
	if _, ready := appCtx.Stats.Get(); ready {
		return true
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
			if _, ready := appCtx.Stats.Get(); ready {
				return true
			}
		}
	}
}

func sendStartupNotification(ctx *AppContext, bot BotAPI) {
	var nextReportStr string
	enabled, _, _, _ := ctx.Settings.GetReportsDetailedSettings()
	if enabled {
		nextReportStr = getNextReportDescription(ctx)
	} else {
		nextReportStr = ctx.Tr("boot_reports_disabled")
	}

	var quietInfo string
	quiet := ctx.Settings.GetQuietHours()
	if quiet.Enabled {
		quietInfo = fmt.Sprintf(ctx.Tr("boot_quiet_fmt"), quiet.Start.Hour, quiet.Start.Minute, quiet.End.Hour, quiet.End.Minute)
	}

	// Check if bot was updated since last run
	var updateInfo string
	ctx.State.Mu.Lock()
	// LastReleaseNotified cannot tell: it already holds the new tag after an
	// update, and a tag that was only announced when the user did not update.
	prevVersion := ctx.State.LastRunVersion
	if prevVersion != "" && prevVersion != Version {
		updateInfo = fmt.Sprintf(ctx.Tr("update_completed"), prevVersion, Version)
	}
	ctx.State.LastRunVersion = Version
	ctx.State.Mu.Unlock()
	if prevVersion != Version {
		// Synchronous: a crash right after start-up must not repeat the announcement.
		saveState(ctx)
	}

	updateInfo += checkAppliedReleaseTook(ctx)
	crashInfo := checkPreviousBootCrash(ctx)
	startupText := fmt.Sprintf(ctx.Tr("boot_online"), nextReportStr, quietInfo) + updateInfo + crashInfo

	msg := tgbotapi.NewMessage(ctx.Cfg().AllowedUserID, startupText)
	msg.ParseMode = "Markdown"
	safeSend(bot, msg)
}

func registerBotCommands(ctx *AppContext, bot BotAPI) {
	cmds := []tgbotapi.BotCommand{
		{Command: "status", Description: ctx.Tr("cmd_status_desc")},
		{Command: "quick", Description: ctx.Tr("cmd_quick_desc")},
		{Command: "docker", Description: ctx.Tr("cmd_docker_desc")},
		{Command: "dstats", Description: ctx.Tr("cmd_dstats_desc")},
		{Command: "top", Description: ctx.Tr("cmd_top_desc")},
		{Command: "temp", Description: ctx.Tr("cmd_temp_desc")},
		{Command: "net", Description: ctx.Tr("cmd_net_desc")},
		{Command: "logs", Description: ctx.Tr("cmd_logs_desc")},
		{Command: "logsearch", Description: ctx.Tr("cmd_logsearch_desc")},
		{Command: "report", Description: ctx.Tr("cmd_report_desc")},
		{Command: "health", Description: ctx.Tr("cmd_health_desc")},
		{Command: "config", Description: ctx.Tr("cmd_config_desc")},
		{Command: "sysinfo", Description: ctx.Tr("cmd_sysinfo_desc")},
		{Command: "diskpred", Description: ctx.Tr("cmd_diskpred_desc")},
		{Command: "settings", Description: ctx.Tr("cmd_settings_desc")},
		{Command: "update", Description: ctx.Tr("cmd_update_desc")},
		{Command: "changelog", Description: ctx.Tr("cmd_changelog_desc")},
		{Command: "diskinfo", Description: ctx.Tr("cmd_diskinfo_desc")},
		{Command: "processes", Description: ctx.Tr("cmd_processes_desc")},
		{Command: "ask", Description: ctx.Tr("cmd_ask_desc")},
		{Command: "speedtest", Description: ctx.Tr("cmd_speedtest_desc")},
		{Command: "backup", Description: ctx.Tr("cmd_backup_desc")},
		{Command: "adblock", Description: ctx.Tr("cmd_adblock_desc")},
		{Command: "language", Description: ctx.Tr("cmd_language_desc")},
		{Command: "ping", Description: ctx.Tr("cmd_ping_desc")},
		{Command: "version", Description: ctx.Tr("cmd_version_desc")},
		{Command: "reboot", Description: ctx.Tr("cmd_reboot_desc")},
		{Command: "shutdown", Description: ctx.Tr("cmd_shutdown_desc")},
		{Command: "help", Description: ctx.Tr("cmd_help_desc")},
	}

	req := tgbotapi.NewSetMyCommands(cmds...)
	if _, err := bot.Request(req); err != nil {
		slog.Warn("Failed to register bot commands", "err", sanitizeErr(err))
	} else {
		slog.Debug("Bot commands registered successfully")
	}
}

// Global PID file variable
var pidFile *os.File

func pidFilePath() string {
	if p := os.Getenv("NASBOT_PID_FILE"); p != "" {
		return p
	}
	return "var/nasbot.pid"
}

func acquirePIDLock() {
	pidPath := pidFilePath()
	ensureParentDir(pidPath)

	f, err := os.OpenFile(pidPath, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		slog.Error("PID lock failed", "err", err)
		os.Exit(1)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		slog.Error("Another instance is already running", "pid_file", pidPath)
		os.Exit(1)
	}

	if err := f.Truncate(0); err == nil {
		_, _ = f.Seek(0, 0)
		_, _ = f.WriteString(fmt.Sprintf("%d", os.Getpid()))
	}

	pidFile = f
}

func releasePIDLock() {
	if pidFile == nil {
		return
	}
	_ = pidFile.Close()
	pidFile = nil
}
