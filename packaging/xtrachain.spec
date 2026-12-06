Name:           xtrachain
Version:        0.2.2
Release:        1%{?dist}
Summary:        Percona XtraBackup chain manager with a local web UI

License:        MIT
URL:            https://github.com/Roaphy/xtrachain
Source0:        %{name}-%{version}.tar.gz

BuildArch:      noarch
BuildRequires:  tar
BuildRequires:  gzip

# The tool installs under /opt and is run through /usr/bin/xtrachain, so rpm's perl
# generator would demand perl(Xtrachain::Config) and friends, which nothing provides.
# Every dependency is therefore stated here instead.
AutoReq:        no
Requires:       perl-interpreter
Requires:       perl(JSON::PP)
Requires:       perl(Digest::SHA)
Requires:       perl(MIME::Base64)
Requires:       openssl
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
# Through a symlink that is /usr/bin, where there is no Xtrachain/ anywhere.
cat > %{buildroot}%{_bindir}/xtrachain <<'Xtrachain'
#!/bin/sh
# xtrachain: hand perl the real script and its library directory, and tell it
# which of the two names was run so --help and errors use that name.
XTRACHAIN_PROG=$(basename "$0")
export XTRACHAIN_PROG
exec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"
Xtrachain
chmod 0755 %{buildroot}%{_bindir}/xtrachain
# the same program under the name the service and the docs use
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
# xtrachain may move the live datadir aside before a restore, restart the
# database afterwards, and give the restored datadir back to mysql. Nothing
# else runs as root. If your datadir is not /var/lib/mysql, change the path on
# the chown line to match the config: the helper takes the path as an argument.
xtrachain ALL=(root) NOPASSWD: /usr/bin/systemctl restart mysqld, /usr/bin/systemctl restart mysqld.service, /usr/bin/systemctl start mysqld, /usr/bin/systemctl start mysqld.service
xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir move-aside /*
xtrachain ALL=(root) NOPASSWD: /usr/bin/chown -R mysql\:mysql /var/lib/mysql
SUDO
chmod 0440 %{buildroot}%{_sysconfdir}/sudoers.d/xtrachain

%pre
# A dedicated, unprivileged account, in the mysql group so it can read the
# datadir without owning it.
getent group xtrachain >/dev/null || groupadd -r xtrachain
getent passwd xtrachain >/dev/null || useradd -r -g xtrachain -d /var/lib/xtrachain \
    -s /sbin/nologin -c "xtrachain backup manager" xtrachain
usermod -aG mysql xtrachain 2>/dev/null || :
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
# the host and a new rule would sit unread in .rpmnew. Add just the rule a
# restore needs; every path the host has edited stays as it is.
SUDO=/etc/sudoers.d/xtrachain
if [ -f "$SUDO" ] && ! grep -q 'xtrachain-datadir' "$SUDO" 2>/dev/null; then
    echo 'xtrachain ALL=(root) NOPASSWD: /usr/libexec/xtrachain-datadir move-aside /*' >> "$SUDO"
    if ! visudo -cf "$SUDO" >/dev/null 2>&1; then
        sed -i '/xtrachain-datadir/d' "$SUDO"
    fi
    chmod 0440 "$SUDO" 2>/dev/null || :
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
* Sun Dec 06 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.2-1
- The package ships one command, xtrachain; the old xbm name and its
  /usr/bin symlink are gone.
- Restore moves the live datadir aside with the packaged helper instead of
  failing at "Permission denied"; validate checks that it can.
- Every backup row has a small download icon for that backup's own job log.
- The job log panel shows one job at a time; Download saves only that job.
- Job logs keep one line per copied file: xtrabackup's duplicate
  "Done: Copying" note is dropped.
- Notices for backup, validate and restore; sign-in page with a session
  cookie; password rule; stored UI password; ui.hosts; service account and
  the xtrachain command.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-11
- An upgrade now adds the restore's datadir rule to an existing
  /etc/sudoers.d/xtrachain instead of leaving it in an unread .rpmnew file,
  which is why the previous package could still fail a restore after installing.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-10
- A restore no longer dies at "Permission denied" moving the live datadir
  aside: the package ships /usr/libexec/xtrachain-datadir and allows exactly
  that move in /etc/sudoers.d/xtrachain.
- Validation now says whether the datadir can be replaced, so a chain that
  passes validation is one that can also be restored.
- Restores announce their result over the page, like backups.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-9
- A new UI password must be at least 10 characters and mix three of lower
  case, upper case, digits and symbols; admin123 is no longer accepted.
- A password change hands back a session, so the UI opens straight away
  instead of asking anyone to sign in again.
- Backup and validation results appear as notices over the page: green when a
  job finished, red when it failed, cleared on their own.
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-8
- The UI signs in on its own page instead of the browser's credential dialog.
  A form post sets an HttpOnly session cookie for 12 hours, so changing the
  password no longer leaves the browser asking for credentials it does not
  have; /logout ends the session. Basic auth is still accepted for scripts.
- A page opened without a session redirects to /login, and the API answers 401
  without WWW-Authenticate, so no dialog appears over the UI.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-7
- The UI password is hashed as UTF-8 bytes, so a password with characters
  outside ASCII can be set and then used. Before, a Latin-1 character made a
  record nothing could match, and a character above U+00FF failed with a Perl
  "Wide character in subroutine entry" error shown in the page.
- A password that cannot be saved is reported in the page, and the detail goes
  to the service log instead of printing a Perl message with its file and line.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-6
- Fix the ownership of the UI password file after `xtrachain passwd` runs as
  root: a misplaced ternary made the chown act on the wrong thing, so the
  service could not read the record.
- The service no longer replaces a password file it cannot read with the
  default admin/admin; it logs the problem and refuses the login until the file
  is fixed or reset with `xtrachain passwd`.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-5
- `xtrachain passwd` and the other commands find the packaged config in
  /etc/xtrachain/xtrachain.json without -c, so setting the UI password from a
  shell works the way the README says.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-4
- The web UI login is a stored password instead of a generated token: a fresh
  install starts as admin/admin and every request but the change form is
  refused until that is replaced, so the first sign-in sets one. The password
  is kept as a PBKDF2-SHA256 hash with a random salt in the state directory
  (mode 0600), never in the config and never in clear, and `xtrachain passwd`
  sets or resets it from a shell.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-3
- The UI is reachable again when ui.bind is 0.0.0.0: the Host header is now
  accepted for an IP address of the machine, and ui.hosts lists the DNS names
  the UI is served under.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-2
- Rebuild of 1.1.1: an upgrade now also fixes the ownership of the job state
  directory and of the encrypted-password key, so the service account can read
  its password and write its logs after the switch away from mysql.
- `xtrachain --version` names the command that was run.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.1-1
- The service runs as its own xtrachain account (member of mysql) instead of
  mysql, and ships /etc/sudoers.d/xtrachain so the ownership change and the
  restart after a restore work without a password prompt; a failed command now
  says exactly what to grant.
- The package installs xtrachain as well as xtrachain, so `xtrachain --version` and
  `xtrachain --help` work.
- The Job log panel can download the whole log of the job it shows.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.1.0-1
- The UI asks for a login, validates Host/Origin, keeps restores inside
  restore_roots and writes config, keys and job logs with private modes.
- Backups are listed ten a page, the table is no longer rebuilt on every poll,
  and the page shows its version and copyright.
- Ships as an RPM: code under /opt/xtrachain, /usr/bin/xtrachain as a wrapper, a
  hardened systemd unit and /etc/xtrachain/xtrachain.json as a config file.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.0.0-1
- First package: CLI, web UI, scheduler, encrypted password storage, restore
  with bounded targets and chain reset, optional MySQL restart after restore.
