<div align="center">
  <img src="docs/brand/icon.png" width="88" alt="xtrachain icon">
  <h1>xtrachain</h1>
  <p><em>Go CLI and local web UI for Percona XtraBackup and MariaDB backup chains: backup, validate, prepared restore, point-in-time recovery and retention.</em></p>
  <p>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue?style=flat-square" alt="License: Apache-2.0"></a>
    <a href="https://github.com/Roaphy/xtrachain/releases/latest"><img src="https://img.shields.io/github/v/release/Roaphy/xtrachain?style=flat-square&amp;color=7c3aed" alt="latest release"></a>
    <a href="https://github.com/Roaphy/xtrachain/releases"><img src="https://img.shields.io/github/downloads/Roaphy/xtrachain/total?style=flat-square&amp;color=7c3aed" alt="downloads"></a>
    <a href="https://github.com/Roaphy/xtrachain/actions/workflows/tests.yml"><img src="https://img.shields.io/github/actions/workflow/status/Roaphy/xtrachain/tests.yml?style=flat-square&amp;label=tests&amp;logo=github" alt="tests"></a>
    <a href="https://github.com/Roaphy/xtrachain/actions/workflows/gate.yml"><img src="https://img.shields.io/github/actions/workflow/status/Roaphy/xtrachain/gate.yml?style=flat-square&amp;label=gate&amp;logo=github" alt="gate"></a>
    <a href="https://github.com/Roaphy/xtrachain/blob/main/go.mod"><img src="https://img.shields.io/github/go-mod/go-version/Roaphy/xtrachain?style=flat-square&amp;color=7c3aed" alt="Go version"></a>
    <a href="https://scorecard.dev/viewer/?uri=github.com/Roaphy/xtrachain"><img src="https://api.scorecard.dev/projects/github.com/Roaphy/xtrachain/badge" alt="OpenSSF Scorecard"></a>
  </p>
  <p><sub>A <a href="https://github.com/Roaphy">Roaphy</a> tool</sub></p>
</div>

It runs on RHEL 8/9, Debian 12+ and Ubuntu 22.04+. It manages one full backup
plus any number of incremental backups, with a scheduler, a local web UI and a
CLI. It is one static Go binary for x86_64 Linux, with no language runtime, no
Node.js and no build step at run time.

XtraBackup takes good backups, but it leaves the bookkeeping to you: which
increments belong to which full backup, when to apply the log, and whether the
result can be restored. xtrachain keeps that chain, validates it on a copy so
live backups are never touched, and restores by backup name or by point in
time. It runs on the database host and writes backups to a local filesystem or
a mounted NFS share.

https://github.com/user-attachments/assets/db8b52af-d968-4091-af87-6053dbf80ee0

```bash
xtrachain gui                              # web UI on http://127.0.0.1:8765
xtrachain full                             # full backup
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

## Contents

- [Features](#features)
- [Requirements](#requirements)
- [Install](#install)
- [Service account and sudo](#service-account-and-sudo)
- [Using the UI](#using-the-ui)
- [Compression and encryption](#compression-and-encryption)
- [CLI](#cli)
- [Configuration reference](#configuration-reference)
- [Files and permissions](#files-and-permissions)
- [Upgrade](#upgrade)
- [Security and reliability](#security-and-reliability)
- [Licence](#licence)

## Features

- **Full and incremental backups** on MySQL and MariaDB. xtrachain checks the
  chain by LSN before use and picks `xtrabackup` or `mariadb-backup` for the
  host.
- **Validate**: prepares a copy of a chain and proves it is restorable, without
  touching the live backups or the datadir.
- **Restore** by backup name or by time. The nearest backup wins.
- **Scheduler**: an incremental every 15 minutes and a full every 7 days. After three failed incremental backups in a row, the scheduler runs a full backup.
- **Delete** one backup from its row, only when no later backup builds on it.
- **Retention** by count and by age.
- Optional compression (`zstd`, `lz4`) and AES encryption (`AES128`, `AES192`,
  `AES256`) for a whole chain. MariaDB backups use QuickLZ compression and are
  encrypted by xtrachain itself.
- The MySQL password is encrypted in the config, never stored in clear text.
- Web UI with its own login, and the same actions on the CLI.

## Requirements

- Linux x86_64: RHEL, Rocky Linux, AlmaLinux or Oracle Linux 8/9; Debian 12+ or
  Ubuntu 22.04+.
- MySQL or Percona Server 8.0/8.4, or MariaDB 10.x/11.x.
- Percona XtraBackup 8.0/8.4, or `mariadb-backup` for MariaDB.
- Disk for the backup root, plus free space in `stage_root` (default
  `backup_root/.stage`) for the largest chain.

## Install

Run these steps as root on the database host.

### 1. Install the backup tool

**MySQL or Percona Server**

```bash
dnf install -y https://repo.percona.com/yum/percona-release-latest.noarch.rpm
percona-release enable-only tools release
dnf install -y percona-xtrabackup-84
xtrabackup --version
```

**MariaDB**

`mariadb-backup` comes with MariaDB. Install it with the server package, or on
its own:

```bash
dnf install -y mariadb-backup
mariadb-backup --version
dnf install -y qpress          # only needed to unpack compressed backups
```

### 2. Install xtrachain

Get the package for your release from the
[releases page](https://github.com/Roaphy/xtrachain/releases/latest).

**RHEL, Rocky, AlmaLinux, Oracle Linux**

```bash
dnf -y install ./xtrachain-0.4.3-1.el9.x86_64.rpm     # the .el8 file on EL8
```

**Debian, Ubuntu**

```bash
apt install ./xtrachain_0.4.3-1_amd64.deb
```

Both RPMs are for x86_64 and include the binary and the web UI files in
`/opt/xtrachain/assets`. The `.deb` depends on `openssl`, `sudo`, `adduser`,
`zstd` and `lz4`, and keeps your config on upgrade. The RPM also requires
`openssl`, `sudo`, `shadow-utils`, `zstd` and `lz4`. The `.deb` is built from
the source tree with `packaging/build-deb-go.sh`.

`dnf install ./file.rpm` and `dnf upgrade ./file.rpm` resolve dependencies.
`rpm -ivh` installs the files but not what they need. Use `install` the first
time and `upgrade` after that.

**What the package installs**

| Path | What |
| --- | --- |
| `/opt/xtrachain/bin/xtrachain` | the binary |
| `/opt/xtrachain/assets` | the web UI files |
| `/usr/bin/xtrachain` | the command (a link) |
| `/etc/xtrachain/xtrachain.json` | the config (`%config(noreplace)`, a conffile in the `.deb`) |
| `/etc/sudoers.d/xtrachain` | the restart and datadir helper rules, nothing else |
| `/usr/libexec/xtrachain-datadir` | moves the datadir aside and sets its owner |
| `/usr/lib/systemd/system/xtrachain.service` | the service (`/lib/systemd/system` in the `.deb`) |
| `/var/backups/mysql`, `/var/log/xtrachain` | backups and log, owned by `xtrachain` |

The package creates the system account `xtrachain` (member of the `mysql`
group). It does not start the service.

```bash
xtrachain --version        # xtrachain 0.4.3
xtrachain --help
```

### 3. Create the backup user

The backup tool connects as this user. It locks tables, reads every schema,
reads and writes the binary log, and a restore replays what it staged. Replace
the password below, then set the same user in the config as
`"user": "bck_user"`.

**MySQL 8.0 / 8.4**

```sql
CREATE USER 'bck_user'@'localhost' IDENTIFIED BY 'CHANGE_ME_strong_password';
GRANT SELECT, RELOAD, LOCK TABLES, SHOW DATABASES, REPLICATION CLIENT, PROCESS, SHOW VIEW, TRIGGER, EVENT, EXECUTE, INSERT, UPDATE, DELETE, CREATE, DROP, INDEX, ALTER, REFERENCES, BACKUP_ADMIN, BINLOG_ADMIN, SYSTEM_VARIABLES_ADMIN ON *.* TO 'bck_user'@'localhost';
FLUSH PRIVILEGES;
```

**MariaDB 10.x / 11.x**

MariaDB has no `BACKUP_ADMIN` or `BINLOG_ADMIN`. `BINLOG MONITOR` is the
MariaDB name for `REPLICATION CLIENT`.

```sql
CREATE USER 'bck_user'@'localhost' IDENTIFIED BY 'CHANGE_ME_strong_password';
GRANT SELECT, RELOAD, LOCK TABLES, SHOW DATABASES, REPLICATION CLIENT, PROCESS, SHOW VIEW, TRIGGER, EVENT, EXECUTE, INSERT, UPDATE, DELETE, CREATE, DROP, INDEX, ALTER, REFERENCES, SUPER ON *.* TO 'bck_user'@'localhost';
FLUSH PRIVILEGES;
```

### 4. Configure

Edit `/etc/xtrachain/xtrachain.json`:

```json
{
  "xtrabackup_bin": "auto",
  "backup_root": "/var/backups/mysql",
  "datadir": "/var/lib/mysql",
  "defaults_file": "/etc/mysql/my.cnf",
  "socket": "",
  "user": "bck_user",
  "log_file": "/var/log/xtrachain/xtrachain.log",
  "parallel": 2,
  "compress": "none",
  "encrypt": "none",
  "encrypt_key_file": "",
  "extra_args": ["--no-version-check"],
  "schedule": { "enabled": true, "inc_every_minutes": 15, "full_every_days": 7 },
  "retention": { "full_backups": 7, "max_age_days": 30 },
  "health": { "enabled": true, "min_free_bytes": 1073741824, "max_replication_lag_seconds": 300 },
  "restore_backup": 1,
  "datadir_owner": "mysql:mysql",
  "restore_roots": ["/var/lib"],
  "mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysqld"],
  "ui": { "bind": "127.0.0.1", "port": 8765 }
}
```

`"xtrabackup_bin": "auto"` picks the tool for this host: `mariadb-backup` when
the datadir is MariaDB (it has `aria_log_control`), `xtrabackup` otherwise. Both
`xtrabackup` and `mariadb-backup` in this field mean auto. A path to a binary
is used as it is. Each backup records the binary it used, so a later prepare or
restore uses the same tool.

Leave `datadir` empty to use the datadir from the running server
(`SHOW VARIABLES LIKE 'datadir'`); set `defaults_file` to the option file on
this host when it has one. `restore_roots` lists the directories a restore may
write to; when unset, it is the datadir's parent. `["/var/lib"]` allows the
datadir and any sibling of it.

Socket lookup order when `socket` is empty: `SHOW VARIABLES LIKE 'socket'`,
then the `socket` line in `defaults_file`, then `<datadir>/mysql.sock`, then
`/var/run/mysqld/mysqld.sock`. Find a different socket with:

```bash
mysql -Nse 'select @@socket'
```

The package creates `/var/backups/mysql`. For another `backup_root`, create it
once:

```bash
install -d -o xtrachain -g mysql -m 0750 /data/backups/mysql
```

**Datadir permissions**

No change is needed on a normal host. The package does not touch your datadir.
A datadir that is `750` and owned by `mysql:mysql` is readable as it is.

Run this only if the datadir is `700`, owned by someone else, or a backup
failed with a datadir error:

```bash
chown -R mysql:mysql /mysql/data     # your datadir
chmod 750 /mysql/data                # owner rwx, group r-x, others none
systemctl restart xtrachain
```

Check that the service account can read it:

```bash
sudo -u xtrachain test -r /mysql/data/mysql.ibd && echo ok
```

**MySQL password**

Nothing is written in clear text. Set the password in the UI after signing in
(**Config → MySQL password**). It is stored encrypted in `password_enc` with
RSA-OAEP (SHA-256) and a 4096-bit RSA private key in `xtrachain.key` beside the
config (PEM, mode `0600`). You can also set `MYSQL_PWD` in the service
environment.

Old configs may still use the earlier AES-256-CBC scheme and symmetric key.
xtrachain still decrypts those values. When a new password is saved with an old
key file, the key is upgraded to RSA 4096 and the old AES key is kept as
`xtrachain.key.legacy` (mode `0600`) so old values stay readable.

The password is required before the first job. Without it, the job buttons
stay disabled, the API answers `409` naming the setting, and the scheduler
waits instead of failing a connection. Once it is saved, everything opens
again.

### 5. Start the service

```bash
systemctl daemon-reload
systemctl enable --now xtrachain
systemctl status xtrachain
journalctl -u xtrachain -n 20 --no-pager
```

The service runs as `xtrachain` with
`XTRACHAIN_CONFIG=/etc/xtrachain/xtrachain.json`.

### 6. Sign in and secure the UI

Open `http://127.0.0.1:8765` on the server, or from your workstation through a
tunnel:

```bash
ssh -N -L 8765:127.0.0.1:8765 root@dbserver
```

With `ui.bind` set to `0.0.0.0`, open `http://<server-ip>:8765` on the LAN. The
Host header is checked: loopback, the `ui.bind` address and any name in
`ui.hosts` are accepted, and a bare IP is accepted on a `0.0.0.0` bind.

8765 is a default, not a constant. Move the UI with `ui.port` in
`/etc/xtrachain/xtrachain.json` (or `xtrachain gui -p N` for one run) and choose
the address with `ui.bind`. The firewall also has to allow the port. On a host
with firewalld enabled, open that one port and nothing else:

```bash
firewall-cmd --add-port=8765/tcp --permanent   # your ui.port, if you changed it
firewall-cmd --reload
firewall-cmd --list-ports                      # 8765/tcp
```

Set the password before the port is reachable. Restart the service after
editing `ui.port` or `ui.bind`: `systemctl restart xtrachain`. Without
firewalld, the port is open as soon as it is bound.

The panel speaks plain HTTP. For anything beyond a loopback tunnel, put a TLS
proxy in front of it (nginx, Caddy, stunnel) and forward to `127.0.0.1:8765`.
When the proxy on this host sends `X-Forwarded-Proto: https`, the session
cookie gets the `Secure` flag and the answer gets HSTS. A proxy on another host
is not trusted for that header.

The UI has its own sign-in page, `/login`:

| | Default | Where to change it |
| --- | --- | --- |
| user | `admin` | `ui.user`, or `xtrachain passwd --user NAME` |
| password | `admin` until the first sign-in | the change form, or `xtrachain passwd` |

A fresh install starts as **admin / admin**. Every page except the change form
answers `password change required` until a new password is saved. Saving it
keeps you signed in.

The new password needs at least 12 characters with upper case, lower case, a
digit and a symbol. It cannot repeat a character three times, contain a
sequence like `abc` or `123`, contain the user name, or be a common word.
`admin123` is refused; `Xtra-backup-2026` is fine. `xtrachain passwd` applies
the same rule.

A sign-in ends after 30 minutes with no requests; each request resets the
timer. `/logout` ends it. Scripts can use HTTP basic auth
(`curl -u admin:the-password …`), which creates no session.

Set the password from a shell before the port is on the LAN:

```bash
sudo xtrachain passwd                # prompts twice, no echo
sudo xtrachain passwd --user admin   # also the way back in after a lost password
```

No restart is needed: the next request uses the new record. The password is in
neither the config nor clear text anywhere.
`/var/backups/mysql/.xtrachain/ui-passwd.json` (mode `0600`) holds the user, a
random salt and a PBKDF2-SHA256 hash, and an upgrade never resets it.

`ui.auth_token_hash` is the shared-secret login. Set it to the SHA-256 hex
digest of the password (`printf %s "$PASSWORD" | sha256sum`); it is the password
with `ui.user`. The secret is never stored in clear text. Both the change form
and `xtrachain passwd` refuse to touch it. `"ui": { "auth": false }` removes
the login entirely; the server refuses a no-auth UI on a public bind. Anyone
who can reach the port can then restore over your data, so use no-auth only on
a loopback bind or a firewalled port.

## Service account and sudo

The service runs as `xtrachain`, not `root` and not `mysql`. It is in the
`mysql` group, so it can read a datadir that is `750` and owned by
`mysql:mysql`.

A restore needs root for two steps: move the old datadir aside, and give the
restored files back to their owner. The package adds two sudo rules for these
steps:

```bash
cat /etc/sudoers.d/xtrachain
# xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, /usr/bin/systemctl restart mysqld.service, /usr/bin/systemctl start mysqld, /usr/bin/systemctl start mysqld.service
# xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *
visudo -cf /etc/sudoers.d/xtrachain     # syntax check
```

On Debian and Ubuntu, the same sudoers file also allows `restart` and `start`
of `mysql` and `mysql.service`. The helper takes the path and the owner from
the config. No datadir is written in the sudoers file.

- `xtrachain-datadir move-aside <datadir>` renames the datadir to
  `<datadir>.pre-restore-<stamp>` and makes an empty directory in its place.
  `--copy-back` needs this.
- `xtrachain-datadir chown <datadir> <owner>` gives the restored files to
  `datadir_owner`.

The helper refuses a path that is not a plain directory, a bad parent, or an
owner that is not `user:group`. If you change `datadir` or `datadir_owner`, you
do not need to edit the sudoers file. **Validate** checks both steps, so a chain
that validates can be restored.

If your database service is not `mysqld`, change the name in two places:
`mysql_restart_command` in the config, and the `systemctl` rule in the sudoers
file. For a service called `mysql`:

```json
"mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysql"]
```

```
xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysql, /usr/bin/systemctl start mysql
```

If the service account already owns the datadir, remove `datadir_owner` from the
config. Without the restart rule, a restore still finishes. The job log says
MySQL was not restarted and shows the command to run.

To use another account, set `User=` in the systemd unit
(`/usr/lib/systemd/system/xtrachain.service` on RPM, or
`/lib/systemd/system/xtrachain.service` on Debian and Ubuntu), give it the same
sudoers line, and give it ownership of `/var/backups/mysql`,
`/var/log/xtrachain` and `/etc/xtrachain`.

## Using the UI

1. Open **Config**. Set the backup root, datadir, MySQL user and password. Press **Save**.
2. Press **Full backup** to start a chain.
3. Tick **Run backups automatically**. Press **Save**.
4. Press **Validate** on a row to prove that the chain is restorable.
5. Press **Restore** on a row. Pick the target datadir. Press **Restore**.

Saving retention settings alone does not delete backups. When you lower
`full_backups` or `max_age_days` and save, the UI asks for confirmation, then
starts a prune job with the new values. Scheduled backups also prune old chains
after they finish.

### The backups table and job log

- The table lists ten backups per page, newest first.
- **Log**: the download icon saves that backup's log as `<backup-name>.log`. A
  dash means no log was kept.
- **Stored**: how the backup was written: `plain`, or its compressor and cipher
  (`zstd`, `lz4`, `AES128`, `AES192`, `AES256`). This comes from the backup's
  own metadata.
- **Duration**: how long the backup took. A running backup counts up the time
  so far. An older backup with no timing shows `—`.

**Job log** shows the running job, or the latest finished job (scheduled or
manual) with its status. A new job replaces the panel. **Download log** saves
the log on screen.
Duplicate `Done: Copying` lines from xtrabackup are removed.

### Validate

**Validate** on a row checks that backup and its chain. **Validate newest**,
next to **Save configuration**, checks the newest backup. Both run as a job.

- Checks the chain files and that the LSNs line up from the full backup to the
  last increment, before copying.
- Copies the chain to `stage_root/<name>-<stamp>/` and runs `--prepare` on the
  copy. The live backups and datadir are not touched.
- On success, logs `validation PASSED: … this chain is restorable` and deletes
  the copy.
- On failure, logs the reason and keeps the copy at the path it prints.
- Warns, without failing, if a restore could later fail to move the datadir
  aside or set `datadir_owner` (usually a missing sudoers rule).

Validate never writes to the datadir and never restarts MySQL. It needs free
space in `stage_root` equal to the chain size. It is disabled until a MySQL
password is stored.

### Restore point in time

Enter a date and time under **Restore point in time** and press **Search**. It
shows the backup a restore would use, how far away it is, and its LSN. Press
**Restore this…** to open the restore form for that backup. A tie picks the
earlier backup. The same from the CLI:

```bash
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`--at` also accepts `now` or a unix timestamp.

### What a restore does

- Checks node health. An offline server or an unsafe node stops the restore
  before anything is copied, unless an administrator passes `--break-glass`.
- Copies the chain to staging and prepares it. The live chain is not changed.
- Checks that the prepared data ends at the LSN of the backup you chose. It
  stops before writing if not.
- Moves the current datadir to `<datadir>.pre-restore-YYYYmmdd-HHMMSS`.
- Copies the prepared data back, sets `datadir_owner`, and restarts MySQL.
- Marks the chain as reset, so the next backup is a full backup.

## Compression and encryption

Both settings apply to the full backup and every increment:

```json
"compress": "zstd",
"encrypt": "AES256",
"encrypt_key_file": "/etc/xtrachain/xtrachain-backup.key"
```

`compress` is `none`, `zstd` or `lz4`; `encrypt` is `none`, `AES128`, `AES192`
or `AES256`. Any other value stops the save instead of failing hours later
during a backup. XtraBackup 8.0 removed `quicklz`, so a config that still says
`quicklz` is read as `zstd` rather than refusing to start.

On MySQL, xtrabackup handles both. On MariaDB, `mariadb-backup` only has the
old QuickLZ compressor (`--compress=quicklz`): `zstd` and `lz4` are stored as
QuickLZ (`.qp` files) there, and `qpress` must be installed to unpack them. The
backup row shows `quicklz` for these backups. `mariadb-backup` has no backup
encryption options, so xtrachain encrypts the MariaDB backup files itself with
the key file (AES-CTR, HMAC-SHA256, same AES128/AES192/AES256 key lengths).
Compression runs first, then encryption; a prepare or restore decrypts first,
then decompresses.

The key file is created on the first encrypted backup: exactly as many
characters as the algorithm needs (`16`, `24` or `32`) and no trailing newline,
because a line ending makes the key the wrong size and xtrabackup refuses it.
By default it is `xtrachain-backup.key` beside the config. Point
`encrypt_key_file` at a file you manage to use your own key.

Each backup records the algorithm, the key file and the key's SHA-256 id, so an
old chain still opens after the setting changes, and a restore decrypts before
it decompresses. Before a backup starts, its key is also copied to
`<encrypt_key_file>.d/<id>` (directory `0700`, files `0600`). That copy keeps
the exact key the backup used.

Rotate the key without making old backups unreadable:

```bash
sudo xtrachain rotate-key
sudo systemctl restart xtrachain
```

The command copies the current key to the store, writes a new key of the same
length, and prints both ids. Old backups name the old id and still restore; new
backups use the new key. **Keep a copy of the key and its `.d` directory
elsewhere.** Without them the encrypted backups cannot be read, and `validate`
says so before anything is restored.

```bash
sudo cat /etc/xtrachain/xtrachain-backup.key     # store this somewhere else
sudo cp -a /etc/xtrachain/xtrachain-backup.key.d /your/safe/place/
```

The package requires `zstd` and `lz4` so a restore can always unpack a chain.

## CLI

```
xtrachain full                                      full backup
xtrachain inc                                       incremental since the newest backup
xtrachain prepare -b NAME                           prepare in place (ends the chain)
xtrachain verify [-b NAME]                          check the chain
xtrachain validate [-b NAME]                        staged prepare, proves the chain restores
xtrachain restore -b NAME -d PATH                   staged prepare + copy-back
xtrachain restore --at '2026-12-04 20:30' -d PATH   nearest backup to that time
xtrachain list | xtrachain status
xtrachain prune -k 3 --yes                          retention
xtrachain passwd [--user NAME]                      set the web UI password
xtrachain rotate-key                                keep old keys, write a new backup key
xtrachain gui                                       web UI + scheduler
```

Options: `-c/--config`, `-b/--backup`, `-d/--datadir`, `-k/--keep`, `--at`,
`-n/--dry-run`, `-f/--force`, `--restart`, `--no-restart`, `-y/--yes`,
`-p/--port`, `--bind`, `--user`, `--no-schedule`, `-v/--verbose`, `-h/--help`,
`-V/--version`. Exit codes: `0` ok, `1` failure, `2` usage or config error.

Run the CLI as the service account, so the files it writes keep the right
owner:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json list
sudo XTRACHAIN_CONFIG=/etc/xtrachain/xtrachain.json xtrachain status
```

## Configuration reference

| Key | Default | Meaning |
| --- | --- | --- |
| `xtrabackup_bin` | `auto` | backup binary; `auto` uses `mariadb-backup` on MariaDB and `xtrabackup` on MySQL |
| `backup_root` | required | where chains are written |
| `datadir` | from `SHOW VARIABLES` | the MySQL datadir; empty means auto |
| `defaults_file` | — | `--defaults-file` for xtrabackup |
| `user` | — | MySQL user for backups |
| `socket` | `SHOW VARIABLES`, `my.cnf`, else `<datadir>/mysql.sock` | MySQL socket |
| `log_file` | — | service log |
| `parallel` | — | xtrabackup threads |
| `compress` | `none` | `none`, `zstd`, `lz4` |
| `encrypt` | `none` | `none`, `AES128`, `AES192`, `AES256` |
| `encrypt_key_file` | `xtrachain-backup.key` beside the config | raw key, one line, mode `600` |
| `extra_args` | `[]` | extra xtrabackup arguments |
| `replica` | `auto` | `auto`, `on`, `off`: `--slave-info` on the backup of a replica |
| `stage_root` | `backup_root/.stage` | staging copies for validate and restore; follows `backup_root` unless set |
| `state_dir` | `backup_root/.xtrachain` | schedule, job history, logs, UI password; moves with `backup_root` |
| `schedule.enabled` | `true` | run backups automatically |
| `schedule.inc_every_minutes` | `15` | incremental interval |
| `schedule.full_every_days` | `7` | full backup interval |
| `retention.full_backups` | `7` | count: drop chains beyond the newest N, whatever their age |
| `retention.max_age_days` | `30` | age: drop chains older than this, whatever the count |
| `health.enabled` | `true` | check node health before a backup or restore; `0` turns the gate off |
| `health.min_free_bytes` | `1073741824` (1 GiB) | free space below this on the backup root or restore target refuses the job; `0` turns this rule off |
| `health.max_replication_lag_seconds` | `300` | replication lag above this refuses the job; `0` turns this rule off |
| `restore_backup` | `1` | keep the old datadir as `datadir.pre-restore-*` |
| `restore_roots` | parent of `datadir` | where a restore may write |
| `datadir_owner` | — | owner given to a restored datadir, e.g. `mysql:mysql` |
| `mysql_restart_command` | `[]` | argv run after a restore; `[]` never restarts |
| `ui.bind` | `127.0.0.1` | UI address; `0.0.0.0` listens everywhere |
| `ui.port` | `8765` | UI port; any free port, or `xtrachain gui -p N` |
| `ui.hosts` | `[]` | DNS names the UI is served under |
| `ui.auth` | `true` | require a login |
| `ui.user` | `admin` | login name |
| `ui.auth_token_hash` | — | fixed login password as a SHA-256 hex digest; overrides the stored record |

## Files and permissions

| Path | Owner | Mode |
| --- | --- | --- |
| `/opt/xtrachain`, `/usr/bin/xtrachain` | `root:root` | `755` |
| `/etc/xtrachain/xtrachain.json` | `xtrachain:xtrachain` | `640` |
| `/etc/xtrachain/xtrachain.key` | `xtrachain:xtrachain` | `600` |
| `/etc/xtrachain/xtrachain.key.legacy` (only after migration from AES) | `xtrachain:xtrachain` | `600` |
| `/etc/sudoers.d/xtrachain` | `root:root` | `440` |
| `/var/backups/mysql` | `xtrachain:mysql` | `750` |
| `/var/backups/mysql/.xtrachain` | `xtrachain:mysql` | `700` |
| `/var/backups/mysql/.xtrachain/ui-passwd.json` | `xtrachain:mysql` | `600` |
| `/var/log/xtrachain/xtrachain.log` | `xtrachain:mysql` | `640` |
| `/etc/xtrachain/xtrachain-backup.key` | `xtrachain:xtrachain` | `600` |
| restored datadir | `mysql:mysql` | `750` |

### SELinux

On SELinux hosts, label the backup root:

```bash
sudo semanage fcontext -a -t mysqld_db_t "/var/backups/mysql(/.*)?"
sudo restorecon -Rv /var/backups/mysql
```

## Upgrade

Get the package for the new version from the
[releases page](https://github.com/Roaphy/xtrachain/releases/latest), then:

```bash
sudo dnf -y upgrade ./xtrachain-0.4.3-1.el9.x86_64.rpm   # the .el8 file on EL8
sudo systemctl restart xtrachain
```

On Debian or Ubuntu:

```bash
sudo apt install ./xtrachain_0.4.3-1_amd64.deb
sudo systemctl restart xtrachain
```

The config, the keys, the UI password and the backups are not part of the
package, so they survive the upgrade. `dnf` keeps
`/etc/xtrachain/xtrachain.json` and writes a `.rpmnew` beside it only if the
shipped default changed. Restart between jobs, not during one: a restart stops
the running job.

One name, `xtrachain`: the command, the binary, the UI files and the state
directory (`/usr/bin/xtrachain`, `/opt/xtrachain`,
`<backup_root>/.xtrachain`).

## Security and reliability

xtrachain is designed with secure coding and reliability practices aligned with
OWASP ASVS, the NCA Secure Coding guidelines and ISO/IEC 25010 principles. This
is a design alignment, not a certification, formal audit or compliance claim.

### Application controls

- **Backup and restore integrity:** every backup has a SHA-256 manifest. LSN
  chain checks, staged Validate and a pre-write LSN check prove the chosen chain
  can be restored. Validate and restore check free space and datadir read
  access. Restore verifies every copied file by SHA-256 and size, and puts the
  old datadir back if a copy fails.
- **Node health gate:** a full or incremental backup and a restore refuse an
  unsafe node: the server is offline or returns an error, a replica's IO or SQL
  thread is not running, replication lag is above the limit, a Galera node is a
  donor, desynced or not primary, or free space at the backup root or restore
  target is below the minimum. The check is skipped when the `mysql`/`mariadb`
  client is missing or the run is a dry run. An administrator can override it
  with `--break-glass`, or `"break_glass": true` in the backup or restore API
  call; the reasons are still logged. A stopped server counts as offline, so a
  restore on a stopped server needs the override.
- **Jobs and state:** one job runs at a time. A file lock on the backup root
  stops two processes from changing backups together. Config, job, schedule,
  activity and login-limit files use temporary-file writes and rename. A
  `backup_root` change moves state safely. Backup names follow a fixed pattern
  and path traversal is rejected.
- **Secrets and access:** the MySQL password is encrypted at rest with
  RSA-4096 OAEP (SHA-256) and a 4096-bit RSA key file. The UI password is a
  salted PBKDF2-SHA256 record with a strong password rule. UI
  sessions expire after 30 idle minutes. Login limits, Host and Origin checks
  and browser security headers protect the web UI. A per-backup encryption key
  store keeps old chains readable after key rotation.
- **Safe commands:** xtrachain does not use a shell. Commands use argument
  lists. The root helper and sudoers rules allow only the datadir swap and the
  database restart. Security events are logged with user, source address,
  result and time.
- **Tests:** the Go test suite covers failure cases such as tamper detection,
  rollback, locks, low disk space, broken chains, path traversal, login limits
  and password policy. Native Go fuzz tests in `internal/config` check path
  cleaning; run a fuzz session with
  `go test -fuzz=FuzzCleanPath -fuzztime=30s ./internal/config`. Run the tests
  with `go test ./...`. `go vet ./...` and `go build ./...` are also available.

### Automated checks and supply chain

GitHub runs these checks on the repository:

- **Tests** run the shared Go checks from `Roaphy/.github` through
  `.github/workflows/tests.yml`: `gofmt`, `go vet ./...`, `go test -race ./...`,
  `golangci-lint` v2 and `govulncheck ./...`. They run on pushes to `main`,
  pull requests and manual runs.
- **CodeQL code scanning** runs in the pinned advanced workflow
  `.github/workflows/codeql.yml` on pushes and pull requests to `main`, a weekly
  schedule and manual runs. It scans Actions, Go and JavaScript/TypeScript.
  **CodeQL Code Quality** uses its own default setup for Go and
  JavaScript/TypeScript. Code scanning default setup is off because the
  advanced workflow above handles code scanning.
- **OSV-Scanner and OpenSSF Scorecard** run in the shared security workflow
  `.github/workflows/security.yml`. OSV-Scanner scans Go module dependencies in
  `go.mod` (and `go.sum` when present) on push to `main`, pull requests and a
  weekly schedule. It uploads SARIF results to Code Scanning, and the
  pull-request check fails if it finds a new vulnerability. OpenSSF Scorecard
  runs on push to `main`, a weekly schedule and manual runs, publishes its
  results and uploads SARIF to Code Scanning.
- **Package scanning** runs in `.github/workflows/security-scans.yml` on pull
  requests, a weekly schedule and manual runs. It builds the EL8/EL9 RPM and
  amd64 DEB packages and scans their root filesystems with Trivy
  (non-blocking) and uploads SARIF to Code Scanning.
- **Roaphy Gate** runs in `.github/workflows/gate.yml` on pushes to `main`,
  pull requests and manual runs. It checks the repository against the Roaphy
  organization standard with `strict: false` (Incubating tier): findings are
  warnings until the repository meets the Production tier.
- **Dependabot** has alerts, security updates and weekly grouped version
  updates for Go modules and GitHub Actions enabled. The dependency graph is
  enabled.
- **Secret scanning** with push protection and **private vulnerability
  reporting** are enabled.
- **Branch ruleset:** `main` is protected by a repository ruleset. It blocks
  deletion and force pushes, requires linear history, a pull request, one
  approving review from a code owner (`.github/CODEOWNERS`), approval of the
  most recent push, and the `go test`, CodeQL and OSV pull-request checks with
  the branch up to date. Stale reviews are dismissed on new pushes. The
  repository admin role can bypass the rules only by merging a pull request.
- All workflow actions and reusable workflow calls are pinned to full commit
  SHAs with version comments. Workflows use read-only default permissions, and
  write permissions apply only to the job that needs them.

### Release build provenance

On a `v*` tag, `.github/workflows/release.yml` builds the Linux amd64 CLI
binary, a `.tar.gz` archive with the web assets and SHA-256 checksums, EL8/EL9
x86_64 RPMs and the amd64 `.deb`. It attaches SLSA build provenance
attestations to the CLI binary, archive, RPMs and `.deb` with `actions/attest`,
then uploads the files to the GitHub Release. To verify a downloaded file:

```bash
gh attestation verify xtrachain-0.4.3-1.el9.x86_64.rpm --repo Roaphy/xtrachain
gh attestation verify xtrachain_0.4.3-1_amd64.deb --repo Roaphy/xtrachain
gh attestation verify xtrachain_0.4.3_linux_amd64.tar.gz --repo Roaphy/xtrachain
```

Use the file names for the release you downloaded. The release checksums file
covers the CLI binary and archive. Attestations are available for files
produced by the tag release workflow.

Current scan results are in the repository's **Security** tab. The full policy,
application controls and deployment checklist are in
[SECURITY.md](SECURITY.md).

### Reporting a security issue

Do not open a public issue. Report the problem privately through GitHub, as
[SECURITY.md](SECURITY.md) describes.

## Licence

Apache-2.0 — see [LICENSE](LICENSE).
