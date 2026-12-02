#!/usr/bin/env bash
# Sourced, not run: works out a Go toolchain and a usable module cache, and exports
# everything the Makefile exports.
#
#   . "$(dirname "$0")/goenv.sh"      # sets GO_BIN, exports GOWORK/CGO_ENABLED/...
#
# It is a separate file because local-build.sh and release.sh both need it and this logic
# was expensive to get right -- two copies would drift, and the drift would be silent.
# See the comments below: each paragraph is a failure that happened.
#
# Expects $root to be set to the module root by the caller.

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
			echo "$(basename -- "$0"): GO=$GO is not an executable" >&2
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

if ! GO_BIN=$(find_go); then
	cat >&2 <<EOF
$(basename -- "$0"): no Go toolchain found.

  Searched: \$GO, then PATH, then
    $root/../../.tmp/toolchain/go/bin/go
    /usr/local/go/bin/go
    /opt/homebrew/bin/go

  Point it at one:  GO=/path/to/go $0
EOF
	return 1 2>/dev/null || exit 1
fi
export GO_BIN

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
	# GOENV_QUIET: a caller that has already chosen and announced a cache -- release.sh
	# running four inner builds -- does not need it restated four more times.
	[ -n "${GOENV_QUIET:-}" ] || echo "note: module cache $GOMODCACHE (from the environment)" >&2
else
	ambient=$("$GO_BIN" env GOMODCACHE 2>/dev/null || true)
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


# Build tags are REQUIRED: a build with none registers no plugins and rejects every
# config it is handed. One file, so the Makefile, CI and these scripts cannot disagree.
GO_TAGS=$(cat "$root/.build-tags")
export GO_TAGS
