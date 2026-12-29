# Changelog

What changed in each release, newest first. Every section is also the text of
that GitHub release, with the packages attached there. Older releases are on the
[releases page](https://github.com/Roaphy/xtrachain/releases).

## 0.4.2 — 2026-12-29

0.4.2 adds a node health gate, backup preflight checks and RSA-4096 password encryption. It also keeps scheduled retention automatic and relicenses the project under Apache-2.0.

### Added

- **Node health gate.** A full or incremental backup and a restore refuse to start on an unsafe node: the server is offline or returns an error, a replica's IO or SQL thread is not running, replication lag is above `health.max_replication_lag_seconds` (default 300), a Galera node is a donor, desynced or not primary, or free space at the backup root or restore target is below `health.min_free_bytes` (default 1 GiB). The engine sits behind a shared runner interface: MySQL/XtraBackup first, MariaDB with its Galera signals on the same contract. An administrator can use `--break-glass` on the CLI or `"break_glass": true` in the backup and restore API calls; the reasons are still logged. The check is skipped when the `mysql`/`mariadb` client is missing or the run is a dry run.

### Changed

- **Backup preflight checks.** A backup refuses `parallel` higher than the host CPU count before xtrabackup starts, and the config form refuses to save such a value. A backup warns when compression is on and `2 × parallel` is higher than the CPU count, and when the redo log capacity is below 1 GiB or the estimated redo log write time is below 60 seconds. The redo log check reads `innodb_redo_log_capacity` on MySQL 8.0.30+ and Percona Server, or `innodb_log_file_size` on MariaDB and older MySQL, through the `mysql` or `mariadb` client; it is skipped if the client or query fails.
- **Config save warning.** Saving a configuration where compression and `parallel` use more threads than the CPU count shows a yellow warning in the UI.
- **Apache-2.0 licence.** The project moved from MIT to Apache-2.0, and the release archive, RPM and DEB packages ship the NOTICE file.

### Security

- **RSA-4096 password encryption.** The stored MySQL password (`password_enc`) now uses RSA-OAEP with SHA-256 and a 4096-bit RSA private key in `xtrachain.key` (PEM, mode `0600`). The UI shows the active scheme. Values from the earlier AES-256-CBC scheme stay readable; saving a password with an old key upgrades the key and keeps the old key as `xtrachain.key.legacy`.

### Fixed

- **Chain verify rejects mixed and backwards chains.** `verify` and the check before an incremental backup now reject a chain that mixes backup tools or checkpoint formats, or whose LSN moves backwards. The old check passed such a chain, but prepare failed on it.
- **Automatic retention after scheduled backups.** A scheduled full or incremental backup now applies `retention.full_backups` and `retention.max_age_days` when it succeeds, so old chains are removed without a manual prune.
- **Failed backups keep their duration.** Failed full and incremental backups now save their start time, finish time and duration in the backup metadata.

## 0.4.1 — 2026-12-16

0.4.1 adds MariaDB support, hardens the Go rewrite and adds repository security and release automation.

### Added

- **MariaDB support.** xtrachain reads `mariadb_backup_checkpoints`, accepts the `full-backuped` backup type, and prepares, validates and restores MariaDB chains with `mariadb-backup`.
- **Automatic tool detection.** The default `xtrabackup_bin: "auto"` finds MariaDB from the data directory, uses `mariadb-backup` on MariaDB or `xtrabackup` on MySQL, records the tool in each backup and shows it in the UI.
- **MariaDB compression and encryption.** MariaDB backups use QuickLZ compression and xtrachain AES-CTR/HMAC-SHA256 encryption because `mariadb-backup` has no AES option.
- **MariaDB install and grant steps** in the README cover `mariadb-backup`, `qpress` and the MariaDB grants with `BINLOG MONITOR`.
- **Go test and fuzz coverage.** Tests cover MariaDB tool detection and server defaults, `FuzzCleanPath` checks path cleaning, and GitHub runs formatting, `go vet`, `go test` and `go build` on pushes and pull requests.
- **Release workflow and build attestations.** A `v*` tag builds the Linux amd64 CLI binary, `.tar.gz` archive, SHA-256 checksums, EL8/EL9 x86_64 RPMs and amd64 `.deb`, attaches SLSA build provenance with `actions/attest`, and uploads them to the GitHub Release.

### Security

- **Hardening from code scans.** The command runner rejects unsafe executable names, configured paths are cleaned and normalized, the UI login cache uses a keyed HMAC, key and lock close errors are handled, and UI ports above 65535 are rejected.
- **Repository security checks.** Dependabot alerts, security updates and weekly version updates cover Go modules and GitHub Actions; secret scanning with push protection and private vulnerability reporting are on; CodeQL scans Actions, Go and JavaScript/TypeScript; Code Quality scans Go and JavaScript/TypeScript; OSV-Scanner and OpenSSF Scorecard run on the repository.
- **Branch and workflow controls.** CodeQL and OSV results upload to Code Scanning, all actions are pinned to full commit SHAs, workflow tokens use read-only defaults, and the `main` ruleset blocks deletion and force pushes, requires linear history and requires the tests, CodeQL and OSV pull-request checks with the branch up to date.
- **Safer datadir access check.** The pre-backup datadir read check rejects a directory without search permission, including for non-root accounts.

### Changed

- **Documentation.** The README and security policy were rewritten with clear sections for installation, configuration, restore, encryption, CLI, repository controls and deployment security.
- **Go-only repository.** The legacy Perl program, tests, packaging, benchmark and Perl RPM workflow are removed, and the test workflow runs Go formatting, vet, tests and build checks.
- **MariaDB backup behavior.** `zstd` and `lz4` settings map to QuickLZ on MariaDB, the backup row shows `quicklz`, and `mariadb-backup` is selected for MariaDB datadirs.
- **Database defaults.** When unset, datadir, socket and datadir owner are detected from the running server, and tests no longer depend on the host server.
- **Release packaging.** RPMs and the `.deb` build from the Go code, RPMs include the changelog in the source archive, and the release workflow builds and attests all packages.

### Fixed

- **Non-root CI tests.** The datadir search-permission test and key-rotation backup timing test now pass on a non-root GitHub runner.

### Removed

- **Legacy Perl code and tooling.** Removed `bin/xtrachain`, `lib/Xtrachain`, the Perl tests in `t/`, Perl packaging scripts and specs, `bench/` and `.github/workflows/rpm.yml`; the Go tests keep the shell mock in `t/mock/xtrabackup`, and Python was removed from the CodeQL and Code Quality setups because no Python code remains.

## 0.4.0 — 2026-12-16

0.4.0 is a complete rewrite of xtrachain from Perl to Go.

- **All existing features from 0.3.2 are kept**: the same commands, web UI and config file.
- **Written in Go, shipped as one static binary for x86_64 Linux** in place of the Perl program.
- **The same package name**, so an upgrade keeps the config, keys, UI password and backups.
- **x86_64 RPMs for RHEL 8 and 9, and an amd64 `.deb`** for Debian and Ubuntu.

## 0.3.2 — 2026-12-13

### Security

- **Signing out is a POST.** A link or an image on another page can no longer end the session.
- **The panel page and its script need a session.** The panel files answer `401` without one; only the sign-in files stay public.
- **A lockout answer no longer counts down in public.** It says "try again later" and gives the wait in a `Retry-After` header.
- **The session cookie gets `Secure` behind a TLS proxy on this host**, and every answer carries `Permissions-Policy`. HSTS follows HTTPS.
- **The backup-name check uses the same rule as delete**, so a path never reaches a job.
- **The state answer no longer gives the config path**, and the password key file is a name, not a path.
- **The web pages no longer carry inline CSS or JavaScript.** They load separate files, and the CSP allows no inline code.
- **The password rule is stricter, and a session now ends after 30 idle minutes.** A new password needs 12 characters, upper and lower case, a digit and a symbol, no three equal characters, no run like `abc` or `123`, no user name and no common word. A password change ends the other sessions, the auth cache keeps only a hash, and the server refuses a no-auth UI on a public bind.
- **A stored auth token is kept as a SHA-256 hash.** A plaintext token in an old config is hashed and removed on load.
- **Login lockouts survive a restart and resist many addresses.** Failures are saved in a file in the state directory: five from one address lock it for an hour, and thirty from any addresses in ten minutes lock every address for a minute.
- **Backup keys can be rotated without breaking old backups.** Each backup records a key id, and `xtrachain rotate-key` keeps the old key in a folder next to the key file before it writes a new one.

### Reliability

- **A backup is ready only when its files are hashed and checked.** Each backup records a SHA-256 hash of its data, and verify, validate and restore compare it with the files on disk and refuse a backup that changed or lost a file.
- **A backup that ends without checkpoints is marked failed.** A run that exits cleanly but leaves no end position, or a full backup without its system tablespace, is no longer shown as `ok`.
- **A restore is checked after the copy.** Every data file of the prepared backup must be in the data directory with the same hash; a short or broken copy fails the restore.
- **A failed restore puts the old data directory back.** If the copy fails or does not match, the data directory kept before the restore is moved back in place.
- **Only one backup or restore runs at a time.** A second one is refused with a clear message, so two jobs cannot work on the same chain.
- **A backup checks for free space before it starts.** It refuses to run when the target has less room than the data directory needs.
- **An incremental backup that does not continue its chain is marked failed.** Before, it only logged a warning and stayed `ok`.
- **Job and schedule state is written safely.** State files go to a temporary file and are renamed, so a crash cannot leave half a file, and a job record left by a dead process no longer blocks new jobs.

### Added

- **The Activity page, `validate` on the command line, the replica setting and the chain rules are in this release.**
- **A Duration column on every backup row**: the exact time a finished backup took, the time so far for one still being written, and `—` for a backup from before timings were recorded.
- **A CHANGELOG**, this file, and a `SECURITY.md`.

### Changed

- **The README shows the web UI** and says what the tool is for and what it is not: a status line, why the chain bookkeeping is worth automating, who should not use it, and how much space the staging folder needs.
- **The MariaDB grant block is gone.** Percona XtraBackup 8.0 refuses a MariaDB server, so the README promised something the binary cannot do.

### Fixed

- **An upgrade stops the old service before its files are replaced**, so the new process can bind the port instead of failing with "address already in use".
- **A backup now checks the datadir before it starts.** If the account that runs xtrabackup cannot read or search a path, the backup stops at once and names the path. A restore with a bad ACL no longer leaves a partial backup and an InnoDB error that does not name the cause.
- **The suite no longer needs a writable log folder**, which made one test fail on a non-root CI runner and turned the tests workflow red.

## 0.3.1 — 2026-12-07

### Added

- **Delete one backup from its row**, refused for a full backup that later
  increments were taken from.
- **A backup root the service account cannot use is refused on save**, with the
  `install -d` or `chown` line to run instead of a permission error from inside
  the save.
- **A `.deb` for Debian and Ubuntu**, built with `dpkg-deb` or, when that is
  missing, with `ar` and `tar`.

### Changed

- **The state directory moves with `backup_root`**, so the login and the job
  history survive a changed root; an upgrade moves an existing directory.
- **Staging and state follow `backup_root`** unless set explicitly.
- **The MySQL socket field behaves like the staging directory**: it stays empty
  while the socket is found, and only a typed value is stored.
- **Typed paths are stored cleaned** — no trailing or doubled separator.
- **Retention defaults to 7 full chains and 30 days**; 0 is refused.
- **A config that still names its log through the old name** is moved to
  `/var/log/xtrachain/xtrachain.log` on the next start.

### Fixed

- **A config save that cannot finish no longer loses the login**: copy, write,
  then remove, and a failed save puts the copy back.
- **A backup being written shows as `running`**, a half-written directory as
  `incomplete`.
- **The MySQL password is required before the first job**, in the UI and with a
  409 from the API.
- **Polling recovers from a bad answer** instead of stopping on a parse error.

## 0.3.0 — 2026-12-06

### Added

- **Encryption with xtrabackup's own support** (AES128/192/256) from a key file
  created on first use, with every backup recording the cipher it was written
  with.
- **A Stored column** showing `plain`, the compressor, or both, read from that
  backup's metadata.
- **An RPM for RHEL 8** as well as RHEL 9.

### Changed

- **One name, `xtrachain`, end to end** — command, modules, state directory and
  cookie; the old `xbm` names are no longer read.
- **Compression is chosen per backup** (`zstd`, `lz4`), and a config still
  saying `quicklz` is read as `zstd`.

### Fixed

- **Validate no longer calls a compressed or encrypted full backup incomplete**
  because `ibdata1` is stored under a different name.
- **A backup checks the service account can read the datadir** and prints the
  `usermod`/`chmod` line when it cannot.
