Name:           xtrachain
Version:        1.0.0
Release:        1%{?dist}
Summary:        Percona XtraBackup chain manager with a local web UI

License:        MIT
URL:            https://github.com/Roaphy/xtrachain
Source0:        %{name}-%{version}.tar.gz

BuildArch:      noarch

# All core Perl: no CPAN, no Node, no build step.
Requires:       perl
Requires:       perl(base)
Requires:       perl(Cwd)
Requires:       perl(Digest::SHA)
Requires:       perl(File::Basename)
Requires:       perl(File::Find)
Requires:       perl(File::Path)
Requires:       perl(File::Spec)
Requires:       perl(File::Temp)
Requires:       perl(Fcntl)
Requires:       perl(Getopt::Long)
Requires:       perl(IO::Select)
Requires:       perl(IO::Socket::INET)
Requires:       perl(IPC::Open2)
Requires:       perl(JSON::PP)
Requires:       perl(MIME::Base64)
Requires:       perl(POSIX)

# The stored MySQL password is encrypted through openssl; the tool refuses to
# save a password without it.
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

install -d %{buildroot}%{_bindir}
# a symlink, not a copy: bin/xbm finds lib/ and assets/ through its own path
ln -s /opt/xtrachain/bin/xbm %{buildroot}%{_bindir}/xbm

install -d %{buildroot}%{_unitdir}
install -m 644 packaging/xtrachain.service %{buildroot}%{_unitdir}/xtrachain.service

install -d %{buildroot}%{_sysconfdir}/xtrachain
install -m 640 xtrabackup.example.json %{buildroot}%{_sysconfdir}/xtrachain/xtrachain.json

install -d %{buildroot}%{_docdir}/%{name}
install -m 644 README.md xtrabackup.example.json %{buildroot}%{_docdir}/%{name}/

%post
# the service runs as mysql, so it owns its state and its logs
install -d -o mysql -g mysql -m 0750 /var/backups/mysql /var/log/xbm 2>/dev/null || :
%systemd_post xtrachain.service

%preun
%systemd_preun xtrachain.service

%postun
%systemd_postun_with_restart xtrachain.service

%files
%license LICENSE
%doc %{_docdir}/%{name}/README.md
%doc %{_docdir}/%{name}/xtrabackup.example.json
%config(noreplace) %attr(0640,root,mysql) %{_sysconfdir}/xtrachain/xtrachain.json
/opt/xtrachain
%{_bindir}/xbm
%{_unitdir}/xtrachain.service

%changelog
* Sat Dec 05 2026 Ahmed Habeeb <ahmed@localhost> - 1.0.0-1
- First package: CLI, web UI, scheduler, encrypted password storage, restore
  with bounded targets and chain reset, optional MySQL restart after restore.
