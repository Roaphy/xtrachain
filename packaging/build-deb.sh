#!/bin/sh
#
# Build the xtrachain Debian package for Debian and Ubuntu (architecture: all).
#
#   packaging/build-deb.sh              # -> ./debbuild/xtrachain_<version>_all.deb
#   DEB_OUT=/tmp/deb packaging/build-deb.sh
#   DEB_REVISION=2 packaging/build-deb.sh
#
# dpkg-deb is used when it is installed. Otherwise the same package is written
# with ar and tar, so a RHEL/Rocky build host can produce the Debian file too;
# both routes create an ordinary two-member .deb.
#
# Needs: tar, gzip, ar. dpkg-deb is optional.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname "$here")
cd "$root"

# The spec is the source of truth for the version, as it is for the RPM.
version=$(sed -n 's/^Version:[[:space:]]*//p' packaging/xtrachain.spec | head -n 1)
[ -n "$version" ] || { echo "cannot read Version: from packaging/xtrachain.spec" >&2; exit 1; }
revision=${DEB_REVISION:-1}
name=xtrachain
out=${DEB_OUT:-$PWD/debbuild}
stage=$out/stage

rm -rf "$out"
mkdir -p "$stage/DEBIAN" "$stage/opt/$name" "$stage/usr/bin" \
    "$stage/lib/systemd/system" "$stage/usr/libexec" "$stage/etc/xtrachain" \
    "$stage/etc/sudoers.d" "$stage/usr/share/doc/$name"

# ---------------------------------------------------------------- payload ---

cp -r bin lib assets "$stage/opt/$name/"
find "$stage/opt/$name" -name '*.bak' -delete
chmod 0755 "$stage/opt/$name/bin/xtrachain"

# A wrapper, not a symlink: bin/xtrachain finds lib/ and assets/ through
# FindBin, which uses the directory of the script it was started from.
cat > "$stage/usr/bin/$name" <<'XTRACHAIN'
#!/bin/sh
# xtrachain: hand perl the real script and its library directory.
exec /usr/bin/perl -I/opt/xtrachain/lib /opt/xtrachain/bin/xtrachain "$@"
XTRACHAIN
chmod 0755 "$stage/usr/bin/$name"

install -m 0644 packaging/debian/xtrachain.service \
    "$stage/lib/systemd/system/xtrachain.service"
install -m 0755 packaging/xtrachain-datadir \
    "$stage/usr/libexec/xtrachain-datadir"
install -m 0640 xtrabackup.example.json \
    "$stage/etc/xtrachain/xtrachain.json"
install -m 0440 packaging/debian/sudoers \
    "$stage/etc/sudoers.d/xtrachain"
install -m 0644 README.md "$stage/usr/share/doc/$name/README.md"
install -m 0644 LICENSE   "$stage/usr/share/doc/$name/copyright"

# --------------------------------------------------------------- metadata ---

sed "s/@VERSION@/$version-$revision/" packaging/debian/control \
    > "$stage/DEBIAN/control"
install -m 0644 packaging/debian/conffiles "$stage/DEBIAN/conffiles"
install -m 0755 packaging/debian/postinst  "$stage/DEBIAN/postinst"
install -m 0755 packaging/debian/prerm     "$stage/DEBIAN/prerm"
install -m 0755 packaging/debian/postrm    "$stage/DEBIAN/postrm"

# md5sums covers the payload, never the conffiles: dpkg keeps those for the
# operator and tracks them itself.
(
    cd "$stage"
    find . -type f ! -path './DEBIAN/*' \
        ! -path './etc/xtrachain/xtrachain.json' \
        ! -path './etc/sudoers.d/xtrachain' \
        -printf '%P\0' | sort -z | xargs -0 md5sum > DEBIAN/md5sums
)

# ------------------------------------------------------------------ build ---

deb=$out/${name}_${version}-${revision}_all.deb
if command -v dpkg-deb >/dev/null 2>&1; then
    dpkg-deb --build --root-owner-group "$stage" "$deb" >/dev/null
else
    # Same layout dpkg-deb writes: debian-binary, control.tar.gz, data.tar.gz,
    # with gzip -n so two builds of one commit are byte-identical.
    ( cd "$stage/DEBIAN" && tar -cf - . | gzip -9n > "$out/control.tar.gz" )
    # DEBIAN holds the metadata, never the payload: a data.tar.gz that carries
    # it would install a /DEBIAN directory on the target.
    ( cd "$stage" && tar -cf - --exclude=./DEBIAN --owner=0 --group=0 \
        --numeric-owner . | gzip -9n > "$out/data.tar.gz" )
    printf '2.0\n' > "$out/debian-binary"
    (
        cd "$out"
        ar rcs "$deb" debian-binary control.tar.gz data.tar.gz
    )
    rm -f "$out/debian-binary" "$out/control.tar.gz" "$out/data.tar.gz"
fi

echo
echo "built:"
echo "$deb"
