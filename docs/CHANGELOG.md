# Changelog

All notable changes to this project are documented in this file.

Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/): one `## vX.Y.Z - YYYY-MM-DD`
section per tag, in reverse chronological order. The date is the tag's creation date
(`git for-each-ref --sort=creatordate refs/tags`), not the date of the last commit.

> **Tags without a section:** `v0.2.0` through `v1.4.0` predate the rule above and have no
> section here. Their release notes live on the GitHub Releases page. `scripts/ci_guard.sh
> release <tag>` only requires a section for the tag being released, so those releases are
> unaffected — but new tags must follow this format.

## v1.10.2 - 2027-01-02

### Fixed
- **A failing disk in standby could go unreported.** v1.10.1 stopped waking
  spun-down disks, so after a restart of the bot a failing disk that slept raised
  no alert, and one behind a USB bridge that misreports its power mode might
  never be read. A known failure now keeps alerting until a real read clears it.
- `/temp` shows a known failure of a sleeping disk instead of standby, and
  recognises the `STANDBY_Y` mode of some drives.
- `notifications.smart.excluded_devices` had no effect when it listed every
  detected disk.
- Quick edits of the warning and critical thresholds of a new disk no longer
  reset each other, and quick taps on the same button all count.
- Trimming an oversized log no longer loads 25 MiB into memory.

### Changed
- A disk with no SMART read since the bot started, or for 24 hours, is read even
  if that wakes it: a restart can spin up sleeping disks once.
- A partial `/configset` entry for a new disk gets the defaults (enabled, 90/95)
  for its other fields instead of leaving it disabled.
- **Native installs that do not run as root:** a sudoers rule that lists the
  exact `smartctl` arguments must also allow the ones with `-n standby`, in use
  since v1.10.1. See the README.

## v1.10.1 - 2026-12-24

### Security
- **The bot token no longer reaches the logs.** The Telegram library printed
  every failed poll with the full endpoint URL, token included, to stderr, so
  it ended up in `docker logs` and in the systemd journal. Its messages now go
  through the bot's own logger, masked. Logs written by earlier versions still
  hold the token: if anyone else could read them, regenerate it in @BotFather.
- `deploy_runtime_rsync.sh` refuses targets with `..` segments.

### Added
- `notifications.smart.excluded_devices`: disks listed there are never added
  back by the hotplug sync.

### Changed
- `smartctl` no longer wakes spun-down disks; `/temp` shows them as standby.
- `:latest` is not moved by prerelease tags.
- gopsutil 4.26.11, Alpine 3.25.

### Fixed
- Forced reboots: the network watchdog falls back to TCP when ping fails, and
  network and out-of-memory reboots wait 30 minutes after a boot.
- Updater: auto-apply no longer loops on a release that did not install, and
  the boot message says when an install did not take.
- Alerts: long AI analyses are split instead of being rejected by Telegram;
  disk recovery and I/O errors are never swallowed by the cooldown; inactive md
  arrays are reported; a warning that turns critical is sent at once.
- Healthchecks: 5xx, 429 and a shutdown no longer count as NAS downtime.
- Docker auto-restart leaves at least 10 minutes between restarts of a container.
- Log pruning no longer loses lines and keeps the file under its size limit.
- `/configset` applies quiet hours, reports and weekly prune at once and keeps
  them; two quick disk threshold edits no longer overwrite each other.
- A corrupt `state.json` is moved aside instead of being overwritten.
- `/top` and `/processes` read process names with spaces.

## v1.10.0 - 2026-11-29

### Changed
- **Go 1.26 is the minimum to build from source**; released binaries and images
  need no Go. gopsutil v4 and every other module updated.
- CI check names no longer carry a Go version. The minimum is read from
  `go.mod` and the latest is the current stable Go, so a Go upgrade no longer
  needs a change to the branch rules.

## v1.9.5 - 2026-11-29

### Added
- **Logs to AI** switch in `/settings` (`gemini_send_logs`, on by default). Off,
  no system or container log is sent to Gemini.

### Security
- Log masking covers secrets near the 16 KB line cap, YAML lists at the
  indentation of their key, trailing whitespace of any kind, text after a
  bearer token, and multi-line values behind journald, syslog, dmesg and
  Compose prefixes. A fuzz test guards it.

### Fixed
- `/dstats` showed memory as `1.2GiBG`.
- `/configset` claimed success when every key was refused, and lost its
  formatting on names with an underscore.
- `/container` showed Docker's English status in every language.

### Tested
- The container image runs end to end against fake Telegram and Gemini servers
  that enforce the main limits: the commands and menus, in all six languages.
  Actions that really reboot or shut down the machine were not run.

## v1.9.4 - 2026-11-29

### Security
- **Log masking rewritten as a linear line scanner.** v1.9.3 could take very
  long on a huge line full of keys. Multi-line YAML values and PEM blocks are
  now masked too.

## v1.9.3 - 2026-11-29

### Security
- Log masking also covers a value on the line after its key.

## v1.9.2 - 2026-11-29

### Security
- **Log masking no longer depends on the order of its rules**, so one match
  cannot hide the context of another, and `secretKey`, `accessKey` and similar
  names, missed by v1.9.1, are masked again.

## v1.9.1 - 2026-11-29

### Security
- **Wider credential masking in logs** shown in chat or sent to Gemini: every
  `Authorization` scheme, cookies and API key headers, passwords in URLs,
  escaped JSON, and values containing delimiters. Masking stays best effort.

## v1.9.0 - 2026-11-29

### Security
- **`/agy` is off by default.** An agent CLI can run anything, so it now needs
  `shell_command.enabled` and `agy` in `shell_command.allowed_binaries`, like
  `/cmd`. **Action needed if you use it.**
- **Release binaries are built with Go 1.27** instead of the end-of-life 1.23.
- The updater checks every redirect against the GitHub host allowlist.
- `/logsearch` refuses names that Docker would read as options.
- The process manager refuses to signal PID 1 and the bot itself.
- Credentials are masked in logs, before any truncation, when they are shown in
  chat or sent to Gemini.

### Fixed
- **Reboot loop during long network outages.** The once-per-outage guard was
  lost by the reboot itself. It is now persisted.
- **Thresholds of secondary disks could not be edited**: their buttons never
  matched a disk. A prefix match could also write to the wrong one.
- **Settings could not be saved in Docker.** A bind-mounted `config.json`
  cannot be replaced by rename; it is now rewritten in place.
- **State was lost when the container was recreated**: Compose mounts `./var`.
- **Refresh turned a message into raw markup** when nothing had changed.
- **Reports could be sent twice** when the scheduler woke just before the slot,
  and the interval was off by one day across a DST change.
- **The update confirmation was never sent**, or claimed an update that had
  not happened.
- Long messages are split by Telegram's real limit and keep code blocks intact.
- Container AI analysis sent a broken prompt; release notes longer than a
  message could not be shown; `/backup` ignored `NASBOT_CONFIG`.
- `/config` showed the schedule of the file instead of the active one.
- "Restart Docker" works from the container image.
- A panic no longer stops a watchdog, the statistics or the alerts for good.
- A failed reboot or shutdown command is reported instead of ignored.
- `NaN` is no longer a valid threshold; temperature accepts up to 120 °C.

### Changed
- **Gemini models:** `gemini-3.5-flash-lite`, `gemini-3.8-flash`,
  `gemini-4-hydrogen`, then `gemini-flash-latest`. Answers split in parts are
  joined, reasoning is hidden, blocked or truncated answers say why, and a
  rejected key stops the chain at once.
- **Translations:** every screen, alert and report event is localized in all six
  languages; wrong, swapped and mixed-language strings corrected.
- **Interface:** no doubled button icons, clearer thresholds and settings
  layout, localized uptimes, complete `/help`.
- GitHub Actions and Go modules updated within the supported Go range.

### Added
- `gemini_models` overrides the model list.
- Quiet hours and the prune hour can be edited from `/settings`.
- Report and Settings buttons on the dashboard, and more commands in the menu.

## v1.8.1 - 2026-10-19

### Fixed
- **Report scheduler busy-loop.** Inside the 5-minute grace window the
  scheduler compared the slot with a fresh `time.Now()`, treated it as moved
  and looped without sleeping, logging thousands of lines per second. On a
  real NAS this grew `nasbot.log` to 41 GB and caused ~4 TB of disk I/O.
- **CPU temperature events during quiet hours.** No alert is sent in quiet
  hours, so the alert cooldown never started and every 10 s check added a
  "CPU temp high" event, flushing the whole 100-event history out of the daily
  report. Events now have their own 30-minute cooldown.
- **Resource and container events flooded the report history the same way.**
  The monitor loop recorded every CPU, RAM, swap, SSD, disk and SMART alert on
  every 30 s check, and a stopped critical container added an event per check
  during quiet hours. Each condition now records at most one event every
  30 minutes per level.
- **`/ask` and `/logs` hid the real error** behind "no logs available"; it is
  now logged.

### Changed
- **Go 1.23 is the minimum.** `go.mod` declares 1.23.0 (1.22 is end of life),
  releases are built with Go 1.23.x, the CI matrix is 1.23.x / 1.27.x and the
  `main` ruleset requires those checks. `golang.org/x/sys` is updated.
- **`docker-compose.yml` tracks the `1.8` minor series** instead of `:latest`,
  so `docker compose pull` takes patch releases but never a new minor on its own.

### Added
- **`docker-compose.hardened.yml` (experimental).** Replaces `privileged: true`
  with an explicit capability list, `no-new-privileges` and a block-device
  cgroup rule. Not validated on real hardware: try it on a test run first and
  fall back to `docker-compose.yml` if SMART, process or reboot features come
  back empty. See `docs/SECURITY.md`.

### Internal
- The legacy `cfg` / `cfgMu` configuration mirror is replaced by an atomic
  bootstrap pointer; test-only helpers (`parseSemverTag`, `sendScheduledReport`)
  are removed.

## v1.8.0 - 2026-10-17

### Added
- **Severity marks on the dashboard.** `/status` flags CPU, RAM and disk lines
  with 🟡 / 🔴 once they cross their configured warning / critical thresholds;
  healthy lines stay clean.
- **AdGuard Home support** for the AdBlock pause/resume buttons
  (`adblock.type: "adguard"`, token as `user:password`).

### Changed
- **`/cmd` allowlist refuses shells and interpreters** (`sh`, `bash`, `env`,
  `python*`, `sudo`, `ssh`, ...); `find`, `docker` and similar log a warning.
- **Updater downloads only over HTTPS from GitHub hosts** and validates
  `NASBOT_GITHUB_REPO`.
- **Pending confirmations expire after 3 minutes**; messages are accepted only
  when both sender and chat match `allowed_user_id`.
- `config.go` and `translations.go` are split into topical files (no behavior
  change).

### Fixed
- OOM-loop reboot now goes through the shared power path (event recorded,
  state saved, `nsenter` fallback in containers).
- A dead NFS/CIFS mount no longer freezes statistics collection (3 s `statfs`
  deadline); the deep scan stops on shutdown and stays on one filesystem.
- A corrupt `config.json` no longer overwrites a good `config.json.bak`.
- Report retries resume after the last delivered chunk instead of resending.
- `/top` shows current CPU usage instead of the lifetime average.
- Healthchecks pinger applies `period_seconds` changes without a restart.

## v1.7.3 - 2026-10-09

### Fixed
- **SMART readings in Docker.** Disk checks ran `sudo -n smartctl`, but the
  image ships no `sudo` — and the container runs as root anyway, so every disk
  reported UNKNOWN. `smartctl` now runs directly when uid is 0 and keeps the
  `sudo -n` escalation otherwise.
- **`/top` in Docker.** The image had no `procps`, whose `ps --sort` the BusyBox
  `ps` cannot do, so every process view failed with exit status 1. `procps` is
  installed, and the lookup falls back to the host `ps` through the `/hostfs`
  bind mount and then to unfiltered native enumeration.

### Changed
- **`docker-compose.yml` documents two outage lessons:** never mount a host
  binary over `/app/nasbot` (glibc vs musl kills the container in a restart
  loop), and `paths.ssd` must use the `/hostfs`-prefixed host path — there is
  no `/host` in this setup.

## v1.7.2 - 2026-10-09

### Fixed
- **Scheduled reports survive non-UTF-8 bytes.** Report text embeds kernel logs,
  filenames and container output, which can carry stray bytes (latin-1, binary
  garbage). They reached Telegram verbatim and the whole report was rejected.
  Messages are normalized once before splitting, so every chunk is valid UTF-8.
- **RAID alerts are capped.** One `/proc/mdstat` header line can match an
  unbounded number of failed devices, building an alert longer than the
  4096-character Bot API limit — rejected exactly when it matters. Issues are
  capped at 25 with a `+N more` tail.

### Added
- **Fuzz coverage for the parsers.** Twelve Go fuzz targets (docker JSON/stats,
  mdstat, semver, checksum manifest, callback data, Telegram splitter) with
  structural invariants, plus a scheduler clock-skew test. Crasher inputs are
  kept as regression seeds.

## v1.7.1 - 2026-10-09

### Fixed
- **Scheduled reports no longer fire every 10 minutes.** The scheduler woke up on
  the 10-minute settings-poll ceiling (or a settings change) and treated every
  wake-up as an expired timer, so an unchanged schedule still produced a report
  (plus a Gemini call) per wake-up. A wake-up now sends a report only when the
  scheduled slot actually arrived (30s jitter tolerance); early wake-ups just
  recompute the schedule.
- **Report retries now sleep the full backoff.** The retry path used the same
  wakeable sleep, so backoffs longer than 10 minutes fired early. They use a
  plain sleep instead, preserving the 5-minute to 6-hour exponential schedule.

### Added
- **Lockdown regression tests for `/configset`.** Thirteen bypass spellings of the
  locked keys (`bot_token`, `allowed_user_id`, `update.auto_apply`,
  `shell_command`, including case variants and nested maps) are all refused and
  leave the config file untouched.

## v1.7.0 - 2026-10-07

### Security
- **Config file permissions are now enforced.** `config.json` must be mode `0600`:
  loading fails with `permissions 0644 expose bot_token to other users, want 0600`
  instead of starting with a world-readable token, and an existing file is tightened
  with a warning in the log. Every install procedure in the documentation
  (`README.md`, `docs/RUNTIME.md`, `docs/CONTRIBUTING.md`) now says `chmod 600`, and
  `./start_bot.sh config init` creates the file with the right mode.
- **Centralized secret redaction** in `pkg/model/secrets.go`. Transport errors embed the
  full request URL (`.../bot<TOKEN>/getMe`), so every logged Telegram error used to carry
  the bot token; one sanitizer now masks credentials wherever errors are formatted,
  instead of one copy per package.
- **`/configset` can no longer write credentials.** `bot_token`, `allowed_user_id` and
  `update.auto_apply` are refused (and reported back as refused), so a stolen chat
  cannot turn itself into full control or into unattended remote code execution.
- **`scripts/secret_scan.sh` rewritten around two tiers.** High-confidence credential
  shapes are scanned with no exclusions, anywhere; credential-shaped config keys skip
  `*_test.go` and ignore documented placeholders. `--staged` (the default) scans the git
  index, `--repo` scans tracked files.
- **`scripts/setup_hooks.sh` activates the hooks it writes** with
  `git config core.hooksPath .githooks`. Before this, the hook files were written and
  never run.

### Changed
- **`pkg/config` deleted.** It was a fork of the configuration code that nothing imported,
  with its own diverging copy of the sanitization.
- **The filesystem watchdog runs inside the bot.** It is a lane of the watchdog manager
  (`internal/app/monitors_manager.go`), not a second binary built with the `fswatchdog`
  build tag — that entry point, which no pipeline ever compiled, is gone. Its alerts
  arrive on the normal Telegram session.
- **`scripts/ci_guard.sh` treats a malformed `NASBOT_MIN_COVERAGE` as a failure**, never
  as a disabled gate, and computes per-package statement coverage from the profile.
- **Documentation rewritten against the code.** Removed the `/wol` command (removed from
  the bot in `v0.12.1`), documented `--target` instead of the positional argument that
  never worked, listed the real bundle contents, documented the two conflicting
  `update.auto_apply` defaults, added `chmod 600` everywhere, documented the container
  attack surface, and rewrote `MODULAR_CONFIG_GUIDE.md` against the keys the scripts
  actually read (35 of the 45 keys in `nasbot.config.template` were dead and are gone)
  plus the real `--config` precedence.

### Added
- **`/cmd` is off by default and allowlisted.** It used to run `sh -c` with whatever the
  authorized user typed, which turns a leaked bot token into a root shell on the NAS: the
  bot runs as root inside a privileged container with the Docker socket mounted. It now
  runs only the binaries named in `shell_command.allowed_binaries`, never through a shell,
  and answers with a refusal unless the section is enabled in `config.json`
  (`shell_command.enabled`, plus the list). `/configset` cannot turn it on from a chat.
  **To keep the old behaviour**, set `"shell_command": {"enabled": true,
  "allowed_binaries": ["ls", "df", ...]}` and restart.
- **The weekly Docker prune asks first.** `docker system prune -a -f` is irreversible —
  an image no container refers to cannot be pulled again without network access, so a
  rollback image is lost — and it was the only destructive action without confirmation,
  while `container kill` and `reboot` both had one. The prune now shows an inventory
  (`docker system df -v`: unused images, stopped containers, dangling networks), the
  count and names per category, the irreversibility warning, and only runs after an
  explicit confirmation. It **refuses to run at all** when the inventory cannot be
  produced. Confirmation is single-use and does not survive a restart, so a stale keyboard
  cannot execute anything.
- **`/diskinfo`** for on-demand disk usage with the last check and last deep scan times.

### Fixed
- **Half of the inline keyboard buttons did nothing.** Callback routing matched prefixes by
  ranging over a Go map, so the order was random, and a catch-all prefix of `""` matched
  everything: about half the time it won and the button did nothing, silently, for the
  health, AdBlock, container and process callbacks. Longest-prefix matching now runs
  first, and the catch-all only when nothing else matches.
- **A configuration reload could kill the process.** `loadConfig` decoded `config.json`
  into the live config struct while half a dozen goroutines read it. `encoding/json` reuses
  a non-nil map and writes into it, so a `/config` while the bot was running could trigger
  `fatal error: concurrent map iteration and map write`, which no `recover()` can catch.
  The published config is now an immutable snapshot swapped atomically.
- **A failed report send looped.** The scheduler did not record the attempt, so a report
  that Telegram rejected for length restarted immediately and called Gemini in a tight
  loop. Bounded retries with backoff, and the report is split to the message limit.
- **The updater installed unverified binaries.** A downloaded release asset was renamed
  over the running executable with no integrity check, and a truncated download was
  installed as if it had succeeded, because `io.Copy` with a `LimitReader` reports no
  error at the limit. The release now verifies the asset against `SHA256SUMS.txt` before
  installing, refuses an oversized or short download, and propagates a failed rename
  instead of exiting as if it had succeeded.
- **The Gemini API key was sent in the URL.** Transport errors report the full URL, and
  those errors reached both the log and Telegram, so the key was written to
  `var/nasbot.log` and sent in chat. It now travels in a header, and errors are sanitized.
- **`/cmd` children survived.** The runner killed only `sh`, so `sh -c 'sleep 300 &'` left
  an orphan behind. It now kills the whole process group.
- **The forced reboot could loop.** The healthcheck watchdog rebooted unconditionally after
  six minutes of an unreachable pinger, with no configuration and no quiet hours. It is now
  configurable (`healthchecks.force_reboot_on_prolonged_down`, `force_reboot_after_minutes`,
  default 15 minutes), announces itself even during quiet hours, and fires **at most once
  per downtime episode** with a minimum interval, so a network outage cannot reboot the NAS
  every fifteen minutes.
- **RAID and hung-task detection could not fire.** The RAID parser skipped the second line
  of `/proc/mdstat`, the one that carries `[U_]` and `(F)`, so a degraded or failed array
  was silent. The hung-task keyword was a regex used with `strings.Contains`.
- **Alerts were lost.** Cooldowns advanced before the quiet-hours check, so an alert
  suppressed at night was never delivered; disk alerts ignored the cooldown entirely.
- **Telegram edits could fail twice.** `editMessage` did not respect the 4096 character
  limit and its fallback retried with the same markup, so a long message failed and then
  failed again.
- **`build_release.sh` leaked the build machine.** Binaries carried 61 absolute paths,
  including the build user's home directory: different hashes on different machines, and
  the published artifact disclosed who built it. Fixed with `-trimpath` and `-s -w`.
- **Both GitHub rulesets were unsatisfiable.** `main` required a check named
  `CodeQL Analysis (go)` that no workflow produces, so no pull request could ever be
  merged, and required signed commits while none are signed. A tag ruleset blocked the
  creation of `v*` tags for everyone, which would have made every release impossible.
- **The release pipeline had not run since 2026-09-01.** `permissions:` written inside a
  step is not valid: GitHub rejects the whole file, creates no job, and reports a failed
  run on every push with `This run likely failed because of a workflow file issue`. YAML
  parsers accept it happily, so every other check stayed green while the pipeline was
  dead. The single job is now four, each carrying its own job-level permissions — the same
  least-privilege result, at the granularity GitHub supports. The tag check also runs
  before the checkout, so a bad tag is refused with an explicit message instead of dying
  in the ref resolver. `scripts/check_workflows.sh` is wired into the gate so a file GitHub
  would refuse cannot pass silently again: unparseable YAML, duplicate keys and permissions
  on a step, each tested in both directions.

### Changed
- **`update.auto_apply` defaults to `false`** in both the code and `config.example.json`,
  which disagreed. A bot that replaces its own binary over the network is the largest
  supply-chain surface here, and it is now opt-in.
- **`scripts/ci_guard.sh` gained a coverage gate** (`NASBOT_MIN_COVERAGE`, default 36)
  and runs `shellcheck_all.sh` in the local gate, not only in CI.

### Validation
- Quality gate passing (`scripts/ci_guard.sh`).
- Tests passing under the race detector with the deadlock tag.
- Statement coverage **36.2%** (`nasbot` and `internal/cmdexec` 100%, `pkg/model` 99.1%,
  `internal/format` 97.5%, `pkg/commands` 53.2%, `internal/app` 28.4%). The gate holds
  this floor so it cannot slip; the goal is to raise it, package by package.
- Documentation gate passing (`scripts/quality_check.sh`).
- Not verified here: a real NAS, real Telegram delivery, and ARM64 hardware.

## v1.6.2 - 2026-09-01

### Added
- **100% translation coverage.** Every key present in the English map exists in all 6
  languages (`it`, `en`, `es`, `de`, `zh`, `uk`), pinned by
  `translations_coverage_test.go` and `translations_deep_test.go`.
- **Hardened Telegram Markdown fallback:** `safeSend` retries with plain text when the
  API rejects a parse-mode message, instead of dropping the notification.

### Changed
- Documentation streamlined and the runtime deployment guide consolidated into
  `docs/RUNTIME.md`.

## v1.6.1 - 2026-08-24

### Changed
- README rewritten as a compact overview, with the deployment instructions moved to
  `docs/RUNTIME.md`.
- `scripts/package_runtime.sh` cleans its output directory before building, so a second
  packaging run with another architecture can no longer leave the previous binary in
  the bundle.

## v1.6.0 - 2026-08-24

### Added
- **Disk & Mount Point Watchdog:** real-time disk mount monitoring
  (`internal/app/monitor_disks.go`) detecting added, removed and unmounted disks, and
  I/O access errors.
- **Docker Ghost Mount Detection:** detects disk reconnections and device node changes
  (e.g. `sda1` -> `sdb1`) and warns when running containers (Plex, Bazarr, FileBrowser)
  still hold stale mount references.
- **Container Impact Inspection:** identifies the containers mapping an affected mount
  point and offers Telegram buttons to restart them.
- **Virtual filesystem types** and exact mount matching in `getContainersUsingMount`,
  plus a configured-path I/O fallback.

### Changed
- **`/status` UI/UX refactoring:** clean section layout, consistent storage formatting,
  safe Markdown escaping, no stray newlines.
- **Translations:** new disk-monitoring keys in all 6 languages.

## v1.5.0 - 2026-08-14

### Added
- **Report scheduling by weekdays** and a deep configuration merge, replacing the
  per-report period field.
- **Docker Readiness:** provided `Dockerfile` (Alpine-based) and `docker-compose.yml` for
  containerized deployments.
- **Testing:** comprehensive test coverage with 30+ new unit and integration tests across
  application logic, commands, configurations, and utilities.
- **S.M.A.R.T. Monitoring:** HDD SMART monitoring refactored to use a thread-safe
  `SmartCache` in `MonitorState`, optimizing system calls.
- **CI/CD:** `govulncheck` and `deadlock-race-gate.yml` in the pipeline.
- **Configuration:** structure updated to support a robust `SecondaryDisks` mapping.

### Validation
- Quality gate passing (`scripts/ci_guard.sh`).
- Tests passing (`go test ./... -v`).
- Docker deployment verified.

## v0.1.1 - 2026-02-14

### Added
- Hardened CI quality gate script (`scripts/ci_guard.sh`) used by CI and release workflows.
- Versioned GitHub ruleset templates for branch/tag protections under `.github/rulesets/`.
- Ruleset automation script (`scripts/apply_github_rulesets.sh`) with create/update and dry-run modes.
- CODEOWNERS baseline for repository and security-critical paths.
- Operational rollout guide for rulesets (`docs/governance/GITHUB_RULESET_SETUP.md`).

### Changed
- CI workflow now uses a unified quality gate with timeout guards.
- Release workflow validates the semantic tag before publishing assets. The changelog
  presence check added around this release was **removed again in `v0.2.1`** and is
  enforced once more today: `scripts/ci_guard.sh release <tag>` requires both a valid
  semver tag and a matching `## <tag>` section in `docs/CHANGELOG.md`.
- Security policy and branch protection docs now include automation and enforcement guidance.

### Validation
- Quality gate passing (`scripts/ci_guard.sh`).
- Tests passing (`go test ./...`).
- Build passing (`go build ./...`).
- Release binaries built successfully (`./scripts/build_release.sh`).

## v0.1.0 - 2026-02-14

### Added
- Network watchdog forced reboot on prolonged downtime (configurable threshold in minutes).
- Manual forced reboot command/button without interactive confirmation.
- Extended language support: English, Italian, Spanish, German, Chinese, Ukrainian.
- Automatic translation key coverage sync from English fallback.
- Legacy config auto-heal/merge for missing fields using default templates.
- New tests for system commands, network watchdog, language callbacks, config defaults, translation coverage.

### Changed
- Refactored callback/settings handlers into focused modules.
- Split monitor management into dedicated files (`manager`, `runtime`, `raid`, `stress`).
- Split reports into runtime/schedule/AI focused modules.
- Centralized translation runtime helpers in dedicated module.
- Hardened config sanitization and defaults for new watchdog settings.

### Validation
- Test suite passing (`go test ./...`).
- Build passing (`go build ./...`).
- Release binaries built successfully (`./scripts/build_release.sh`).
