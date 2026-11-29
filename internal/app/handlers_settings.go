package app

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func sendLanguageSelection(ctx *AppContext, bot BotAPI, chatID int64) {
	msg := tgbotapi.NewMessage(chatID, ctx.Tr("lang_select"))
	kb := getLanguageSelectionKeyboard(ctx, false)
	msg.ReplyMarkup = kb
	safeSend(bot, msg)
}

type supportedLanguage struct {
	Code    string
	Flag    string
	NameKey string
}

var supportedLanguages = []supportedLanguage{
	{Code: "en", Flag: "🇬🇧", NameKey: "lang_name_en"},
	{Code: "it", Flag: "🇮🇹", NameKey: "lang_name_it"},
	{Code: "es", Flag: "🇪🇸", NameKey: "lang_name_es"},
	{Code: "de", Flag: "🇩🇪", NameKey: "lang_name_de"},
	{Code: "zh", Flag: "🇨🇳", NameKey: "lang_name_zh"},
	{Code: "uk", Flag: "🇺🇦", NameKey: "lang_name_uk"},
}

var supportedLanguageByCode = func() map[string]supportedLanguage {
	byCode := make(map[string]supportedLanguage, len(supportedLanguages))
	for _, lang := range supportedLanguages {
		byCode[lang.Code] = lang
	}
	return byCode
}()

func getLanguageSelectionKeyboard(ctx *AppContext, forSettings bool) tgbotapi.InlineKeyboardMarkup {
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, 4)

	for i := 0; i < len(supportedLanguages); i += 2 {
		row := make([]tgbotapi.InlineKeyboardButton, 0, 2)
		for j := i; j < i+2 && j < len(supportedLanguages); j++ {
			lang := supportedLanguages[j]
			callback := "set_lang_" + lang.Code
			if forSettings {
				callback += "_settings"
			}
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(lang.Flag+" "+ctx.Tr(lang.NameKey), callback))
		}
		rows = append(rows, row)
	}

	if forSettings {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings"),
		))
	}

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func parseLanguageCallbackData(data string) (lang string, fromSettings bool, ok bool) {
	if !strings.HasPrefix(data, "set_lang_") {
		return "", false, false
	}

	base := strings.TrimPrefix(data, "set_lang_")
	if strings.HasSuffix(base, "_settings") {
		base = strings.TrimSuffix(base, "_settings")
		fromSettings = true
	}

	if _, exists := supportedLanguageByCode[base]; exists {
		return base, fromSettings, true
	}
	return "", false, false
}

func languageSetKey(lang string) string {
	if _, exists := supportedLanguageByCode[lang]; exists {
		return "lang_set_" + lang
	}
	return "lang_set_en"
}

func languageNameKey(lang string) string {
	if meta, exists := supportedLanguageByCode[lang]; exists {
		return meta.NameKey
	}
	return "lang_name_en"
}

func languageFlag(lang string) string {
	if meta, exists := supportedLanguageByCode[lang]; exists {
		return meta.Flag
	}
	return "🌐"
}

func sendSettingsMenu(ctx *AppContext, bot BotAPI, chatID int64) {
	text, kb := getSettingsMenuText(ctx)
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = kb
	safeSend(bot, msg)
}

func getSettingsMenuText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	currentLang := ctx.Settings.GetLanguage()
	langName := ctx.Tr(languageNameKey(currentLang)) + " " + languageFlag(currentLang)

	repEnabled, repInterval, repTimes, repDays := ctx.Settings.GetReportsDetailedSettings()
	reportText := ctx.Tr("report_disabled")
	if repEnabled {
		if len(repDays) > 0 {
			timesCount := fmt.Sprintf(ctx.Tr("report_times_count"), len(repTimes))
			reportText = fmt.Sprintf("%s (%s)", formatDaysList(ctx, repDays), timesCount)
		} else {
			reportText = reportIntervalText(ctx, repInterval) + " · " + fmt.Sprintf(ctx.Tr("report_times_count"), len(repTimes))
		}
	}

	quiet := ctx.Settings.GetQuietHours()
	quietEnabled := quiet.Enabled
	qStartH := quiet.Start.Hour
	qStartM := quiet.Start.Minute
	qEndH := quiet.End.Hour
	qEndM := quiet.End.Minute
	prune := ctx.Settings.GetDockerPrune()
	pruneEnabled := prune.Enabled
	pruneDay := prune.Day
	pruneHour := prune.Hour

	quietText := ctx.Tr("quiet_disabled")
	if quietEnabled {
		quietText = fmt.Sprintf("%02d:%02d - %02d:%02d", qStartH, qStartM, qEndH, qEndM)
	}

	pruneText := ctx.Tr("prune_disabled")
	if pruneEnabled {
		pruneText = fmt.Sprintf("%s %02d:00", ctx.Tr(pruneDay), pruneHour)
	}

	text := fmt.Sprintf("%s\n\n", ctx.Tr("settings_title"))
	text += fmt.Sprintf("🌐 %s: %s\n", ctx.Tr("settings_lang"), langName)
	text += fmt.Sprintf("📨 %s: %s\n", ctx.Tr("settings_reports"), reportText)
	text += fmt.Sprintf("🌙 %s: %s\n", ctx.Tr("settings_quiet"), quietText)
	text += fmt.Sprintf("🧹 %s: %s\n", ctx.Tr("settings_prune"), pruneText)

	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 "+ctx.Tr("settings_lang"), "settings_change_lang"),
			tgbotapi.NewInlineKeyboardButtonData("📨 "+ctx.Tr("settings_reports"), "settings_change_reports"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌙 "+ctx.Tr("settings_quiet"), "settings_change_quiet"),
			tgbotapi.NewInlineKeyboardButtonData("🧹 "+ctx.Tr("settings_prune"), "settings_change_prune"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⚠️ "+ctx.Tr("settings_thresholds"), "settings_change_thresholds"),
			tgbotapi.NewInlineKeyboardButtonData("📦 "+ctx.Tr("settings_backup"), "settings_change_backup"),
		),
	)
	if cfg := ctx.Cfg(); cfg.GeminiAPIKey != "" {
		label, data := ctx.Tr("ai_logs_allowed"), "ai_logs_off"
		if !cfg.LogsToAIAllowed() {
			label, data = ctx.Tr("ai_logs_denied"), "ai_logs_on"
		}
		kb.InlineKeyboard = append(kb.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(label, data),
		))
	}
	return text, kb
}

func reportIntervalText(ctx *AppContext, days int) string {
	if days == 1 {
		return ctx.Tr("every_day")
	}
	return fmt.Sprintf(ctx.Tr("report_interval_btn"), days)
}

// thresholdLabel names a threshold resource on screen.
func thresholdLabel(ctx *AppContext, resource string) string {
	if ref, ok := strings.CutPrefix(resource, "disk:"); ok {
		return escapeMarkdown(resolveCallbackRef(ref))
	}
	if resource == "temp" {
		return ctx.Tr("temperature")
	}
	return strings.ToUpper(resource)
}

func formatDaysList(ctx *AppContext, days []int) string {
	if len(days) == 0 || len(days) == 7 {
		return ctx.Tr("report_preset_all")
	}
	dayNames := make([]string, 0, len(days))
	for _, d := range days {
		dayNames = append(dayNames, getWeekdayShortName(ctx, d))
	}
	return strings.Join(dayNames, ", ")
}

func getReportSettingsText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("report_settings_title")
	enabled, interval, times, days := ctx.Settings.GetReportsDetailedSettings()

	if !enabled {
		text += "\n" + ctx.Tr("status_disabled")
	} else {
		if len(days) > 0 {
			text += "\n" + fmt.Sprintf(ctx.Tr("report_days_fmt"), formatDaysList(ctx, days), len(times))
		} else {
			text += "\n" + reportIntervalText(ctx, interval)
		}
		desc := getNextReportDescription(ctx)
		if desc != "" {
			text += "\n" + strings.TrimSpace(desc)
		}
	}

	rows := [][]tgbotapi.InlineKeyboardButton{}

	toggleText := ctx.Tr("enable")
	toggleData := "report_enable"
	if enabled {
		toggleText = ctx.Tr("disable")
		toggleData = "report_disable"
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(toggleText, toggleData),
	))

	if enabled {
		modeBtnText := ctx.Tr("report_mode_days")
		modeBtnData := "report_mode_days"
		if len(days) > 0 {
			modeBtnText = ctx.Tr("report_mode_interval")
			modeBtnData = "report_mode_interval"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔀 "+modeBtnText, modeBtnData),
		))

		if len(days) == 0 {
			// Interval Mode controls
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("➖", "report_interval_dec"),
				tgbotapi.NewInlineKeyboardButtonData(reportIntervalText(ctx, interval), "noop"),
				tgbotapi.NewInlineKeyboardButtonData("➕", "report_interval_inc"),
			))
		} else {
			// Days of Week Mode controls
			// Presets row
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("report_preset_workdays"), "report_preset_workdays"),
				tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("report_preset_weekend"), "report_preset_weekend"),
				tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("report_preset_all"), "report_preset_all"),
			))

			// Days toggle checkboxes row 1 (Mon, Tue, Wed, Thu)
			row1 := []tgbotapi.InlineKeyboardButton{}
			for _, d := range []int{1, 2, 3, 4} {
				check := "⬜"
				if ctx.Settings.HasReportDay(d) {
					check = "✅"
				}
				label := fmt.Sprintf("%s %s", check, getWeekdayShortName(ctx, d))
				row1 = append(row1, tgbotapi.NewInlineKeyboardButtonData(label, fmt.Sprintf("report_toggle_day_%d", d)))
			}
			rows = append(rows, row1)

			// Days toggle checkboxes row 2 (Fri, Sat, Sun)
			row2 := []tgbotapi.InlineKeyboardButton{}
			for _, d := range []int{5, 6, 0} {
				check := "⬜"
				if ctx.Settings.HasReportDay(d) {
					check = "✅"
				}
				label := fmt.Sprintf("%s %s", check, getWeekdayShortName(ctx, d))
				row2 = append(row2, tgbotapi.NewInlineKeyboardButtonData(label, fmt.Sprintf("report_toggle_day_%d", d)))
			}
			rows = append(rows, row2)
		}

		// Time points rows
		timeRow := []tgbotapi.InlineKeyboardButton{}
		for i, tp := range times {
			btnText := fmt.Sprintf("✖ %02d:%02d", tp.Hour, tp.Minute)
			btnData := fmt.Sprintf("report_del_time_%d", i)
			timeRow = append(timeRow, tgbotapi.NewInlineKeyboardButtonData(btnText, btnData))
			if len(timeRow) == 2 {
				rows = append(rows, timeRow)
				timeRow = []tgbotapi.InlineKeyboardButton{}
			}
		}
		if len(timeRow) > 0 {
			rows = append(rows, timeRow)
		}

		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("➕ "+ctx.Tr("add_time"), "report_add_time"),
		))
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings"),
	))

	kb := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return text, kb
}

func getThresholdsMenuText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("thresholds_settings_title")

	// Read current thresholds from the published config snapshot
	cfg := ctx.Cfg()
	cpuW, cpuC := cfg.Notifications.CPU.WarningThreshold, cfg.Notifications.CPU.CriticalThreshold
	ramW, ramC := cfg.Notifications.RAM.WarningThreshold, cfg.Notifications.RAM.CriticalThreshold
	ssdW, ssdC := cfg.Notifications.DiskSSD.WarningThreshold, cfg.Notifications.DiskSSD.CriticalThreshold
	tempW, tempC := cfg.Temperature.WarningThreshold, cfg.Temperature.CriticalThreshold

	rows := [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("🧠 CPU: %.0f%% / %.0f%%", cpuW, cpuC), "thresh_edit_cpu"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("💾 RAM: %.0f%% / %.0f%%", ramW, ramC), "thresh_edit_ram"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("💿 SSD: %.0f%% / %.0f%%", ssdW, ssdC), "thresh_edit_ssd"),
		),
	}

	diskMap := make(map[string]ResourceConfig)
	for mount, diskCfg := range cfg.Notifications.SecondaryDisks {
		diskMap[mount] = diskCfg
	}

	if s, ready := ctx.Stats.Get(); ready {
		for mount := range s.SecondaryVols {
			if _, ok := diskMap[mount]; !ok {
				diskMap[mount] = ResourceConfig{Enabled: true, WarningThreshold: 90, CriticalThreshold: 95}
			}
		}
	}

	var mounts []string
	for mount := range diskMap {
		mounts = append(mounts, mount)
	}
	sort.Strings(mounts)

	// A mount path cannot go into callback_data: Telegram caps it at 64 bytes and
	// cutting it produced a second, truncated entry in config.json whenever the
	// button was pressed. Register the mounts and address them by short token.
	registerCallbackMounts(mounts)

	for _, mount := range mounts {
		diskCfg := diskMap[mount]
		btnText := fmt.Sprintf("🗄 %s: %.0f%% / %.0f%%", mount, diskCfg.WarningThreshold, diskCfg.CriticalThreshold)
		cbData := "thresh_edit_disk:" + callbackRefFor(mount)
		if !callbackDataFits(cbData) {
			// Refuse instead of truncating: a cut payload would address a
			// different, shorter mount and quietly write to the wrong disk.
			slog.Warn("Skipping disk threshold button: callback data too long", "mount", mount, "bytes", len(cbData))
			continue
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnText, cbData),
		))
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("🌡 %s: %.0f°C / %.0f°C", ctx.Tr("temperature"), tempW, tempC), "thresh_edit_temp"),
	))

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings"),
	))

	return text, tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func getThresholdResourceText(ctx *AppContext, resource string) (string, tgbotapi.InlineKeyboardMarkup) {
	text := fmt.Sprintf(ctx.Tr("thresh_edit_title"), thresholdLabel(ctx, resource))

	cfg := ctx.Cfg()
	var w, c float64
	var unit string

	if strings.HasPrefix(resource, "disk:") {
		// The payload carries a short token, not the mount path itself.
		mount := resolveCallbackRef(strings.TrimPrefix(resource, "disk:"))
		diskCfg, ok := cfg.Notifications.SecondaryDisks[mount]
		if !ok {
			diskCfg = ResourceConfig{Enabled: true, WarningThreshold: 90, CriticalThreshold: 95}
		}
		w, c = diskCfg.WarningThreshold, diskCfg.CriticalThreshold
		unit = "%"
		// Every button below carries the token, never the path.
		resource = "disk:" + callbackRefFor(mount)
	} else {
		switch resource {
		case "cpu":
			w, c = cfg.Notifications.CPU.WarningThreshold, cfg.Notifications.CPU.CriticalThreshold
			unit = "%"
		case "ram":
			w, c = cfg.Notifications.RAM.WarningThreshold, cfg.Notifications.RAM.CriticalThreshold
			unit = "%"
		case "ssd":
			w, c = cfg.Notifications.DiskSSD.WarningThreshold, cfg.Notifications.DiskSSD.CriticalThreshold
			unit = "%"
		case "temp":
			w, c = cfg.Temperature.WarningThreshold, cfg.Temperature.CriticalThreshold
			unit = "°C"
		}
	}

	// Build the inc/dec buttons. A disk resource is already addressed by a
	// short token, so every payload stays within Telegram's limit; refuse to
	// build a button that would not, rather than cutting it.
	warningDec := fmt.Sprintf("thresh_dec_w_%s", resource)
	warningInc := fmt.Sprintf("thresh_inc_w_%s", resource)
	criticalDec := fmt.Sprintf("thresh_dec_c_%s", resource)
	criticalInc := fmt.Sprintf("thresh_inc_c_%s", resource)
	warningCustom := fmt.Sprintf("thresh_custom_w_%s", resource)
	criticalCustom := fmt.Sprintf("thresh_custom_c_%s", resource)
	callbacks := []*string{&warningDec, &warningInc, &criticalDec, &criticalInc, &warningCustom, &criticalCustom}
	for _, cb := range callbacks {
		if !callbackDataFits(*cb) {
			slog.Warn("Threshold resource too long for callback data", "resource", resource, "bytes", len(*cb))
			*cb = "noop"
		}
	}

	rows := [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("➖", warningDec),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("⚠️ %s %.0f%s", ctx.Tr("level_warning"), w, unit), "noop"),
			tgbotapi.NewInlineKeyboardButtonData("➕", warningInc),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("thresh_custom_btn"), warningCustom),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("➖", criticalDec),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("🚨 %s %.0f%s", ctx.Tr("level_critical"), c, unit), "noop"),
			tgbotapi.NewInlineKeyboardButtonData("➕", criticalInc),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("thresh_custom_btn"), criticalCustom),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "settings_change_thresholds"),
		),
	}

	return text, tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func getQuietHoursSettingsText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("quiet_settings_title")
	quiet := ctx.Settings.GetQuietHours()
	enabled := quiet.Enabled
	startH := quiet.Start.Hour
	startM := quiet.Start.Minute
	endH := quiet.End.Hour
	endM := quiet.End.Minute
	if enabled {
		text += fmt.Sprintf(ctx.Tr("quiet_currently"), startH, startM, endH, endM)
	} else {
		text += ctx.Tr("disabled") + "\n"
	}
	toggleText := ctx.Tr("enable")
	toggleData := "quiet_enable"
	if enabled {
		toggleText = ctx.Tr("disable")
		toggleData = "quiet_disable"
	}
	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(toggleText, toggleData),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("quiet_btn_edit"), "quiet_set_hours"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings"),
		),
	)
	return text, kb
}

func getDockerPruneSettingsText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("prune_settings_title")
	prune := ctx.Settings.GetDockerPrune()
	enabled := prune.Enabled
	day := prune.Day
	hour := prune.Hour
	if enabled {
		dayName := ctx.Tr(day)
		text += fmt.Sprintf("%s: %s %02d:00\n", ctx.Tr("schedule"), dayName, hour)
	} else {
		text += ctx.Tr("disabled") + "\n"
	}
	toggleText := ctx.Tr("enable")
	toggleData := "prune_enable"
	if enabled {
		toggleText = ctx.Tr("disable")
		toggleData = "prune_disable"
	}
	rows := [][]tgbotapi.InlineKeyboardButton{{tgbotapi.NewInlineKeyboardButtonData(toggleText, toggleData)}}
	if enabled {
		rows = append(rows, []tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardButtonData("📅 "+ctx.Tr("schedule"), "prune_change_schedule")})
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("➖", "prune_hour_dec"),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("🕓 %02d:00", hour), "noop"),
			tgbotapi.NewInlineKeyboardButtonData("➕", "prune_hour_inc"),
		))
	}
	rows = append(rows, []tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings")})
	kb := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return text, kb
}

func getPruneScheduleText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("prune_schedule_title")
	days := []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	currentDay := ctx.Settings.GetDockerPrune().Day
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, day := range days {
		check := " "
		if currentDay == day {
			check = "✓"
		}
		rows = append(rows, []tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardButtonData(check+" "+ctx.Tr(day), "prune_day_"+day)})
	}
	rows = append(rows, []tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "settings_change_prune")})
	kb := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return text, kb
}

func getBackupSettingsText(ctx *AppContext) (string, tgbotapi.InlineKeyboardMarkup) {
	text := ctx.Tr("backup_settings_title")

	cfg := ctx.Cfg()
	uid := cfg.Backup.TargetUserID
	if uid == 0 {
		text += fmt.Sprintf(ctx.Tr("backup_current_default"), cfg.AllowedUserID)
	} else {
		text += fmt.Sprintf(ctx.Tr("backup_current_uid"), uid)
	}

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("backup_btn_edit"), "backup_set_uid"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(ctx.Tr("back"), "back_settings"),
		),
	)

	return text, keyboard
}
