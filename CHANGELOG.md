# Changelog

What changed in each release, newest first. Every section is also the text of
that GitHub release, with the packages attached there. Older releases are on the
[releases page](https://github.com/Roaphy/xtrachain/releases).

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

- **The web UI listens on port 8080 by default**, in place of 8765. A config that already sets the port keeps its own port.
- **The README shows the web UI** and says what the tool is for and what it is not: a status line, why the chain bookkeeping is worth automating, who should not use it, and how much space the staging folder needs.
- **The MariaDB grant block is gone.** Percona XtraBackup 8.0 refuses a MariaDB server, so the README promised something the binary cannot do.

### Fixed

- **An upgrade stops the old service before its files are replaced**, so the new process can bind the port instead of failing with "address already in use".
- **A backup now checks the datadir before it starts.** If the account that runs xtrabackup cannot read or search a path, the backup stops at once and names the path. A restore with a bad ACL no longer leaves a partial backup and an InnoDB error that does not name the cause.
- **The suite no longer needs a writable log folder**, which made one test fail on a non-root CI runner and turned the tests workflow red.

## 0.3.1 — 2026-12-07

State that follows the backup root, delete for a single backup, honest job statuses, a Debian package beside the two RPMs, and a config form that checks what it saves.

### Added

- **Delete one backup from its row**, with the same job log and notice as the other actions. A full backup that later increments were taken from is refused until those increments are gone, so a chain is never left without a base.
- **A backup root the service account cannot use is refused when the form is saved**, with the command to run instead of a permission error from inside the save. A missing root the account may create is created by the save.
- **A Debian package for Debian and Ubuntu**, built without extra tools, with the same layout as the RPM, a unit that names the MySQL service, conffiles for the config and the sudoers file, and maintainer scripts that create the account and the folders.

### Changed

- **The state folder moves with the backup root**, so job history, the schedule and the UI password are no longer left behind when the root changes on the form, and the login survives it. An upgrade moves an existing state folder instead of starting empty.
- **The staging folder and the state folder follow the backup root** by default and are fixed only once one is typed in the form.
- **The MySQL socket field behaves like the staging folder**: it stays empty while the socket is found, shows that path as a hint, and only a typed value is saved.
- **A path typed with a trailing or a doubled slash is saved cleaned**, so the staging hint no longer shows a doubled slash, and a value that only differs by a slash still counts as the default it equals.
- **Retention defaults are 7 full chains and 30 days**; 0 is refused for either, and the form says which rule counts chains and which counts days.
- **A config that still names its log through the old name** is moved to the new log file on the next start, so nothing keeps writing into the old folder.

### Fixed

- **A config save that cannot finish no longer loses the login**: the state folder is copied, the config written, and only then the old copy removed, so a save that fails puts the copy back. That was what turned a failed save into "password change required" with the default login.
- **A backup being written shows as running** in amber instead of unknown, and a folder a job left half-written shows incomplete.
- **The MySQL password is required before the first job**: with neither a stored password nor one from the environment, the UI disables every job button and says why, the API refuses every job with a 409 naming the setting, and the scheduler stays paused instead of failing a connection.
- **Polling recovers from a bad answer** instead of stopping on a parse error, and a forced password change moves the page to the form instead of stacking a notice on every poll.
## 0.3.0 — 2026-12-06

One name, `xtrachain`, end to end — the command, the modules and the state folder — plus encryption and compression, and a backup row that says how each backup was stored.

### Added

- **Encryption with xtrabackup's own support**: none, AES128, AES192 or AES256, using a key file created on first use.
- **Every backup records the cipher it was written with and the key it used**, and a restore reads both before it decompresses, so an encrypted, compressed chain opens again.
- **A Stored column on every backup row**: plain, or the compressor and cipher it was written with, read from that backup's own metadata.
- **An RPM for RHEL 8** as well as RHEL 9.
- **A README that describes the grants a backup user actually needs**, split by server, with the UI port and its firewall rule spelled out.

### Changed

- **One name everywhere**: the command, the modules, the state folder, the config, the environment and the cookie. The old `xbm` names are no longer read.
- **The listener reports itself as `xtrachain`** in `ss -p` and `ps`, not `perl`, so a process check finds it by name.
- **Compression is chosen per backup** — zstd or lz4, as XtraBackup 8.0 has them — and a config that still says quicklz is read as zstd.

### Fixed

- **Validate no longer calls a compressed or encrypted full backup incomplete** because the data file has a different name.
- **A backup checks that the service account can read the datadir**, and prints the ownership command to run when it cannot.
