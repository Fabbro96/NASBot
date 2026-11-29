package app

import (
	"fmt"
	"strings"
	"time"

	"nasbot/internal/format"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func checkResourceStress(ctx *AppContext, bot BotAPI, resource string, currentValue, threshold float64) {
	// A non-positive threshold means "not configured". The sanitizer accepts 0
	// as a valid minimum, and `currentValue >= 0` is true for every sample, so
	// "warning_threshold": 0 produced a permanent stress state and a
	// "CPU 0% da 2m0s" message.
	if threshold <= 0 {
		return
	}

	ctx.State.Mu.Lock()

	tracker := ctx.State.ResourceStress[resource]
	if tracker == nil {
		tracker = &StressTracker{}
		ctx.State.ResourceStress[resource] = tracker
	}

	isStressed := currentValue >= threshold
	stressDurationThreshold := time.Duration(ctx.Cfg().StressTracking.DurationThresholdMinutes) * time.Minute

	var notifyMsg string
	var eventType, eventMsg string

	if isStressed {
		if tracker.CurrentStart.IsZero() {
			tracker.CurrentStart = time.Now()
			tracker.StressCount++
			tracker.Notified = false
		}

		stressDuration := time.Since(tracker.CurrentStart)
		if stressDuration >= stressDurationThreshold && !tracker.Notified && !ctx.IsQuietHours() {
			var emoji, unit string
			switch resource {
			case "HDD":
				emoji = "💾"
				unit = "I/O"
			case "SSD":
				emoji = "💿"
				unit = ctx.Tr("stress_usage")
			case "CPU":
				emoji = "🧠"
				unit = ctx.Tr("stress_usage")
			case "RAM":
				emoji = "💾"
				unit = ctx.Tr("stress_usage")
			case "Swap":
				emoji = "🔄"
				unit = ctx.Tr("stress_usage")
			}

			notifyMsg = fmt.Sprintf(ctx.Tr("stress_notify_fmt"), emoji, resource, unit, currentValue, stressDuration.Round(time.Second))
			tracker.Notified = true
			eventType = "warning"
			eventMsg = fmt.Sprintf(ctx.Tr("ev_stress_high"), resource, currentValue, stressDuration.Round(time.Second))
		}
	} else {
		if !tracker.CurrentStart.IsZero() {
			stressDuration := time.Since(tracker.CurrentStart)
			tracker.TotalStress += stressDuration
			if stressDuration > tracker.LongestStress {
				tracker.LongestStress = stressDuration
			}

			if tracker.Notified && !ctx.IsQuietHours() {
				notifyMsg = fmt.Sprintf(ctx.Tr("stress_normalized_fmt"), resource, stressDuration.Round(time.Second))
				eventType = "info"
				eventMsg = fmt.Sprintf(ctx.Tr("ev_stress_normal"), resource, stressDuration.Round(time.Second))
			}

			tracker.CurrentStart = time.Time{}
			tracker.Notified = false
		}
	}
	ctx.State.Mu.Unlock()

	// Perform I/O and non-reentrant lock calls outside the locked section
	if notifyMsg != "" {
		m := tgbotapi.NewMessage(ctx.Cfg().AllowedUserID, notifyMsg)
		m.ParseMode = "Markdown"
		safeSend(bot, m)
	}

	if eventType != "" {
		ctx.State.AddEvent(eventType, eventMsg)
	}
}

func getStressSummary(ctx *AppContext) string {
	ctx.State.Mu.Lock()
	defer ctx.State.Mu.Unlock()

	var parts []string
	for _, res := range []string{"CPU", "RAM", "Swap", "SSD", "HDD"} {
		tracker := ctx.State.ResourceStress[res]
		if tracker == nil || tracker.StressCount == 0 {
			continue
		}
		if tracker.LongestStress < 5*time.Minute {
			continue
		}

		entry := fmt.Sprintf("%s %dx", res, tracker.StressCount)
		if tracker.LongestStress > 0 {
			entry += fmt.Sprintf(" `%s`", format.FormatDuration(tracker.LongestStress))
		}
		parts = append(parts, entry)
	}

	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " · ")
}

func resetStressCounters(ctx *AppContext) {
	ctx.State.Mu.Lock()
	defer ctx.State.Mu.Unlock()

	for _, tracker := range ctx.State.ResourceStress {
		tracker.StressCount = 0
		tracker.LongestStress = 0
		tracker.TotalStress = 0
	}
}
