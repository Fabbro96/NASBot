package app

import (
	"context"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"nasbot/internal/cmdexec"
	"nasbot/internal/format"
	pmodel "nasbot/pkg/model"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// truncate is a convenience alias kept for readability in call sites (e.g. docker.go).
func truncate(s string, max int) string { return format.Truncate(s, max) }

// telegramMaxTextRunes is the per-message character budget Telegram enforces.
// Anything longer is rejected with "message is too long".
const telegramMaxTextRunes = 4096

// sanitizeSecrets masks the credentials embedded in an error or a text.
//
// It is applied to every Telegram error before it reaches slog and before it
// reaches a Telegram message: the same error object is used for both, so
// sanitizing only the log would still leak the token into the chat.
//
// The pattern lives in pkg/model (model.SanitizeSecrets): pkg/commands logs and
// sends Telegram errors too and cannot import internal/app, so a second copy of
// the pattern here would be one more thing to keep in sync.
func sanitizeSecrets(text string) string { return pmodel.SanitizeSecrets(text) }

// sanitizeErr is sanitizeSecrets for an error, keeping the original in the chain
// so errors.Is/errors.As keep working.
func sanitizeErr(err error) error { return pmodel.SanitizeErr(err) }

// codeText makes s safe inside a code span or fence, where only a backtick ends
// the entity.
func codeText(s string) string { return strings.ReplaceAll(s, "`", "'") }

// escapeMarkdown makes s safe outside a code span.
var markdownEscaper = strings.NewReplacer("_", "\\_", "*", "\\*", "`", "\\`", "[", "\\[")

func escapeMarkdown(s string) string { return markdownEscaper.Replace(s) }

// utf16Len is the length Telegram counts: an emoji outside the BMP is two units.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// splitTextChunks slices text into chunks Telegram accepts. It cuts at a line
// break when there is one in the second half of the chunk, and a code fence cut
// in two is closed and reopened so both halves keep rendering as code.
func splitTextChunks(text string, max int) []string {
	text = strings.ToValidUTF8(text, "�")
	if max <= 0 || utf16Len(text) <= max {
		return []string{text}
	}
	const fence = "```"
	var chunks []string
	reopen := ""
	for text != "" {
		budget := max - len(reopen)
		if utf16Len(text) <= budget {
			chunks = append(chunks, reopen+text)
			break
		}
		// Room for the closing fence, unless the budget is too small to care.
		if budget > 64 {
			budget -= len(fence) + 1
		}
		cut, units, lastNL := 0, 0, -1
		for i, r := range text {
			if units += utf16.RuneLen(r); units > budget {
				break
			}
			cut = i + utf8.RuneLen(r)
			if r == '\n' {
				lastNL = cut
			}
		}
		if cut == 0 {
			_, cut = utf8.DecodeRuneInString(text)
		}
		if lastNL > cut/2 {
			cut = lastNL
		}
		body := reopen + text[:cut]
		text = text[cut:]
		reopen = ""
		if max > 64 && strings.Count(body, fence)%2 != 0 {
			body = strings.TrimRight(body, "\n") + "\n" + fence
			reopen = fence + "\n"
		}
		chunks = append(chunks, body)
	}
	return chunks
}

// readCPUTemp reads CPU temperature from thermal zone or hwmon
func readCPUTemp() float64 {
	candidates := []string{
		"/sys/class/thermal/thermal_zone0/temp",
		"/sys/class/thermal/thermal_zone1/temp",
		"/sys/class/hwmon/hwmon0/temp1_input",
		"/sys/class/hwmon/hwmon1/temp1_input",
		"/sys/class/hwmon/hwmon2/temp1_input",
	}

	for _, path := range candidates {
		raw, err := os.ReadFile(path)
		if err == nil {
			val, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err == nil {
				temp := float64(val) / 1000.0
				if temp > -50 && temp < 150 {
					return temp
				}
			}
		}
	}
	return 0
}

// smartctlArgv prefixes a smartctl invocation. The container and a root
// native install run as uid 0 and call smartctl directly — the image ships no
// sudo, so `sudo -n` fails there with "command not found" and every disk reads
// UNKNOWN. Anything else keeps the old `sudo -n` escalation.
func smartctlArgv(args ...string) []string {
	if os.Geteuid() == 0 {
		return append([]string{"smartctl"}, args...)
	}
	return append([]string{"sudo", "-n", "smartctl"}, args...)
}

// smartctlTimeout covers a typical HDD spin-up: with 2s the read was killed
// after waking the disk anyway, and reported UNKNOWN. It stays well under the
// monitor cadence because SMARTMonitor runs in series with the CPU/RAM checks.
const smartctlTimeout = 8 * time.Second

// smartStandbyRe matches the line smartctl prints when "-n standby" skips a
// device. The mode is not always plain STANDBY: drives with EPC power conditions
// report STANDBY_Y.
var smartStandbyRe = regexp.MustCompile(`is in\s+(STANDBY|SLEEP)[^\n]* mode`)

func smartSaysStandby(out []byte) bool {
	return smartStandbyRe.Match(out)
}

// readDiskSMART reads disk SMART data without waking a spun-down disk, which is
// reported as pmodel.SmartHealthStandby.
func readDiskSMART(device string) (temp int, health string) {
	return readDiskSMARTWith(device, "-n", "standby")
}

// readDiskSMARTWaking reads disk SMART data even if that spins the disk up.
func readDiskSMARTWaking(device string) (temp int, health string) {
	return readDiskSMARTWith(device)
}

func readDiskSMARTWith(device string, powerArgs ...string) (temp int, health string) {
	temp = -1
	health = pmodel.SmartHealthUnknown
	smartctl := func(flag string) []string {
		return smartctlArgv(append(slices.Clone(powerArgs), flag, "/dev/"+device)...)
	}

	// Use separate contexts for sequential commands to avoid timeout overlaps
	ctxA, cancelA := context.WithTimeout(context.Background(), smartctlTimeout)
	// With "-n standby" smartctl skips a spun-down disk, exits 2 and says so.
	argvA := smartctl("-A")
	outA, attrErr := runCommandStdout(ctxA, argvA[0], argvA[1:]...)
	cancelA()
	if smartSaysStandby(outA) {
		return -1, pmodel.SmartHealthStandby
	}

	for _, line := range strings.Split(string(outA), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(line, "Temperature_Celsius") || strings.Contains(line, "Temperature_Internal") {
			fields := strings.Fields(line)
			if len(fields) >= 10 {
				t, _ := strconv.Atoi(fields[9])
				if t > 0 {
					temp = t
				}
			}
		} else if strings.HasPrefix(trimmed, "Temperature:") {
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				t, _ := strconv.Atoi(fields[1])
				if t > 0 {
					temp = t
				}
			}
		} else if strings.HasPrefix(trimmed, "Temperature Sensor") { // NVMe extended sensors
			fields := strings.Fields(trimmed)
			// Example: "Temperature Sensor 1:   35 Celsius"
			for i, f := range fields {
				if f == "Celsius" && i > 0 {
					t, _ := strconv.Atoi(fields[i-1])
					if t > 0 {
						temp = t
					}
				}
			}
		}
	}

	ctxH, cancelH := context.WithTimeout(context.Background(), smartctlTimeout)
	argvH := smartctl("-H")
	outH, healthErr := runCommandStdout(ctxH, argvH[0], argvH[1:]...)
	cancelH()

	passed := false
	failed := false
	for _, line := range strings.Split(string(outH), "\n") {
		if strings.Contains(line, "PASSED") {
			passed = true
		} else if strings.Contains(line, "FAILED") {
			failed = true
		}
	}

	if smartSaysStandby(outH) {
		// Spun down between the two reads.
		return temp, pmodel.SmartHealthStandby
	}
	if failed {
		health = "FAILED!"
	} else if passed {
		health = "PASSED"
	} else if healthErr == nil {
		health = "OK"
	}

	if attrErr != nil {
		slog.Warn("smartctl attribute read failed", "device", device, "err", attrErr)
	}
	if healthErr != nil {
		slog.Warn("smartctl health read failed", "device", device, "err", healthErr)
	}

	return temp, health
}

// parseUptime parses Docker container uptime
func parseUptime(status string) string {
	if !strings.Contains(status, "Up") {
		return "stopped"
	}
	parts := strings.Fields(status)
	if len(parts) >= 2 {
		result := parts[1]
		if len(parts) >= 3 {
			result += " " + parts[2]
		}
		return result
	}
	return "running"
}

// containerUptime is the localized uptime of a running container. Docker only
// speaks English ("Up 3 hours (healthy)"), so number and unit are translated
// and any other wording is shown as it is.
func containerUptime(ctx *AppContext, status string) string {
	fields := strings.Fields(parseUptime(status))
	if len(fields) != 2 {
		return ctx.Tr("status_running")
	}
	n, err := strconv.Atoi(fields[0])
	if err != nil {
		return ctx.Tr("status_running")
	}
	seconds := map[string]int{"second": 1, "minute": 60, "hour": 3600, "day": 86400, "week": 7 * 86400, "month": 30 * 86400, "year": 365 * 86400}
	unit, ok := seconds[strings.TrimSuffix(fields[1], "s")]
	if !ok {
		return ctx.Tr("status_running")
	}
	return format.FormatPeriodL(n*unit, ctx.Tr)
}

// getSmartDevices returns configured devices or defaults to sda/sdb, minus the
// excluded ones. The exclusion is applied here too, not only to the detection:
// when every detected disk is excluded the sync leaves the list as it is.
func getSmartDevices(ctx *AppContext) []string {
	devices := []string{"sda", "sdb"}
	if ctx == nil {
		return devices
	}
	cfg := ctx.Cfg()
	if cfg == nil {
		return devices
	}
	smart := cfg.Notifications.SMART
	if len(smart.Devices) > 0 {
		devices = smart.Devices
	}
	return withoutExcludedDevices(devices, smart.ExcludedDevices)
}

// isNotModified reports Telegram's answer to an edit that changes nothing, such
// as Refresh pressed twice. It is a success: retrying without the parse mode
// would replace the message with its raw markup.
func isNotModified(err error) bool {
	return err != nil && strings.Contains(err.Error(), "message is not modified")
}

// sendWithParseFallback sends msg and, when the send fails on the parse mode,
// retries once with it cleared, so a single unbalanced Markdown marker costs the
// formatting of one message instead of the whole text.
//
// It returns the error of the last attempt, or nil when something was delivered.
func sendWithParseFallback(bot BotAPI, msg tgbotapi.Chattable) error {
	if bot == nil {
		return nil
	}
	_, err := bot.Send(msg)
	if err == nil || isNotModified(err) {
		return nil
	}

	switch typed := msg.(type) {
	case tgbotapi.MessageConfig:
		if typed.ParseMode == "" {
			return err
		}
		slog.Warn("Telegram markdown send failed, retrying without parse mode", "err", sanitizeErr(err))
		typed.ParseMode = ""
		if _, retryErr := bot.Send(typed); retryErr != nil {
			return retryErr
		}
		return nil
	case *tgbotapi.MessageConfig:
		if typed == nil || typed.ParseMode == "" {
			return err
		}
		slog.Warn("Telegram markdown send failed, retrying without parse mode", "err", sanitizeErr(err))
		typed.ParseMode = ""
		if _, retryErr := bot.Send(typed); retryErr != nil {
			return retryErr
		}
		return nil
	case tgbotapi.EditMessageTextConfig:
		if typed.ParseMode == "" {
			return err
		}
		slog.Warn("Telegram markdown edit failed, retrying without parse mode", "err", sanitizeErr(err))
		typed.ParseMode = ""
		if _, retryErr := bot.Send(typed); retryErr != nil {
			return retryErr
		}
		return nil
	case *tgbotapi.EditMessageTextConfig:
		if typed == nil || typed.ParseMode == "" {
			return err
		}
		slog.Warn("Telegram markdown edit failed, retrying without parse mode", "err", sanitizeErr(err))
		typed.ParseMode = ""
		if _, retryErr := bot.Send(typed); retryErr != nil {
			return retryErr
		}
		return nil
	}
	return err
}

// safeSend sends a Telegram message and logs any error, falling back to plain
// text if Markdown fails.
func safeSend(bot BotAPI, msg tgbotapi.Chattable) {
	if err := sendWithParseFallback(bot, msg); err != nil {
		slog.Error("Telegram send failed", "err", sanitizeErr(err))
	}
}

func setCommandRunner(r cmdexec.Runner) (restore func()) {
	return cmdexec.SetRunner(r)
}

func commandExists(name string) bool {
	return cmdexec.Exists(name)
}

func runCommandOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	return cmdexec.CombinedOutput(ctx, name, args...)
}

func runCommandStdout(ctx context.Context, name string, args ...string) ([]byte, error) {
	return cmdexec.Output(ctx, name, args...)
}

func runCommand(ctx context.Context, name string, args ...string) error {
	return cmdexec.Run(ctx, name, args...)
}
