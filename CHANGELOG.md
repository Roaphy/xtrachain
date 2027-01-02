# Changelog

What changed in each release, newest first. Every section is also the text of
that GitHub release, with the packages attached there. Older releases are on the
[releases page](https://github.com/Roaphy/xtrachain/releases).

## 0.4.3 — 2027-01-02

### Changed

- **Roaphy branding.** New logo, favicon, theme colors, and README header layout, plus a live demo video in the README ([#134](https://github.com/Roaphy/xtrachain/pull/134), [#135](https://github.com/Roaphy/xtrachain/pull/135), [#136](https://github.com/Roaphy/xtrachain/pull/136), [#141](https://github.com/Roaphy/xtrachain/pull/141)).
- **Release workflow.** Tag releases now use the Roaphy release notes standard and the shared breaking-change guard ([#142](https://github.com/Roaphy/xtrachain/pull/142), [#143](https://github.com/Roaphy/xtrachain/pull/143), [#144](https://github.com/Roaphy/xtrachain/pull/144), [#145](https://github.com/Roaphy/xtrachain/pull/145)).
- **Copyright year.** Updated copyright notices to 2027.

### Fixed

- **Scheduler recovery.** After three failed incremental backups in a row, the scheduler runs a full backup. Fixed job history tracking by job ID so the 40-entry history cap no longer stops schedule updates ([#140](https://github.com/Roaphy/xtrachain/pull/140)).
- **Retention confirmation.** Saving stricter retention settings asks for confirmation and starts a prune job with the new limits. If the prune job cannot start, the config stays saved and the popup reports that the next scheduled backup applies retention ([#139](https://github.com/Roaphy/xtrachain/pull/139)).
- **Job log.** The job log always shows the running job or the latest finished job with its status, and no longer stays pinned to an older manual job ([#138](https://github.com/Roaphy/xtrachain/pull/138)).

## 0.4.2 — 2026-12-29

### Added

- **Node health gate.** Backups and restores stop on an unhealthy server, high replication lag, non-primary Galera nodes, or low disk space; `--break-glass` overrides it ([#108](https://github.com/Roaphy/xtrachain/pull/108)).

### Changed

- **Backup preflight checks.** Backups and config saves block `parallel` above the CPU count and warn on high compression threads or a small redo log ([#9](https://github.com/Roaphy/xtrachain/pull/9), [#12](https://github.com/Roaphy/xtrachain/pull/12), [#14](https://github.com/Roaphy/xtrachain/pull/14)).
- **Stricter CI lint checks.** Synced the org lint config with uncapped linter reporting and updated workflow pins ([#127](https://github.com/Roaphy/xtrachain/pull/127), [#129](https://github.com/Roaphy/xtrachain/pull/129)).

### Security

- **RSA-4096 password encryption.** Stored MySQL passwords now use RSA-4096 OAEP with SHA-256 while keeping old AES-256 values readable ([#130](https://github.com/Roaphy/xtrachain/pull/130)).
- **Config path hardening.** Pinned the password key path, blocked `..` path traversal in config saves, and reloaded saved config from disk ([#132](https://github.com/Roaphy/xtrachain/pull/132)).

### Fixed

- **Chain verify safety.** `verify` and incremental preflight now reject chains with mixed tools, mixed checkpoint formats, or backwards LSNs ([#131](https://github.com/Roaphy/xtrachain/pull/131)).
- **Scheduled retention.** Scheduled backups now run retention after they finish ([#128](https://github.com/Roaphy/xtrachain/pull/128)).
- **Failed backup duration.** Failed backups now record their start time, finish time, and duration ([#10](https://github.com/Roaphy/xtrachain/pull/10)).

## 0.4.1 — 2026-12-16

### Added

- **MariaDB support.** Added `mariadb-backup` support, QuickLZ compression, AES-CTR/HMAC encryption, and automatic tool detection (`xtrabackup_bin: "auto"`).
- **Release workflow and packages.** Tag pushes build and attest the Linux binary, archive, checksums, EL8/EL9 RPMs, and `.deb` package ([#6](https://github.com/Roaphy/xtrachain/pull/6)).
- **CodeQL and fuzz tests.** Added CodeQL scanning and `FuzzCleanPath` fuzz coverage ([#3](https://github.com/Roaphy/xtrachain/pull/3)).

### Security

- **Code hardening.** Rejected unsafe executable names, normalized configured paths, added keyed HMAC for the login cache, and blocked invalid UI ports.
- **Datadir permission check.** Pre-backup checks now reject datadirs without search permission.

### Changed

- **Server defaults.** Datadir, socket, and owner are now detected from the running server when unset.
- **Documentation.** Rewrote the README and security policy ([#5](https://github.com/Roaphy/xtrachain/pull/5)).

### Removed

- **Legacy Perl code.** Removed the old Perl program, tests, benchmarks, and Perl packaging ([#4](https://github.com/Roaphy/xtrachain/pull/4)).

## 0.4.0 — 2026-12-16

Complete rewrite of xtrachain from Perl to Go.

- **Same interface.** Keeps all commands, web UI, config format, and package name from 0.3.2.
- **Single binary.** Ships one static Linux amd64 binary with EL8/EL9 RPMs and an amd64 `.deb`.

## 0.3.2 — 2026-12-13

### Security

- **Stricter UI auth.** Sign-out requires `POST`, panel assets require a session, and idle sessions expire after 30 minutes.
- **Harder passwords and lockouts.** Passwords require 12+ mixed characters, lockouts persist across restarts, and lockout responses use `Retry-After`.
- **Tokens and headers.** Stored auth tokens use SHA-256 hashes, inline CSS/JS is removed under strict CSP, and cookies set `Secure` over HTTPS.
- **Backup key rotation.** `xtrachain rotate-key` rotates encryption keys while keeping old keys for older backups.

### Reliability

- **SHA-256 integrity checks.** Backups and restores verify file hashes and fail if files change or go missing.
- **Safe restore rollback.** A failed restore restores the previous datadir automatically.
- **Job guards.** Only one backup or restore runs at a time, free space is checked before backup, and broken increments are marked failed.

### Added

- **Activity log and CLI `validate`.** Added the Activity page, duration column, `validate` command, replica option, `CHANGELOG.md`, and `SECURITY.md`.

### Fixed

- **Upgrade and permission fixes.** Upgrades stop the old service first, and backups check datadir read/search permissions before starting.

## 0.3.1 — 2026-12-07

### Added

- **Single backup delete.** Delete one backup from its row; full bases with increments are protected.
- **Debian package.** Added a `.deb` package for Debian and Ubuntu.
- **Backup root check.** Saving an unusable backup root fails immediately with the fix command.

### Changed

- **State and staging paths.** State and staging folders follow `backup_root` by default, and paths are cleaned on save.
- **Retention defaults.** Default retention is 7 full chains and 30 days; `0` is rejected.

### Fixed

- **Safe config saves.** Failed config saves keep the existing state folder and login.
- **UI status and password guard.** Running and incomplete backups show clear states, and jobs require a MySQL password first.

## 0.3.0 — 2026-12-06

### Added

- **Backup encryption.** Added AES128/192/256 encryption with automatic key creation and per-backup metadata.
- **Stored column and EL8 RPM.** Added a Stored column in the UI and an RPM package for RHEL 8.

### Changed

- **Unified `xtrachain` name.** Renamed all commands, modules, state paths, and cookies from `xbm` to `xtrachain`.
- **Compression options.** Switched compression to `zstd` or `lz4` (`quicklz` maps to `zstd`).

### Fixed

- **Validate and datadir checks.** `validate` accepts compressed or encrypted backups, and backups check datadir read permissions first.
