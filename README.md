# xtrachain

Backup chain manager for Percona XtraBackup on RHEL 8/9, Debian and Ubuntu:
one full backup plus any number of incrementals, a scheduler, a local web UI
and a CLI. Core Perl only — no CPAN, no Node, no build step.

```bash
xtrachain gui                              # web UI on http://127.0.0.1:8765
xtrachain full                             # a full backup
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`xtrachain` is the command the package installs.

What you get:

- full and incremental backups, with the chain checked by LSN before it is used;
- **Validate**: prepares a copy of a chain and proves it is restorable;
- **Restore** by backup name or by time (the nearest backup wins);
- optional compression (`zstd`, `lz4`) and AES encryption (`AES128`, `AES192`,
  `AES256`) of a whole chain;
- retention by count and by age: keep the newest N chains, and nothing older
  than the max age;
- **Delete** one backup from its row, once nothing later builds on it;
- scheduler: an incremental every 15 minutes, a full every 7 days;
- the MySQL password encrypted in the config, never in clear;
- web UI with its own login on loopback, and the same actions on the CLI.

---

## Requirements

- RHEL, Rocky Linux, AlmaLinux or Oracle Linux 8 or 9
- Debian 12 or newer, or Ubuntu 22.04 or newer (`architecture: all`)
- Percona XtraBackup 8.0 or 8.4
- MySQL or Percona Server 8.0/8.4 on the same host
- Perl 5.26 or newer (`dnf install -y perl`)

---

## Install

Run these as root on the database host.

### 1. Perl and Percona XtraBackup

```bash
dnf install -y perl
dnf install -y https://repo.percona.com/yum/percona-release-latest.noarch.rpm
percona-release enable-only tools release
dnf install -y percona-xtrabackup-84
xtrabackup --version
```

The RPM requires `perl`, so `dnf` pulls it in, but a minimal image often needs
it named here to be sure.

### 2. The xtrachain package

Download the RPM for your release from the
[latest release](https://github.com/Roaphy/xtrachain/releases/latest), one file
per build, and install it:

```bash
cd /tmp
curl -fLO https://github.com/Roaphy/xtrachain/releases/latest/download/xtrachain-0.3.1-1.el9.noarch.rpm
dnf -y install ./xtrachain-0.3.1-1.el9.noarch.rpm
```

`xtrachain-0.3.1-1.el8.noarch.rpm` is the same package built on RHEL 8; take
that file on an EL8 host. The payload is noarch perl, so the files inside are
the same.

Offline, with the RPM already copied to the host:

```bash
dnf -y install ./xtrachain-0.3.1-1.el9.noarch.rpm     # or: dnf -y upgrade ./…
```

`dnf install ./file.rpm` and `dnf upgrade ./file.rpm` resolve the dependencies;
`rpm -ivh` installs the files but not what they need. Use `install` the first
time and `upgrade` after that.

On Debian or Ubuntu the same program ships as `xtrachain_0.3.1-1_all.deb`
(`architecture: all`); `apt` resolves the dependencies (`perl`, `openssl`,
`sudo`, `adduser`, `zstd`, `lz4`) and keeps your config on upgrade:

```bash
apt install ./xtrachain_0.3.1-1_all.deb
# without apt: dpkg -i ./xtrachain_0.3.1-1_all.deb, then apt -f install
```

The package installs:

| Path | What |
| --- | --- |
| `/opt/xtrachain` | the program, its modules and the UI |
| `/usr/bin/xtrachain` | the command |
| `/etc/xtrachain/xtrachain.json` | the config (`%config(noreplace)`, a conffile in the `.deb`) |
| `/etc/sudoers.d/xtrachain` | the restart and the datadir helper, nothing else |
| `/usr/libexec/xtrachain-datadir` | moves the datadir aside, sets its owner |
| `/usr/lib/systemd/system/xtrachain.service` | the service (`/lib/systemd/system` in the `.deb`) |
| `/var/backups/mysql`, `/var/log/xtrachain` | backups and log, owned by `xtrachain` |

It creates the system account `xtrachain` (member of the `mysql` group) and does
not start the service.

```bash
xtrachain --version        # xtrachain 0.3.1
xtrachain --help
```

### 3. Backup user (MySQL or MariaDB)

xtrabackup connects as this user: it locks tables, reads every schema and reads
and writes the binary log, and a restore replays what it staged. The grants are
almost the same on both servers; the administrative privilege is what differs.

MySQL 8.0 / 8.4:

```sql
CREATE USER 'bck_user'@'localhost' IDENTIFIED BY 'CHANGE_ME_strong_password';
REVOKE ALL PRIVILEGES, GRANT OPTION FROM 'bck_user'@'localhost';
GRANT SELECT, RELOAD, LOCK TABLES, SHOW DATABASES, REPLICATION CLIENT, PROCESS, SHOW VIEW, TRIGGER, EVENT, EXECUTE ON *.* TO 'bck_user'@'localhost';
GRANT INSERT, UPDATE, DELETE, CREATE, DROP, INDEX, ALTER, REFERENCES ON *.* TO 'bck_user'@'localhost';
GRANT BACKUP_ADMIN, BINLOG_ADMIN, SYSTEM_VARIABLES_ADMIN ON *.* TO 'bck_user'@'localhost';
FLUSH PRIVILEGES;
```

MariaDB 10.x / 11.x:

```sql
CREATE USER 'bck_user'@'localhost' IDENTIFIED BY 'CHANGE_ME_strong_password';
REVOKE ALL PRIVILEGES, GRANT OPTION FROM 'bck_user'@'localhost';
GRANT SELECT, RELOAD, LOCK TABLES, SHOW DATABASES, REPLICATION CLIENT, PROCESS, SHOW VIEW, TRIGGER, EVENT, EXECUTE ON *.* TO 'bck_user'@'localhost';
GRANT INSERT, UPDATE, DELETE, CREATE, DROP, INDEX, ALTER, REFERENCES ON *.* TO 'bck_user'@'localhost';
GRANT SUPER ON *.* TO 'bck_user'@'localhost';
FLUSH PRIVILEGES;
```

The last grant is the only difference: MySQL 8 grants the narrower dynamic
privileges, MariaDB has no `BACKUP_ADMIN` and still uses `SUPER`. Replace the
password, then put the same user in the config as `"user": "bck_user"`.

### 4. Configure

Edit `/etc/xtrachain/xtrachain.json`:

```json
{
  "xtrabackup_bin": "xtrabackup",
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

Set `datadir` and `defaults_file` to the values on this host. `restore_roots`
lists the directories a restore may write to; unset, it is the datadir's parent.
A `restore_roots` of `["/var/lib"]` allows the datadir and any sibling of it.

`socket` is optional. When it is empty, the `socket` line of `defaults_file` is
used, then `<datadir>/mysql.sock`, then `/var/run/mysqld/mysqld.sock`. Set it
when MySQL listens somewhere else:

```bash
mysql -Nse 'select @@socket'
```

A `backup_root` outside `/var/backups/mysql` must exist and belong to the
service account; the package only prepares its own default:

```bash
install -d -o xtrachain -g mysql -m 0750 /data/backups/mysql
```

#### The datadir has to be readable by the service account

Backups are read as `xtrachain`, not as `mysql`. The package puts the account in
the `mysql` group, and the datadir has to let that group in too. On a host whose
datadir is, say, `/mysql/data`:

```bash
sudo usermod -aG mysql xtrachain     # the package already does this
sudo chown -R mysql:mysql /mysql/data
sudo chmod 750 /mysql/data           # owner rwx, group r-x, others none
sudo systemctl restart xtrachain     # a new group is only seen by a new process
```

`700` on the datadir locks everyone but `mysql` out, and a backup then stops with
these commands in the job log. Check it from the service account:

```bash
sudo -u xtrachain test -r /mysql/data/mysql.ibd \
  && echo "the service account can read the datadir"
```

Keep the config readable by the service account only:

```bash
sudo chown xtrachain:xtrachain /etc/xtrachain/xtrachain.json
sudo chmod 640 /etc/xtrachain/xtrachain.json
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json list
```

The MySQL password is not written here in clear. Type it once in the UI
(*Config → MySQL password*): it is stored encrypted in `password_enc`, and the
key is `xtrachain.key` beside the config (mode `0600`). Or set `MYSQL_PWD` in
the service environment.

It is required before the first job: with neither a stored password nor
`MYSQL_PWD`, the UI disables **Full backup**, **Incremental**, **Validate**,
**Restore**, **Delete** and **Prune**, shows *MySQL password required*, and the
API refuses those calls with a `409` saying which setting to fill in. The
scheduler is paused with a line in the log rather than attempting a backup that
cannot connect. Once the password is saved, everything opens again.

### 5. Start the service

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now xtrachain
systemctl status xtrachain
journalctl -u xtrachain -n 20 --no-pager
```

The service runs as `xtrachain` with `XTRACHAIN_CONFIG=/etc/xtrachain/xtrachain.json`.

### 6. Log in

Open `http://127.0.0.1:8765` on the server, or from your workstation through a
tunnel:

```bash
ssh -N -L 8765:127.0.0.1:8765 root@dbserver
```

With `ui.bind` set to `0.0.0.0` you can open `http://<server-ip>:8765` on the
LAN. The Host header is checked: loopback, the `ui.bind` address and any name in
`ui.hosts` are accepted, and a bare IP is accepted on a `0.0.0.0` bind.

8765 is a default, not a constant: `ui.port` in `/etc/xtrachain/xtrachain.json`
moves the UI to any free port (or `xtrachain gui -p N` for one run), and `ui.bind`
says which address it listens on. The address is only half of it — a firewall
still has to let the port through. On a host with firewalld enabled, open that
one port and nothing else:

```bash
firewall-cmd --add-port=8765/tcp --permanent   # your ui.port, if you changed it
firewall-cmd --reload
firewall-cmd --list-ports                      # 8765/tcp
```

Set the password before the port is reachable, and restart the service after
editing `ui.port` or `ui.bind` (`systemctl restart xtrachain`). Without
firewalld, nothing else is needed: the port is open as soon as it is bound.

The UI has its own sign-in page, `/login`, so the browser's credential dialog
never appears:

| | Default | Where it is changed |
| --- | --- | --- |
| user | `admin` | `ui.user`, or `xtrachain passwd --user NAME` |
| password | `admin` until the first sign-in | the change form, or `xtrachain passwd` |

A fresh install starts as **admin / admin**, and every page but the change form
answers `password change required` until a new one is saved. Saving it keeps you
signed in.

The new password needs **at least 10 characters, mixing three of** lower case,
upper case, digits and symbols. `admin123` is refused; `Xtra-backup-2026` is
fine, and `xtrachain passwd` applies the same rule.

A sign-in lasts 12 hours and is renewed as you use the UI; `/logout` ends it.
Scripts can use HTTP basic auth (`curl -u admin:the-password …`), which creates
no session.

Set the password from a shell instead, before the port is on the LAN:

```bash
sudo xtrachain passwd                # prompts twice, no echo
sudo xtrachain passwd --user admin   # also the way back in after a forgotten one
```

No restart is needed: the next request uses the new record. The password is in
neither the config nor clear text anywhere — `/var/backups/mysql/.xtrachain/ui-passwd.json`
(mode `0600`) holds the user, a random salt and a PBKDF2-SHA256 hash, and an
upgrade never resets it.

`ui.auth_token` is the older shared-secret login and still works: when it is set
it is the password (with `ui.user`), and both the change form and `xtrachain
passwd` refuse to touch it. `"ui": { "auth": false }` removes the login
entirely — anyone who can reach the port can then restore over your data, so
keep that for a loopback bind or a firewalled port.

### 7. First backup

In the UI: **Full backup**. Or:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json full
```

Storing the MySQL password is what unlocks these buttons on a fresh install
(see step 4).

Every job answers with a notice at the top right: green **finished**, red
**failed**, gone in a few seconds, with the job log one click away. Then
**Validate** the row: it stages and prepares the chain and reports that it is
restorable. **Delete** removes that one backup, with the same notice and job
log; a full backup that later increments were taken from is refused until those
increments are deleted first, because the chain would have no base left.

The status column says what a backup really is: **running** (amber) while its
job is writing it, **ok** once it recorded itself, **failed** when the job
exited non-zero, and **incomplete** for a directory a job left half-written,
which cannot be restored.

---

## The service account and sudo

The service runs as `xtrachain`, not `root` and not `mysql`. Being in the `mysql`
group is enough to read a datadir that is `750` and owned by `mysql:mysql`.

A restore replaces the datadir under a running server, so two steps need root:
moving the old datadir aside (its parent belongs to root) and giving the restored
files back to their owner. Both go through one helper that takes the path and
the owner from the config, so no datadir is written into sudoers:

```bash
cat /etc/sudoers.d/xtrachain
# xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, …
# xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *
visudo -cf /etc/sudoers.d/xtrachain     # syntax check
```

`xtrachain-datadir move-aside <datadir>` renames the datadir to
`<datadir>.pre-restore-<stamp>` and puts an empty directory back, which is what
`--copy-back` needs. `xtrachain-datadir chown <datadir> <owner>` hands the
restored files to `datadir_owner`. The helper refuses anything that is not a
plain directory with a sensible parent and a plain `user:group`, so changing
`datadir` or `datadir_owner` never needs a sudoers edit. **Validate** checks both
steps, so a chain that validates is one that can be restored.

If the database service is not called `mysqld`, change the name in both places:
`mysql_restart_command` in the config and the `systemctl` line in the sudoers
file. For a service called `mysql`:

```json
"mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysql"]
```

```
xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysql, /usr/bin/systemctl start mysql
```

Remove `datadir_owner` from the config to skip the ownership change, when the
service account already owns the datadir. Without the restart rule a restore
still completes; the job log says MySQL was not restarted and prints the command
to run.

To use another account, set `User=` in
`/usr/lib/systemd/system/xtrachain.service`, give it the same sudoers line and
the ownership of `/var/backups/mysql`, `/var/log/xtrachain` and `/etc/xtrachain`.

---

## Using the UI

1. **Config** → backup root, datadir, MySQL user and password → **Save**.
2. **Full backup** once, to start a chain.
3. Tick **Run backups automatically** → **Save**.
4. **Validate** on a row to prove the chain is restorable.
5. **Restore** on a row → target datadir → **Restore**.

Backups are listed ten per page, newest first. Every row has a download icon in
its **Log** column that saves that backup's own log as `<backup-name>.log`; a
dash means no log was kept.

The **Stored** column says how each backup was written: `plain`, or the
compressor and cipher it used (`zstd`, `lz4`, `AES128`, `AES192`, `AES256`). It
comes from that backup's own metadata, so a row keeps showing what is really on
disk after the config changes.

**Job log** shows one job at a time: the one you started (full, incremental,
validate, restore). Starting another replaces the panel, and **Download log**
saves exactly the job on screen. xtrabackup's duplicate `Done: Copying` lines
are dropped, so a long chain does not double the size of the log.

### Restore point in time

Enter a date and time under **Restore point in time** and press **Search**: it
shows the backup a restore would use, how far away it is and its LSN, with
**Restore this…** to open the restore form for it. A tie goes to the earlier
backup. From the CLI:

```bash
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`--at` also accepts `now` or a unix timestamp.

### What a restore does

- stages a copy of the chain and prepares it; the live chain is not modified;
- checks that the prepared data ends at the LSN of the backup you asked for and
  stops before writing anything if it does not;
- moves the current datadir to `<datadir>.pre-restore-YYYYmmdd-HHMMSS`;
- copies the prepared data back, sets `datadir_owner`, and restarts MySQL;
- marks the chain as reset: the next backup is a full one.

---

## Compression and encryption

Both are xtrabackup's own, applied to the full backup and every increment:

```json
"compress": "zstd",
"encrypt": "AES256",
"encrypt_key_file": "/etc/xtrachain/xtrachain-backup.key"
```

`compress` is `none`, `zstd` or `lz4`; `encrypt` is `none`, `AES128`, `AES192`
or `AES256`. Any other value stops the save instead of failing hours later
during a backup. XtraBackup 8.0 removed `quicklz`, so a config that still says
`quicklz` is read as `zstd` rather than refusing to start.

The key file is created on the first encrypted backup: exactly as many
characters as the algorithm needs (`16`, `24` or `32`) and no trailing newline,
because a line ending makes the key the wrong size and xtrabackup refuses it. By
default it is `xtrachain-backup.key` beside the config; point
`encrypt_key_file` at a file you already manage to use your own key.

Each backup records the algorithm and the key file it was written with, so an
old chain still opens after the setting changes, and a restore decrypts before
it decompresses. **Keep a copy of the key elsewhere**: without it the encrypted
backups cannot be read, and `validate` says so before anything is restored.

```bash
sudo cat /etc/xtrachain/xtrachain-backup.key     # store this somewhere else
```

The package requires `zstd` and `lz4` so a restore can always unpack a chain.

---

## CLI

```
xtrachain full                                      full backup
xtrachain inc                                       incremental since the newest backup
xtrachain prepare -b NAME                           prepare in place (ends the chain)
xtrachain verify [-b NAME]                          check the chain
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

Run the CLI as the service account, so the files it writes keep the right owner:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json list
sudo XTRACHAIN_CONFIG=/etc/xtrachain/xtrachain.json xtrachain status
```

---

## Configuration reference

| Key | Default | Meaning |
| --- | --- | --- |
| `xtrabackup_bin` | `xtrabackup` | binary to run |
| `backup_root` | required | where chains are written |
| `datadir` | — | the MySQL datadir |
| `defaults_file` | — | `--defaults-file` for xtrabackup |
| `user` | — | MySQL user for backups |
| `socket` | `my.cnf`, else `<datadir>/mysql.sock` | MySQL socket |
| `log_file` | — | service log |
| `parallel` | — | xtrabackup threads |
| `compress` | `none` | `none`, `zstd`, `lz4` |
| `encrypt` | `none` | `none`, `AES128`, `AES192`, `AES256` |
| `encrypt_key_file` | `xtrachain-backup.key` beside the config | raw key, one line, mode `600` |
| `extra_args` | `[]` | extra xtrabackup arguments |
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
| `ui.auth_token` | — | fixed login password; overrides the stored record |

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

The staging copy needs room for one full chain. On SELinux hosts label the
backup root:

```bash
sudo semanage fcontext -a -t mysqld_db_t "/var/backups/mysql(/.*)?"
sudo restorecon -Rv /var/backups/mysql
```

---

## Update

```bash
cd /tmp
curl -fLO https://github.com/Roaphy/xtrachain/releases/latest/download/xtrachain-0.3.1-1.el9.noarch.rpm   # the el8 file on EL8
sudo dnf -y upgrade ./xtrachain-0.3.1-1.el9.noarch.rpm
sudo systemctl restart xtrachain
```

The same on Debian or Ubuntu:

```bash
cd /tmp
curl -fLO https://github.com/Roaphy/xtrachain/releases/latest/download/xtrachain_0.3.1-1_all.deb
sudo apt install ./xtrachain_0.3.1-1_all.deb
sudo systemctl restart xtrachain
```

The config, the keys, the UI password and the backups are not part of the
package, so they survive the upgrade. `dnf` keeps your
`/etc/xtrachain/xtrachain.json` and writes a `.rpmnew` beside it only if the
shipped default changed. Restart between jobs, not during one: a restart stops
the running job.

Upgrading from 0.2.0 moves the service account from `mysql` to `xtrachain`, and
the package fixes the ownership of `/var/backups/mysql`, `/var/log/xtrachain` and
`/etc/xtrachain` for you. 0.2.1 replaces the old generated token with a stored
password: the first sign-in is **admin / admin** and must be changed right there,
or set first with `sudo xtrachain passwd`.

One name, `xtrachain`. The command, the modules and the state directory all
carry it — `/usr/bin/xtrachain`, `lib/Xtrachain`, `<backup_root>/.xtrachain` —
and an upgrade keeps the config, the stored UI password and the backups.

---

## Troubleshooting

**Forgotten UI password** — `sudo xtrachain passwd` sets a new one for the
record on this host; the next request uses it, no restart needed.

**Restore refused** — `target outside restore_roots`: add that directory to
`restore_roots`. `datadir is not empty`: pass `--force` or pick an empty
directory.

**Backups fail with access denied** — the backup user is missing a grant from
step 3; `SHOW GRANTS FOR 'bck_user'@'localhost'` shows what it has. A password
also has to be set in *Config* or in `MYSQL_PWD`. If the log still says `(using password: NO)`, the
stored password cannot be decrypted because its key is unreadable by the service
account:

```bash
sudo chown xtrachain:mysql /etc/xtrachain.key
sudo chmod 0600 /etc/xtrachain.key
sudo systemctl restart xtrachain
```

**`cannot write log file /var/log/xtrachain/xtrachain.log: Permission denied`** — the
service is running an old copy of the program, usually one installed by hand in
`/usr/local/bin` before the package, whose jobs run as `mysql` and cannot write
the log the package gives to `xtrachain`:

```bash
ps -o user,args -p "$(systemctl show -p MainPID --value xtrachain)"
sudo systemctl stop xtrachain
sudo mv /usr/local/bin/xtrachain /root/xtrachain.stale 2>/dev/null
sudo rm -rf /usr/local/lib/Xtrachain   # modules from a hand install
sudo chown -R xtrachain:mysql /var/backups/mysql /var/log/xtrachain
sudo systemctl start xtrachain
```

The last command must show user `xtrachain` and
`/usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain gui`.

---

## Build and test

```bash
sudo dnf install -y rpm-build git tar gzip
git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
packaging/build-rpm.sh
sudo dnf -y install ./rpmbuild/RPMS/noarch/xtrachain-0.3.1-1.*.rpm
```

The Debian package builds without dpkg: `packaging/build-deb.sh` writes
`debbuild/xtrachain_0.3.1-1_all.deb` with `ar` and `tar` when `dpkg-deb` is not
installed, and with `dpkg-deb` when it is. Install it with
`sudo apt install ./debbuild/xtrachain_0.3.1-1_all.deb`.

On an EL9 host, `RPMBUILD_DIST=.el8 packaging/build-rpm.sh` tags a build for
RHEL 8. The spec is the source of truth for the version, and CI builds the same
package on every push inside an EL8 and an EL9 container.

The suite needs only perl — `t/mock/xtrabackup` stands in for the real binary:

```bash
prove -Ilib -It/lib t
for f in t/*.t; do perl -Ilib -It/lib "$f" || break; done   # same, one file at a time
```

### Install without the package

Only for a host without rpm or dnf. Keep `bin/`, `lib/` and `assets/` together
and start the program through a wrapper — a copy of `bin/xtrachain` in
`/usr/local/bin` does not work, because it looks for the library next to itself:

```bash
git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
sudo install -d /opt/xtrachain
sudo cp -r bin lib assets /opt/xtrachain/
printf '#!/bin/sh\nexec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"\n' \
  | sudo tee /usr/local/bin/xtrachain >/dev/null
sudo chmod 755 /usr/local/bin/xtrachain
```

Then follow steps 3 to 7, using `/etc/xtrachain.json` and
`/usr/local/bin/xtrachain` in the unit file.

---

## Licence

MIT — see [LICENSE](LICENSE).
