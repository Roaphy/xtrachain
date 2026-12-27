#!/bin/sh
#
# Build the xtrachain Go Debian package for Debian and Ubuntu (amd64).
#
#   packaging/build-deb-go.sh           # -> ./debbuild/xtrachain_<version>-<rev>_amd64.deb
#   DEB_OUT=/tmp/deb packaging/build-deb-go.sh
#   DEB_REVISION=1 packaging/build-deb-go.sh
#
# Needs: go, tar, gzip, ar. dpkg-deb is optional: without it the same package
# is written with ar and tar, so a RHEL/Rocky build host can produce it too.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname "$here")
cd "$root"

version=$(sed -n 's/^Version:[[:space:]]*//p' packaging/xtrachain-go.spec | head -n 1)
[ -n "$version" ] || { echo "cannot read Version: from packaging/xtrachain-go.spec" >&2; exit 1; }
revision=${DEB_REVISION:-$(sed -n 's/^Release:[[:space:]]*\([0-9]*\).*/\1/p' packaging/xtrachain-go.spec | head -n 1)}
[ -n "$revision" ] || revision=1
name=xtrachain
out=${DEB_OUT:-$PWD/debbuild-go}
stage=$out/stage

rm -rf "$out"
mkdir -p "$stage/DEBIAN" "$stage/opt/$name/bin" "$stage/usr/bin" \
    "$stage/lib/systemd/system" "$stage/usr/libexec" "$stage/etc/xtrachain" \
    "$stage/etc/sudoers.d" "$stage/usr/share/doc/$name"

# ---------------------------------------------------------------- payload ---

CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$stage/opt/$name/bin/xtrachain" ./cmd/xtrachain
chmod 0755 "$stage/opt/$name/bin/xtrachain"

cp -r assets "$stage/opt/$name/assets"
find "$stage/opt/$name/assets" -type d -exec chmod 0755 {} +
find "$stage/opt/$name/assets" -type f -exec chmod 0644 {} +

ln -s ../../opt/$name/bin/xtrachain "$stage/usr/bin/$name"

install -m 0644 packaging/debian/xtrachain.service \
    "$stage/lib/systemd/system/xtrachain.service"
install -m 0755 packaging/xtrachain-datadir \
    "$stage/usr/libexec/xtrachain-datadir"
install -m 0640 xtrabackup.example.json \
    "$stage/etc/xtrachain/xtrachain.json"
install -m 0440 packaging/debian/sudoers \
    "$stage/etc/sudoers.d/xtrachain"
install -m 0644 README.md "$stage/usr/share/doc/$name/README.md"
install -m 0644 CHANGELOG.md "$stage/usr/share/doc/$name/CHANGELOG.md"
install -m 0644 LICENSE   "$stage/usr/share/doc/$name/copyright"
install -m 0644 NOTICE    "$stage/usr/share/doc/$name/NOTICE"

# --------------------------------------------------------------- metadata ---

sed "s/@VERSION@/$version-$revision/" packaging/debian-go/control \
    > "$stage/DEBIAN/control"
install -m 0644 packaging/debian/conffiles "$stage/DEBIAN/conffiles"
install -m 0755 packaging/debian/postinst  "$stage/DEBIAN/postinst"
install -m 0755 packaging/debian/prerm     "$stage/DEBIAN/prerm"
install -m 0755 packaging/debian/postrm    "$stage/DEBIAN/postrm"

(
    cd "$stage"
    find . -type f ! -path './DEBIAN/*' \
        ! -path './etc/xtrachain/xtrachain.json' \
        ! -path './etc/sudoers.d/xtrachain' \
        -printf '%P\0' | sort -z | xargs -0 md5sum > DEBIAN/md5sums
)

# ------------------------------------------------------------------ build ---

deb=$out/${name}_${version}-${revision}_amd64.deb
if command -v dpkg-deb >/dev/null 2>&1; then
    dpkg-deb --build --root-owner-group "$stage" "$deb" >/dev/null
else
    ( cd "$stage/DEBIAN" && tar -cf - . | gzip -9n > "$out/control.tar.gz" )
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
