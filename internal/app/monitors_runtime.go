package app

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"nasbot/pkg/model"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gopsnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

type MonitorAlert struct {
	Level string // "critical", "warning"
	// Key identifies what the alert is about ("cpu", "disk:/mnt/x", ...),
	// independently of the value in Message, so repeated checks of the same
	// condition can share one event cooldown.
	Key     string
	Message string
}

type ResourceMonitor interface {
	Check(ctx *AppContext, s *Stats) []MonitorAlert
}

// thresholdReached reports whether currentValue crossed threshold.
// A threshold <= 0 means "not configured": the config sanitizer accepts 0 as a
// valid minimum, and `value >= 0` is true for every reading, which turned
// "critical_threshold": 0 into a critical alert every 30 minutes with the real
// temperature, and "warning_threshold": 0 into permanent stress on CPU, RAM,
// Swap and SSD.
func thresholdReached(currentValue, threshold float64) bool {
	if threshold <= 0 {
		return false
	}
	return currentValue >= threshold
}

type CPUMonitor struct{}

func (m *CPUMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	cfg := ctx.Cfg().Notifications.CPU
	if !cfg.Enabled {
		return alerts
	}
	if thresholdReached(s.CPU, cfg.CriticalThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "critical", Key: "cpu", Message: fmt.Sprintf(ctx.Tr("mon_cpu_crit"), s.CPU)})
	} else if thresholdReached(s.CPU, cfg.WarningThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "warning", Key: "cpu", Message: fmt.Sprintf(ctx.Tr("mon_cpu_high"), s.CPU)})
	}
	return alerts
}

type RAMMonitor struct{}

func (m *RAMMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	cfg := ctx.Cfg().Notifications.RAM
	if !cfg.Enabled {
		return alerts
	}
	if thresholdReached(s.RAM, cfg.CriticalThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "critical", Key: "ram", Message: fmt.Sprintf(ctx.Tr("mon_ram_crit"), s.RAM)})
	} else if thresholdReached(s.RAM, cfg.WarningThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "warning", Key: "ram", Message: fmt.Sprintf(ctx.Tr("mon_ram_high"), s.RAM)})
	}
	return alerts
}

type SwapMonitor struct{}

func (m *SwapMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	cfg := ctx.Cfg().Notifications.Swap
	if !cfg.Enabled {
		return alerts
	}
	// Note: Swap has no critical threshold check currently
	if thresholdReached(s.Swap, cfg.WarningThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "warning", Key: "swap", Message: fmt.Sprintf(ctx.Tr("mon_swap_high"), s.Swap)})
	}
	return alerts
}

type SSDMonitor struct{}

func (m *SSDMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	cfg := ctx.Cfg().Notifications.DiskSSD
	if !cfg.Enabled {
		return alerts
	}
	if thresholdReached(s.VolSSD.Used, cfg.CriticalThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "critical", Key: "ssd", Message: fmt.Sprintf(ctx.Tr("mon_ssd_crit"), s.VolSSD.Used)})
	} else if thresholdReached(s.VolSSD.Used, cfg.WarningThreshold) {
		alerts = append(alerts, MonitorAlert{Level: "warning", Key: "ssd", Message: fmt.Sprintf(ctx.Tr("mon_ssd_high"), s.VolSSD.Used)})
	}
	return alerts
}

type SecondaryDiskMonitor struct{}

func (m *SecondaryDiskMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	for mountPoint, volStats := range s.SecondaryVols {
		diskCfg, ok := ctx.Cfg().Notifications.SecondaryDisks[mountPoint]
		if !ok {
			diskCfg = ResourceConfig{Enabled: true, WarningThreshold: 90.0, CriticalThreshold: 95.0}
		}
		if diskCfg.Enabled {
			if thresholdReached(volStats.Used, diskCfg.CriticalThreshold) {
				alerts = append(alerts, MonitorAlert{Level: "critical", Key: "disk:" + mountPoint, Message: fmt.Sprintf(ctx.Tr("mon_disk_crit"), escapeMarkdown(mountPoint), volStats.Used)})
			} else if thresholdReached(volStats.Used, diskCfg.WarningThreshold) {
				alerts = append(alerts, MonitorAlert{Level: "warning", Key: "disk:" + mountPoint, Message: fmt.Sprintf(ctx.Tr("mon_disk_high"), mountPoint, volStats.Used)})
			}
		}
	}
	return alerts
}

type SMARTMonitor struct{}

// smartMaxUnread is how long a disk may go without a SMART read before one that
// is allowed to wake it. It bounds how long a failure can hide behind a disk that
// always sleeps, or behind a USB bridge that always reports standby.
const smartMaxUnread = 24 * time.Hour

func (m *SMARTMonitor) Check(ctx *AppContext, s *Stats) []MonitorAlert {
	var alerts []MonitorAlert
	if !ctx.Cfg().Notifications.SMART.Enabled {
		return alerts
	}

	ctx.Monitor.Mu.Lock()
	needsCheck := time.Since(ctx.Monitor.SmartLastCheckTime) >= 10*time.Minute
	ctx.Monitor.Mu.Unlock()

	var cache map[string]model.SmartResult
	if needsCheck {
		// Hotplug, PRIMA di rigenerare la cache: la lista di config.json viene
		// riallineata ai dischi presenti e il ciclo di lettura qui sotto usa
		// già la lista aggiornata, così un disco plugato entra in cache da
		// subito invece di aspettare il ciclo successivo (massimo 10 minuti,
		// il rate-limit implicito di questa sync). Un detection vuoto o una
		// lista già corretta sono no-op: nessuna riscrittura. Nessun lock è
		// tenuto in questo punto: ctx.Monitor.Mu è stato rilasciato sopra.
		syncSMARTDevicesPeriodic(ctx)

		ctx.Monitor.Mu.Lock()
		prevCache := ctx.Monitor.SmartCache
		prevRead := ctx.Monitor.SmartLastFullRead
		ctx.Monitor.Mu.Unlock()
		newCache := make(map[string]model.SmartResult)
		newRead := make(map[string]time.Time)
		for _, dev := range getSmartDevices(ctx) {
			temp, health := readDiskSMART(dev)
			newRead[dev] = prevRead[dev]
			// Never read since startup counts as overdue: a failure seen before
			// a restart is not in the cache any more.
			if model.SmartHealthIsUnread(health) && time.Since(prevRead[dev]) >= smartMaxUnread {
				temp, health = readDiskSMARTWaking(dev)
				// Recorded even when it fails, so a disk without SMART is not
				// retried every cycle.
				newRead[dev] = time.Now()
			}
			if !model.SmartHealthIsUnread(health) {
				newRead[dev] = time.Now()
			}
			// A disk that was not read keeps alerting for a failure seen at its
			// last read instead of going quiet while it sleeps.
			health = model.KeepSmartFailure(health, prevCache[dev].Health)
			newCache[dev] = model.SmartResult{Temp: temp, Health: health}
		}
		ctx.Monitor.Mu.Lock()
		ctx.Monitor.SmartCache = newCache
		ctx.Monitor.SmartLastFullRead = newRead
		ctx.Monitor.SmartLastCheckTime = time.Now()
		ctx.Monitor.Mu.Unlock()
		cache = newCache
	} else {
		ctx.Monitor.Mu.Lock()
		cache = make(map[string]model.SmartResult)
		for k, v := range ctx.Monitor.SmartCache {
			cache[k] = v
		}
		ctx.Monitor.Mu.Unlock()
	}

	for dev, res := range cache {
		if model.SmartHealthIsFailed(res.Health) {
			alerts = append(alerts, MonitorAlert{Level: "critical", Key: "smart-health:" + dev, Message: fmt.Sprintf(ctx.Tr("mon_disk_failing"), dev)})
		}
		if res.Temp > 0 && thresholdReached(float64(res.Temp), ctx.Cfg().Temperature.CriticalThreshold) {
			alerts = append(alerts, MonitorAlert{Level: "critical", Key: "smart-temp:" + dev, Message: fmt.Sprintf(ctx.Tr("mon_disk_temp_crit"), dev, res.Temp)})
		}
	}
	return alerts
}

func monitorAlerts(ctx *AppContext, bot BotAPI, runCtx context.Context) {
	ticker := time.NewTicker(time.Duration(ctx.Cfg().Intervals.MonitorSeconds) * time.Second)
	defer ticker.Stop()

	monitors := []ResourceMonitor{
		&CPUMonitor{},
		&RAMMonitor{},
		&SwapMonitor{},
		&SSDMonitor{},
		&SecondaryDiskMonitor{},
		&SMARTMonitor{},
	}

	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			s, ready := ctx.Stats.Get()
			if !ready {
				continue
			}

			var criticalAlerts []string
			var allAlerts []MonitorAlert

			for _, m := range monitors {
				var alerts []MonitorAlert
				runGuarded("monitor-alerts", func() { alerts = m.Check(ctx, &s) })
				allAlerts = append(allAlerts, alerts...)
				for _, a := range alerts {
					if a.Level == "critical" {
						criticalAlerts = append(criticalAlerts, a.Message)
					}
				}
			}

			cfg := ctx.Cfg()
			cooldown := time.Duration(cfg.Intervals.CriticalAlertCooldownMins) * time.Minute
			ctx.Monitor.Mu.Lock()
			lastAlert := ctx.Monitor.LastCriticalAlert
			ctx.Monitor.Mu.Unlock()

			if len(criticalAlerts) > 0 && time.Since(lastAlert) >= cooldown && !ctx.IsQuietHours() {
				msg := ctx.Tr("critical_title") + strings.Join(criticalAlerts, "\n")
				m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
				m.ParseMode = "Markdown"

				if cfg.GeminiAPIKey != "" {
					m.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
						tgbotapi.NewInlineKeyboardRow(
							tgbotapi.NewInlineKeyboardButtonData("🤖 "+ctx.Tr("analyze_with_ai"), "ai_analyze_critical"),
						),
					)
				}

				safeSend(bot, m)
				ctx.Monitor.Mu.Lock()
				ctx.Monitor.LastCriticalAlert = time.Now()
				ctx.Monitor.Mu.Unlock()
			}

			recordMonitorEvents(ctx, allAlerts)
		}
	}
}

// recordMonitorEvents adds the alerts of one monitor tick to the report
// history, at most once per eventCooldown for each level and key: a disk that
// stays above its threshold must not add an event every 30 seconds.
func recordMonitorEvents(ctx *AppContext, alerts []MonitorAlert) {
	for _, a := range alerts {
		if !eventDue(ctx, a.Level+"/"+a.Key) {
			continue
		}
		// The report history is plain text: strip the Markdown backticks.
		ctx.State.AddEvent(a.Level, strings.NewReplacer("`", "", "\\", "").Replace(a.Message))
	}
}

// monotonicDelta returns curr-prev, or 0 when the counter went backwards.
// /proc/diskstats and /proc/net/dev counters are not monotonic across a device
// re-enumeration: a USB disk unplugged and plugged back in under the same name
// restarts its counters at zero, and the unsigned subtraction wrapped to about
// 1.8e19, so /status showed "R 18014398509481984 MB/s" until the next sample
// realigned. A counter that moved backwards contributes nothing instead.
func monotonicDelta(curr, prev uint64) uint64 {
	if curr < prev {
		return 0
	}
	return curr - prev
}

// isSecondaryDataMount reports whether a mount point is a secondary data
// volume, i.e. one of the external/internal disks the user cares about.
// The pseudo-filesystem filtering is shared with the disk mount watchdog
// (isVirtualOrIgnoredFS) so a mount on cgroup2 or pstore cannot be a data
// volume in one place and be watched as a disk in the other.
func isSecondaryDataMount(mountpoint string) bool {
	return strings.HasPrefix(mountpoint, "/mnt") || strings.HasPrefix(mountpoint, "/media")
}

func statsCollector(ctx *AppContext, runCtx context.Context) {
	var lastIO map[string]disk.IOCountersStat
	var lastIOTime time.Time

	var lastNet []gopsnet.IOCountersStat
	var lastNetTime time.Time

	ticker := time.NewTicker(time.Duration(ctx.Cfg().Intervals.StatsSeconds) * time.Second)
	defer ticker.Stop()

	collect := func() {
		c, _ := cpu.Percent(0, false)
		v, _ := mem.VirtualMemory()
		sw, _ := mem.SwapMemory()
		l, _ := load.Avg()
		h, _ := host.Info()
		var dSSD *disk.UsageStat
		if ctx.Cfg().Paths.SSD != "" {
			dSSD, _ = guardedDiskUsage(ctx.Cfg().Paths.SSD)
		}

		secVols := make(map[string]VolumeStats)
		partitions, err := disk.Partitions(true)
		if err == nil {
			for _, p := range partitions {
				// Single source of truth for pseudo filesystems, loop devices
				// and Docker mounts: the same predicate the disk mount watchdog
				// uses. The old inline list here was missing cgroup2, pstore,
				// ramfs, efivarfs, autofs, binfmt_misc, debugfs and selinuxfs.
				if isVirtualOrIgnoredFS(p.Device, p.Fstype, p.Mountpoint) {
					continue
				}
				// SecondaryVols is the "data volumes" list, so it stays limited
				// to the external mount roots.
				if !isSecondaryDataMount(p.Mountpoint) {
					continue
				}
				if p.Mountpoint == ctx.Cfg().Paths.SSD {
					continue
				}
				dSec, err := guardedDiskUsage(p.Mountpoint)
				if err == nil {
					secVols[p.Mountpoint] = VolumeStats{Used: dSec.UsedPercent, Free: dSec.Free}
				}
			}
		}

		currentIO, _ := disk.IOCounters()
		var readMBs, writeMBs, diskUtil float64
		if lastIO != nil && !lastIOTime.IsZero() {
			elapsed := time.Since(lastIOTime).Seconds()
			if elapsed > 0 {
				var rBytes, wBytes uint64
				var maxUtil float64
				for k, curr := range currentIO {
					if prev, ok := lastIO[k]; ok {
						rBytes += monotonicDelta(curr.ReadBytes, prev.ReadBytes)
						wBytes += monotonicDelta(curr.WriteBytes, prev.WriteBytes)
						deltaIOTime := monotonicDelta(curr.IoTime, prev.IoTime)
						util := float64(deltaIOTime) / (elapsed * 10)
						if util > 100 {
							util = 100
						}
						if util > maxUtil {
							maxUtil = util
						}
					}
				}
				readMBs = float64(rBytes) / elapsed / 1024 / 1024
				writeMBs = float64(wBytes) / elapsed / 1024 / 1024
				diskUtil = maxUtil
			}
		}
		lastIO = currentIO
		lastIOTime = time.Now()

		currentNet, _ := gopsnet.IOCounters(false)
		var rxMbps, txMbps float64
		var rxTotal, txTotal float64
		if len(currentNet) > 0 {
			rxTotal = float64(currentNet[0].BytesRecv) / 1024 / 1024
			txTotal = float64(currentNet[0].BytesSent) / 1024 / 1024

			// len(lastNet) matters: gopsnet can return a non-nil empty slice,
			// and lastNet[0] would have panicked.
			if len(currentNet) > 0 && len(lastNet) > 0 && !lastNetTime.IsZero() {
				elapsed := time.Since(lastNetTime).Seconds()
				if elapsed > 0 {
					rxBytes := monotonicDelta(currentNet[0].BytesRecv, lastNet[0].BytesRecv)
					txBytes := monotonicDelta(currentNet[0].BytesSent, lastNet[0].BytesSent)
					// Convert bytes/sec to Megabits/sec (Mbps)
					rxMbps = (float64(rxBytes) * 8 / 1000000) / elapsed
					txMbps = (float64(txBytes) * 8 / 1000000) / elapsed
				}
			}
			lastNet = currentNet
			lastNetTime = time.Now()
		}

		topCPU, topRAM := getTopProcesses(5)
		cVal := 0.0
		if len(c) > 0 {
			cVal = c[0]
		}
		if math.IsNaN(cVal) {
			// A CPU total of 0 makes gopsutil return NaN, which used to reach
			// MakeProgressBar and panic the whole bot.
			cVal = 0
		}

		// gopsutil returns nil with its error: an unreadable /proc entry must
		// cost one reading, not the whole collector.
		if v == nil {
			v = &mem.VirtualMemoryStat{}
		}
		if sw == nil {
			sw = &mem.SwapMemoryStat{}
		}
		if l == nil {
			l = &load.AvgStat{}
		}
		if h == nil {
			h = &host.InfoStat{}
		}

		newStats := Stats{
			CPU:           cVal,
			RAM:           v.UsedPercent,
			RAMFreeMB:     v.Available / 1024 / 1024,
			RAMTotalMB:    v.Total / 1024 / 1024,
			Swap:          sw.UsedPercent,
			Load1m:        l.Load1,
			Load5m:        l.Load5,
			Load15m:       l.Load15,
			Uptime:        h.Uptime,
			ReadMBs:       readMBs,
			WriteMBs:      writeMBs,
			DiskUtil:      diskUtil,
			NetRxMbps:     rxMbps,
			NetTxMbps:     txMbps,
			NetRxTotalMB:  rxTotal,
			NetTxTotalMB:  txTotal,
			TopCPU:        topCPU,
			TopRAM:        topRAM,
			SecondaryVols: secVols,
		}

		if dSSD != nil {
			newStats.VolSSD = VolumeStats{Used: dSSD.UsedPercent, Free: dSSD.Free}
		}

		ctx.Stats.Set(newStats)
	}

	runGuarded("stats-collector", collect)
	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			runGuarded("stats-collector", collect)
		}
	}
}

// topProcessSampleGap is the interval between the two CPU-time samples that
// turn cumulative CPU seconds into a current percentage.
const topProcessSampleGap = 400 * time.Millisecond

// cpuSeconds returns the cumulative user+system CPU time of p.
func cpuSeconds(p *process.Process) (float64, bool) {
	t, err := p.Times()
	if err != nil || t == nil {
		return 0, false
	}
	return t.User + t.System, true
}

func getTopProcesses(limit int) (topCPU, topRAM []ProcInfo) {
	ps, err := process.Processes()
	if err != nil {
		return nil, nil
	}

	// Process.CPUPercent on a fresh Process is the average since the process
	// started, not what it uses now. Sample the CPU time twice instead.
	first := make(map[int32]float64, len(ps))
	for _, p := range ps {
		if s, ok := cpuSeconds(p); ok {
			first[p.Pid] = s
		}
	}
	start := time.Now()
	time.Sleep(topProcessSampleGap)
	elapsed := time.Since(start).Seconds()

	var list []ProcInfo
	for _, p := range ps {
		name, err := p.Name()
		if err != nil || name == "" {
			continue
		}
		memP, _ := p.MemoryPercent()
		var cpuP float64
		if s0, ok := first[p.Pid]; ok && elapsed > 0 {
			if s1, ok := cpuSeconds(p); ok && s1 >= s0 {
				cpuP = (s1 - s0) / elapsed * 100
			}
		}
		if memP > 0.1 || cpuP > 0.1 {
			list = append(list, ProcInfo{Name: name, Mem: float64(memP), Cpu: cpuP})
		}
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Cpu > list[j].Cpu })
	if len(list) > limit {
		topCPU = append([]ProcInfo{}, list[:limit]...)
	} else {
		topCPU = append([]ProcInfo{}, list...)
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Mem > list[j].Mem })
	if len(list) > limit {
		topRAM = append([]ProcInfo{}, list[:limit]...)
	} else {
		topRAM = append([]ProcInfo{}, list...)
	}

	return topCPU, topRAM
}

// tempAlertCooldown spaces out the Telegram alerts for a CPU that stays hot.
const tempAlertCooldown = 30 * time.Minute

// eventCooldown spaces out report events for a condition that persists across
// checks (a hot CPU, a full disk, a stopped critical container).
const eventCooldown = 30 * time.Minute

func checkTemperatureAlert(ctx *AppContext, bot BotAPI) {
	handleTemperature(ctx, bot, readCPUTemp())
}

// eventDue reports whether an event for key may be recorded now, and starts
// that key's cooldown when it may. Telegram cooldowns alone were not enough:
// they start only when a message goes out (never during quiet hours), and the
// monitor loop recorded an event on every check regardless. A condition that
// persisted for one night filled the 100-event history and pushed every other
// event out of the report.
func eventDue(ctx *AppContext, key string) bool {
	ctx.Monitor.Mu.Lock()
	defer ctx.Monitor.Mu.Unlock()
	if ctx.Monitor.LastEventByKey == nil {
		ctx.Monitor.LastEventByKey = make(map[string]time.Time)
	}
	if last, ok := ctx.Monitor.LastEventByKey[key]; ok && time.Since(last) < eventCooldown {
		return false
	}
	ctx.Monitor.LastEventByKey[key] = time.Now()
	return true
}

func handleTemperature(ctx *AppContext, bot BotAPI, temp float64) {
	if temp <= 0 {
		return
	}

	ctx.Monitor.Mu.Lock()
	if time.Since(ctx.Monitor.LastTempAlert) < tempAlertCooldown {
		ctx.Monitor.Mu.Unlock()
		return
	}
	ctx.Monitor.Mu.Unlock()

	cfg := ctx.Cfg()
	if thresholdReached(temp, cfg.Temperature.CriticalThreshold) {
		if !ctx.IsQuietHours() {
			msg := fmt.Sprintf(ctx.Tr("temp_crit_alert"), temp, cfg.Temperature.CriticalThreshold)
			m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
			m.ParseMode = "Markdown"
			safeSend(bot, m)
			// Only consume the cooldown when the alert actually went out. The
			// timestamp used to be written before the quiet-hours check, so a
			// critical temperature during quiet hours started a 30 minute
			// cooldown nobody was ever told about, and a condition that cleared
			// inside that window was never reported at all.
			ctx.Monitor.Mu.Lock()
			ctx.Monitor.LastTempAlert = time.Now()
			ctx.Monitor.Mu.Unlock()
		}
		if eventDue(ctx, "temp") {
			ctx.State.AddEvent("critical", fmt.Sprintf(ctx.Tr("ev_temp_crit"), temp))
		}
	} else if thresholdReached(temp, cfg.Temperature.WarningThreshold) {
		if !ctx.IsQuietHours() {
			msg := fmt.Sprintf(ctx.Tr("temp_warn_alert"), temp, cfg.Temperature.WarningThreshold)
			m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
			m.ParseMode = "Markdown"
			safeSend(bot, m)
			ctx.Monitor.Mu.Lock()
			ctx.Monitor.LastTempAlert = time.Now()
			ctx.Monitor.Mu.Unlock()
		}
		if eventDue(ctx, "temp") {
			ctx.State.AddEvent("warning", fmt.Sprintf(ctx.Tr("ev_temp_high"), temp))
		}
	}
}

// Trend retention and display widths.
//
// recordTrendPoint runs every 5 minutes, so trendRetainedPoints is 6 hours of
// history. getTrendSummary used to ask for 12 points (1 hour) while 72 were
// kept, so 60 of every 72 collected points were never displayed and the two
// numbers were never tied to each other.
const (
	trendRetainedPoints = 72
	trendGraphPoints    = 24
)

func recordTrendPoint(ctx *AppContext) {
	s, ready := ctx.Stats.Get()
	if !ready {
		return
	}

	now := time.Now()
	ctx.Monitor.Mu.Lock()
	defer ctx.Monitor.Mu.Unlock()

	ctx.Monitor.CPUTrend = append(ctx.Monitor.CPUTrend, TrendPoint{Time: now, Value: s.CPU})
	ctx.Monitor.RAMTrend = append(ctx.Monitor.RAMTrend, TrendPoint{Time: now, Value: s.RAM})

	maxPoints := trendRetainedPoints
	if len(ctx.Monitor.CPUTrend) > maxPoints {
		ctx.Monitor.CPUTrend = ctx.Monitor.CPUTrend[len(ctx.Monitor.CPUTrend)-maxPoints:]
	}
	if len(ctx.Monitor.RAMTrend) > maxPoints {
		ctx.Monitor.RAMTrend = ctx.Monitor.RAMTrend[len(ctx.Monitor.RAMTrend)-maxPoints:]
	}
}

func getTrendSummary(ctx *AppContext) (cpuGraph, ramGraph string) {
	ctx.Monitor.Mu.Lock()
	defer ctx.Monitor.Mu.Unlock()

	cpuGraph = getMiniGraph(ctx.Monitor.CPUTrend, trendGraphPoints)
	ramGraph = getMiniGraph(ctx.Monitor.RAMTrend, trendGraphPoints)
	return
}

// getMiniGraph renders the last maxPoints samples as a sparkline of block
// runes. maxPoints <= 0 means "all points".
func getMiniGraph(points []TrendPoint, maxPoints int) string {
	if len(points) == 0 {
		return ""
	}
	if maxPoints > 0 && len(points) > maxPoints {
		points = points[len(points)-maxPoints:]
	}

	chars := []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	var result strings.Builder

	for _, p := range points {
		idx := 0
		if !math.IsNaN(p.Value) && p.Value > 0 {
			idx = int(p.Value / 12.5)
		}
		if idx < 0 {
			idx = 0
		}
		if idx > 7 {
			idx = 7
		}
		result.WriteRune(chars[idx])
	}

	return result.String()
}

func checkCriticalContainers(ctx *AppContext, bot BotAPI) {
	if len(ctx.Cfg().CriticalContainers) == 0 {
		return
	}

	containers := getCachedContainerList(ctx)
	containerMap := make(map[string]bool)
	for _, c := range containers {
		containerMap[c.Name] = c.Running
	}

	for _, name := range ctx.Cfg().CriticalContainers {
		running, exists := containerMap[name]
		if !exists || !running {
			ctx.Monitor.Mu.Lock()
			lastAlert, ok := ctx.Monitor.LastCriticalContainerAlert[name]
			ctx.Monitor.Mu.Unlock()

			if ok && time.Since(lastAlert) < 10*time.Minute {
				continue
			}

			if !ctx.IsQuietHours() {
				status := ctx.Tr("status_not_running")
				if !exists {
					status = ctx.Tr("status_not_found")
				}
				msg := fmt.Sprintf(ctx.Tr("crit_cont_alert"), name, status)
				m := tgbotapi.NewMessage(ctx.Cfg().AllowedUserID, msg)
				m.ParseMode = "Markdown"
				safeSend(bot, m)
				// The cooldown is consumed only when the alert was delivered:
				// during quiet hours the user got nothing, and a container that
				// came back before the 10 minutes elapsed was never reported.
				ctx.Monitor.Mu.Lock()
				ctx.Monitor.LastCriticalContainerAlert[name] = time.Now()
				ctx.Monitor.Mu.Unlock()
			}
			if eventDue(ctx, "container:"+name) {
				ctx.State.AddEvent("critical", fmt.Sprintf(ctx.Tr("ev_crit_container"), name))
			}
		}
	}
}

// dockerCacheErrCooldown is how long a failed `docker ps` is remembered before
// the next attempt. Keyed by *DockerManager so two AppContexts (tests, a second
// InitApp) never share it.
//
// TODO(model): this exists only because model.DockerCache has no way to
// distinguish "valid, empty" from "unknown". With a `Valid bool` (or a
// `LastError time.Time`) field on DockerCache this table disappears.
const dockerCacheErrCooldown = 30 * time.Second

var (
	dockerCacheErrMu    model.Mutex
	dockerCacheErrSince = map[*model.DockerManager]time.Time{}
)

// dockerProbeRecentlyFailed reports whether a probe for this manager failed
// within dockerCacheErrCooldown. It does not refresh the marker: a persistent
// outage must not be able to postpone the next attempt forever.
func dockerProbeRecentlyFailed(dm *model.DockerManager) bool {
	dockerCacheErrMu.Lock()
	defer dockerCacheErrMu.Unlock()
	if len(dockerCacheErrSince) > 64 {
		// Keep the table bounded: one entry per manager, pruned lazily.
		cutoff := time.Now().Add(-10 * dockerCacheErrCooldown)
		for k, t := range dockerCacheErrSince {
			if t.Before(cutoff) {
				delete(dockerCacheErrSince, k)
			}
		}
	}
	last, ok := dockerCacheErrSince[dm]
	return ok && time.Since(last) < dockerCacheErrCooldown
}

func markDockerProbeFailed(dm *model.DockerManager) {
	dockerCacheErrMu.Lock()
	defer dockerCacheErrMu.Unlock()
	dockerCacheErrSince[dm] = time.Now()
}

func clearDockerProbeFailed(dm *model.DockerManager) {
	dockerCacheErrMu.Lock()
	defer dockerCacheErrMu.Unlock()
	delete(dockerCacheErrSince, dm)
}

func copyContainerList(in []ContainerInfo) []ContainerInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]ContainerInfo, len(in))
	copy(out, in)
	return out
}

// getCachedContainerList returns the container list, using the cached copy while
// it is fresh.
//
// Cache contract (the other lane changing getContainerList must preserve it):
//   - A cache entry is VALID as soon as time.Since(Cache.LastUpdate) < ttl.
//     Validity does NOT depend on the number of containers: an empty list is a
//     real answer and must be cached, otherwise a stopped daemon makes
//     checkDockerHealth and checkCriticalContainers run `docker ps` twice every
//     10 seconds for the whole day.
//   - A SUCCESSFUL probe always refreshes Cache.LastUpdate, even when it returns
//     zero containers, and stores a non-nil (possibly empty) slice.
//   - A FAILED probe must NOT touch Cache.Containers nor Cache.LastUpdate, and
//     returns no containers. Serving a stale list as if it were fresh would make
//     "container not found" alerts fire for a Docker outage; serving an empty
//     list as valid would defeat the TTL.
//   - A failed probe is rate limited by dockerCacheErrCooldown so an outage does
//     not turn into a `docker ps` storm. The cache is still not refreshed, so the
//     next successful probe wins.
func getCachedContainerList(ctx *AppContext) []ContainerInfo {
	ttl := time.Duration(ctx.Cfg().Cache.DockerTTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Second
	}

	ctx.Docker.Mu.RLock()
	if time.Since(ctx.Docker.Cache.LastUpdate) < ttl {
		result := copyContainerList(ctx.Docker.Cache.Containers)
		ctx.Docker.Mu.RUnlock()
		return result
	}
	ctx.Docker.Mu.RUnlock()

	// Only one caller probes at a time; the others wait and then find the
	// cache fresh instead of each running their own `docker ps`.
	containerRefreshMu.Lock()
	defer containerRefreshMu.Unlock()

	ctx.Docker.Mu.RLock()
	if time.Since(ctx.Docker.Cache.LastUpdate) < ttl {
		result := copyContainerList(ctx.Docker.Cache.Containers)
		ctx.Docker.Mu.RUnlock()
		return result
	}
	ctx.Docker.Mu.RUnlock()

	if dockerProbeRecentlyFailed(ctx.Docker) {
		return nil
	}

	containers, err := getContainerListWithError()
	if err != nil {
		markDockerProbeFailed(ctx.Docker)
		slog.Warn("Docker container list failed, cache left untouched", "err", err)
		return nil
	}
	clearDockerProbeFailed(ctx.Docker)

	// Always a non-nil slice, so "no containers" is cached as a real answer.
	cached := containers
	if cached == nil {
		cached = []ContainerInfo{}
	}
	ctx.Docker.Mu.Lock()
	ctx.Docker.Cache.Containers = cached
	ctx.Docker.Cache.LastUpdate = time.Now()
	ctx.Docker.Mu.Unlock()

	return copyContainerList(containers)
}

// containerRefreshMu serializes cache refreshes in getCachedContainerList.
var containerRefreshMu sync.Mutex

// diskUsageTimeout bounds one statfs. A dead NFS/CIFS mount blocks the syscall
// indefinitely, and statsCollector is the single producer of ctx.Stats: one
// stuck mount would freeze CPU, RAM and every alert built on them.
const diskUsageTimeout = 3 * time.Second

type usageSlot struct {
	inflight bool
	last     *disk.UsageStat
}

var (
	usageSlotsMu sync.Mutex
	usageSlots   = map[string]*usageSlot{}
	// diskUsageFn is swapped by tests.
	diskUsageFn = disk.Usage
)

// guardedDiskUsage is disk.Usage with a deadline. While a previous call for the
// same path is still blocked no new goroutine is started (they would pile up);
// the last known value is returned instead, with an error when there is none.
func guardedDiskUsage(path string) (*disk.UsageStat, error) {
	return diskUsageWithDeadline(path, true)
}

// probeDiskUsage is guardedDiskUsage for the mount watchdog: a mount that does
// not answer is an error, never a stale success, because detecting a dead mount
// is the whole point of that caller.
func probeDiskUsage(path string) (*disk.UsageStat, error) {
	return diskUsageWithDeadline(path, false)
}

func diskUsageWithDeadline(path string, useLast bool) (*disk.UsageStat, error) {
	usageSlotsMu.Lock()
	slot := usageSlots[path]
	if slot == nil {
		slot = &usageSlot{}
		usageSlots[path] = slot
	}
	if slot.inflight {
		last := slot.last
		usageSlotsMu.Unlock()
		if useLast && last != nil {
			return last, nil
		}
		return nil, fmt.Errorf("statfs %s still blocked", path)
	}
	slot.inflight = true
	usageSlotsMu.Unlock()

	type result struct {
		u   *disk.UsageStat
		err error
	}
	ch := make(chan result, 1)
	usage := diskUsageFn // read here, not in the goroutine
	go func() {
		u, err := usage(path)
		usageSlotsMu.Lock()
		slot.inflight = false
		if err == nil {
			slot.last = u
		}
		usageSlotsMu.Unlock()
		ch <- result{u, err}
	}()

	select {
	case r := <-ch:
		return r.u, r.err
	case <-time.After(diskUsageTimeout):
		slog.Warn("statfs timed out", "path", path, "timeout", diskUsageTimeout)
		usageSlotsMu.Lock()
		last := slot.last
		usageSlotsMu.Unlock()
		if useLast && last != nil {
			return last, nil
		}
		return nil, fmt.Errorf("statfs %s timed out", path)
	}
}
