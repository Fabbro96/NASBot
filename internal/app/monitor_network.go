package app

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"nasbot/internal/format"

	"github.com/shirou/gopsutil/v4/host"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══════════════════════════════════════════════════════════════════
//  NETWORK WATCHDOG — gateway, internet reachability, DNS
// ═══════════════════════════════════════════════════════════════════

// checkNetworkHealth runs the full network probe. It is the slowest watchdog
// (~18s worst case: 2 ping x 2 attempts x 2s + 1s pause, plus 2 DNS lookups of
// 3s + 1s pause), which is why it owns its own goroutine and its own ticker.
// runCtx only shortens shutdown: a probe in flight is abandoned instead of
// holding the goroutine (and the 60s ticker) past the signal.
func checkNetworkHealth(ctx *AppContext, bot BotAPI, runCtx context.Context) {
	cfg := ctx.Cfg()
	forceRebootAfter := networkForceRebootAfter(cfg)

	ctx.Monitor.Mu.Lock()
	ctx.Monitor.NetLastCheckTime = time.Now()
	ctx.Monitor.Mu.Unlock()

	targets := cfg.NetworkWatchdog.Targets
	if len(targets) == 0 {
		targets = []string{"9.9.9.9", "1.1.1.1"}
	}
	dnsHost := cfg.NetworkWatchdog.DNSHost
	if dnsHost == "" {
		dnsHost = "quad9.net"
	}
	threshold := cfg.NetworkWatchdog.FailureThreshold
	if threshold <= 0 {
		threshold = 3
	}
	cooldown := time.Duration(cfg.NetworkWatchdog.CooldownMins) * time.Minute
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}

	pingOk := false
	var reasons []string

	if cfg.NetworkWatchdog.Gateway != "" {
		if pingHost(runCtx, cfg.NetworkWatchdog.Gateway) {
			pingOk = true
		} else {
			reasons = append(reasons, fmt.Sprintf(ctx.Tr("net_down_reason_gateway"), cfg.NetworkWatchdog.Gateway))
		}
	}

	for _, target := range targets {
		if pingHost(runCtx, target) {
			pingOk = true
			break
		}
	}
	// ICMP can fail on a perfectly healthy link: no ping binary in the image,
	// no CAP_NET_RAW in the container, ICMP filtered upstream. Counting that as
	// a full outage forced a reboot of a working NAS, so a TCP connect to the
	// same targets is the tie-breaker before declaring them unreachable.
	if !pingOk && tcpReachable(runCtx, targets) {
		pingOk = true
	}
	if !pingOk {
		reasons = append(reasons, ctx.Tr("net_down_reason_no_targets"))
	}

	dnsOk := checkDNS(runCtx, dnsHost)
	if !dnsOk {
		reasons = append(reasons, fmt.Sprintf(ctx.Tr("net_down_reason_dns"), dnsHost))
	}

	// Healthy network
	if pingOk && dnsOk {
		var shouldNotify bool
		var downSince time.Time
		ctx.Monitor.Mu.Lock()
		ctx.Monitor.NetFailCount = 0
		// Re-armed only by a working network, also when the outage predates
		// this process (NetDownSince is volatile, the flag is persisted).
		rearmed := ctx.Monitor.NetForceRebootTriggered
		ctx.Monitor.NetForceRebootTriggered = false
		ctx.Monitor.NetConsecutiveDegraded = 0
		if !ctx.Monitor.NetDownSince.IsZero() {
			shouldNotify = cfg.NetworkWatchdog.RecoveryNotify
			downSince = ctx.Monitor.NetDownSince
			ctx.Monitor.NetDownSince = time.Time{}
		}
		ctx.Monitor.Mu.Unlock()
		if rearmed {
			saveState(ctx)
		}

		if shouldNotify && !ctx.IsQuietHours() {
			msg := fmt.Sprintf(ctx.Tr("net_recovered"), format.FormatDuration(time.Since(downSince)))
			m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
			m.ParseMode = "Markdown"
			safeSend(bot, m)
		}
		return
	}

	// DNS-only issue
	if pingOk && !dnsOk {
		shouldNotify := false
		ctx.Monitor.Mu.Lock()
		ctx.Monitor.NetConsecutiveDegraded++
		// The link is up: this is not a continuation of a full outage. Without
		// the reset a later single failure inherited the old count and the old
		// NetDownSince, and the force-reboot fired on the first bad check.
		ctx.Monitor.NetFailCount = 0
		ctx.Monitor.NetDownSince = time.Time{}
		if time.Since(ctx.Monitor.NetDNSAlertTime) >= cooldown {
			ctx.Monitor.NetDNSAlertTime = time.Now()
			shouldNotify = true
		}
		ctx.Monitor.Mu.Unlock()

		if shouldNotify {
			msg := fmt.Sprintf(ctx.Tr("net_dns_fail"), dnsHost)
			m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
			m.ParseMode = "Markdown"
			if !ctx.IsQuietHours() {
				safeSend(bot, m)
			}
			ctx.State.AddEvent("warning", ctx.Tr("ev_dns"))
		}
		return
	}

	// Full network failure
	var shouldAlert bool
	var shouldForceReboot bool
	var downFor time.Duration
	ctx.Monitor.Mu.Lock()
	ctx.Monitor.NetFailCount++
	ctx.Monitor.NetConsecutiveDegraded++
	if ctx.Monitor.NetFailCount >= threshold {
		if ctx.Monitor.NetDownSince.IsZero() {
			ctx.Monitor.NetDownSince = time.Now()
		}
		downFor = time.Since(ctx.Monitor.NetDownSince)
		if time.Since(ctx.Monitor.NetDownAlertTime) >= cooldown {
			ctx.Monitor.NetDownAlertTime = time.Now()
			shouldAlert = true
		}
		if forceRebootAfter > 0 && downFor >= forceRebootAfter && !ctx.Monitor.NetForceRebootTriggered && hostUpLongEnoughForReboot() {
			ctx.Monitor.NetForceRebootTriggered = true
			shouldForceReboot = true
		}
	}
	ctx.Monitor.Mu.Unlock()

	if shouldAlert {
		msg := fmt.Sprintf(ctx.Tr("net_down"), "- "+escapeMarkdown(strings.Join(reasons, "\n- ")))
		m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
		m.ParseMode = "Markdown"
		if !ctx.IsQuietHours() {
			safeSend(bot, m)
		}
		ctx.State.AddEvent("critical", ctx.Tr("ev_net_down"))
	}

	if shouldForceReboot {
		msg := fmt.Sprintf(ctx.Tr("net_force_reboot"), format.FormatDuration(downFor))
		m := tgbotapi.NewMessage(cfg.AllowedUserID, msg)
		m.ParseMode = "Markdown"
		safeSend(bot, m)
		executeForcedReboot(ctx, bot, cfg.AllowedUserID, 0, "network-down-timeout")
	}
}

// hostUptime is swappable in tests.
var hostUptime = host.Uptime

// hostUpLongEnoughForReboot is the boot grace of the network force-reboot:
// a host that came up less than healthchecksMinRebootInterval ago is not
// rebooted again. NetForceRebootTriggered is re-armed by the first healthy
// check, so a link that flaps after boot (or an outage that persists after a
// healthchecks-driven reboot) otherwise rebooted the NAS every few minutes.
// An unreadable uptime does not block the reboot.
func hostUpLongEnoughForReboot() bool {
	up, err := hostUptime()
	if err != nil {
		return true
	}
	return time.Duration(up)*time.Second >= healthchecksMinRebootInterval
}

// tcpReachable reports whether any target accepts a TCP connection on 443 or
// 53. It needs no raw socket, so it works where ping cannot.
func tcpReachable(runCtx context.Context, targets []string) bool {
	d := net.Dialer{Timeout: 2 * time.Second}
	for _, t := range targets {
		if t == "" || strings.HasPrefix(t, "-") {
			continue
		}
		for _, port := range []string{"443", "53"} {
			conn, err := d.DialContext(runCtx, "tcp", net.JoinHostPort(t, port))
			if err == nil {
				_ = conn.Close()
				return true
			}
			if runCtx.Err() != nil {
				return false
			}
		}
	}
	return false
}

func networkForceRebootAfter(cfg *Config) time.Duration {
	if cfg == nil || !cfg.NetworkWatchdog.ForceRebootOnDown {
		return 0
	}
	mins := cfg.NetworkWatchdog.ForceRebootAfterMins
	if mins <= 0 {
		mins = 3
	}
	return time.Duration(mins) * time.Minute
}

// pingHost tries up to 2 times with a 1 second pause. It returns false as soon
// as runCtx is done, so a shutdown during a probe does not wait out the
// remaining attempts.
func pingHost(runCtx context.Context, host string) bool {
	// A host starting with "-" would be parsed by ping as an option.
	if host == "" || strings.HasPrefix(host, "-") {
		return false
	}
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(runCtx, 2*time.Second)
		err := runCommand(ctx, "ping", "-c", "1", "-W", "2", host)
		cancel()
		if err == nil {
			return true // Success
		}
		if runCtx.Err() != nil {
			return false
		}
		if i < 1 {
			if !sleepWithContext(runCtx, 1*time.Second) {
				return false
			}
		}
	}
	return false
}

func checkDNS(runCtx context.Context, host string) bool {
	if doCheckDNS(runCtx, host) {
		return true
	}
	if !sleepWithContext(runCtx, 1*time.Second) {
		return false
	}
	return doCheckDNS(runCtx, host)
}

func doCheckDNS(runCtx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(runCtx, 3*time.Second)
	defer cancel()

	r := &net.Resolver{}
	_, err := r.LookupHost(ctx, host)
	return err == nil
}
