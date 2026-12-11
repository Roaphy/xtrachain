# Changelog

What changed in each release, newest first. Every section is also the text of
that GitHub release, with the packages attached there. Older releases are on the
[releases page](https://github.com/Roaphy/xtrachain/releases).

## Unreleased

### Added

- **Replica backups.** On a host that copies from another MySQL server the
  backup now gets `--slave-info --safe-slave-backup`, so it records the source
  position and can follow a new primary after a restore. XtraBackup 8.0 asks
  for the safe flag whenever GTID is off and the SQL thread has workers; it
  stops that thread for the copy, and replication catches up afterwards.
  `replica` is `auto` by default: the manager asks `SHOW REPLICA STATUS`,
  falls back to `SHOW SLAVE STATUS`, then looks for a relay log in the
  datadir. Set it to `on` or `off` to decide for the host yourself. The header
  of the UI marks a replica, and the configuration form shows what the check
  found.
- **The same replica setting in the Perl program.** `replica` is read the same
  way there, so the old build and the Go build share one config file while
  both are on the machine, and `t/92-replica.t` covers it.

### Fixed

- **A full backup that fails no longer leaves the chain half-open.** The next
  run is a full again, and an increment is refused until one finishes, so
  increments can no longer hang off an older base the operator thought was
  replaced.
- **The same two fixes in the Perl program.** A failed full now asks for a new
  full there too, and `delete` follows the chain record (`basedir`) instead of
  the order of the names, so a failed full can be removed while a real base
  cannot. `t/93-chain.t` covers both.
- **Delete follows the chain, not the name order.** A backup is refused only
  when another backup really starts at it (`basedir`), and a failed full, which
  no chain uses, can be deleted even when later backups sit in the list.

## 0.4.0 — 2026-12-09

### Added

- **The Go program.** The manager is a single static binary now, with the
  same commands, the same web UI and the same config file as the Perl
  version. Restore and validate still never prepare the live chain.
- **`xtrachain validate` is back on the command line**, with the stage,
  prepare and prove steps the package and the API already had.
- **A Duration column on every backup row**: the exact time a finished backup
  took, the time so far for one still being written, and `—` for a backup from
  before timings were recorded.
- **A CHANGELOG**, this file, and a `SECURITY.md`.

### Changed

- **The README says what the tool is for and what it is not**: a status line,
  why the chain bookkeeping is worth automating, who should not use it, and how
  much space `stage_root` needs.
- **The MariaDB grant block is gone.** Percona XtraBackup 8.0 refuses a MariaDB
  server, so the README promised something the binary cannot do.

### Fixed

- **`verify` accepts a prepared chain.** prepare moves the base to_lsn past
  the from_lsn the increments recorded, so the old check called a chain
  that restores fine broken. A prepared base is checked against the
  newest increment, and an increment that was not applied is still found.
- **`validate` proves the prepared copy ends at the newest backup**, the
  check the restore makes before it touches the live datadir.
- **`validate` works on a chain prepared in place**, which xtrabackup
  refuses to prepare a second time.
- **Changing the UI password needs the current password**, so a signed-in
  tab or a stolen session can no longer lock the real admin out.
- **The suite no longer needs a writable `/var/log`**, which made `t/82` fail on
  a non-root CI runner and turned the tests workflow red.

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
