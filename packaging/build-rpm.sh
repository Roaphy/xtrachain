#!/bin/sh
#
# Build the xtrachain RPM from a git checkout.
#
#   packaging/build-rpm.sh            # -> ./rpmbuild/RPMS/noarch/xtrachain-*.rpm
#   RPMBUILD=/tmp/rpm packaging/build-rpm.sh
#
# Needs: git, tar, gzip, rpm-build. On a RHEL/Rocky/Alma host:
#   sudo dnf install -y rpm-build git tar gzip
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname "$here")
cd "$root"

# The spec is the source of truth for the package version: taking it from the
# script would need a working perl just to name the tarball.
version=$(sed -n 's/^Version:[[:space:]]*//p' packaging/xtrachain.spec | head -n 1)
[ -n "$version" ] || { echo "cannot read Version: from packaging/xtrachain.spec" >&2; exit 1; }
name=xtrachain
top=${RPMBUILD:-$PWD/rpmbuild}

mkdir -p "$top/SOURCES" "$top/SPECS" "$top/BUILD" "$top/BUILDROOT" "$top/RPMS" "$top/SRPMS"

# The tarball is built from the commit, never from whatever is lying around:
# an upgrade must be reproducible from a tag.
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git archive --format=tgz --prefix="$name-$version/" \
        -o "$top/SOURCES/$name-$version.tar.gz" HEAD
else
    tar czf "$top/SOURCES/$name-$version.tar.gz" \
        --transform "s,^\.,$name-$version," \
        ./bin ./lib ./assets ./packaging ./README.md ./LICENSE ./xtrabackup.example.json
fi

cp packaging/xtrachain.spec "$top/SPECS/$name.spec"
rpmbuild -bb "$top/SPECS/$name.spec" \
    --define "_topdir $top" \
    --define "_sourcedir $top/SOURCES"

echo
echo "built:"
find "$top/RPMS" -name "$name-*.rpm" -print
