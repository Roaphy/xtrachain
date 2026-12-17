# Project History & Roadmap

## Project Overview

xtrachain is a backup chain manager for Percona XtraBackup and MariaDB Backup on RHEL 8/9, Debian 12+ and Ubuntu 22.04+. It manages one full backup plus any number of incremental backups, with a built-in scheduler, a local web UI and a CLI. Since v0.4.0 it is a single static Go binary for x86_64 Linux with no language runtime, no Node.js and no build step at run time.

- **Current version:** v0.4.1 (released 2026-12-17)
- **Current status:** Active; production-ready for single-host MySQL/Percona Server and MariaDB deployments. Cross-host restore is not built yet.
- **Repository:** [Roaphy/xtrachain](https://github.com/Roaphy/xtrachain)
- **History at a glance:** 188 commits from the initial commit `687ae72` (2026-12-05) to `b06c30a` (2026-12-17); 10 releases from v0.1.0 to v0.4.1; 5 merged pull requests (#3–#7); 2 closed Dependabot pull requests (#1–#2).
- **Documentation:** [README.md](README.md), [CHANGELOG.md](CHANGELOG.md), [SECURITY.md](SECURITY.md), and the [GitHub project board](https://github.com/orgs/Roaphy/projects/2).

### Repository state and remaining work

- No open issues and no open pull requests.
- No `TODO`, `FIXME`, `XXX` or `HACK` comments in the codebase.
- The only remote branch is `main`; there are no unfinished remote feature branches.
- Local-only stale branches exist in some clones (`backup-before-port-8765`, `docs/0.4.1-one-line-notes`, `docs/rewrite-readme-security`, `rel/0.1.0`–`rel/0.2.3`); they are not on `origin` and do not block work.
- The remaining work below is a forward-looking roadmap based on known limits and operational gaps, not a list of open issues.

## Phase-by-Phase Breakdown

### Phase 1 — Core Backup Engine & MVP

- **Release Tag / Version & Date:** v0.1.0 — 2026-12-05
- **Key Objectives & Delivered Features:** Delivered the first working backup manager: full and incremental backups with chain tracking, a built-in scheduler (incremental every 15 minutes and a fresh full every N days), validation on a staged copy, restore by backup name or point in time, retention by chain count and age, an encrypted MySQL password, and a local web UI, JSON API and CLI.
- **Notable Technical Changes:** Initial implementation in core Perl only (no CPAN, no Node.js, no build step). Added LSN/log-position checks before restore, AES-256-CBC/PBKDF2 (200k rounds) password encryption with a 0600 key file and short-lived 0600 option file, and whole-chain retention rules. Known limits at release: beta, one host, no UI login, and no cross-host restore.
- **Status:** Completed

### Phase 2 — Access Control, Restore Safety & Packaging

- **Release Tag / Version & Date:** v0.2.0 — 2026-12-05
- **Key Objectives & Delivered Features:** Added authentication on the panel and every API route, bounded restore targets, paginated backup listing, a version footer, EL9 RPM packaging, restart-after-restore support, and request hardening. Fixed failed full backups so they never head a chain.
- **Notable Technical Changes:** HTTP Basic authentication with a token stored or generated at mode 0600; restore targets limited to allowed roots; Host/Origin checks, request size limits, per-connection timeouts, security headers and private file modes; RPM with wrapper, hardened systemd unit, config marked as a config file and explicit dependencies; restart command, datadir owner and chain reset after restore.
- **Status:** Completed

### Phase 3 — Service Account, Sign-in & Configurable Paths

- **Release Tag / Version & Date:** v0.2.1, v0.2.2 and v0.2.3 — 2026-12-06
- **Key Objectives & Delivered Features:** Moved the service to a dedicated `xtrachain` account, replaced the old command names with one `xtrachain` command, added a stored UI password and sign-in page with sessions, per-backup logs and job notices, configurable datadir/owner/socket settings, and a packaged restore helper.
- **Notable Technical Changes:** `xtrachain` user in the `mysql` group with a limited sudoers rule; PBKDF2-SHA256 password file at mode 0600, HttpOnly session cookie, sign-out, password policy and forced first change; per-backup downloadable logs and single active job log; datadir, owner and socket moved into config with socket detection; packaged datadir-swap helper and sudoers merge on upgrade; validation now checks that the datadir can be replaced.
- **Status:** Completed

### Phase 4 — Unified Brand, Encryption & Compression

- **Release Tag / Version & Date:** v0.3.0 — 2026-12-06
- **Key Objectives & Delivered Features:** Unified the product under the single `xtrachain` name, added AES encryption and per-backup compression, exposed how each backup is stored, added an EL8 RPM, documented the required grants, and added a pre-backup datadir read check.
- **Notable Technical Changes:** Renamed command, modules, state directory, config, environment and cookie from `xbm` to `xtrachain`; AES128/192/256 encryption using XtraBackup's key file with cipher and key recorded per backup; zstd/lz4 compression per backup; Stored column in the UI; validate fixed for compressed and encrypted full backups; EL8 RPM alongside EL9; README grants split by server; datadir read check with ownership fix command.
- **Status:** Completed

### Phase 5 — State Portability, Deletion & Debian Packaging

- **Release Tag / Version & Date:** v0.3.1 — 2026-12-07
- **Key Objectives & Delivered Features:** Added single-backup deletion, made state and staging follow the backup root, improved config validation and first-use guards, set retention defaults, and shipped a Debian/Ubuntu package.
- **Notable Technical Changes:** Delete refused for a full backup with dependent increments; state directory migration on upgrade and login preservation across config saves; path cleaning and socket hint behavior; retention defaults of 7 full chains and 30 days (0 refused); `.deb` built with `dpkg-deb` or `ar`/`tar` fallback; polling recovery; clearer job statuses and MySQL password requirement before the first job.
- **Status:** Completed

### Phase 6 — Security, Integrity & Reliability Hardening

- **Release Tag / Version & Date:** v0.3.2 — 2026-12-13
- **Key Objectives & Delivered Features:** Hardened the web UI and sessions, added persistent login lockouts and token hashing, added backup integrity checks and key rotation, made restores safer with rollback and single-job locking, and added the Activity page, duration column, CHANGELOG and SECURITY.md.
- **Notable Technical Changes:** POST sign-out, session-protected panel assets, Secure cookie behind a TLS proxy, CSP without inline code, Permissions-Policy/HSTS, stricter password policy and 30-minute idle timeout; persistent lockouts with per-address and global limits; SHA-256 token hashes; per-backup SHA-256 hashes verified on validate/restore; key IDs and `xtrachain rotate-key`; restore rollback on failed copy; one backup/restore at a time; free-space check; failed non-continuing incrementals; atomic state writes; Activity page, CLI validate, replica setting and duration column; upgrade stops the old service before replacing files.
- **Status:** Completed

### Phase 7 — Go Rewrite & Static Distribution

- **Release Tag / Version & Date:** v0.4.0 — 2026-12-16
- **Key Objectives & Delivered Features:** Completed a full rewrite from Perl to Go while keeping the existing commands, web UI, config file and upgrade path. Shipped one static x86_64 Linux binary and matching packages.
- **Notable Technical Changes:** Go implementation replaces the Perl program; same package name so upgrades keep config, keys, UI password and backups; static binary for x86_64 Linux; EL8/EL9 RPMs and amd64 `.deb`; Go test suite and CI foundation with the shell mock for xtrabackup retained.
- **Status:** Completed

### Phase 8 — MariaDB Support, Security Automation & Release Pipeline

- **Release Tag / Version & Date:** v0.4.1 — 2026-12-17
- **Key Objectives & Delivered Features:** Added MariaDB support with automatic backup-tool detection, MariaDB compression and encryption, server default detection, Go tests and fuzzing, a release workflow with build attestations, repository security controls, scan hardening, legacy Perl removal, and a README/SECURITY rewrite.
- **Notable Technical Changes:** Reads `mariadb_backup_checkpoints`, accepts `full-backuped`, and prepares/validates/restores with `mariadb-backup`; `xtrabackup_bin: "auto"` detects the tool from the datadir; MariaDB uses QuickLZ compression and xtrachain AES-CTR/HMAC-SHA256 encryption; datadir, socket and owner defaults detected from the running server; `FuzzCleanPath` and CI formatting/vet/test/build; `v*` release workflow builds binary, `.tar.gz`, checksums, EL8/EL9 RPMs and `.deb` with SLSA provenance via `actions/attest`; Dependabot, secret scanning with push protection, private vulnerability reporting, CodeQL, Code Quality, OSV-Scanner, OpenSSF Scorecard, pinned actions, read-only workflow tokens and a `main` ruleset requiring tests, CodeQL and OSV; path/command hardening and keyed HMAC login cache; legacy Perl code, tests, packaging, benchmark and Perl RPM workflow removed; README and SECURITY.md rewritten. Merged PRs #3–#7.
- **Status:** Completed

## Upcoming Phases (Remaining Work)

### Phase 9 — Production Readiness & Observability

- **Target Release / Version & Date:** v0.5.0 — planned (date to be set)
- **Key Objectives & Delivered Features:** Define production readiness criteria and SLOs, verify real database and package lifecycles in CI, and add observability and alerting for backup health.
- **Notable Technical Changes:** CI matrix running backup/validate/restore against real MySQL/Percona Server and MariaDB instances; RPM and `.deb` install/upgrade smoke tests on clean EL8/EL9/Debian/Ubuntu images; structured job logs, health/readiness endpoint, backup-age and failure metrics, and optional failure notifications.
- **Status:** In Progress (planning)

### Phase 10 — Cross-Host Restore & Scale

- **Target Release / Version & Date:** v0.6.0 — planned (date to be set)
- **Key Objectives & Delivered Features:** Deliver cross-host restore, remote/object storage targets, multi-instance management and role-based access with an audit trail.
- **Notable Technical Changes:** Cross-host restore with explicit target checks and rollback; optional S3-compatible or remote backup targets with retention and integrity checks; per-instance configs, schedules and dashboards; read-only/operator/admin roles and audit logging for backup, restore, delete and config changes.
- **Status:** Planned

### Phase 11 — Ecosystem & Long-Term Maintenance

- **Target Release / Version & Date:** v0.7.0 — planned (date to be set); maintenance ongoing
- **Key Objectives & Delivered Features:** Broaden platform support, document compatibility guarantees and operator runbooks, and establish a sustainable contribution and security maintenance cadence.
- **Notable Technical Changes:** Debian 13/Ubuntu 24.04+ and ARM64 packages; CLI/API/config compatibility and deprecation policy; disaster-recovery and upgrade runbooks plus architecture overview; `CONTRIBUTING.md` and issue/PR templates; ongoing Go module, GitHub Actions and security-scan maintenance.
- **Status:** Planned
