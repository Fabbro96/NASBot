# 🖥️ NASBot

> A lightweight, self-hosted Telegram bot to monitor, manage, and protect your Linux NAS or home server.

[![Latest release](https://img.shields.io/github/v/release/Fabbro96/NASBot)](https://github.com/Fabbro96/NASBot/releases/latest)
[![CI](https://github.com/Fabbro96/NASBot/actions/workflows/ci.yml/badge.svg)](https://github.com/Fabbro96/NASBot/actions/workflows/ci.yml)
[![Security](https://github.com/Fabbro96/NASBot/actions/workflows/security.yml/badge.svg)](https://github.com/Fabbro96/NASBot/actions/workflows/security.yml)
![Platform](https://img.shields.io/badge/Linux-amd64%20%7C%20arm64-orange)
[![License](https://img.shields.io/badge/License-MIT-green)](LICENSE)

One Go binary that puts a **live dashboard**, proactive hardware alerts, and Docker management inside Telegram. No web UI, no database, no open ports.

**Contents:** [Features](#-features) · [Quick start](#-quick-start) · [Configuration](#️-configuration) · [Commands](#-commands) · [AI models](#-ai-models) · [Updates](#-updates) · [Security](#️-security) · [Development](#-development)

### What it looks like

```text
🖥 NAS at 08:30
🧠 CPU  ██░░░░░░░░  18%  ▁▂▂▃▂▂
💾 RAM  ███████░░░  71%  ▄▅▅▆▆▇ 🟡

💿 SSD 42% · 612G free
🗄 data 91% · 1T free 🔴
🐳 12 containers running · 1 stopped
⏱ Running for 14d6h
```

A 🟡 / 🔴 appears only when a reading crosses its warning / critical threshold, so a healthy dashboard stays clean.

---

## ✨ Features

| | |
|:--|:--|
| 📊 **Live dashboard** | CPU, RAM, swap, storage, disk I/O, network and temperatures, with trend sparklines |
| 🗄️ **Disk watchdog** | Added, removed or remounted disks, stale Docker mounts, I/O errors, SMART health |
| 💾 **Space watchdog** | Free-space checks with a deep scan for the largest files past the critical threshold, and a fill-up forecast |
| 🐳 **Docker** | Start, stop, restart, kill, logs and stats from buttons; daemon watchdog; weekly prune with preview and confirmation |
| 🛡️ **System watchdogs** | Network, kernel (OOM, panic, hung task, read-only filesystem), RAID and ZFS |
| ⚙️ **Process manager** | Ranked process list with SIGTERM / SIGKILL buttons |
| 🤖 **AI diagnostics** | Optional log and alert analysis with Google Gemini |
| 📨 **Reports** | Scheduled summaries by interval or weekday, plus [Healthchecks.io](https://healthchecks.io) pings |
| 🌙 **Quiet hours** | Editable from Telegram; critical kernel and disk-space alerts still get through |
| 🌍 **Six languages** | English, Italian, Spanish, German, Chinese and Ukrainian, with every key present in each |

---

## 🚀 Quick Start

### Option 1: Docker Compose

> The native runtime bundle (Option 2) is the supported deployment path. Compose is
> documented because it exists, not because it is safer: it needs `privileged: true`,
> `pid: host`, `network_mode: host` and the Docker socket, which together are root on
> the NAS. Read [docs/SECURITY.md](docs/SECURITY.md#attack-surface) before deploying it.

1. Clone and navigate to the project:
   ```bash
   git clone https://github.com/Fabbro96/NASBot.git
   cd NASBot
   ```
2. Create your configuration:
   ```bash
   cp config.example.json config.json
   chmod 600 config.json          # required: the file holds bot_token
   # Edit config.json and set bot_token and allowed_user_id
   ```
   > [!IMPORTANT]
   > `chmod 600` is not optional. With the default `umask 022`, `cp` leaves the
   > file `0644`, so every account on the NAS can read your bot token. NASBot
   > tightens it to `0600` at startup, but until then the token is exposed. A file
   > named by `NASBOT_CONFIG` with open permissions is refused outright.
3. Start the container:
   ```bash
   docker compose up -d
   ```
   State and logs live in `./var`, which Compose mounts so that they survive an update.

---

### Option 2: Minimal Standalone Runtime (No Source / No Go Toolchain)

For clean NAS setups where you only want the executable binary and runner script:

👉 **[Read the Runtime Deployment Guide (docs/RUNTIME.md)](docs/RUNTIME.md)**

```bash
# Build the bundle on your workstation
./scripts/package_runtime.sh --arch arm64

# On the NAS, after copying dist/runtime into place
cp config.example.json config.json
chmod 600 config.json            # or: ./start_bot.sh config init
./start_bot.sh install
```

---

### Option 3: Build from Source

Requires Go 1.26 or newer (`go.mod`).

```bash
cp config.example.json config.json
chmod 600 config.json            # required: the file holds bot_token
# Edit config.json with your credentials
go build -o nasbot .             # single package main: "./..." fails
./nasbot
```

---

## ⚙️ Configuration

Create a bot with [@BotFather](https://t.me/BotFather), get your numeric user ID, and set the only two required fields, `bot_token` and `allowed_user_id`:

```json
{
  "bot_token": "YOUR_TELEGRAM_BOT_TOKEN",
  "allowed_user_id": 123456789,
  "gemini_api_key": "",
  "timezone": "Europe/Rome",
  "paths": {
    "ssd": "/"
  }
}
```

Every other field has a default. Language, reports, quiet hours, thresholds, prune schedule and backup recipient can be changed from `/settings`; any other non-locked field with `/configset`.

`notifications.smart.devices` follows the disks that are detected and is rewritten when one is plugged in or removed. To keep a disk out of SMART monitoring, list it in `notifications.smart.excluded_devices` (for example `["sdc"]`): removing it from `devices` alone is undone at the next sync. A spun-down disk is not woken at every check and `/temp` shows it as in standby; it is woken for a SMART read only if it has had none for 24 hours or since the bot started.

On a native install that does not run as root, SMART is read through `sudo -n smartctl`. If your sudoers rule lists the exact arguments, it must allow both `-n standby -A /dev/…` and `-n standby -H /dev/…`, and the same two without `-n standby`.

| Variable | Purpose |
|:--|:--|
| `NASBOT_CONFIG` | Path of `config.json` |
| `NASBOT_STATE_FILE` | Path of the state file (default `var/nasbot_state.json`) |
| `NASBOT_LOG_FILE` | Path of the log (default `var/nasbot.log`) |
| `NASBOT_PID_FILE` | Path of the PID lock (default `var/nasbot.pid`) |
| `NASBOT_GITHUB_REPO` | `owner/name` the updater follows |

> [!TIP]
> **Modular Deployments:** NASBot supports environment variable overrides and configuration inheritance. Check out [MODULAR_CONFIG_GUIDE.md](MODULAR_CONFIG_GUIDE.md) and [nasbot.config.template](nasbot.config.template) for advanced setups.

---

## 🎮 Commands

The main commands are registered in the Telegram menu at every start, in the bot's language. Those marked ⚙️ are not in the menu: type them, or add them with [`docs/operations/BOTFATHER_COMMANDS.txt`](docs/operations/BOTFATHER_COMMANDS.txt).

### 📊 System & Monitoring
| Command | Description |
|:--------|:------------|
| `/status`, `/start` | Live system overview (CPU, RAM, Disks, Docker, Uptime) |
| `/quick`, `/q` | Compact diagnostic snapshot |
| `/top`, `/processes` | Top processes; `/processes` opens the interactive manager with signal buttons |
| `/sysinfo` | Detailed OS, kernel, CPU model, and hardware specifications |
| `/temp` | Hardware temperatures (CPU cores, NVMe/SATA drives) |
| `/diskpred` | Linear regression disk space exhaustion prediction |
| `/diskinfo` | Disk usage on demand, with the last check and last deep scan times |
| `/net`, `/speedtest` | IP addresses, traffic, and an on-demand speed test (needs `speedtest-cli`) |
| `/ping` | Check that the bot process is alive |

### 🐳 Docker & Power
| Command | Description |
|:--------|:------------|
| `/docker` | Interactive container management dashboard |
| `/dstats` | Real-time container resource usage metrics |
| `/container <name>` ⚙️ | State and resource use of a single container |
| `/kill <name>` ⚙️ | Force kill a container, with confirmation |
| `/restartdocker` | Restart the system Docker daemon |
| `/adblock` | Pi-hole/AdGuard control panel: pause and resume filtering |
| `/reboot`, `/shutdown` | NAS power management, with confirmation (`/reboot force` skips it) |
| `/forcereboot` ⚙️ | Immediate forced restart without confirmation |

### 🤖 AI, Logs & Utilities
| Command | Description |
|:--------|:------------|
| `/ask <question>` | Ask Gemini AI about recent log events and system behavior |
| `/agy <args>` ⚙️ | Run the Antigravity CLI. **Disabled by default**: needs `shell_command.enabled: true` and `agy` in `shell_command.allowed_binaries` |
| `/cmd <command>` ⚙️ | Run a program where the bot runs. **Disabled by default** and limited to the binaries in `shell_command.allowed_binaries`, see [docs/SECURITY.md](docs/SECURITY.md) |
| `/report` | Generate a full diagnostic and health report |
| `/logs`, `/logsearch <name> <keyword>` | Recent system logs; search in the logs of a container |
| `/config`, `/settings`, `/language` | Show the configuration, change settings or language |
| `/configjson` ⚙️ | Show the full `config.json` with secrets redacted |
| `/configset <json>` ⚙️ | Apply a JSON patch to `config.json`; `bot_token`, `allowed_user_id`, `update.auto_apply` and `shell_command` are locked |
| `/health` | Healthchecks.io ping status and watchdog history |
| `/backup` | Send the configuration, state and log as a zip; `/backup confirm` when the recipient is another user |
| `/version` | Show the running bot version |
| `/changelog` | Show the release notes of the latest version |
| `/update` | Check for and apply the latest GitHub release |
| `/help` | List every available command |

> [!NOTE]
> **Aliases:** `/start` → `/status`, `/q` → `/quick`, `/prediction` → `/diskpred`, `/healthchecks` → `/health`, `/v` → `/version`, `/shell` and `/exec` → `/cmd`.
>
> Wake-on-LAN (`/wol`) was **removed** in `v0.12.1` and is not part of the bot. See [docs/CHANGELOG.md](docs/CHANGELOG.md).

---

## 🤖 AI models

Set `gemini_api_key` ([Google AI Studio](https://aistudio.google.com/apikey)) to enable `/ask`, AI summaries in reports, container log analysis and alert diagnosis. Without a key everything else works as usual.

Models are tried in order until one answers:

1. `gemini-3.5-flash-lite`
2. `gemini-3.8-flash`
3. `gemini-4-hydrogen`
4. `gemini-flash-latest`, the alias Google keeps on a current model

Override the list with `"gemini_models": ["model-a", "model-b"]`. Logs sent for analysis leave your NAS and are processed by Google. Credentials are masked first, but masking is best effort: turn **Logs to AI** off in `/settings` (`"gemini_send_logs": false`) to keep every log at home.

---

## 🔄 Updates

- The updater checks GitHub Releases every hour (`update.check_interval_hours`) and notifies you. Set `update.auto_apply` to install without asking.
- Native installs download the binary for their architecture, verify it against `SHA256SUMS.txt`, replace it and restart. Anything unverified is refused.
- After an update the bot confirms the old and new version on Telegram.
- In Docker the bot only notifies. Update with `docker compose pull && docker compose up -d`.

---

## 🛡️ Security

- **Access Control:** The bot answers only to `allowed_user_id`, in its private chat. Everything else is dropped.
- **Config file permissions:** `config.json` must be mode `0600` (see the note in the quick start).
- **No shell:** `/cmd` and `/agy` are off by default, run only allowlisted binaries, and never go through a shell.
- **Reboot-loop guard:** a watchdog reboots the NAS at most once per network outage, also across the reboot itself.
- **Release provenance:** binaries are attested. Verify one with `gh attestation verify nasbot --repo Fabbro96/NASBot`.
- **Secret Isolation:** `config.json` is git-ignored and sanitized in logs and configuration previews.
- **Git Hooks:** `./scripts/setup_hooks.sh` writes the `pre-commit`, `pre-push` and `commit-msg` hooks **and activates them** by setting `git config core.hooksPath .githooks` for this clone. Run it once after cloning, otherwise no hook ever fires.
- Read [docs/SECURITY.md](docs/SECURITY.md) for vulnerability reporting, the container attack surface, and leak response protocols.

---

## 🧪 Development

```bash
# Run all tests with race detector
go test -race ./...

# Run the complete CI quality gate locally (what the pre-push hook runs)
./scripts/ci_guard.sh

# Shell lint alone (ci_guard.sh runs it too)
./scripts/shellcheck_all.sh
```

- **CI Pipeline:** Automated formatting, static analysis (`go vet`), race detection, and GitHub release generation with attested build provenance.
- **Release gate:** `scripts/ci_guard.sh release vX.Y.Z` additionally requires a valid semver tag **and** a `## vX.Y.Z - YYYY-MM-DD` section in [docs/CHANGELOG.md](docs/CHANGELOG.md).
- **Full History:** See [docs/CHANGELOG.md](docs/CHANGELOG.md) for release notes.
- **Contributing:** [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md) · **Governance:** [docs/governance/BRANCH_PROTECTION.md](docs/governance/BRANCH_PROTECTION.md)
- **License:** [MIT](LICENSE)
