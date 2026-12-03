package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

var (
	persistentLogFile *os.File
	persistentLogPath string
	loggingMu         sync.Mutex
)

func defaultPersistentLogPath() string {
	logPath := os.Getenv("NASBOT_LOG_FILE")
	if logPath == "" {
		logPath = filepath.Join("var", "nasbot.log")
	}
	return logPath
}

func ensureParentDir(path string) {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return
	}
	_ = os.MkdirAll(dir, 0o750)
}

// setupLogger initializes the structured logger
func setupLogger() {
	// tgbotapi logs its own errors (GetUpdatesChan prints every failed poll) to
	// a private stderr logger. Those errors are *url.Error values carrying the
	// endpoint URL, bot token included, so a network outage would write the
	// token to the journal every 3 seconds. Route them through slog, masked.
	// Set once here, not in setupLoggerLocked: that one re-runs after every log
	// prune, and SetLogger writes an unsynchronised package global the polling
	// goroutine reads.
	_ = tgbotapi.SetLogger(botLogger{})
	loggingMu.Lock()
	defer loggingMu.Unlock()
	setupLoggerLocked(true)
}

func setupLoggerLocked(announce bool) {
	if persistentLogFile != nil {
		_ = persistentLogFile.Sync()
		_ = persistentLogFile.Close()
		persistentLogFile = nil
	}

	logPath := defaultPersistentLogPath()
	persistentLogPath = logPath
	ensureParentDir(logPath)

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		logFile = nil
	}

	opts := &slog.HandlerOptions{
		Level: slog.LevelInfo,
		// AddSource: true, // Uncomment to see file/line numbers in logs (optional)
	}

	var out io.Writer = os.Stdout
	if logFile != nil {
		persistentLogFile = logFile
		out = io.MultiWriter(os.Stdout, logFile)
	}

	handler := slog.NewTextHandler(out, opts)
	logger := slog.New(handler).With("app", "nasbot")
	slog.SetDefault(logger)

	if announce {
		if logFile != nil {
			slog.Info("Persistent logging enabled", "file", logPath)
		} else {
			slog.Error("Persistent logging disabled: failed to open log file", "file", logPath)
		}
	}
}

func closeLogger() {
	loggingMu.Lock()
	defer loggingMu.Unlock()
	closeLoggerLocked()
}

func closeLoggerLocked() {
	if persistentLogFile == nil {
		return
	}
	_ = persistentLogFile.Sync()
	_ = persistentLogFile.Close()
	persistentLogFile = nil
}

func prunePersistentLogsAfterReport(ctx *AppContext) {
	retention := reportLogRetentionDuration(ctx)
	if retention <= 0 {
		return
	}
	if err := prunePersistentLogsOlderThan(retention); err != nil {
		slog.Error("Failed to prune persistent logs", "err", err, "retention", retention.String())
		return
	}
	slog.Info("Persistent logs pruned", "retention", retention.String())
}

// maxPersistentLogBytes is the size above which the log is pruned even when no
// report is due. Pruning otherwise only runs after a report, so with reports
// disabled the file would grow forever.
const maxPersistentLogBytes = 50 << 20

// pruneLogsIfOversized prunes the persistent log when it exceeds
// maxPersistentLogBytes, keeping the configured retention.
func pruneLogsIfOversized(ctx *AppContext) {
	loggingMu.Lock()
	path := persistentLogPath
	loggingMu.Unlock()
	if path == "" {
		path = defaultPersistentLogPath()
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() <= maxPersistentLogBytes {
		return
	}
	slog.Info("Persistent log is oversized, pruning", "bytes", info.Size())
	prunePersistentLogsAfterReport(ctx)
}

// logSizeGuard checks the log size periodically until runCtx is done.
func logSizeGuard(ctx *AppContext, runCtx context.Context) {
	t := time.NewTicker(30 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-runCtx.Done():
			return
		case <-t.C:
			pruneLogsIfOversized(ctx)
		}
	}
}

func reportLogRetentionDuration(ctx *AppContext) time.Duration {
	if ctx == nil {
		return 48 * time.Hour
	}

	// GetReportsSettings takes the read lock itself. Taking it here as well made
	// this a recursive RLock on a sync.RWMutex: a writer queuing between the two
	// acquisitions blocks the second one forever, and a deadlock is not a panic,
	// so goSafeResilient never restarted the report goroutine.
	reportsEnabled, reportInterval, _ := ctx.Settings.GetReportsSettings()

	if !reportsEnabled || reportInterval <= 0 {
		return 48 * time.Hour // default
	}

	// Keep logs for 2 report intervals plus 1 extra day (minimum 48 hours)
	days := reportInterval*2 + 1
	if days < 2 {
		days = 2
	}
	return time.Duration(days) * 24 * time.Hour
}

func prunePersistentLogsOlderThan(retention time.Duration) error {
	cutoff := time.Now().Add(-retention)

	loggingMu.Lock()
	defer loggingMu.Unlock()

	logPath := persistentLogPath
	if logPath == "" {
		logPath = defaultPersistentLogPath()
		persistentLogPath = logPath
	}

	closeLoggerLocked()
	defer setupLoggerLocked(false)

	in, err := os.Open(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer in.Close()

	tmpPath := logPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	writer := bufio.NewWriter(out)

	for scanner.Scan() {
		line := scanner.Text()
		if ts, ok := extractLogTimestamp(line); ok && ts.Before(cutoff) {
			continue
		}
		if _, err := writer.WriteString(line + "\n"); err != nil {
			_ = out.Close()
			_ = os.Remove(tmpPath)
			return err
		}
	}

	if err := scanner.Err(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	if err := writer.Flush(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, logPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

func extractLogTimestamp(line string) (time.Time, bool) {
	idx := strings.Index(line, "time=")
	if idx < 0 {
		return time.Time{}, false
	}

	valuePart := line[idx+len("time="):]
	if valuePart == "" {
		return time.Time{}, false
	}

	var raw string
	if valuePart[0] == '"' {
		end := strings.IndexByte(valuePart[1:], '"')
		if end < 0 {
			return time.Time{}, false
		}
		raw = valuePart[1 : end+1]
	} else {
		end := strings.IndexByte(valuePart, ' ')
		if end < 0 {
			raw = valuePart
		} else {
			raw = valuePart[:end]
		}
	}

	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}

	return ts, true
}

// botLogger adapts tgbotapi.BotLogger to slog, masking secrets in every line.
type botLogger struct{}

func (botLogger) Println(v ...interface{}) {
	slog.Warn("telegram", "msg", sanitizeSecrets(strings.TrimSuffix(fmt.Sprintln(v...), "\n")))
}

func (botLogger) Printf(format string, v ...interface{}) {
	slog.Warn("telegram", "msg", sanitizeSecrets(strings.TrimSuffix(fmt.Sprintf(format, v...), "\n")))
}
