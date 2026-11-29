package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nasbot/internal/format"
	"nasbot/pkg/model"
)

func getLogsText(ctx *AppContext) string {
	tr := ctx.Tr
	recentLogs, err := getRecentLogs(ctx)
	if err != nil {
		slog.Warn("/logs could not read system logs", "err", sanitizeErr(err))
		return tr("logs_title") + tr("logs_none")
	}

	return fmt.Sprintf("%s```\n%s\n```", tr("logs_title"), codeText(recentLogs))
}

// errNoLogs is internal only: the user sees the translated "no logs" message.
var errNoLogs = errors.New("no logs available")

func getRecentLogs(_ *AppContext) (string, error) {
	reqCtx, cancel := context.WithTimeout(context.Background(), logCmdTimeout)
	defer cancel()

	out, err := runCommandOutput(reqCtx, "dmesg")
	if err != nil || len(out) == 0 {
		// Own context for the fallback: when dmesg blocks until its deadline
		// (common when the kernel ring buffer is full) the request context is
		// already expired, so journalctl had ~0 ms left and /logs reported
		// "No logs available" even though journalctl would have worked.
		fallbackCtx, cancelFallback := context.WithTimeout(context.Background(), logCmdTimeout)
		defer cancelFallback()

		fallbackOut, fallbackErr := runCommandOutput(fallbackCtx, "journalctl", "-n", strconv.Itoa(maxLogLines), "--no-pager")
		if fallbackErr != nil || len(fallbackOut) == 0 {
			if err != nil {
				return "", fmt.Errorf("dmesg failed: %w; journalctl failed: %v", err, fallbackErr)
			}
			return "", errNoLogs
		}
		out = fallbackOut
	}
	if len(out) == 0 {
		return "", errNoLogs
	}

	// Before the cuts below, see SanitizeLog.
	lines := strings.Split(model.SanitizeLog(string(out)), "\n")
	start := len(lines) - maxLogLines
	if start < 0 {
		start = 0
	}
	recentLogs := strings.Join(lines[start:], "\n")

	// Keep the newest lines: a byte slice would split runes in half and turn
	// non-ASCII kernel timestamps into U+FFFD, which makes Telegram reject the
	// message.
	recentLogs = runeTail(recentLogs, maxLogChars)

	return strings.TrimSpace(recentLogs), nil
}

// ═══════════════════════════════════════════════════════════════════
//  LOG SEARCH
// ═══════════════════════════════════════════════════════════════════

// reContainerName is the grammar Docker itself enforces on container names.
var reContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

func getLogSearchText(ctx *AppContext, args string) string {
	tr := ctx.Tr
	// Parse: container keyword
	parts := strings.SplitN(strings.TrimSpace(args), " ", 2)
	if len(parts) < 2 {
		return tr("logsearch_usage")
	}

	container := parts[0]
	keyword := parts[1]

	// docker would read a leading "-" as an option, so only real names pass.
	if !reContainerName.MatchString(container) {
		return tr("logsearch_invalid_container")
	}

	// Search logs
	reqCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, err := runCommandOutput(reqCtx, "docker", "logs", "--tail", "500", container)
	if err != nil {
		return trf(tr, "err_generic", codeText(sanitizeErr(err).Error()))
	}

	// Filter lines containing keyword
	lines := strings.Split(model.SanitizeLog(string(out)), "\n")
	var matches []string
	keywordLower := strings.ToLower(keyword)

	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), keywordLower) {
			// Truncate long lines (rune-safe)
			matches = append(matches, format.Truncate(line, maxLogLineChars))
		}
	}

	if len(matches) == 0 {
		return trf(tr, "logsearch_no_matches", codeText(keyword), container)
	}

	// Limit to last 10 matches
	totalFound := len(matches)
	if len(matches) > 10 {
		matches = matches[len(matches)-10:]
	}

	var b strings.Builder
	b.WriteString(trf(tr, "logsearch_title", codeText(keyword), container))
	b.WriteString(trf(tr, "logsearch_found_fmt", totalFound, len(matches)))
	b.WriteString("```\n")
	for _, m := range matches {
		b.WriteString(codeText(m) + "\n")
	}
	b.WriteString("```")

	return b.String()
}
