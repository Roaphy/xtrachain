# Changelog

What changed in each release, newest first. Every section is also the text of
that GitHub release, with the packages attached there. Older releases are on the
[releases page](https://github.com/Roaphy/xtrachain/releases).

## 0.4.0 — 2026-12-16

The first official release of the single static binary. It replaces the Perl
program with the same commands, web UI and config file, and ships as an x86_64
RPM for RHEL 8 and 9 and an amd64 `.deb` for Debian and Ubuntu.

### Security

- **Signing out is a POST.** `GET /logout` answers `405`.
- **The panel page and its script need a session.** Only the sign-in files stay public.
- **A lockout answer no longer counts down in public.** It gives the wait in a `Retry-After` header.
- **The session cookie gets `Secure` behind a TLS proxy on this host**, and every answer carries `Permissions-Policy`.
- **The validate API checks the backup name** with the same rule as delete.
- **The state answer no longer gives the config path**, and the password key file is a name, not a path.

### Added

- **The official build is one static binary for x86_64 Linux**, with the same commands, web UI and config file.
- **`validate` on the command line**, with the stage, prepare and prove steps.
- **Replica backups** get `--slave-info --safe-slave-backup`, with `replica` set to `auto`, `on` or `off`.
- **A Duration column on every backup row**: the exact time a finished backup took, or the time so far for one being written.
- **A CHANGELOG**, this file, and a `SECURITY.md`.

### Changed

- **The README shows the web UI** and says what the tool is for and what it is not.
- **The header pill says `local only`** and the beta notice is gone.

### Fixed

- **A backup checks the datadir before it starts** and names the unreadable path.
- **A failed or cancelled full backup no longer stops the chain.**
- **The chain and prune follow `basedir`**, not the order of backup names.
- **Delete follows the chain, not the name order.**
- **`verify` accepts a prepared chain**, and `validate` proves the prepared copy ends at the newest backup.
- **Changing the UI password needs the current password.**
- **The MariaDB grant block is gone** from the README, because XtraBackup 8.0 refuses a MariaDB server.
- **The suite no longer needs a writable `/var/log`.**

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
