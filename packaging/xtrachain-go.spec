%global debug_package %{nil}

Name:           xtrachain
Version:        0.4.3
Release:        1%{?dist}
Summary:        Percona XtraBackup chain manager with a local web UI (Go build)

License:        Apache-2.0
URL:            https://github.com/Roaphy/xtrachain
Source0:        %{name}-%{version}.tar.gz

# The Go binary is compiled for one CPU type, so this package is x86_64 only.
ExclusiveArch:  x86_64
BuildRequires:  golang
BuildRequires:  tar
BuildRequires:  gzip
AutoReq:        no
AutoProv:       no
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

This package is the Go build: a single static binary for x86_64 Linux.

%prep
%autosetup -n %{name}-%{version}

%build
export GOPATH=%{_builddir}/gopath
export GOCACHE=%{_builddir}/gocache
export GOFLAGS=-mod=mod
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o xtrachain ./cmd/xtrachain

%install
install -d %{buildroot}/opt/xtrachain/bin
install -m 0755 xtrachain %{buildroot}/opt/xtrachain/bin/xtrachain

# The Go binary does not embed the web pages: it reads them from assets next
# to its bin folder (/opt/xtrachain/assets). Every Go RPM must ship this folder,
# or the UI fails with "missing assets/login.html".
cp -r assets %{buildroot}/opt/xtrachain/assets
chmod -R u=rwX,go=rX %{buildroot}/opt/xtrachain/assets

install -d %{buildroot}%{_bindir}
ln -s ../../opt/xtrachain/bin/xtrachain %{buildroot}%{_bindir}/xtrachain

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

# Narrow sudo rules, for the datadir swap, the ownership change and the
# restart after a restore, and nothing else.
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

# On an upgrade, stop the running service before its files are replaced.
if [ "${1:-0}" -ge 2 ] && [ -d /run/systemd/system ]; then
    systemctl stop xtrachain.service >/dev/null 2>&1 || :
fi
exit 0

%post
# the service account owns its state, its backups and its log
install -d -o xtrachain -g mysql -m 0750 /var/backups/mysql /var/log/xtrachain 2>/dev/null || :
chown -R xtrachain:mysql /var/log/xtrachain 2>/dev/null || :
if [ "$(stat -c %U /var/backups/mysql 2>/dev/null)" != "xtrachain" ]; then
    chown -R xtrachain:mysql /var/backups/mysql 2>/dev/null || :
fi
for dir in /var/backups/mysql/.xtrachain /var/backups/mysql/.stage; do
    [ -d "$dir" ] && chown -R xtrachain:mysql "$dir" 2>/dev/null || :
done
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
exit 0

%preun
if [ "${1:-0}" -eq 0 ]; then
    systemctl --no-reload disable --now xtrachain.service >/dev/null 2>&1 || :
fi

%postun
systemctl daemon-reload >/dev/null 2>&1 || :

%files
%license LICENSE
%license NOTICE
%doc README.md
%doc CHANGELOG.md
%doc xtrabackup.example.json
%dir %attr(0750,xtrachain,xtrachain) %{_sysconfdir}/xtrachain
%config(noreplace) %attr(0640,xtrachain,xtrachain) %{_sysconfdir}/xtrachain/xtrachain.json
%config(noreplace) %attr(0440,root,root) %{_sysconfdir}/sudoers.d/xtrachain
%{_libexecdir}/xtrachain-datadir
/usr/lib/systemd/system/xtrachain.service
/opt/xtrachain/bin/xtrachain
/opt/xtrachain/assets
%{_bindir}/xtrachain

%changelog
* Sat Jan 02 2027 Ahmed Habeeb <ahmed@localhost> - 0.4.3-1
- Run a full backup after three failed increments, keep the job log on
  the latest job, confirm retention purges on save, and apply Roaphy
  branding.

* Tue Dec 29 2026 Ahmed Habeeb <ahmed@localhost> - 0.4.2-1
- Add node health gate, backup preflight checks, RSA-4096 password
  encryption, chain safety checks, config path hardening, automatic
  scheduled retention, and duration on failed backups.

* Wed Dec 16 2026 Ahmed Habeeb <ahmed@localhost> - 0.4.1-1
- Add MariaDB support with automatic backup tool detection, and MariaDB
  checkpoints, grants, compression and backup-file encryption.

* Wed Dec 16 2026 Ahmed Habeeb <ahmed@localhost> - 0.4.0-1
- First official release of the Go build: remove the beta label and beta
  notice from the UI, ship the 0.4.0 README, changelog and screenshot, and
  include the web assets at /opt/xtrachain/assets.
