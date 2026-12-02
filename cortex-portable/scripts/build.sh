#!/usr/bin/env bash
# One command to build cortex-portable, from anywhere, with no setup.
#
#   scripts/build.sh                        # -> bin/cortex-portable, version "dev"
#   scripts/build.sh v0.10.4-portable.7     # stamped as that version
#   scripts/build.sh dev /tmp/cp            # ...and written somewhere else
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
# build` line from the Makefile by hand. That went wrong three different ways in one
# session: GOWORK=off dropped, CGO_ENABLED=0 dropped (which silently produces a binary
# whose `version` reports cgo ENABLED, unlike every release), and the tags passed as one
# shell word, which fails with "flag provided but not defined: -tags include_plugin_..."
# -- an error that never hints at word splitting.
#
# Everything the Makefile exports is therefore set here explicitly, and the Makefile is
# left alone as the canonical description.
#
# bash via env, not /bin/sh. On macOS /bin/sh resolves through /private/var/select/sh,
# which this project's sandbox denies outright -- a #!/bin/sh script cannot start here at
# all, which is a confusing way to learn that your build script is fine. The body stays
# POSIX-ish regardless, so it would run under dash too.
set -euo pipefail

# The module root, derived from this script's own location, so the command works from
# any directory rather than only from the module root.
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)

version=${1:-${VERSION:-dev}}
out=${2:-"$root/bin/cortex-portable"}

# # Finding a Go toolchain
#
# `go` is not necessarily on PATH -- in this project's sandbox it is unpacked under
# .tmp/toolchain and nothing adds it. Rather than failing with "command not found" and
# leaving the reader to guess, look in the places it is actually likely to be, and say
# what was searched when there is nothing.
find_go() {
	if [ -n "${GO:-}" ]; then
		# Checked, not trusted. Returning it unchecked made a mistyped GO= exit SILENTLY:
		# the first thing the script does with it is a command substitution with stderr
		# suppressed, so `set -e` killed the script with no message at all.
		if [ ! -x "$GO" ]; then
			echo "build.sh: GO=$GO is not an executable" >&2
			return 1
		fi
		printf '%s\n' "$GO"
		return 0
	fi
	if command -v go >/dev/null 2>&1; then
		command -v go
		return 0
	fi
	# A toolchain unpacked beside the checkout, which is this sandbox's arrangement:
	# <sandbox>/.tmp/toolchain/go/bin/go, with the checkout at <sandbox>/cortex.
	for c in \
		"$root/../../.tmp/toolchain/go/bin/go" \
		"$root/../../../.tmp/toolchain/go/bin/go" \
		/usr/local/go/bin/go \
		/opt/homebrew/bin/go \
		/usr/lib/go/bin/go; do
		if [ -x "$c" ]; then
			# Resolved to an absolute path, because $root is relative to this script and
			# the build runs after a cd. (Writing `(cd ... && pwd)/go` here is a syntax
			# error, not a path: the suffix cannot be appended to a subshell.)
			printf '%s\n' "$(CDPATH= cd -- "$(dirname -- "$c")" && pwd)/go"
			return 0
		fi
	done
	return 1
}

if ! go_bin=$(find_go); then
	cat >&2 <<EOF
build.sh: no Go toolchain found.

  Searched: \$GO, then PATH, then
    $root/../../.tmp/toolchain/go/bin/go
    /usr/local/go/bin/go
    /opt/homebrew/bin/go

  Point it at one:  GO=/path/to/go $0
EOF
	exit 1
fi

# Everything below is what the Makefile exports. Set here rather than inherited, because
# inheriting it is exactly what goes wrong when this is run by hand.
#
#   GOWORK=off      the module is deliberately NOT in the repo's go.work (design rule 1):
#                   adding it there would modify an existing upstream file.
#   CGO_ENABLED=0   what makes one static binary per platform. Left on, the build still
#                   succeeds and `version` reports "cgo enabled", which differs from
#                   every release and is the kind of difference nobody notices.
#   TMPDIR          /tmp is denied in this sandbox, and the go build cache needs
#                   somewhere to work.
export GOWORK=off
export CGO_ENABLED=0
if [ ! -w "${TMPDIR:-/tmp}" ]; then
	TMPDIR="$root/.tmp-build"
	mkdir -p "$TMPDIR"
	export TMPDIR
	echo "note: ${TMPDIR} is being used for temporary files" >&2
fi

# # The module cache: prefer one beside the checkout, and always say which
#
# A build script for this project must not depend on the state of the developer's
# personal module cache. Two different failures made that concrete:
#
#   - A GOPATH the sandbox denies: `go` downloads into a cache it cannot read back and
#     reports `no required module provides package github.com/go-jose/go-jose/v4; to add
#     it: go get ...` -- while that module IS in go.mod as an indirect requirement and in
#     go.sum. Following the advice would edit go.mod to fix a permissions problem.
#   - A readable but somehow unusable personal cache, which produced the SAME message on
#     a second run with no downloads at all, while a fresh cache at another path built
#     the identical tree without complaint.
#
# The second one could not be diagnosed from inside the sandbox -- the cache was
# unreadable from here -- and it did not need to be: a cache beside the checkout is
# reproducible, which is what a build command should be. CI has this property for free by
# starting empty every time.
#
# Order: an explicit GOMODCACHE from the caller wins, then a usable cache beside the
# checkout, then whatever go is configured with, then one created under the module. The
# choice is always printed, so a surprising build is never silent about where its
# dependencies came from.
usable_cache() {
	[ -n "$1" ] && mkdir -p "$1" 2>/dev/null && ls "$1" >/dev/null 2>&1
}

if [ -n "${GOMODCACHE:-}" ]; then
	echo "note: module cache $GOMODCACHE (from the environment)" >&2
else
	ambient=$("$go_bin" env GOMODCACHE 2>/dev/null || true)
	picked=""
	for alt in "$root/../../go/pkg/mod" "$root/../../../go/pkg/mod"; do
		if [ -d "$alt" ] && usable_cache "$alt"; then
			picked=$(CDPATH= cd -- "$alt" && pwd)
			break
		fi
	done
	if [ -z "$picked" ] && usable_cache "$ambient"; then
		picked="$ambient"
	fi
	if [ -z "$picked" ]; then
		picked="$root/.gopath/pkg/mod"
		mkdir -p "$picked"
		echo "note: no usable module cache found; using $picked (this build will download)" >&2
	fi
	if [ "$picked" != "$ambient" ]; then
		echo "note: module cache $picked (go is configured for ${ambient:-none})" >&2
	fi
	GOMODCACHE="$picked"
	export GOMODCACHE
fi

cd "$root"

# The build tags are REQUIRED, not optional: a build with none registers no plugins and
# rejects every config it is handed. They live in one file so the Makefile, CI and this
# script cannot disagree about them.
tags=$(cat "$root/.build-tags")

vpkg=github.com/aslom/cortex-portable/internal/version
rpkg=github.com/aslom/cortex-portable/internal/release

# The upstream commit, read from the build rather than from a constant somebody has to
# remember to bump.
# `|| true` so that a failure here cannot end the script with no output: stderr is
# suppressed (go list is noisy about a missing module cache), and under `set -e` a failed
# substitution would exit silently. An empty commit is a cosmetic loss in `version`; a
# silent exit is not.
upstream_commit=$("$go_bin" list -m -f '{{.Version}}' github.com/rossoctl/cortex/core 2>/dev/null | sed 's/.*-//' || true)
if [ -z "$upstream_commit" ]; then
	echo "note: could not read the pinned core version; `version` will not show its commit" >&2
fi

# release.Repo is where `update` looks for releases. CI stamps it with the publishing
# repository; a local build would otherwise use the source default, which is right only
# for that one fork. REPO= overrides it.
repo=${REPO:-}

ldflags="-s -w \
 -X main.version=$version \
 -X $vpkg.portable=$version \
 -X $vpkg.upstream=${UPSTREAM:-main} \
 -X $vpkg.upstreamCommit=$upstream_commit"
if [ -n "$repo" ]; then
	ldflags="$ldflags -X $rpkg.Repo=$repo"
fi

# -buildvcs=false, and not out of laziness.
#
# `go build` shells out to `git` to stamp VCS info, and NOTHING in this program reads it:
# version.go reports the Go version, cgo, the plugin registry and the core module version,
# all from debug.ReadBuildInfo, and the portable version comes from the ldflags above.
#
# Meanwhile /usr/bin/git on macOS is an Xcode shim, exactly like /usr/bin/make, and in
# this project's sandbox it fails with "xcode-select: error: unable to read data link at
# '/var/select/developer_dir'". A real git lives elsewhere (Homebrew), so the build worked
# or failed depending on whether PATH happened to include it -- and the failure reads as
# "error obtaining VCS status: exit status 1", which says nothing about git being a shim.
#
# Turning the stamping off makes the build independent of git, and changes nothing the
# program can report.
mkdir -p "$(dirname -- "$out")"
# shellcheck disable=SC2086 # $tags and $ldflags are intentionally word-split here
"$go_bin" build -tags "$tags" -trimpath -buildvcs=false -ldflags="$ldflags" -o "$out" ./cmd/cortex-portable

printf '\nbuilt %s\n' "$out"
"$out" version | sed 's/^/  /'
