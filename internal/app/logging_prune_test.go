package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// withTempLog points the persistent logger at a fresh file and restores the
// previous logger when the test ends.
func withTempLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nasbot.log")
	t.Setenv("NASBOT_LOG_FILE", path)
	prev := slog.Default()
	loggingMu.Lock()
	setupLoggerLocked(false)
	loggingMu.Unlock()
	t.Cleanup(func() {
		closeLogger()
		slog.SetDefault(prev)
	})
	return path
}

func logLine(ts time.Time, msg string) string {
	return fmt.Sprintf("time=%s level=INFO msg=%q app=nasbot\n", ts.Format(time.RFC3339Nano), msg)
}

// TestPruneKeepsLinesLoggedDuringPrune pins the no-loss swap: lines logged by
// other goroutines while the log is rewritten end up in the new file.
func TestPruneKeepsLinesLoggedDuringPrune(t *testing.T) {
	path := withTempLog(t)

	var old strings.Builder
	for i := 0; i < 20000; i++ {
		old.WriteString(logLine(time.Now().Add(-100*time.Hour), "old"))
	}
	logWriter.mu.Lock()
	_, _ = logWriter.file.WriteString(old.String())
	logWriter.mu.Unlock()

	const writers, perWriter = 4, 200
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < perWriter; i++ {
				slog.Info("concurrent", "w", w, "i", i)
			}
		}(w)
	}
	close(start)
	if err := prunePersistentLogsOlderThan(48 * time.Hour); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	slog.Info("after-prune")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, `msg="old"`) {
		t.Fatal("old lines survived the prune")
	}
	if got := strings.Count(text, "msg=concurrent"); got != writers*perWriter {
		t.Fatalf("lost lines logged during the prune: got %d, want %d", got, writers*perWriter)
	}
	if !strings.Contains(text, "msg=after-prune") {
		t.Fatal("logging after the prune does not reach the new file")
	}
}

// TestPruneBoundsSize pins the size cap: recent lines above the limit are
// trimmed from the oldest end, at a line boundary.
func TestPruneBoundsSize(t *testing.T) {
	path := withTempLog(t)

	line := logLine(time.Now(), strings.Repeat("x", 1000))
	n := int(maxPersistentLogBytes/int64(len(line))) + 2000
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(line)
	}
	b.WriteString(logLine(time.Now(), "newest"))
	logWriter.mu.Lock()
	_, _ = logWriter.file.WriteString(b.String())
	logWriter.mu.Unlock()

	if err := prunePersistentLogsOlderThan(48 * time.Hour); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) > maxPersistentLogBytes/2+int64(len(line)) {
		t.Fatalf("log not bounded: %d bytes", len(data))
	}
	if !strings.HasPrefix(string(data), "time=") {
		t.Fatal("trim did not cut at a line boundary")
	}
	if !strings.Contains(string(data), `msg="newest"`) {
		t.Fatal("the newest line must be kept")
	}
}

// TestPruneKeepsVeryLongLine pins that a single line longer than the old
// scanner buffer no longer makes every prune fail.
func TestPruneKeepsVeryLongLine(t *testing.T) {
	path := withTempLog(t)
	long := logLine(time.Now(), strings.Repeat("y", 3<<20))
	logWriter.mu.Lock()
	_, _ = logWriter.file.WriteString(logLine(time.Now().Add(-100*time.Hour), "old") + long)
	logWriter.mu.Unlock()

	if err := prunePersistentLogsOlderThan(48 * time.Hour); err != nil {
		t.Fatalf("prune failed on a long line: %v", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != long {
		t.Fatalf("unexpected content after prune (%d bytes)", len(data))
	}
}
