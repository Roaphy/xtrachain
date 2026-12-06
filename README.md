# xtrachain

A small Perl manager for [Percona XtraBackup](https://docs.percona.com/percona-xtrabackup/8.4/)
**backup chains** — one full backup plus any number of incrementals — with a
local web UI, so you never hand-write `xtrabackup` flags and never think about
`--prepare`.

```bash
xtrachain gui    # web UI on http://127.0.0.1:8765 plus the 15-minute scheduler
```

Everything is **core Perl only**: no CPAN, no Node, no build step. It deploys to
a locked-down database server as a handful of files.

- **Config** — backup root, datadir, MySQL user, threads, compression, staging
  directory, retention and schedule, all saved back to one JSON file. The MySQL
  password is encrypted with AES-256 before it is written to disk.
- **Full / Incremental** buttons, plus a scheduler that takes an incremental
  every 15 minutes (configurable) and a fresh full every N days.
- **Validate** — stages a copy of a chain, prepares it, and proves it is
  restorable. Your live chain keeps accepting increments while it runs.
- **Restore** — by backup name *or* by time ("give me 20:30" picks the nearest
  backup), stages and prepares a copy, moves the datadir it is about to
  overwrite aside first, then copies the prepared data back and starts MySQL
  again.
- **Live log** for the running job and a history of finished ones.

---

## Status

**Beta. One host.** The config, the backup root, the schedule and every restore
target are paths on the machine it runs on, and the UI says so at the top of the
page. That is deliberate: a backup tool earns trust by being watched on a real
instance first, and a single-host deployment stays a handful of files with no
agent to install.

Planned, not built:

- **Central management** — one controller for many servers, each running a small
  agent, with backups still running locally when the controller is unreachable.
  Everything the UI does today is already a JSON API (`/api/state`,
  `/api/backup`, `/api/restore`, …), which is the foundation for it.
- **Restore onto a different server** — take a chain from host A and restore it
  on host B, gated on `Validate` having passed on the source.
- **Finer point-in-time restore** — today "nearest backup" is the granularity;
  replaying binlogs would reach an exact moment between two backups.

Run it on the machine it backs up, keep the UI on loopback or behind an SSH
tunnel, and watch it rather than treating it as set-and-forget.

---

## Install

### 1. XtraBackup

Debian / Ubuntu:

```bash
wget https://repo.percona.com/apt/percona-release_latest.$(lsb_release -sc)_all.deb
sudo dpkg -i percona-release_latest.$(lsb_release -sc)_all.deb
sudo percona-release enable-only tools release
sudo apt update && sudo apt install -y percona-xtrabackup-84
```

RHEL / Rocky / Alma / Oracle Linux:

```bash
sudo dnf install -y https://repo.percona.com/yum/percona-release-latest.noarch.rpm
sudo percona-release enable-only tools release
sudo dnf install -y percona-xtrabackup-84
```

### 2. xtrachain

```bash
git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
sudo install -d /opt/xtrachain
sudo cp -r bin lib assets /opt/xtrachain/
sudo install -m 755 /opt/xtrachain/bin/xtrachain /usr/local/bin/xtrachain
xtrachain --version
```

`bin/xtrachain` locates `lib/` next to itself, and `assets/index.html` is the UI page,
so keep `bin/`, `lib/` and `assets/` together. Install it as a symlink or a
wrapper (`exec perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"`), not as a
copy: `FindBin` resolves the directory of the script it started from, so a copy
in `/usr/local/bin` would look for `/usr/local/lib/Xtrachain` and fail.

### 3. A backup user

```sql
CREATE USER 'backup'@'localhost' IDENTIFIED BY 'change-me';
GRANT RELOAD, LOCK TABLES, PROCESS, REPLICATION CLIENT ON *.* TO 'backup'@'localhost';
FLUSH PRIVILEGES;
```

### 4. Configuration

```bash
sudo install -d -o mysql -g mysql -m 750 /var/backups/mysql /var/log/xtrachain
sudo install -o mysql -g mysql -m 640 /opt/xtrachain/xtrabackup.example.json /etc/xtrachain.json
```

```json
{
  "xtrabackup_bin": "xtrabackup",
  "backup_root": "/var/backups/mysql",
  "datadir": "/var/lib/mysql",
  "defaults_file": "/etc/mysql/my.cnf",
  "user": "backup",
  "log_file": "/var/log/xtrachain/xtrachain.log",
  "parallel": 2,
  "compress": "none",
  "extra_args": ["--no-version-check"],
  "schedule": { "enabled": true, "inc_every_minutes": 15, "full_every_days": 7 },
  "retention": { "full_backups": 3, "max_age_days": 14 },
  "restore_backup": 1,
  "datadir_owner": "mysql:mysql",
  "mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysqld"],
  "ui": { "bind": "127.0.0.1", "port": 8765 }
}
```

`stage_root`, `state_dir` and `ui` are optional and default to
`backup_root/.stage`, `backup_root/.xtrachain` and `127.0.0.1:8765`.

`socket` is the MySQL unix socket handed to xtrabackup. Leave it unset and the
tool uses `<datadir>/mysql.sock` when that socket exists, otherwise xtrabackup's
own default.

The MySQL password is never put on a command line — it would show up in `ps`.
There is exactly **one** password setting: type it once in *Config → MySQL
password*. It is encrypted (AES-256-CBC, PBKDF2 with 200k iterations, random
salt) into `password_enc` in the config, and the key lives in its own file,
`xtrachain.key`, beside the config with mode `0600`. The field never shows the
stored value back — leave it empty to keep what is saved, or press **Clear** to
forget it. `password_key_file` overrides where the key lives.

If you would rather not store the password at all, leave the field empty and
provide `MYSQL_PWD` in the service environment; XtraBackup reads it, so nothing
is written to the config.

`restore_backup` (default `1`) keeps a copy of the datadir a restore is about to
overwrite; set it to `0` to stop doing that.

`mysql_restart_command` is the argv run to start the database again once the
files are back: a JSON list, never a shell string, so nothing in the config is
interpreted (`[]` or absent = never restart). `datadir_owner`, when set (e.g.
`mysql:mysql`), is handed to the restored datadir with `chown -R`.

`restore_roots` bounds where a restore may write: the configured `datadir`,
plus anything under these absolute paths. Unset, it is the parent of `datadir`.
A target outside them is refused before anything is copied, so a mistyped
`--datadir` (or an API call) cannot put a backup over `/etc`. Set it when you
restore into scratch directories elsewhere, e.g.
`"restore_roots": ["/var/lib/mysql-data", "/var/lib/restore"]`.

`ui.auth` (default `true`) turns the login off, and `ui.user` (default `xtrachain`)
names the user it asks for. There is no reason to turn it off on a shared host.

### Security notes for a production host

- The UI is an administrative interface: it takes backups, prunes them and
  **overwrites datadirs**. Treat its port like SSH, not like a status page.
- Every request needs the login; every state-changing call also needs the
  `X-Requested-With: xtrachain` header and a matching `Origin`, and a `Host` header
  that names this machine, which blocks cross-site requests and DNS rebinding.
- Files the tool writes are private: config `0600` (it holds the password
  ciphertext), key `0600`, `ui-token`, schedule state and job logs `0600`, state
  directories `0700`.
- Passwords never reach a command line: an encrypted copy is in the config, the
  plaintext goes to xtrabackup through a short-lived `0600` option file, and
  `ps` never shows it.
- External commands are run as argv, never through a shell, so no config value
  can turn into a second command.
- If an EDR agent (Cortex XDR and friends) watches the host, allow-list the
  service user and `/opt/xtrachain`, and exclude `backup_root` from on-access
  scanning: a backup tool reads and writes thousands of files at a time, and the
  agent's own work is what usually makes it look slow or noisy. The tool never
  downloads code, writes to system paths outside `backup_root`, `stage_root`,
  `state_dir` and the restore target, installs a service or edits cron — so
  there is nothing else to allow.

### 5. Run the UI as a service

```ini
# /etc/systemd/system/xtrachain.service
[Unit]
Description=xtrachain — XtraBackup manager UI and scheduler
After=network.target mysql.service

[Service]
Type=simple
User=mysql
# Environment=MYSQL_PWD=change-me   # only if you do not store the password in the UI
Environment=XTRACHAIN_CONFIG=/etc/xtrachain.json
ExecStart=/usr/local/bin/xtrachain gui
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now xtrachain
journalctl -u xtrachain -f
```

Open `http://127.0.0.1:8765` on the server, or from your laptop through a
tunnel: `ssh -L 8765:127.0.0.1:8765 you@dbserver`, then the same URL locally.

### 6. Or install it as an RPM

On RHEL, Rocky, Alma or Oracle Linux the whole thing is one package. Build it
from a checkout, then install the result:

```bash
sudo dnf install -y rpm-build git tar gzip

git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
packaging/build-rpm.sh          # -> rpmbuild/RPMS/noarch/xtrachain-1.1.0-1.*.rpm

sudo dnf install -y ./rpmbuild/RPMS/noarch/xtrachain-1.1.0-1.*.rpm
sudo systemctl enable --now xtrachain
```

The package owns `/opt/xtrachain` (the code), `/usr/bin/xtrachain` (a symlink), the
systemd unit, and `/etc/xtrachain/xtrachain.json` as a `%config(noreplace)`
file, so an upgrade never overwrites your settings. It also creates
`/var/backups/mysql` and `/var/log/xtrachain`, owned by `mysql`, and pulls in the core
Perl modules plus `openssl`. It does **not** install XtraBackup itself — that
comes from the Percona repository (step 1) — and it does not start the service
for you.

CI builds this RPM on every push (`.github/workflows/rpm.yml`) and attaches it
to the run as the `xtrachain-rpm` artifact, so you can download a package
without a build host.

---

## Updating a host

The config, the state directory and the backups are never part of the package,
so an upgrade replaces code and the unit file only.

```bash
# on the machine you build on
packaging/build-rpm.sh
scp rpmbuild/RPMS/noarch/xtrachain-1.1.0-1.el9.noarch.rpm root@dbserver:/tmp/

# on the database server
sudo dnf -y upgrade /tmp/xtrachain-1.1.0-1.el9.noarch.rpm
sudo systemctl restart xtrachain
journalctl -u xtrachain -n 20 --no-pager
```

`dnf upgrade` keeps `/etc/xtrachain/xtrachain.json` (a `.rpmnew` is written
beside it if the shipped default ever changes) and leaves `state_dir`, the
encryption key and the backups alone. Restart the service between backups, not
in the middle of one: a restart kills the running job.

If you would rather not `scp` and `dnf upgrade` by hand, publish a tiny local
repository on any web server and let `dnf` do it:

```bash
# on the build host
sudo dnf install -y createrepo_c
sudo mkdir -p /var/www/xtrachain
sudo cp rpmbuild/RPMS/noarch/*.rpm /var/www/xtrachain/
sudo createrepo_c --update /var/www/xtrachain

# on the database server, once
sudo tee /etc/yum.repos.d/xtrachain.repo >/dev/null <<'EOF'
[xtrachain]
name=xtrachain
baseurl=http://build-host/xtrachain
enabled=1
gpgcheck=0
EOF
sudo dnf upgrade xtrachain
```

Set `gpgcheck=1` and sign the packages (`rpm --addsign`) once you have a key;
then a host only installs a package you signed.

Releasing a new version is: bump `Version:` in `packaging/xtrachain.spec`, add a
`%changelog` line, and tag the commit (`git tag -a v1.1.0 -m v1.1.0`). The tag
is what the build script archives, so the RPM always matches the tag.

> The UI asks for a login: user `xtrachain` (or `ui.user`), password from
> `ui.auth_token`, or — when that is unset — a random one generated on first
> start into `state_dir/ui-token` (mode `0600`) and named in the service log.
> It is HTTP basic, so the browser prompts once and remembers it. Keep the bind
> on loopback anyway; if you point it at `0.0.0.0`, put a VPN or SSH tunnel in
> front of it and use a long `ui.auth_token`.

---

## Using the UI

1. **Config** → set backup root, datadir, MySQL user and password → **Save**.
2. **Full backup** once, to start a chain.
3. Tick **Run backups automatically**, set 15 minutes and 7 days → **Save**.
   Incrementals then run on their own and the header shows the countdown.
4. **Validate** on any row proves the chain prepares into a restorable state —
   the "will my restore work?" button.
5. **Restore** → pick a row → target datadir → Restore. The tick boxes on the
   restore card decide whether the integrity check runs, whether the current
   datadir is kept, whether MySQL is started again, and whether a non-empty
   target may be overwritten.

### Restoring to a point in time

Every row shows **when** the backup was taken, next to its name. If you know the
moment you need rather than the backup name, use the **Restore point in time**
panel just below the backups: enter a date and time and press **Search**. It
answers with the one backup a restore would use — its name, when it was taken,
how far it is from your moment and its LSN — plus **Restore this…**, which opens
the restore form for exactly that backup. Ties go to the **earlier** backup. A
row's own **Restore** button restores that exact backup instead.

| You ask for | Backups | Restored |
| --- | --- | --- |
| 20:30 | 20:25, 20:35, 20:45 | **20:25** — both 5 min away, earlier wins |
| 20:40 | 20:25, 20:35, 20:45 | **20:35** — tie again, earlier wins |
| 20:26 | 20:25, 20:35 | **20:25** — 1 min before |
| 20:34 | 20:25, 20:35 | **20:35** — 1 min after, closer than 9 min before |
| 20:50 | 20:25, 20:35, 20:45 | **20:45** — nothing later exists |

The same from the CLI: `xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-test`.
`--at` also accepts `now` or a unix timestamp.

### What a restore does about your current data

`restore` **moves the existing datadir out of the way before writing anything**,
to `<datadir>.pre-restore-YYYYmmdd-HHMMSS`, and creates a fresh empty directory
in its place. If the copy-back then fails, the log tells you the exact `mv` that
puts your original data back. Untick *Keep the current datadir* (or set
`restore_backup: 0`) only when you truly do not want the copy.

### Starting MySQL again, and why the chain starts over

A restore replaces the datadir under a running server, so the last step is a
restart — and the tool cannot assume it may do that. Set `mysql_restart_command`
to the argv that starts your service and let the account that runs xtrachain run
exactly that one command:

```json
"mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysqld"]
```

```
# /etc/sudoers.d/xtrachain   (install -m 0440, check with visudo -c)
mysql ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld
```

On RHEL/Rocky the unit is `mysqld`, on Debian it is `mysql`. Distributions with
polkit can drop the wrapper and let the service user manage just
`mysqld.service` instead. Without the permission the data is still restored, and
the log says plainly that MySQL was not restarted, and prints the exact command
to run. The UI has a **Start MySQL again when the copy is done** tick box, and
the CLI has `--restart` / `--no-restart`.

A restore also ends the chain: the data the increments were built on is gone, so
they can never be applied again. The restore marks the chain as reset, `xtrachain inc`
refuses with *take a full backup first*, and the scheduler's next job is a full
one whatever the intervals say. The UI shows *chain reset — the next backup will
be a full one* with the restore that caused it, and taking that full clears it.

### Why you can trust an incremental restore

A restore is not "copy some files and hope". Before anything is written the
staged chain is prepared in order (full, then each increment by its LSN), and
the tool then **reads the prepared `xtrabackup_checkpoints` and compares its
`to_lsn` with the `to_lsn` of the backup you asked for**. If they differ — an
increment that did not apply, a gap, a chain in the wrong order — the restore
stops and nothing is written:

```
restore chain: 20261204-020000-full -> 20261204-021500-inc -> 20261204-023000-inc
chain start 0 -> target LSN 400
LSN check passed: prepared data ends at 400
```

Every action's output streams into the **Job log** panel and finished jobs stay
in the history, so you can see exactly which command ran.

---

## CLI

Same engine, no browser:

```
xtrachain full                                     take a full backup
xtrachain inc                                      incremental since the newest backup
xtrachain prepare -b NAME                          prepare in place (advanced: ends the chain)
xtrachain verify [-b NAME]                         check chain integrity
xtrachain restore -b NAME -d PATH                  staged prepare + copy-back
xtrachain restore --at '2026-12-04 20:30' -d PATH  nearest backup to that time
xtrachain list / xtrachain status
xtrachain prune -k 3 --yes                         retention (the newest chain is always kept)
xtrachain gui                                      web UI + scheduler
```

Options: `-c/--config`, `-b/--backup`, `-d/--datadir`, `-k/--keep`, `--at WHEN`,
`-n/--dry-run`, `-f/--force`, `--restart`, `--no-restart`, `-y/--yes`,
`-p/--port`, `--bind`, `--no-schedule`, `-v/--verbose`.

Exit codes: `0` ok, `1` failure, `2` usage or config error.

Retention removes a chain when it is beyond `retention.full_backups` **or**
older than `retention.max_age_days`; the newest chain is never removed, and
incrementals always go together with their full.

---

## How the hard parts work

**Prepare is automatic.** `xtrabackup --prepare` mutates a backup in place, and
a prepared chain can no longer accept new increments. So the UI never prepares
your live chain: `Validate` and `Restore` copy the chain into the staging
directory (`backup_root/.stage` by default), prepare *that*, and use or delete
it. That costs disk space and copy time and keeps the chain incrementable.

**Scheduling** keeps its state in `backup_root/.xtrachain/schedule.json`:

- due for a **full** when `now >= last_full + full_every_days`;
- otherwise due for an **incremental** when `now >= last_inc + inc_every_minutes`;
- never two jobs at once — a second request gets a clear "job already running";
- a failed backup backs off for 5 minutes instead of hammering;
- the schedule can be paused from the UI without restarting anything.

A restore writes a small marker next to that state file (`full-required`). While
it exists the scheduler and the CLI treat a full backup as due and refuse
incrementals; taking that full removes it.

**Chain integrity.** Every backup gets a `manager.json` (type, status, LSNs,
size, duration and the time it was taken). `verify`/`Validate` check that each
increment's `from_lsn` continues the previous `to_lsn`, that checkpoints exist,
that a full has `ibdata1`, and that nothing is marked failed. A gap is reported,
never silently restored. A backup whose run failed is never used as the base of
the next increment and never offered as a restore point.

**Secrets.** Plaintext and ciphertext travel through a pipe and the key through
an environment variable, so neither appears on a command line or in a temporary
file. The password is still only as safe as the key file: anyone who can read
both can decrypt it. This is protection at rest (backups, config copies, a
stray `git add`), not protection against `root`.

---

## Permissions on Linux

Run everything — the UI service, the CLI, the scheduler — as the **`mysql`
user**. That account already owns the datadir, so XtraBackup can read the InnoDB
files without `root` or `sudo`:

| Path | Owner | Mode | Why |
| --- | --- | --- | --- |
| `/opt/xtrachain`, `/usr/local/bin/xtrachain` | `root:root` | `755` | code, read-only at runtime |
| `xtrabackup` binary | `root:root` | `755` | only needs to be executable |
| `/etc/xtrachain.json` | `mysql:mysql` | `640` | settings; holds the ciphertext, not the password |
| `xtrachain.key` (beside the config) | `mysql:mysql` | `600` | decrypts the stored password |
| `backup_root` (`/var/backups/mysql`) | `mysql:mysql` | `750` | backups are written here |
| `backup_root/.stage` | `mysql:mysql` | `750` | copy prepared by validate / restore |
| `backup_root/.xtrachain` | `mysql:mysql` | `750` | schedule state, job history, job logs |
| `log_file` (`/var/log/xtrachain/xtrachain.log`) | `mysql:mysql` | `640` | append log |
| restore target datadir | `mysql:mysql` | `750` | MySQL must own what it later starts on |

```bash
sudo install -d -o mysql -g mysql -m 750 /var/backups/mysql /var/log/xtrachain
sudo install -o mysql -g mysql -m 640 xtrabackup.example.json /etc/xtrachain.json
sudo -u mysql xtrachain --version
```

The tool needs nothing beyond that to back up and restore: no `root`, no
`setuid`, no capability. The one exception is the optional restart after a
restore, which the sudo rule under *Starting MySQL again* allows. Two
consequences worth knowing:

- The staging copy needs room for one full chain, owned by the same user — if
  `stage_root` is on another filesystem, make that directory `mysql:mysql` too.
- On SELinux systems, give the backup root a label XtraBackup may write:
  `sudo semanage fcontext -a -t mysqld_db_t "/var/backups/mysql(/.*)?"` then
  `sudo restorecon -Rv /var/backups/mysql`.

---

## Safety notes

- **Restoring is destructive, but it keeps an exit.** `restore` refuses a chain
  it cannot stage, refuses a non-empty datadir without `--force` / the *force*
  tick, verifies the prepared LSN before writing, keeps the old datadir as
  `*.pre-restore-*`, and logs the exact `xtrabackup --copy-back` it ran. Delete
  those directories once you are happy.
- **Back up the key.** `xtrachain.key` decrypts the stored MySQL password. Copy
  it somewhere safe — not next to the config in the same backup — or you will
  have to type the password again after losing it.
- **Staging needs space.** A validate or restore copies the chain before
  preparing it, so keep `stage_root` on a filesystem with room for one full
  chain; the tool checks free space and refuses rather than half-copying.
- **Restarting MySQL after a restore needs one permission.** The files are put
  back by the tool itself, but starting the service again is the configured
  `mysql_restart_command`; grant it with the single rule above.
- The UI is loopback-only by default and requires a custom header on every
  mutating request, so another web page cannot drive it.

---

## Verified so far

The orchestration — chain detection, prepare ordering, LSN-gap detection,
staging, validation, staged restore, retention, job forking, the scheduler state
machine, and the HTTP API/UI — was first exercised end to end against a **mock
`xtrabackup`** on a machine with no MySQL.

It has since been run against the real thing: **Rocky Linux 9, MySQL 8.0.46,
Percona XtraBackup 8.0.35**, on a scratch database, end to end —

- a full backup and a follow-up incremental in one chain, `xtrachain verify` clean;
- a new row inserted after the incremental, then a **point-in-time restore to
  the earlier backup**: the chain was staged and prepared in order, the LSN
  check passed, and MySQL started on the restored datadir returned exactly the
  rows that existed at that backup;
- the encrypted password written to config, reloaded and decrypted, with a wrong
  key refused;
- the live chain left untouched and still incrementable throughout.

Two real-XtraBackup details are baked in from that run: `--defaults-file` has to
be the **first** option on the command line, and XtraBackup 8 does **not** read
`MYSQL_PWD`, so a short-lived `0600` defaults file carrying the password is used
instead (removed as soon as the command exits).

---

## Tests

Core Perl only, like the tool itself: `t/mock/xtrabackup` stands in for the real
binary (including its habit of printing `--version` to stderr), so every backup,
incremental, failure-recovery, restore, point-in-time and scheduling path runs
without MySQL or Percona packages.

```bash
prove -Ilib -It/lib t          # the whole suite
prove -Ilib -It/lib t/40-restore.t   # or one file
```

| file | covers |
| --- | --- |
| `t/10-config.t` | config validation, socket discovery, the encrypted password |
| `t/20-backup.t` | full + incrementals, LSN continuity, no temp credential files left |
| `t/30-failure-recovery.t` | a failed run never seeds or is restored; prepared chains refuse increments |
| `t/40-restore.t` | restore by name and by moment, force guard, restart, chain reset, broken chain refused |
| `t/50-schedule.t` | due/next times, pause, 5-minute failure backoff, forced full after a restore, persistence |
| `t/60-crypto.t` | encrypt/decrypt round-trips, wrong key refused |
| `t/70-cli.t` | every CLI command, exit codes, restore guards |
| `t/80-api.t` | `/api/state`, `/api/pitr`, the `X-Requested-With` guard, validation |

Every push and pull request runs the suite on three Perl versions — see
`.github/workflows/tests.yml`.

---

## Licence

MIT — see [LICENSE](LICENSE).
