Name:           xtrachain
Version:        0.3.2
Release:        1%{?dist}
Summary:        Percona XtraBackup chain manager with a local web UI

License:        MIT
URL:            https://github.com/Roaphy/xtrachain
Source0:        %{name}-%{version}.tar.gz

# Builds on EL8 and EL9 alike: noarch, core perl only, and every Requires below
# is a package both releases carry.
BuildArch:      noarch
BuildRequires:  tar
BuildRequires:  gzip

# The tool installs under /opt and is run through /usr/bin/xtrachain, so rpm's perl
# generator would demand perl(Xtrachain::Config) and friends, which nothing provides.
# Every dependency is therefore stated here instead.
AutoReq:        no
Requires:       perl-interpreter
# a minimal image can have perl-interpreter without the `perl` the wrapper calls
Requires:       perl
Requires:       perl(JSON::PP)
Requires:       perl(Digest::SHA)
Requires:       perl(MIME::Base64)
Requires:       openssl
# xtrabackup's --compress/--decompress uses these two tools; without them a
# compressed chain cannot be unpacked, and the error names neither.
Requires:       zstd
Requires:       lz4
# the dedicated account and the one-command sudo rule
Requires:       shadow-utils
Requires:       sudo

%description
xtrachain manages Percona XtraBackup backup chains — one full backup plus any
number of incrementals — with a small web UI and a scheduler, so you never
hand-write xtrabackup flags and never think about --prepare.

It takes full and incremental backups, validates a chain by staging and
preparing a copy, prunes old chains, and restores by backup name or by point in
time into a bounded set of directories.

Everything is core Perl only: no CPAN, no Node, no build step.

%prep
%autosetup -n %{name}-%{version}

%build
# nothing to build

%install
install -d %{buildroot}/opt/xtrachain
cp -r bin lib assets %{buildroot}/opt/xtrachain/
find %{buildroot}/opt/xtrachain -name '*.bak' -delete
# the checkout may not carry the mode, but /usr/bin/xtrachain must be runnable
chmod 0755 %{buildroot}/opt/xtrachain/bin/xtrachain

install -d %{buildroot}%{_bindir}
# A wrapper, not a symlink and not a copy: bin/xtrachain finds lib/ and assets/
# through FindBin, which uses the directory of the script it was started from.
# Through a symlink that is /usr/bin, where there is no lib/ anywhere.
cat > %{buildroot}%{_bindir}/xtrachain <<'XTRACHAIN'
#!/bin/sh
# xtrachain: hand perl the real script and its library directory.
exec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"
XTRACHAIN
chmod 0755 %{buildroot}%{_bindir}/xtrachain

install -d %{buildroot}/usr/lib/systemd/system
install -m 644 packaging/xtrachain.service \
    %{buildroot}/usr/lib/systemd/system/xtrachain.service

install -d %{buildroot}%{_sysconfdir}/xtrachain
install -m 640 xtrabackup.example.json %{buildroot}%{_sysconfdir}/xtrachain/xtrachain.json

# The datadir swap is the one step of a restore the service account cannot do:
# the directory above the datadir belongs to root. A packaged helper performs
# just that move, and validates the path itself.
install -d -m 0755 %{buildroot}%{_libexecdir}
install -m 0755 packaging/xtrachain-datadir \
    %{buildroot}%{_libexecdir}/xtrachain-datadir

# Narrow sudo rules, for the restart after a restore, the datadir swap and the
# ownership change, and nothing else. The mode has to be exactly 0440: sudo
# silently ignores a file it thinks is writable.
install -d -m 0750 %{buildroot}%{_sysconfdir}/sudoers.d
cat > %{buildroot}%{_sysconfdir}/sudoers.d/xtrachain <<'SUDO'
# xtrachain may move the live datadir aside before a restore, give the restored
# files back to their owner, and restart the database afterwards. Nothing else
# runs as root. The helper checks every path and owner it is given, so a datadir
# that is not /var/lib/mysql, or another owner, needs no edit on this file.
xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, /usr/bin/systemctl restart mysqld.service, /usr/bin/systemctl start mysqld, /usr/bin/systemctl start mysqld.service
xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *
SUDO
chmod 0440 %{buildroot}%{_sysconfdir}/sudoers.d/xtrachain

%pre
# A dedicated, unprivileged account, in the mysql group so it can read the
# datadir without owning it.
getent group xtrachain >/dev/null || groupadd -r xtrachain
getent passwd xtrachain >/dev/null || useradd -r -g xtrachain -d /var/lib/xtrachain \
    -s /sbin/nologin -c "xtrachain backup manager" xtrachain
usermod -aG mysql xtrachain 2>/dev/null || :

# On an upgrade, stop the running service before its files are replaced, so
# the new process can bind the port instead of failing with "address already
# in use" and retrying under Restart=on-failure.
if [ "${1:-0}" -ge 2 ] && [ -d /run/systemd/system ]; then
    systemctl stop xtrachain.service >/dev/null 2>&1 || :
fi
exit 0

%post
# the service account owns its state, its backups and its log
install -d -o xtrachain -g mysql -m 0750 /var/backups/mysql /var/log/xtrachain 2>/dev/null || :
chown -R xtrachain:mysql /var/log/xtrachain 2>/dev/null || :
# an upgrade from a package that ran as mysql: the old backups stay readable and
# the new owner can write beside them
if [ "$(stat -c %U /var/backups/mysql 2>/dev/null)" != "xtrachain" ]; then
    chown -R xtrachain:mysql /var/backups/mysql 2>/dev/null || :
fi
# the state dir can have been rewritten by the old account after the chown above,
# so fix it directly instead of relying on the top-level check
for dir in /var/backups/mysql/.xtrachain /var/backups/mysql/.stage; do
    [ -d "$dir" ] && chown -R xtrachain:mysql "$dir" 2>/dev/null || :
done
# the stored MySQL password is only as readable as its key file, which older
# installs kept as mysql:mysql (the default is /etc/xtrachain/xtrachain.key)
for key in /etc/xtrachain.key /etc/xtrachain/xtrachain.key; do
    if [ -f "$key" ]; then
        chown xtrachain:mysql "$key" 2>/dev/null || :
        chmod 0600 "$key" 2>/dev/null || :
    fi
done
# the config, its key file and the UI password are written by the service
chown xtrachain:xtrachain /etc/xtrachain 2>/dev/null || :
chmod 0750 /etc/xtrachain 2>/dev/null || :
chown xtrachain:xtrachain /etc/xtrachain/xtrachain.json 2>/dev/null || :
chmod 0640 /etc/xtrachain/xtrachain.json 2>/dev/null || :
chmod 0440 /etc/sudoers.d/xtrachain 2>/dev/null || :

# The sudoers file is %config(noreplace), so an upgrade keeps the one already on
# the host and a new rule would sit unread in .rpmnew. Rewrite it from what the
# host has: the helper does both privileged datadir steps now, so an old rule
# that named one datadir for chown is dropped, and every other line the operator
# added stays. The result is checked before it replaces the live file.
SUDO=/etc/sudoers.d/xtrachain
if [ -f "$SUDO" ]; then
    TMP=$(mktemp /tmp/xtrachain-sudoers.XXXXXX 2>/dev/null) || TMP=
    if [ -n "$TMP" ]; then
        {
            echo '# xtrachain may move the live datadir aside before a restore, give the restored'
            echo '# files back to their owner, and restart the database afterwards. Nothing else'
            echo '# runs as root. The helper checks every path and owner it is given, so a datadir'
            echo '# that is not /var/lib/mysql, or another owner, needs no edit on this file.'
            grep -v 'xtrachain-datadir' "$SUDO" \
                | grep -v '^xtrachain ALL=(root) NOPASSWD: /usr/bin/chown -R ' \
                | grep -v '^# xtrachain may move the live datadir aside before a restore' \
                | grep -v '^# files back to their owner' \
                | grep -v '^# runs as root' \
                | grep -v '^# that is not /var/lib/mysql' \
                | grep -v '^# xtrachain may restart the database after a restore' \
                | grep -v '^# datadir back to mysql' \
                | grep -v '^# /var/lib/mysql, change the path on the chown line'
        } > "$TMP" 2>/dev/null || :
        echo 'xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir *' >> "$TMP"
        if visudo -cf "$TMP" >/dev/null 2>&1; then
            install -m 0440 -o root -g root "$TMP" "$SUDO"
        fi
        rm -f "$TMP"
    fi
fi
rm -f "$SUDO.rpmnew" 2>/dev/null || :
exit 0

%preun
if [ "${1:-0}" -eq 0 ]; then
    systemctl --no-reload disable --now xtrachain.service >/dev/null 2>&1 || :
fi

%postun
systemctl daemon-reload >/dev/null 2>&1 || :

%files
%license LICENSE
%doc README.md
%doc xtrabackup.example.json
%dir %attr(0750,xtrachain,xtrachain) %{_sysconfdir}/xtrachain
%config(noreplace) %attr(0640,xtrachain,xtrachain) %{_sysconfdir}/xtrachain/xtrachain.json
%config(noreplace) %attr(0440,root,root) %{_sysconfdir}/sudoers.d/xtrachain
%{_libexecdir}/xtrachain-datadir
/usr/lib/systemd/system/xtrachain.service
/opt/xtrachain

%{_bindir}/xtrachain

%changelog
* Sun Dec 13 2026 Ahmed Habeeb <ahmed@localhost> - 0.3.2-1
- Every backup row shows its Duration: the exact time for a finished backup, the
  time so far for one still being written, and a dash when nothing was recorded.
- The README says what Validate and Validate newest do, and shows the web UI.
- The web UI no longer uses inline code, the shared token is stored as a hash,
  and login lockouts survive a restart.
- Backup keys are kept per backup and can be rotated without breaking an old
  backup.
- The password rule is stricter, a session idles out, and the UI uses port 8080
  by default.
- An upgrade stops the old service before its files are replaced.
- The Perl program has the Activity page, validate, the replica setting and the
  chain rules of the Go build.
- A backup checks the datadir first and names a path the account cannot read.

* Sun Dec 07 2026 Ahmed Habeeb <ahmed@localhost> - 0.3.1-1
- Saving the configuration no longer demands a new password: the state directory
  (job history, schedule and UI password) moves with backup_root instead of
  being left behind, so the login survives a changed root.
- The staging directory and the state directory follow backup_root by default
  and are only fixed once one is typed in the form.
- Each backup row has a Delete button, with the same job log and notice as the
  other actions; a full backup that later increments were taken from is refused
  until those increments are gone, so a chain is never left without a base.
- A backup being written shows as running in amber instead of unknown, and a
  directory a job left half-written shows incomplete.
- A config that still names its log through the old name is moved to
  /var/log/xtrachain/xtrachain.log on the next start, so nothing keeps writing
  into the old directory.
- Retention defaults are 7 full chains and 30 days, 0 is refused for either, and
  the form says which rule counts chains and which counts days.
- The MySQL password is required before the first job: with neither a stored
  password nor MYSQL_PWD the UI disables every job button and says why, the API
  refuses backup, validate, restore, delete and prune with a 409 naming the
  setting, and the scheduler stays paused instead of failing a connection.
- Saving a new backup_root is all or nothing: the state directory is copied,
  the config is written, and only then is the old copy removed. A save that
  cannot write the config no longer deletes the state first and leaves the UI
  answering "password change required" with a fresh admin/admin login.
- A backup root typed with a trailing or a doubled slash is stored cleaned, so
  the staging hint no longer reads /root/bk//.stage and a value that only
  differs by a slash still counts as the default it equals.
- A backup root the service account cannot create or write is refused when the
  form is saved, with the install or chown line to run, instead of a mkdir
  permission error from inside the save. A missing root it may create is
  created by the save.
- The MySQL socket input behaves like the staging directory: it stays empty
  while the socket is found (the option file, the datadir, the usual places),
  shows that path as a hint, and only a typed value is stored in the config.
* Sun Dec 06 2026 Ahmed Habeeb <ahmed@localhost> - 0.3.0-1
- The command, the modules and the state directory carry one name:
  /usr/bin/xtrachain, lib/Xtrachain and the .xtrachain state directory.
- The listener reports itself as xtrachain in ss -p and ps, not perl, so a
  process check finds it by the command name.
- The Perl modules are Xtrachain:: from lib/Xtrachain, so the program, the
  tests and the package name everything the same way.
- Backups can be encrypted with xtrabackup's own encryption: none, AES128,
  AES192 or AES256, using a key file that is created on first use.
- Every backup records its algorithm and key file, and a restore decrypts with
  those before decompressing, so an encrypted, compressed chain opens again.
- Compression is passed as the chosen algorithm, zstd or lz4 as XtraBackup 8.0
  has them, and a config that still says quicklz is read as zstd.
- Validate no longer calls a compressed or encrypted full backup incomplete
  because ibdata1 has a different name.
- A backup now checks that the service account can read the datadir, and names
  usermod -aG mysql xtrachain and chmod 750 when it cannot.
- Every backup row has a Stored column: plain, or the compressor and cipher it
  was written with, read from that backup's own metadata.
- The package builds for RHEL 8 as well as RHEL 9, and CI builds both.
- Debian and Ubuntu are packaged too: packaging/build-deb.sh writes an
  architecture: all .deb with the same layout, unit for mysql.service, and
  maintainer scripts that create the account, directories and ownership.
* Sun Dec 06 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.3-1
- A restore no longer needs a sudoers rule that names one datadir: the packaged
  helper moves the datadir aside and gives the restored files to the configured
  owner, checking both, so another datadir or owner needs no edit.
- The MySQL socket is the configured one, else the socket line of my.cnf, else
  the one in the datadir or a usual place; it can be set in the UI.
- A backup root outside /var/backups/mysql now says which command gives the
  directory to the service account instead of failing with "Permission denied".
- The README install is a shorter numbered list, installs perl, and shows the
  offline dnf localinstall step.
* Sun Dec 06 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.2-1
- Restore moves the live datadir aside with the packaged helper instead of
  failing at "Permission denied"; validate checks that it can.
- Every backup row has a small download icon for that backup's own job log.
- The job log panel shows one job at a time; Download saves only that job.
- Job logs keep one line per copied file: xtrabackup's duplicate
  "Done: Copying" note is dropped.
- Notices for backup, validate and restore; sign-in page with a session
  cookie; password rule; stored UI password; ui.hosts; service account and
  the xtrachain command.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-11
- An upgrade now adds the restore's datadir rule to an existing
  /etc/sudoers.d/xtrachain instead of leaving it in an unread .rpmnew file,
  which is why the previous package could still fail a restore after installing.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-10
- A restore no longer dies at "Permission denied" moving the live datadir
  aside: the package ships /usr/libexec/xtrachain-datadir and allows exactly
  that move in /etc/sudoers.d/xtrachain.
- Validation now says whether the datadir can be replaced, so a chain that
  passes validation is one that can also be restored.
- Restores announce their result over the page, like backups.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-9
- A new UI password must be at least 10 characters and mix three of lower
  case, upper case, digits and symbols; admin123 is no longer accepted.
- A password change hands back a session, so the UI opens straight away
  instead of asking anyone to sign in again.
- Backup and validation results appear as notices over the page: green when a
  job finished, red when it failed, cleared on their own.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-8
- The UI signs in on its own page instead of the browser's credential dialog.
  A form post sets an HttpOnly session cookie for 12 hours, so changing the
  password no longer leaves the browser asking for credentials it does not
  have; /logout ends the session. Basic auth is still accepted for scripts.
- A page opened without a session redirects to /login, and the API answers 401
  without WWW-Authenticate, so no dialog appears over the UI.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-7
- The UI password is hashed as UTF-8 bytes, so a password with characters
  outside ASCII can be set and then used. Before, a Latin-1 character made a
  record nothing could match, and a character above U+00FF failed with a Perl
  "Wide character in subroutine entry" error shown in the page.
- A password that cannot be saved is reported in the page, and the detail goes
  to the service log instead of printing a Perl message with its file and line.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-6
- Fix the ownership of the UI password file after `xtrachain passwd` runs as
  root: a misplaced ternary made the chown act on the wrong thing, so the
  service could not read the record.
- The service no longer replaces a password file it cannot read with the
  default admin/admin; it logs the problem and refuses the login until the file
  is fixed or reset with `xtrachain passwd`.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-5
- `xtrachain passwd` and the other commands find the packaged config in
  /etc/xtrachain/xtrachain.json without -c, so setting the UI password from a
  shell works the way the README says.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-4
- The web UI login is a stored password instead of a generated token: a fresh
  install starts as admin/admin and every request but the change form is
  refused until that is replaced, so the first sign-in sets one. The password
  is kept as a PBKDF2-SHA256 hash with a random salt in the state directory
  (mode 0600), never in the config and never in clear, and `xtrachain passwd`
  sets or resets it from a shell.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-3
- The UI is reachable again when ui.bind is 0.0.0.0: the Host header is now
  accepted for an IP address of the machine, and ui.hosts lists the DNS names
  the UI is served under.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-2
- Rebuild of 0.2.1: an upgrade now also fixes the ownership of the job state
  directory and of the encrypted-password key, so the service account can read
  its password and write its logs after the switch away from mysql.
- `xtrachain --version` names the command that was run.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.1-1
- The service runs as its own xtrachain account (member of mysql) instead of
  mysql, and ships /etc/sudoers.d/xtrachain so the ownership change and the
  restart after a restore work without a password prompt; a failed command now
  says exactly what to grant.
- The package installs one command, xtrachain, so `xtrachain --version` and
  `xtrachain --help` work.
- The Job log panel can download the whole log of the job it shows.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.0-1
- The UI asks for a login, validates Host/Origin, keeps restores inside
  restore_roots and writes config, keys and job logs with private modes.
- Backups are listed ten a page, the table is no longer rebuilt on every poll,
  and the page shows its version and copyright.
- Ships as an RPM: code under /opt/xtrachain, /usr/bin/xtrachain as a wrapper, a
  hardened systemd unit and /etc/xtrachain/xtrachain.json as a config file.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.1.0-1
- First package: CLI, web UI, scheduler, encrypted password storage, restore
  with bounded targets and chain reset, optional MySQL restart after restore.
