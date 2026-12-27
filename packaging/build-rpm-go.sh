#!/bin/sh
#
# Build the xtrachain Go RPM from a git checkout.
#
#   packaging/build-rpm-go.sh            # -> ./rpmbuild/RPMS/x86_64/xtrachain-*.rpm
#   RPMBUILD=/tmp/rpm packaging/build-rpm-go.sh
#   RPMBUILD_DIST=.el8 packaging/build-rpm-go.sh
#
# The Go binary is compiled for x86_64, so this package serves EL8 and EL9 with
# one spec; RPMBUILD_DIST tags a build for another release on a host that is
# not that release.
#
# Needs: git, tar, gzip, rpm-build, golang. On a RHEL/Rocky/Alma host:
#   dnf install -y rpm-build git tar gzip golang
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(dirname "$here")
cd "$root"

version=$(sed -n 's/^Version:[[:space:]]*//p' packaging/xtrachain-go.spec | head -n 1)
[ -n "$version" ] || { echo "cannot read Version: from packaging/xtrachain-go.spec" >&2; exit 1; }
name=xtrachain
top=${RPMBUILD:-$PWD/rpmbuild}
dist=${RPMBUILD_DIST:-}

mkdir -p "$top/SOURCES" "$top/SPECS" "$top/BUILD" "$top/BUILDROOT" "$top/RPMS" "$top/SRPMS"

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git archive --format=tgz --prefix="$name-$version/" \
        -o "$top/SOURCES/$name-$version.tar.gz" HEAD
else
    tar czf "$top/SOURCES/$name-$version.tar.gz" \
        --transform "s,^\.,$name-$version," \
        ./cmd ./internal ./assets ./packaging ./go.mod ./README.md ./CHANGELOG.md ./LICENSE ./NOTICE ./xtrabackup.example.json
fi

cp packaging/xtrachain-go.spec "$top/SPECS/$name.spec"
rpmbuild -bb "$top/SPECS/$name.spec" \
    --define "_topdir $top" \
    --define "_sourcedir $top/SOURCES" \
    ${dist:+--define "dist $dist"}

echo
echo "built:"
find "$top/RPMS" -name "$name-*.rpm" -print
