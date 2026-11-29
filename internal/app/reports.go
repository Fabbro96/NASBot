package app

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"nasbot/internal/format"
)

// ═══════════════════════════════════════════════════════════════════
//  DAILY REPORTS
// ═══════════════════════════════════════════════════════════════════

// generateDailyReport compiles the daily periodic report with events, AI summaries
// and concise service stats (e.g., containers, healthchecks, uptime).
func generateDailyReport(ctx *AppContext, greeting string, onModelChange func(string)) string {
	s, _ := ctx.Stats.Get()
	now := time.Now().In(ctx.State.TimeLocation)

	events := ctx.State.GetEvents()

	ctx.State.Mu.Lock()
	lastReportTime := ctx.State.LastReport
	ctx.State.Mu.Unlock()

	events = filterEventsSince(events, lastReportTime)
	events = filterSignificantEvents(events)

	periodDesc := ""
	if !lastReportTime.IsZero() {
		periodDesc = fmt.Sprintf("%s → %s", lastReportTime.In(ctx.State.TimeLocation).Format("15:04"), now.Format("15:04"))
	} else {
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, ctx.State.TimeLocation)
		periodDesc = fmt.Sprintf("%s → %s", midnight.Format("15:04"), now.Format("15:04"))
	}

	aiReport, aiErr := generateAIReport(ctx, events, onModelChange)
	if aiErr != nil {
		slog.Error("Gemini AI report error", "err", aiErr)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("*%s*\n", greeting))
	b.WriteString(fmt.Sprintf("_%s %s_\n\n", getWeekdayShortName(ctx, int(now.Weekday())), now.Format("02/01")))

	if aiReport != "" {
		b.WriteString(aiReport)
		b.WriteString("\n\n")
	} else if len(events) > 0 {
		b.WriteString(fmt.Sprintf("*%s*\n", ctx.Tr("report_events")))
		for _, e := range events {
			icon := "ℹ️"
			switch e.Type {
			case "warning":
				icon = "⚠️"
			case "critical":
				icon = "🔴"
			case "action":
				icon = "⚙️"
			}
			timeStr := e.Time.In(ctx.State.TimeLocation).Format("15:04")
			b.WriteString(fmt.Sprintf("%s %s %s\n", icon, timeStr, escapeMarkdown(format.Truncate(e.Message, 64))))
		}
		b.WriteString("\n")
	}

	containers := getCachedContainerList(ctx) // use cache
	running, stopped := 0, 0
	for _, c := range containers {
		if c.Running {
			running++
		} else {
			stopped++
		}
	}

	containerLabel := ctx.Tr("containers_running")
	if running == 1 {
		containerLabel = ctx.Tr("container_running")
	}

	if ctx.Cfg().Healthchecks.Enabled {
		ctx.Monitor.Mu.Lock()
		hc := ctx.Monitor.Healthchecks

		// Update the snapshot for the next report period
		ctx.Monitor.Healthchecks.ReportBaseTotal = ctx.Monitor.Healthchecks.TotalPings
		ctx.Monitor.Healthchecks.ReportBaseSuccessful = ctx.Monitor.Healthchecks.SuccessfulPings
		ctx.Monitor.Mu.Unlock()

		goSafe("save-state-healthcheck-snapshot", func() { saveState(ctx) })

		status := "❌"
		if hc.LastPingSuccess {
			status = "✅"
		}

		rate, _ := getHealthchecksPeriodRate(hc)
		b.WriteString(fmt.Sprintf(ctx.Tr("report_healthchecks_line"), status, rate))
	}
	b.WriteString(fmt.Sprintf(ctx.Tr("report_containers_line"), running, containerLabel))
	if stopped > 0 {
		b.WriteString(fmt.Sprintf(", %d %s", stopped, ctx.Tr("containers_stopped")))
	}

	stressSummary := getStressSummary(ctx)
	if stressSummary != "" {
		b.WriteString(fmt.Sprintf("\n\n*%s*\n", ctx.Tr("report_stress")))
		b.WriteString(stressSummary)
	}

	b.WriteString(fmt.Sprintf(ctx.Tr("report_uptime_line"), format.FormatUptime(s.Uptime)))
	if periodDesc != "" {
		b.WriteString(fmt.Sprintf(ctx.Tr("report_period_fmt"), periodDesc))
	}

	resetStressCounters(ctx)
	return b.String()
}

// generateReport generates an on-demand, explicit NAS snapshot, typically triggered
// by direct commands like /report. Reuses daily routines to fetch events and queries the AI.
//
// The manual flag is part of the commands binding signature
// (commands_runtime_bindings.go: GenerateReport) and every in-tree caller passes
// true, so the !manual branch below is kept only because the binding exposes it.
func generateReport(ctx *AppContext, manual bool, onModelChange func(string)) string {
	if !manual {
		return generateDailyReport(ctx, "> *NAS Report*", onModelChange)
	}

	s, _ := ctx.Stats.Get()
	now := time.Now().In(ctx.State.TimeLocation)
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, ctx.State.TimeLocation)

	events := ctx.State.GetEvents()
	events = filterEventsSince(events, midnight)
	filteredEvents := filterSignificantEvents(events)

	periodDesc := fmt.Sprintf("00:00 → %s (%s)", now.Format("15:04"), ctx.Tr("today"))

	aiReport, aiErr := generateAIReport(ctx, filteredEvents, onModelChange)

	var b strings.Builder
	b.WriteString(ctx.Tr("report_title"))
	b.WriteString(fmt.Sprintf("%s\n\n", now.Format("02/01 15:04")))

	if aiErr != nil {
		b.WriteString(fmt.Sprintf(ctx.Tr("llm_error"), escapeMarkdown(aiErr.Error())))
	}

	if aiReport != "" {
		b.WriteString(fmt.Sprintf("%s\n\n", aiReport))
	} else if len(filteredEvents) > 0 {
		b.WriteString(fmt.Sprintf("*%s*\n", ctx.Tr("report_events")))
		for _, e := range filteredEvents {
			b.WriteString(fmt.Sprintf("- %s %s\n", e.Time.In(ctx.State.TimeLocation).Format("15:04"), escapeMarkdown(format.Truncate(e.Message, 64))))
		}
		b.WriteString("\n")
	}

	running, stopped := 0, 0
	for _, c := range getCachedContainerList(ctx) {
		if c.Running {
			running++
		} else {
			stopped++
		}
	}
	b.WriteString(fmt.Sprintf(ctx.Tr("report_containers_summary"), running, stopped))

	b.WriteString(fmt.Sprintf(ctx.Tr("report_uptime_line"), format.FormatUptime(s.Uptime)))
	if periodDesc != "" {
		b.WriteString(fmt.Sprintf(ctx.Tr("report_period_fmt"), periodDesc))
	}

	return b.String()
}

// reStressDurationTail matches the "for <duration>" tail that
// checkResourceStress appends to its events, e.g. "CPU high (95%) for 30s".
// The old filter compared against the literal "for 30s" and "for 1m", which
// never matched the second form (time.Duration renders 60s as "1m0s") and only
// caught one exact duration.
var reStressDurationTail = regexp.MustCompile(`(?:\s(?:for|per|durante|seit|протягом)\s+|已持续\s*)((?:\d+[hms])+)$`)

// filterSignificantEvents drops transient stress blips: a resource that crossed
// the threshold for less than a minute carries no information for the daily
// report. Anything that does not end in a parseable duration is kept.
func filterSignificantEvents(events []ReportEvent) []ReportEvent {
	filtered := make([]ReportEvent, 0, len(events))
	for _, e := range events {
		if isTransientStressEvent(e.Message) {
			continue
		}
		filtered = append(filtered, e)
	}
	return filtered
}

func isTransientStressEvent(message string) bool {
	m := reStressDurationTail.FindStringSubmatch(message)
	if m == nil {
		return false
	}
	d, err := time.ParseDuration(m[1])
	if err != nil {
		return false
	}
	return d < time.Minute
}

// filterEventsSince preserves only memory events recorded past a specific timeframe threshold.
func filterEventsSince(events []ReportEvent, since time.Time) []ReportEvent {
	var filtered []ReportEvent
	for _, e := range events {
		if e.Time.After(since) {
			filtered = append(filtered, e)
		}
	}
	return filtered
}
