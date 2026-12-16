# xtrachain

[![tests](https://github.com/Roaphy/xtrachain/actions/workflows/tests.yml/badge.svg)](https://github.com/Roaphy/xtrachain/actions/workflows/tests.yml)
[![rpm](https://github.com/Roaphy/xtrachain/actions/workflows/rpm.yml/badge.svg)](https://github.com/Roaphy/xtrachain/actions/workflows/rpm.yml)
[![latest release](https://img.shields.io/github/v/release/Roaphy/xtrachain)](https://github.com/Roaphy/xtrachain/releases/latest)
[![licence: MIT](https://img.shields.io/badge/licence-MIT-blue.svg)](LICENSE)

Backup chain manager for Percona XtraBackup and MariaDB Backup on RHEL 8/9,
Debian and Ubuntu.
One full backup plus any number of incrementals, a scheduler, a local web UI
and a CLI. One static binary for x86_64 Linux: no runtime, no CPAN, no Node,
no build step at run time.

XtraBackup takes good backups but leaves the bookkeeping to you: which
increments belong to which full, when the log has to be applied, and whether
the result can be restored. xtrachain keeps that chain, validates it on a copy
so live backups are never touched, and restores by backup name or by point in
time.

![xtrachain web UI](docs/xtrachain-ui.png)

```bash
xtrachain gui                              # web UI on http://127.0.0.1:8765
xtrachain full                             # full backup
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

## Features

- Full and incremental backups, with the chain checked by LSN before use.
- **Validate**: prepares a copy of a chain and proves it is restorable.
- **Restore** by backup name or by time (the nearest backup wins).
- Optional compression and AES encryption (`AES128`, `AES192`, `AES256`) for a
  whole chain.
- Retention by count and by age.
- **Delete** one backup from its row, once nothing later builds on it.
- Scheduler: an incremental every 15 minutes, a full every 7 days.
- The MySQL password encrypted in the config, never in clear text.
- Web UI with its own login on loopback, and the same actions on the CLI.

**Not for you if:** your database is managed and has no filesystem to read
(RDS, Aurora, Cloud SQL); you need backups copied off the host to S3, GCS or
NFS, or restored onto another server; or you need to replay the binary log
past the last backup, since a restore picks a backup, not an LSN inside one.

---

## Requirements

- x86_64 Linux
- RHEL, Rocky Linux, AlmaLinux or Oracle Linux 8 or 9
- Debian 12 or newer, or Ubuntu 22.04 or newer (amd64 package)
- Percona XtraBackup 8.0 or 8.4 on MySQL, or `mariadb-backup` on MariaDB
- MySQL or Percona Server 8.0/8.4, or MariaDB 10.x/11.x, on the same host
- Disk for the backup root, plus free space in `stage_root` (default
  `backup_root/.stage`) at least the size of the largest chain

---

## Install

Run these steps as root on the database host.

### 1. Backup tool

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

### 2. xtrachain

Get the package for your release from the
[releases page](https://github.com/Roaphy/xtrachain/releases/latest).

**RHEL, Rocky, AlmaLinux, Oracle Linux**

```bash
dnf -y install ./xtrachain-0.4.1-1.el9.x86_64.rpm     # the .el8 file on EL8
```

**Debian, Ubuntu**

```bash
apt install ./xtrachain_0.4.1-1_amd64.deb
```

Both RPMs are for x86_64 and include the binary and the web UI files in
`/opt/xtrachain/assets`. The `.deb` depends on `openssl`, `sudo`, `adduser`,
`zstd` and `lz4`, and keeps your config on upgrade.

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
| `/etc/sudoers.d/xtrachain` | the restart and the datadir helper, nothing else |
| `/usr/libexec/xtrachain-datadir` | moves the datadir aside, sets its owner |
| `/usr/lib/systemd/system/xtrachain.service` | the service (`/lib/systemd/system` in the `.deb`) |
| `/var/backups/mysql`, `/var/log/xtrachain` | backups and log, owned by `xtrachain` |

The package creates the system account `xtrachain` (member of the `mysql`
group). It does not start the service.

```bash
xtrachain --version        # xtrachain 0.4.1
xtrachain --help
```

### 3. Backup user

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

No change is needed on a normal host. The package creates the `xtrachain`
account, adds it to the `mysql` group, and creates `/var/backups/mysql` and
`/var/log/xtrachain`. It does not touch your datadir. A datadir that is `750`
and owned by `mysql:mysql` is readable as it is.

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
(**Config → MySQL password**). It is stored encrypted in `password_enc`, with
the key in `xtrachain.key` beside the config (mode `0600`). You can also set
`MYSQL_PWD` in the service environment.

The password is required before the first job. Without it, the job buttons stay
disabled, the API answers `409` naming the setting, and the scheduler waits
instead of failing a connection. Once it is saved, everything opens again.

### 5. Start the service

```bash
systemctl daemon-reload
systemctl enable --now xtrachain
systemctl status xtrachain
journalctl -u xtrachain -n 20 --no-pager
```

The service runs as `xtrachain` with
`XTRACHAIN_CONFIG=/etc/xtrachain/xtrachain.json`.

### 6. Sign in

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

`ui.auth_token_hash` is the older shared-secret login and still works. Set it
to the SHA-256 hex digest of the password
(`printf %s "$PASSWORD" | sha256sum`); it is the password with `ui.user`. An old
plain `ui.auth_token` is hashed and removed the first time the config loads, so
the secret is never stored in clear text. Both the change form and
`xtrachain passwd` refuse to touch it. `"ui": { "auth": false }` removes the
login entirely. Anyone who can reach the port can then restore over your data,
so use that only on a loopback bind or a firewalled port.

### 7. First backup

In the UI, press **Full backup**. Or:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json full
```

A stored MySQL password unlocks these buttons on a fresh install (see step 4).

Every job shows a notice at the top right: green **finished** or red **failed**,
gone in a few seconds, with the job log one click away. Then **Validate** the
row: it stages and prepares the chain and reports that it is restorable.
**Delete** removes that one backup, with the same notice and job log. A full
backup that later increments were taken from is refused until those increments
are deleted first, because the chain would have no base left.

The status column shows what a backup is: **running** (amber) while its job
writes it, **ok** once it recorded itself, **failed** when the job exited
non-zero, and **incomplete** for a directory a job left half-written, which
cannot be restored.

---

## The service account and sudo

The service runs as `xtrachain`, not `root` and not `mysql`. It is in the
`mysql` group, so it can read a datadir that is `750` and owned by
`mysql:mysql`.

A restore needs root for two steps: move the old datadir aside, and give the
restored files back to their owner. The package adds two sudo rules for these
steps:

```bash
cat /etc/sudoers.d/xtrachain
# xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, …
# xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *
visudo -cf /etc/sudoers.d/xtrachain     # syntax check
```

The helper takes the path and the owner from the config. No datadir is written
in the sudoers file.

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

To use another account, set `User=` in
`/usr/lib/systemd/system/xtrachain.service`, give it the same sudoers line, and
give it ownership of `/var/backups/mysql`, `/var/log/xtrachain` and
`/etc/xtrachain`.

---

## Using the UI

1. **Config** → backup root, datadir, MySQL user and password → **Save**.
2. **Full backup** once, to start a chain.
3. Tick **Run backups automatically** → **Save**.
4. **Validate** on a row to prove the chain is restorable.
5. **Restore** on a row → target datadir → **Restore**.

Backups are listed ten per page, newest first. Every row has a download icon
in its **Log** column that saves that backup's own log as `<backup-name>.log`;
a dash means no log was kept.

The **Stored** column shows how each backup was written: `plain`, or the
compressor and cipher it used (`zstd`, `lz4`, `AES128`, `AES192`, `AES256`).
It comes from that backup's own metadata, so a row keeps showing what is on
disk after the config changes.

The **Duration** column shows how long each backup took. A backup still being
written counts up the time so far. A backup from before timings were recorded
shows `—`.

**Job log** shows one job at a time: the one you started (full, incremental,
validate, restore). Starting another replaces the panel, and **Download log**
saves exactly the job on screen. Duplicate `Done: Copying` lines from
xtrabackup are dropped, so a long chain does not double the log size.

### Validate

**Validate** on a backup's row checks that backup and its chain.
**Validate newest**, next to **Save configuration**, does the same for the
newest backup. Both run as a job, so the panel shows the log as for a backup.

- Checks the chain's files and that the LSNs line up from the full backup to
  the last increment, before copying anything.
- Copies the chain into `stage_root/<name>-<stamp>/` and runs
  `xtrabackup --prepare` on the copy, so live backups are never touched.
- On success, logs `validation PASSED: … this chain is restorable` and deletes
  the copy.
- On failure, logs what is wrong and keeps the copy at the path it prints.
- Warns, without failing, if a restore would later stop at moving the datadir
  aside or setting `datadir_owner` (usually a missing sudoers rule).

It never writes to the datadir and never restarts MySQL. It needs free space in
`stage_root` equal to the chain's size, and stays disabled until a MySQL
password is stored.

### Restore point in time

Enter a date and time under **Restore point in time** and press **Search**. It
shows the backup a restore would use, how far away it is and its LSN, with
**Restore this…** to open the restore form for it. A tie goes to the earlier
backup. From the CLI:

```bash
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`--at` also accepts `now` or a unix timestamp.

### What a restore does

- Stages a copy of the chain and prepares it; the live chain is not modified.
- Checks that the prepared data ends at the LSN of the backup you asked for,
  and stops before writing anything if it does not.
- Moves the current datadir to `<datadir>.pre-restore-YYYYmmdd-HHMMSS`.
- Copies the prepared data back, sets `datadir_owner`, and restarts MySQL.
- Marks the chain as reset: the next backup is a full one.

---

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

---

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

---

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

---

## Files and permissions

| Path | Owner | Mode |
| --- | --- | --- |
| `/opt/xtrachain`, `/usr/bin/xtrachain` | `root:root` | `755` |
| `/etc/xtrachain/xtrachain.json` | `xtrachain:xtrachain` | `640` |
| `/etc/xtrachain/xtrachain.key` | `xtrachain:xtrachain` | `600` |
| `/etc/sudoers.d/xtrachain` | `root:root` | `440` |
| `/var/backups/mysql` | `xtrachain:mysql` | `750` |
| `/var/backups/mysql/.xtrachain` | `xtrachain:mysql` | `700` |
| `/var/backups/mysql/.xtrachain/ui-passwd.json` | `xtrachain:mysql` | `600` |
| `/var/log/xtrachain/xtrachain.log` | `xtrachain:mysql` | `640` |
| `/etc/xtrachain/xtrachain-backup.key` | `xtrachain:xtrachain` | `600` |
| restored datadir | `mysql:mysql` | `750` |

The staging copy needs room for one full chain. On SELinux hosts, label the
backup root:

```bash
sudo semanage fcontext -a -t mysqld_db_t "/var/backups/mysql(/.*)?"
sudo restorecon -Rv /var/backups/mysql
```

---

## Upgrade

Get the package for the new version from the
[releases page](https://github.com/Roaphy/xtrachain/releases/latest), then:

```bash
sudo dnf -y upgrade ./xtrachain-0.4.1-1.el9.x86_64.rpm   # the .el8 file on EL8
sudo systemctl restart xtrachain
```

On Debian or Ubuntu:

```bash
sudo apt install ./xtrachain_0.4.1-1_amd64.deb
sudo systemctl restart xtrachain
```

The config, the keys, the UI password and the backups are not part of the
package, so they survive the upgrade. `dnf` keeps
`/etc/xtrachain/xtrachain.json` and writes a `.rpmnew` beside it only if the
shipped default changed. Restart between jobs, not during one: a restart stops
the running job.

Upgrading from the Perl package (0.3.x) uses the same package name, so `dnf
upgrade` or `apt install` replaces it and keeps the config, keys, UI password,
schedule and backups. The old Perl modules under `/opt/xtrachain/lib` are no
longer used:

```bash
sudo rm -rf /opt/xtrachain/lib
```

One name, `xtrachain`: the command, the binary, the UI files and the state
directory (`/usr/bin/xtrachain`, `/opt/xtrachain`,
`<backup_root>/.xtrachain`).

---

## Security & Reliability

xtrachain is designed with secure coding and reliability practices aligned with
OWASP ASVS, the NCA Secure Coding guidelines and ISO/IEC 25010 principles. This
is a design alignment, not a certification, formal audit or compliance claim.

### Backup and restore integrity

- Every finished backup stores a SHA-256 manifest of its data files. Verify,
  validate and restore refuse a backup with a changed or missing file.
- Chains are checked by LSN from the full backup to the last increment. A
  backup with no end checkpoint, a full backup with no system tablespace, or an
  increment that does not continue its chain is marked failed, not `ok`.
- **Validate** copies the chain to `stage_root`, runs `--prepare` on the copy and
  proves the prepared copy ends at the requested backup. It never writes to the
  datadir and never restarts MySQL.
- A restore prepares a copy, checks that it ends at the requested backup, and
  stops before writing if the check fails. It refuses a non-empty datadir unless
  `--force` is given, and only writes to the datadir or a path in `restore_roots`.
- After the copy-back, every restored data file is compared with the prepared
  backup by SHA-256 and size. On a failed copy or a mismatch, the old datadir is
  put back in place.
- Before a backup or a staged copy starts, xtrachain checks that the target has
  enough free space. A backup also checks that it can read the datadir.
- Full and incremental encryption keys are kept per backup in a `0700`/`0600`
  key store, so key rotation keeps old chains readable. A wrong key fails
  validation before a restore writes anything.

### Jobs, state and recovery

- Only one job runs at a time. A second job is refused with a clear message, and
  a job record left by a dead process no longer blocks new jobs.
- A file lock on the backup root stops two processes from running a backup or
  restore at the same time.
- Job state, schedule state and login-limit state are written to a temporary
  file and renamed, so a crash cannot leave half a file. The config is saved the
  same way with mode `0600`.
- Changing `backup_root` moves the state folder as a unit: copy first, save, then
  remove the old copy. A failed save removes the new copy and keeps the old one.
- Backup names must match the fixed `YYYYmmdd-HHMMSS-(full|inc)` pattern. Job log
  paths reject traversal, and deleting or pruning follows the chain so a base
  backup is never removed while increments depend on it.

### Secrets, access and input checks

- The MySQL password is stored encrypted in the config (AES-256-CBC, PBKDF2 key
  derivation, key file mode `0600`), never in clear text. A plain
  `ui.auth_token` from an old config is hashed with SHA-256 and removed on load.
- The web UI login is stored as a salted PBKDF2-HMAC-SHA256 hash (120,000
  iterations) in a `0600` file. The password rule needs 12+ characters with four
  character kinds, and rejects repeats, sequences, the user name and common
  words. The default `admin`/`admin` login must be changed before the UI does
  anything else.
- Every UI page and API route needs a login except the sign-in files. The
  session cookie is `HttpOnly` and `SameSite=Lax`, and gets `Secure` behind a
  local TLS proxy. A session ends after 30 idle minutes. Sign-out is a POST. A
  password change ends other sessions.
- Failed logins are rate limited per address (5 failures lock that address for
  an hour) and across all addresses (30 failures in 10 minutes lock everyone for
  a minute). The counts survive a restart.
- Requests pass a Host header check and an Origin check on state changes. The UI
  sends a Content-Security-Policy, `X-Content-Type-Options: nosniff`,
  `X-Frame-Options: DENY`, `Permissions-Policy` and, behind a TLS proxy, HSTS.
  The UI has no inline CSS or JavaScript.
- Commands run as argument lists, not through a shell. The small root helper
  `xtrachain-datadir` accepts only a plain directory with a sensible parent and
  a plain `user:group` owner. The sudoers file allows only the datadir helper
  and the database restart command.
- Security events and UI actions are logged with the user, source address,
  result and time.

### Testing

- The Go test suite covers failure paths as well as happy paths: tampered and
  missing backup files, failed copy-back rollback, partial restore copy, lock
  contention, stale job records, low disk space, missing checkpoints, broken
  chains, wrong encryption keys, path traversal, login limits, password policy,
  Host/Origin checks and session handling.
- GitHub Actions runs the test suite on each push. The RPM workflow also builds
  the package, checks the installed service account and checks the sudoers file
  with `visudo`.

### Compliance note

Organizational compliance, such as with NCA ECC-2:2024, depends on your own
infrastructure, deployment configuration and governance. xtrachain supplies the
application-level controls above. TLS, network controls, MFA for remote access,
central log retention, key management, patching and change management remain
with the operator.

How to report a problem privately is in [SECURITY.md](SECURITY.md).

---

## Licence

MIT — see [LICENSE](LICENSE).
