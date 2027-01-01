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

// persistentLogWriter is the single writer the slog handler is built on. It
// owns the log file: the prune swaps the file under w.mu, so a line logged by
// another goroutine while the log is rewritten is either copied into the new
// file or written to it, never sent to a closed descriptor.
type persistentLogWriter struct {
	mu   sync.Mutex
	file *os.File
}

var logWriter = &persistentLogWriter{}

func (w *persistentLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = os.Stdout.Write(p)
	if w.file != nil {
		_, _ = w.file.Write(p)
	}
	return len(p), nil
}

// swap installs f as the log file and closes the previous one. The caller
// holds w.mu.
func (w *persistentLogWriter) swapLocked(f *os.File) {
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
	}
	w.file = f
}

func openPersistentLog(path string) *os.File {
	ensureParentDir(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil
	}
	return f
}

func setupLoggerLocked(announce bool) {
	logPath := defaultPersistentLogPath()
	persistentLogPath = logPath
	logFile := openPersistentLog(logPath)

	logWriter.mu.Lock()
	logWriter.swapLocked(logFile)
	logWriter.mu.Unlock()

	opts := &slog.HandlerOptions{
		Level: slog.LevelInfo,
		// AddSource: true, // Uncomment to see file/line numbers in logs (optional)
	}

	handler := slog.NewTextHandler(logWriter, opts)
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
	logWriter.mu.Lock()
	logWriter.swapLocked(nil)
	logWriter.mu.Unlock()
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

// prunePersistentLogsOlderThan rewrites the log without the lines older than
// retention, and then, if it is still above maxPersistentLogBytes, without the
// oldest lines until it fits in half of that: an age-only prune removed nothing
// when more than the limit was logged inside the retention window, so the file
// kept growing and was rewritten in full every 30 minutes.
//
// The live file stays open while the copy is built. Only the final step (copy
// the lines appended meanwhile, rename, reopen) runs under the writer lock, so
// no line logged during the prune is lost.
func prunePersistentLogsOlderThan(retention time.Duration) error {
	cutoff := time.Now().Add(-retention)

	loggingMu.Lock()
	defer loggingMu.Unlock()

	logPath := persistentLogPath
	if logPath == "" {
		logPath = defaultPersistentLogPath()
		persistentLogPath = logPath
	}

	in, err := os.Open(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer in.Close()

	tmpPath := logPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	reader := bufio.NewReaderSize(in, 64*1024)
	writer := bufio.NewWriter(out)
	if err := copyLogLines(reader, writer, cutoff); err != nil {
		return fail(err)
	}
	if err := writer.Flush(); err != nil {
		return fail(err)
	}
	if err := trimLogToSize(out, maxPersistentLogBytes/2); err != nil {
		return fail(err)
	}

	logWriter.mu.Lock()
	defer logWriter.mu.Unlock()

	// Lines appended to the live file since the copy reached EOF: same inode,
	// so the reader simply continues.
	if _, err := out.Seek(0, io.SeekEnd); err != nil {
		return fail(err)
	}
	if _, err := io.Copy(out, reader); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, logPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	logWriter.swapLocked(openPersistentLog(logPath))
	return nil
}

// copyLogLines copies the lines of r that are not older than cutoff. Lines
// without a parseable timestamp are kept. A line is read whole whatever its
// length (bufio.Scanner used to fail the whole prune on a line over 2MB).
func copyLogLines(r *bufio.Reader, w *bufio.Writer, cutoff time.Time) error {
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			if !strings.HasSuffix(line, "\n") {
				// Partial last line: a writer is mid-line. Keep it, the tail
				// copy under the writer lock appends the rest.
				if _, werr := w.WriteString(line); werr != nil {
					return werr
				}
				return nil
			}
			if ts, ok := extractLogTimestamp(line); !ok || !ts.Before(cutoff) {
				if _, werr := w.WriteString(line); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// trimLogToSize drops the oldest lines of f until it is at most keep bytes,
// cutting at a line boundary. f is left positioned anywhere.
func trimLogToSize(f *os.File, keep int64) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size <= 2*keep {
		return nil
	}
	// The kept tail starts past keep, so copying it forward to offset 0 never
	// overwrites bytes still to be read, and needs no keep-sized buffer.
	tail := size - keep
	first, err := bufio.NewReader(io.NewSectionReader(f, tail, keep)).ReadString('\n')
	if err == nil {
		tail += int64(len(first)) // drop the line cut in half
	} else if err != io.EOF {
		return err
	}
	n, err := io.Copy(io.NewOffsetWriter(f, 0), io.NewSectionReader(f, tail, size-tail))
	if err != nil {
		return err
	}
	return f.Truncate(n)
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
