#!/usr/bin/env bash
# Build cortex-portable for THIS machine. One command, from anywhere, with no setup.
#
#   scripts/local-build.sh                        # -> bin/cortex-portable, version "dev"
#   scripts/local-build.sh v0.10.4-portable.7     # stamped as that version
#   scripts/local-build.sh dev ~/bin/cp           # ...and written somewhere else
#
# For the four-platform release set -- tarballs, checksums, the tag -- use
# scripts/release.sh. This script is deliberately host-only, which is what its name says.
#
# # Why this exists when there is a Makefile that does the same thing
#
# `make` is not reliably make. On macOS it is frequently an Xcode shim, and in the
# sandbox this project is developed in it always is -- it fails with
#
#   xcode-select: error: unable to read data link at '/var/select/developer_dir'
#
# before reading a single line of the Makefile. So the documented build command did not
# work on the machine it was documented for, and the fallback was to retype the `go
# build` line by hand. That went wrong three ways in one session: GOWORK=off dropped,
# CGO_ENABLED=0 dropped (which silently produces a binary whose `version` reports cgo
# ENABLED, unlike every release), and the tags passed as one shell word, which fails with
# "flag provided but not defined: -tags include_plugin_..." -- an error that never hints
# at word splitting.
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
version=${1:-${VERSION:-dev}}
out=${2:-"$root/bin/cortex-portable"}

# Toolchain, module cache, and everything the Makefile exports.
# shellcheck source=scripts/goenv.sh
. "$root/scripts/goenv.sh"

cd "$root"

vpkg=github.com/aslom/cortex-portable/internal/version
rpkg=github.com/aslom/cortex-portable/internal/release

# The upstream commit, read from the build rather than from a constant somebody has to
# remember to bump. `|| true` so a failure here cannot end the script with no output:
# stderr is suppressed, and under `set -e` a failed substitution would exit silently.
upstream_commit=$("$GO_BIN" list -m -f '{{.Version}}' github.com/rossoctl/cortex/core 2>/dev/null | sed 's/.*-//' || true)

# release.Repo is where `update` looks for releases. CI stamps it with the publishing
# repository; a local build otherwise uses the source default, which is right only for
# that one fork. REPO= overrides it.
ldflags="-s -w \
 -X main.version=$version \
 -X $vpkg.portable=$version \
 -X $vpkg.upstream=${UPSTREAM:-main} \
 -X $vpkg.upstreamCommit=$upstream_commit"
if [ -n "${REPO:-}" ]; then
	ldflags="$ldflags -X $rpkg.Repo=$REPO"
fi

# -buildvcs=false, and not out of laziness. `go build` shells out to `git` to stamp VCS
# info, and nothing in this program reads it -- version.go uses debug.ReadBuildInfo and
# the ldflags above. Meanwhile /usr/bin/git is an Xcode shim exactly like /usr/bin/make,
# so a build with only /usr/bin on PATH failed with "error obtaining VCS status: exit
# status 1", which says nothing about git being a shim.
mkdir -p "$(dirname -- "$out")"
# shellcheck disable=SC2086 # $GO_TAGS and $ldflags are intentionally word-split
"$GO_BIN" build -tags "$GO_TAGS" -trimpath -buildvcs=false -ldflags="$ldflags" -o "$out" ./cmd/cortex-portable

printf '\nbuilt %s\n' "$out"

# Only run it when it is for THIS machine. Asking a cross-compiled binary for its version
# fails with "cannot execute binary file: Exec format error" -- and under `set -e` that
# ends the script, so a release build died on the third platform. darwin/amd64 on an
# arm64 host hid the bug by succeeding through Rosetta, which is why it surfaced at
# linux/amd64 rather than at the first cross target.
host_os=$("$GO_BIN" env GOHOSTOS)
host_arch=$("$GO_BIN" env GOHOSTARCH)
if [ "${GOOS:-$host_os}" = "$host_os" ] && [ "${GOARCH:-$host_arch}" = "$host_arch" ]; then
	"$out" version | sed 's/^/  /'
else
	printf '  for %s/%s -- not run, it does not execute here\n' "${GOOS:-$host_os}" "${GOARCH:-$host_arch}"
fi
