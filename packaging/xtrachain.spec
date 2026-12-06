Name:           xtrachain
Version:        0.2.0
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
# xtrachain: hand perl the real script and its library directory.
exec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"
Xtrachain
chmod 0755 %{buildroot}%{_bindir}/xtrachain

install -d %{buildroot}/usr/lib/systemd/system
install -m 644 packaging/xtrachain.service \
    %{buildroot}/usr/lib/systemd/system/xtrachain.service

install -d %{buildroot}%{_sysconfdir}/xtrachain
install -m 640 xtrabackup.example.json %{buildroot}%{_sysconfdir}/xtrachain/xtrachain.json

%post
# the service runs as mysql, so it owns its state and its logs
install -d -o mysql -g mysql -m 0750 /var/backups/mysql /var/log/xtrachain 2>/dev/null || :
# and it has to be able to read the config
chgrp mysql /etc/xtrachain/xtrachain.json 2>/dev/null || :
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
%config(noreplace) %attr(0640,root,root) %{_sysconfdir}/xtrachain/xtrachain.json
/usr/lib/systemd/system/xtrachain.service
/opt/xtrachain
%{_bindir}/xtrachain

%changelog
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 0.2.0-1
- The package ships one command, xtrachain; the old xbm name and its
  /usr/bin symlink are gone.
- The UI asks for a login, validates Host/Origin, keeps restores inside
  restore_roots and writes config, keys and job logs with private modes.
- Backups are listed ten a page, the table is no longer rebuilt on every poll,
  and the page shows its version and copyright.
- Ships as an RPM: code under /opt/xtrachain, /usr/bin/xtrachain as a wrapper, a
  hardened systemd unit and /etc/xtrachain/xtrachain.json as a config file.

* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.0.0-1
- First package: CLI, web UI, scheduler, encrypted password storage, restore
  with bounded targets and chain reset, optional MySQL restart after restore.
