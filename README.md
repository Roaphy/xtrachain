# xtrachain

Backup chain manager for Percona XtraBackup: one full backup plus any number of
incrementals, a local web UI and a scheduler. Core Perl only — no CPAN, no Node,
no build step.

```bash
xtrachain gui                              # web UI on http://127.0.0.1:8765
xtrachain full                             # a full backup
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`xtrachain` and `xbm` are the same command. The package installs both.

What it does:

- full and incremental backups, with the chain checked by LSN before it is used;
- **Validate**: prepares a copy of a chain and proves it is restorable;
- **Restore** by backup name or by time (the nearest backup wins);
- optional compression (`zstd`, `lz4`) and AES encryption of a chain;
- retention (keep N chains, delete older than N days);
- scheduler: an incremental every 15 minutes, a full every 7 days;
- encrypted MySQL password in the config;
- web UI on loopback with a login, plus the same actions on the CLI.

---

## Requirements

- RHEL, Rocky Linux, AlmaLinux or Oracle Linux 8 or 9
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

The RPM requires `perl`, so `dnf` pulls it in, but a minimal image often needs it
named here to be sure.

### 2. The xtrachain package

Online:

```bash
cd /tmp
curl -fLO https://github.com/Roaphy/xtrachain/releases/download/0.2.4/xtrachain-rpm.zip
python3 -m zipfile -e xtrachain-rpm.zip .
dnf -y install ./xtrachain-0.2.4-1.el9.noarch.rpm     # el8 on RHEL 8
```

The package is noarch perl, so the release carries one build per major release:
`xtrachain-0.2.4-1.el9.noarch.rpm` and `xtrachain-0.2.4-1.el8.noarch.rpm`. Take
the `el8` one on RHEL, Rocky, Alma or Oracle Linux 8.

Offline, with the RPM already copied to the host:

```bash
dnf -y localinstall ./xtrachain-0.2.4-1.el9.noarch.rpm     # el8 on RHEL 8
```

`dnf install ./file.rpm`, `dnf upgrade ./file.rpm` and `dnf localinstall ./file.rpm`
all work and resolve the dependencies; use `install` for the first time and
`upgrade` after that. `rpm -ivh` also installs the file but not its
dependencies.

The package installs:

| Path | What |
| --- | --- |
| `/opt/xtrachain` | the program, its modules and the UI |
| `/usr/bin/xtrachain`, `/usr/bin/xbm` | the commands |
| `/etc/xtrachain/xtrachain.json` | the config (`%config(noreplace)`) |
| `/etc/sudoers.d/xtrachain` | the restart, and the helper that moves the datadir |
| `/usr/lib/systemd/system/xtrachain.service` | the service |
| `/var/backups/mysql`, `/var/log/xbm` | backups and log, owned by `xtrachain` |

It creates the system account `xtrachain` (member of the `mysql` group) and does
not start the service.

```bash
xtrachain --version        # xtrachain 0.2.4
xtrachain --help
```

### 3. MySQL backup user

```sql
CREATE USER 'backup'@'localhost' IDENTIFIED BY 'change-me';
GRANT RELOAD, LOCK TABLES, PROCESS, REPLICATION CLIENT ON *.* TO 'backup'@'localhost';
FLUSH PRIVILEGES;
```

### 4. Configure

Edit `/etc/xtrachain/xtrachain.json`:

```json
{
  "xtrabackup_bin": "xtrabackup",
  "backup_root": "/var/backups/mysql",
  "datadir": "/var/lib/mysql",
  "defaults_file": "/etc/mysql/my.cnf",
  "user": "backup",
  "log_file": "/var/log/xbm/xbm.log",
  "parallel": 2,
  "compress": "none",
  "encrypt": "none",
  "encrypt_key_file": "",
  "extra_args": ["--no-version-check"],
  "schedule": { "enabled": true, "inc_every_minutes": 15, "full_every_days": 7 },
  "retention": { "full_backups": 3, "max_age_days": 14 },
  "restore_backup": 1,
  "datadir_owner": "mysql:mysql",
  "restore_roots": ["/var/lib"],
  "mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysqld"],
  "ui": { "bind": "127.0.0.1", "port": 8765 }
}
```

Set `datadir` and `defaults_file` to the values on this host. Point
`restore_roots` at the directories a restore may write to — the datadir's parent
by default.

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
the `mysql` group; the datadir has to let that group in as well. On a host whose
datadir is, say, `/mysql/data`:

```bash
sudo usermod -aG mysql xtrachain     # the package already does this
sudo chown -R mysql:mysql /mysql/data
sudo chmod 750 /mysql/data           # owner rwx, group r-x, others none
sudo systemctl restart xtrachain     # a new group is only seen by a new process
```

`700` on the datadir locks everyone but `mysql` out, so a backup stops with a
message naming these commands. Check it from the service account:

```bash
sudo -u xtrachain test -r /mysql/data/mysql.ibd \
  && echo "the service account can read the datadir"
```

Keep the file readable by the service account only:

```bash
sudo chown xtrachain:xtrachain /etc/xtrachain/xtrachain.json
sudo chmod 640 /etc/xtrachain/xtrachain.json
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json list
```

The MySQL password is not written here in clear. Type it once in the UI
(*Config → MySQL password*); it is stored encrypted in `password_enc`, and the
key is `xtrachain.key` beside the config (`0600`). Or leave it empty and set
`MYSQL_PWD` in the service environment.

### 5. Service

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now xtrachain
systemctl status xtrachain
journalctl -u xtrachain -n 20 --no-pager
```

The service runs as `xtrachain` with `XBM_CONFIG=/etc/xtrachain/xtrachain.json`.

### 6. Log in

Open `http://127.0.0.1:8765` on the server, or from your workstation through a
tunnel:

```bash
ssh -N -L 8765:127.0.0.1:8765 root@dbserver
```

With `ui.bind` set to `0.0.0.0` you can open `http://<server-ip>:8765` directly
on the LAN. The Host header is checked, so the address the browser uses has to
be loopback, the `ui.bind` address, or a name listed in `ui.hosts`; a bare IP
address is always accepted on a `0.0.0.0` bind, a DNS name has to be in
`ui.hosts`.

The UI has its own sign-in page, `/login`, so the browser's credential dialog
never appears:

| | Default | Where it is changed |
| --- | --- | --- |
| user | `admin` | `ui.user`, or `xtrachain passwd --user NAME` |
| password | `admin` until the first sign-in | the change form, or `xtrachain passwd` |

A fresh install starts as **admin / admin**, and everything but the change form
answers `password change required`: the first page after signing in is **Set a
new password**, and the rest of the UI is served once one is saved. Saving it
keeps you signed in, so the UI opens straight away instead of asking again.

The new password needs **at least 10 characters, mixing three of**: lower case,
upper case, digits, symbols. `admin123` is refused; `Xtra-backup-2026` is fine.
The same rule applies to `xtrachain passwd`. The stored record lives outside the
package, so an upgrade never resets it.

A sign-in lasts 12 hours and is renewed as you use the UI; `/logout` ends it.
Scripts can still use HTTP basic auth (`curl -u admin:the-password …`), which
creates no session.

Set the password from a shell instead, before you open the UI, if the port is
already on the LAN:

```bash
sudo xtrachain passwd
```

It prompts twice without echoing, stores the hash and names the user it was set
for. No restart is needed: the next request uses the new record. The same
command is the way back in after a forgotten password:

```bash
sudo xtrachain passwd --user admin
```

The password is not in the config and not in clear anywhere: the state
directory holds `/var/backups/mysql/.xbm/ui-passwd.json` (mode `0600`) with the
user, a random salt and a PBKDF2-SHA256 hash. The service log says who the login
is, and whether the default is still in place:

```bash
journalctl -u xtrachain -n 20 --no-pager | grep 'UI login'
```

`ui.auth_token` in the config is the older shared-secret login and still works:
when it is set, it is the password (with `ui.user`), and both the change form
and `xtrachain passwd` refuse to touch it. Setting `"auth": false` removes the
login entirely — anyone who can reach the port can then restore over your data,
so keep that for a loopback bind or a firewalled port.

### 7. First backup

In the UI: **Full backup**. Or:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json full
```

Every job answers with a notice at the top right: green **finished**, red
**failed**, cleared on its own after a few seconds, and the job log is one click
away when something goes wrong.

Then **Validate** the row: it stages and prepares the chain and reports that it
is restorable.

---

## The service account and sudo

The service runs as `xtrachain`, not `root` and not `mysql`. It is a member of
the `mysql` group, which is enough to read the datadir when the directory is
`750` and owned by `mysql:mysql` (step 4). A host where the datadir is still
`700` stops a backup with the `usermod` and `chmod 750` commands in the job
log, so nothing has to be guessed from a bare "Permission denied".

A restore replaces the datadir under a running server, so two steps need root:
moving the old datadir aside (the directory above it belongs to root), and
giving the restored files back to their owner. Both go through one small helper
that takes the path and the owner from the config, so no datadir is written into
sudoers:

```bash
cat /etc/sudoers.d/xtrachain
# xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, ...
# xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *
visudo -cf /etc/sudoers.d/xtrachain     # syntax check
```

`xtrachain-datadir move-aside <datadir>` renames the datadir to
`<datadir>.pre-restore-<stamp>` and puts an empty directory back, which is what
`--copy-back` needs. `xtrachain-datadir chown <datadir> <owner>` hands the
restored files to `datadir_owner`. The helper refuses anything that is not a
plain directory with a sensible parent and a plain `user:group`, so changing
`datadir` or `datadir_owner` in the config never needs a sudoers edit.
Validation checks both steps, so **Validate** passing means the chain can also
be restored.

If the database service is not called `mysqld`, change the name in
`mysql_restart_command` and on the `systemctl` rule:

The config runs it as
`["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysqld"]`. If your
service is called `mysql`, change `mysqld` in both places:

```json
"mysql_restart_command": ["/usr/bin/sudo", "-n", "/usr/bin/systemctl", "restart", "mysql"]
```

```
xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysql, /usr/bin/systemctl start mysql
```

The ownership change uses the same `sudo -n` through the helper, with both the
datadir and the owner from the config. Remove `datadir_owner` from the config to
skip it, when the service account already owns the datadir.

To use another account, set `User=` in
`/usr/lib/systemd/system/xtrachain.service`, give it the same sudoers line and
the ownership of `/var/backups/mysql`, `/var/log/xbm` and `/etc/xtrachain`.
Without the rule the restore still completes; the job log says MySQL was not
restarted and prints the command to run.

---

## Configuration reference

| Key | Default | Meaning |
| --- | --- | --- |
| `xtrabackup_bin` | `xtrabackup` | binary to run |
| `backup_root` | `/var/backups/mysql` | where chains are written |
| `datadir` | `/var/lib/mysql` | the MySQL datadir |
| `defaults_file` | — | `--defaults-file` for xtrabackup |
| `user` | — | MySQL user for backups |
| `socket` | `my.cnf`, else `<datadir>/mysql.sock` | MySQL socket; `mysql -Nse 'select @@socket'` |
| `log_file` | `/var/log/xbm/xbm.log` | service log |
| `parallel` | `2` | xtrabackup threads |
| `compress` | `none` | `none`, `zstd`, `lz4` |
| `encrypt` | `none` | `none`, `AES128`, `AES192`, `AES256` |
| `encrypt_key_file` | `xtrachain-backup.key` beside the config | the raw key file, one line, mode `600` |
| `extra_args` | `[]` | extra xtrabackup arguments |
| `stage_root` | `backup_root/.stage` | staging copies for validate/restore |
| `state_dir` | `backup_root/.xbm` | schedule, job history, job logs, UI token |
| `schedule.enabled` | `true` | run backups automatically |
| `schedule.inc_every_minutes` | `15` | incremental interval |
| `schedule.full_every_days` | `7` | full backup interval |
| `retention.full_backups` | `3` | chains to keep |
| `retention.max_age_days` | — | delete chains older than this |
| `restore_backup` | `1` | keep the old datadir as `datadir.pre-restore-*` |
| `restore_roots` | parent of `datadir` | where a restore may write |
| `datadir_owner` | — | owner given to a restored datadir, e.g. `mysql:mysql` |
| `mysql_restart_command` | `[]` | argv run after a restore; `[]` never restarts |
| `ui.bind` | `127.0.0.1` | UI address; `0.0.0.0` listens everywhere |
| `ui.port` | `8765` | UI port |
| `ui.hosts` | `[]` | DNS names the UI is served under, e.g. `["db.example.com"]` |
| `ui.auth` | `true` | require a login |
| `ui.user` | `admin` | login name a fresh install starts with |
| `ui.auth_token` | — | fixed login password; overrides the stored record |

### Backup encryption

`encrypt` turns on xtrabackup's own backup encryption, for the full backup and
every increment. It works together with compression:

```json
"compress": "zstd",
"encrypt": "AES256",
"encrypt_key_file": "/etc/xtrachain/xtrachain-backup.key"
```

The key file is created on the first encrypted backup: exactly as many
characters as the algorithm needs (`16`, `24` or `32`) and no trailing newline,
because a line ending makes the key the wrong size and xtrabackup refuses it.
Point `encrypt_key_file` at a file you already manage to use your own key.

A backup records the algorithm and the key file it was written with, so an old
chain still opens after the setting changes, and a restore decrypts before it
decompresses. **Keep a copy of the key elsewhere**: without it the encrypted
backups cannot be read, and `validate` says so before anything is restored.

```bash
sudo cat /etc/xtrachain/xtrachain-backup.key     # store this somewhere else
```

The package requires `zstd` and `lz4`, the two compressors XtraBackup 8.0 has,
so a restore can always unpack a chain. XtraBackup 8.0 removed `quicklz`, so a
config that still says `compress: quicklz` is read as `zstd` instead of failing.

---

## Update

```bash
cd /tmp
curl -fLO https://github.com/Roaphy/xtrachain/releases/latest/download/xtrachain-rpm.zip
python3 -m zipfile -e xtrachain-rpm.zip .
sudo dnf -y upgrade ./xtrachain-0.2.4-1.el9.noarch.rpm     # el8 on RHEL 8
sudo systemctl restart xtrachain
```

The config, the key, the UI password and the backups are not part of the
package, so they survive the upgrade. `dnf` keeps your `/etc/xtrachain/xtrachain.json`
and writes a `.rpmnew` beside it only if the shipped default changed. Restart
the service between jobs, not during one: a restart stops the running job.

Upgrading from 0.2.0 moves the service account from `mysql` to `xtrachain`; the
package fixes the ownership of `/var/backups/mysql`, `/var/log/xbm` and
`/etc/xtrachain` for you.

0.2.1-4 replaces the generated login token in `.xbm/ui-token` with a stored
password. The old token stops working: the first sign-in after the upgrade is
**admin / admin**, and it has to be changed right there — or set first with
`sudo xtrachain passwd`.

---

## Using the UI

1. **Config** → backup root, datadir, MySQL user and password → **Save**.
2. **Full backup** once, to start a chain.
3. Tick **Run backups automatically** → **Save**.
4. **Validate** on a row to prove the chain is restorable.
5. **Restore** on a row → target datadir → **Restore**.

**Job log** shows one job at a time: the one you started (full, incremental,
validate, restore). Starting another job replaces the panel instead of adding
to it, and **Download log** saves exactly the job on screen as `<job-id>.log`.

Every row in the backups table has a download icon in its **Log** column: one
click saves that backup's own log as `<backup-name>.log`. A backup is named
after the job that made it, so the icon and the name match, and a dash means no
log was kept for that backup.

xtrabackup writes two note lines for every file it copies. The log keeps the
`Copying` line and drops the duplicate `Done: Copying` echo, so a long chain
does not double the size of the job log.

Backups are listed ten per page, newest first.

The **Stored** column says how each backup was written: `plain`, or the
compressor and the cipher it used (`zstd`, `lz4`, `AES128`, `AES192`,
`AES256`). It is read from that backup's own metadata, so a row keeps showing
what is really on disk after the config changes.

### Restore point in time

Enter a date and time under **Restore point in time** and press **Search**. It
shows the backup a restore would use, how far away it is and its LSN, with
**Restore this…** to open the restore form for it. A tie goes to the earlier
backup.

From the CLI:

```bash
xtrachain restore --at '2026-12-04 20:30' -d /var/lib/mysql-restore
```

`--at` also accepts `now` or a unix timestamp.

### What a restore does

- stages a copy of the chain and prepares it; the live chain is not modified;
- checks that the prepared data ends at the LSN of the backup you asked for,
  and stops before writing anything if it does not;
- moves the current datadir to `<datadir>.pre-restore-YYYYmmdd-HHMMSS`;
- copies the prepared data back, sets `datadir_owner`, and restarts MySQL;
- marks the chain as reset: the next backup is a full one.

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
xtrachain passwd                                    set the web UI password
xtrachain gui                                       web UI + scheduler
```

Options: `-c/--config`, `-b/--backup`, `-d/--datadir`, `-k/--keep`, `--at`,
`-n/--dry-run`, `-f/--force`, `--restart`, `--no-restart`, `-y/--yes`,
`-p/--port`, `--bind`, `--user`, `--no-schedule`, `-v/--verbose`, `-h/--help`,
`-V/--version`. Exit codes: `0` ok, `1` failure, `2` usage or config error.

Run the CLI as the service account:

```bash
sudo -u xtrachain xtrachain -c /etc/xtrachain/xtrachain.json list
sudo XBM_CONFIG=/etc/xtrachain/xtrachain.json xtrachain status
```

---

## Files and permissions

| Path | Owner | Mode |
| --- | --- | --- |
| `/opt/xtrachain`, `/usr/bin/xtrachain`, `/usr/bin/xbm` | `root:root` | `755` |
| `/etc/xtrachain/xtrachain.json` | `xtrachain:xtrachain` | `640` |
| `/etc/xtrachain/xtrachain.key` | `xtrachain:xtrachain` | `600` |
| `/etc/sudoers.d/xtrachain` | `root:root` | `440` |
| `/var/backups/mysql` | `xtrachain:mysql` | `750` |
| `/var/backups/mysql/.xbm` | `xtrachain:mysql` | `700` |
| `/var/backups/mysql/.xbm/ui-passwd.json` | `xtrachain:mysql` | `600` |
| `/var/log/xbm/xbm.log` | `xtrachain:mysql` | `640` |
| `/etc/xtrachain/xtrachain-backup.key` | `xtrachain:xtrachain` | `600` |
| restored datadir | `mysql:mysql` | `750` |

The staging copy needs room for one full chain. On SELinux hosts label the
backup root:

```bash
sudo semanage fcontext -a -t mysqld_db_t "/var/backups/mysql(/.*)?"
sudo restorecon -Rv /var/backups/mysql
```

---

## Troubleshooting

**Forgotten UI password** — `sudo xtrachain passwd` sets a new one for the
record on this host; the next request uses it and the service does not need a
restart.

**Restore refused** — `target outside restore_roots`: add that directory to
`restore_roots`. `datadir is not empty`: pass `--force` or pick an empty
directory.

**Backups fail with access denied** — the MySQL user needs `RELOAD`,
`LOCK TABLES`, `PROCESS` and `REPLICATION CLIENT`, and a password must be set in
*Config* or in `MYSQL_PWD`. If the log still says `(using password: NO)`, the
stored password cannot be decrypted because the key file is not readable by the
service account:

```bash
grep password_key_file /etc/xtrachain/xtrachain.json
sudo chown xtrachain:mysql /etc/xtrachain.key
sudo chmod 0600 /etc/xtrachain.key
sudo systemctl restart xtrachain
```

**`cannot write log file /var/log/xbm/xbm.log: Permission denied`** — the
service is still running an old copy of the program, usually one installed by
hand in `/usr/local/bin` before the package. Jobs from it run as `mysql` and
cannot write the log the package now gives to `xtrachain`. Check and replace it:

```bash
ps -o user,args -p "$(systemctl show -p MainPID --value xtrachain)"
ls -l /usr/local/bin/xbm /usr/local/lib/XBM 2>/dev/null
sudo systemctl stop xtrachain
sudo mv /usr/local/bin/xbm /root/xbm.stale 2>/dev/null
sudo rm -rf /usr/local/lib/XBM
sudo chown -R xtrachain:mysql /var/backups/mysql /var/log/xbm
sudo systemctl start xtrachain
ps -o user,args -p "$(systemctl show -p MainPID --value xtrachain)"
```

The last command must show user `xtrachain` and
`/usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xbm gui`.

---

## Build the RPM yourself

```bash
sudo dnf install -y rpm-build git tar gzip
git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
packaging/build-rpm.sh
sudo dnf -y install ./rpmbuild/RPMS/noarch/xtrachain-0.2.4-1.*.rpm
```

On an EL9 host, `RPMBUILD_DIST=.el8 packaging/build-rpm.sh` tags a build for
RHEL 8; the payload is noarch perl, so the files are the same. CI builds each
release inside its own EL8 and EL9 container, which is where the released
packages come from.

The spec is the source of truth for the version. CI builds the same package on
every push and attaches it to each tagged release.

### Install without the package

Only for a host without rpm/dnf. Keep `bin/`, `lib/` and `assets/` together and
start the program through a wrapper — a copy of `bin/xbm` in `/usr/local/bin`
does not work, because it looks for the library next to itself:

```bash
git clone https://github.com/Roaphy/xtrachain.git
cd xtrachain
sudo install -d /opt/xtrachain
sudo cp -r bin lib assets /opt/xtrachain/
printf '#!/bin/sh\nexec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xbm "$@"\n' \
  | sudo tee /usr/local/bin/xtrachain >/dev/null
sudo ln -sf /usr/local/bin/xtrachain /usr/local/bin/xbm
sudo chmod 755 /usr/local/bin/xtrachain
```

Then follow steps 3 to 7, using `/etc/xtrachain.json` and
`/usr/local/bin/xtrachain` in the unit file.

---

## Tests

```bash
prove -Ilib -It/lib t
```

`t/mock/xtrabackup` stands in for the real binary, so the whole suite runs
without MySQL or Percona packages.

---

## Licence

MIT — see [LICENSE](LICENSE).
