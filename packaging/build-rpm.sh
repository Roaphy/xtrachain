#!/bin/sh
#
# Build the xtrachain RPM from a git checkout.
#
#   packaging/build-rpm.sh            # -> ./rpmbuild/RPMS/noarch/xtrachain-*.rpm
#   RPMBUILD=/tmp/rpm packaging/build-rpm.sh
#   RPMBUILD_DIST=.el8 packaging/build-rpm.sh
#
# The payload is noarch perl, so the same spec serves EL8 and EL9; RPMBUILD_DIST
# tags a build for another release on a host that is not that release. CI builds
# each release inside its own container instead.
#
# Needs: git, tar, gzip, rpm-build. On a RHEL/Rocky/Alma host:
#   dnf install -y rpm-build git tar gzip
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
dist=${RPMBUILD_DIST:-}

mkdir -p "$top/SOURCES" "$top/SPECS" "$top/BUILD" "$top/BUILDROOT" "$top/RPMS" "$top/SRPMS"

# The tarball is built from the commit, never from whatever is lying around:
# an upgrade must be reproducible from a tag. A plain directory (a copied tree
# under test) is packed as it is, which is how a change is tried before it is
# committed.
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
    --define "_sourcedir $top/SOURCES" \
    ${dist:+--define "dist $dist"}

echo
echo "built:"
find "$top/RPMS" -name "$name-*.rpm" -print
