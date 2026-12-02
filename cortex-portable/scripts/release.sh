#!/usr/bin/env bash
# Cut a release, end to end: work out the next version, check everything, build all four
# platforms with their tarballs and checksums, print the plan, and only then -- with an
# explicit yes -- tag and push.
#
#   scripts/release.sh                 # check and build. Pushes NOTHING
#   scripts/release.sh --yes           # ...then tag, push, AND watch it publish
#   scripts/release.sh --version V     # override the computed version
#   scripts/release.sh --skip-tests    # when you have just run them yourself
#   scripts/release.sh --no-build      # checks and the plan only
#   scripts/release.sh --watch         # watch the newest release build, and stop
#   scripts/release.sh --yes --no-watch  # push, do not wait around
#
# # Why the default pushes nothing
#
# Pushing the tag publishes a release: the workflow builds four platforms and calls
# `gh release create`, which is visible to everyone and awkward to retract -- and
# cortex-portable's own daily check starts offering it six hours later. So the
# interesting work here is the CHECKING, and the push is one guarded step at the end.
# Same shape as every other command in this project: print the plan, ask.
#
# # What the local build is and is not
#
# It is a REHEARSAL. CI rebuilds everything from the tag, and that is what gets
# published. Building here first means a compile error, a missing platform or a wrong
# version shows up before a tag exists rather than after -- a tag whose workflow fails
# leaves a tag with no release under it.
#
# # What it checks, and why each one has burned us
#
#   upstream version   The scheme is v<upstream>-portable.N (see internal/version). When
#                      upstream cortex ships v0.10.5, the next portable release is
#                      v0.10.5-portable.1 and NOT v0.10.4-portable.7 -- the counter
#                      resets. Nothing enforces that but this check.
#   the tag exists     A release was once documented as shipping in .5 while .5 had
#                      already been published from the previous commit. Tags get pushed
#                      between one sitting and the next.
#   nothing unpushed   The workflow builds the TAG. A tag pointing at a commit only you
#                      have produces a release built from something nobody can see.
#   upstream untouched The workflow re-runs this gate and fails the build; better to know
#                      before the tag exists than after.
#   the test suite     As above: a failed workflow leaves a bare tag.
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
repo=$(CDPATH= cd -- "$root/.." && pwd)

# The project's git config lives beside the checkout rather than in $HOME, which is how
# this repository is worked on. Respect an explicit one; otherwise use that if present.
if [ -z "${GIT_CONFIG_GLOBAL:-}" ] && [ -f "$repo/../.gitconfig" ]; then
	GIT_CONFIG_GLOBAL=$(CDPATH= cd -- "$repo/.." && pwd)/.gitconfig
	export GIT_CONFIG_GLOBAL
fi

# git -C with an absolute path, every time: the working directory moves around and a bare
# `git` can act on a different repository than the one meant.
git() { command git -C "$repo" "$@"; }

approve=no
skip_tests=no
do_build=yes
watch_after=yes
mode=release
want_version=""
while [ $# -gt 0 ]; do
	case "$1" in
	--yes | -y) approve=yes ;;
	--skip-tests) skip_tests=yes ;;
	--no-build) do_build=no ;;
	--watch) mode=watch ;;
	--no-watch) watch_after=no ;;
	--version)
		shift
		want_version=${1:-}
		;;
	--version=*) want_version=${1#--version=} ;;
	-h | --help)
		sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//;$d'
		exit 0
		;;
	*)
		echo "release.sh: unknown argument $1 (see --help)" >&2
		exit 2
		;;
	esac
	shift
done

say() { printf '%s\n' "$*"; }
fail() {
	printf '\nrelease.sh: %s\n' "$*" >&2
	exit 1
}

# ------------------------------------------------------------------------- watch ----
#
# # Why this does not use the gh CLI
#
# The hints this script used to print did not work, in three different ways at once:
# `gh` needs to be run inside the repository (it reads the remote from git), it needs a
# default repo chosen when there is more than one remote -- and this fork has `origin`
# and `upstream` -- and it looks a workflow up by its DISPLAY NAME, so
# `--workflow 'cortex-portable release'` answered "could not find any workflows named".
#
# None of that is needed. The repository is public, and GitHub's REST API serves both
# the workflow runs and the release to an unauthenticated curl. The workflow is addressed
# by its FILE NAME, which is stable, and the run is filtered by `branch=<tag>` -- a tag
# push records the tag in head_branch -- so the answer is exactly one run and the fields
# can be read without a JSON parser.
#
# Unauthenticated means the API's 60-requests-an-hour-per-IP limit applies, shared behind
# a NAT. Polling every 15s for a five-minute build is twenty requests, and a rate limit
# is reported rather than mistaken for a failed build.
workflow_file=cortex-portable-release.yml

# slug turns the origin URL into owner/name, for both spellings git uses.
slug() {
	git remote get-url origin 2>/dev/null |
		sed -e 's|^git@[^:]*:||' -e 's|^https://[^/]*/||' -e 's|\.git$||'
}

# jget reads one flat field. jq where there is one -- macOS ships it at /usr/bin/jq --
# and sed otherwise. NOT python3: /usr/bin/python3 is an Xcode shim in this project's
# sandbox and fails like /usr/bin/make and /usr/bin/git do.
jget() {
	# $1 file, $2 field
	if command -v jq >/dev/null 2>&1; then
		jq -r ".workflow_runs[0].$2 // .$2 // empty" <"$1" 2>/dev/null
	else
		sed -n "s/.*\"$2\": *\"\([^\"]*\)\".*/\1/p" <"$1" | head -1
	fi
}

watch_run() {
	wtag=$1
	repo_slug=$(slug)
	if [ -z "$repo_slug" ]; then
		say "  cannot tell which GitHub repository this is; skipping the watch"
		return 0
	fi
	api="https://api.github.com/repos/$repo_slug"
	tmp="${TMPDIR:-/tmp}/release-watch.$$"
	trap 'rm -f "$tmp"' EXIT

	say ""
	say "watching $repo_slug for $wtag"
	say "  https://github.com/$repo_slug/actions/workflows/$workflow_file"
	last=""
	tries=0
	waited=0
	# The appearance phase gets its OWN, much shorter bound. A run that never appears is
	# not a slow build, it is a workflow that did not trigger -- and the likeliest cause
	# is a tag the trigger does not match. `portable-v*` is the pattern precisely because
	# a bare vX.Y.Z would instead set off upstream cortex's own release machinery, so
	# getting this wrong is a real and recoverable mistake. Spending ten minutes saying
	# "waiting..." before mentioning it would be the worst of both.
	appear_limit=12 # x10s = two minutes
	while [ "$tries" -lt 60 ]; do
		tries=$((tries + 1))
		if ! curl -fsS "$api/actions/workflows/$workflow_file/runs?branch=$wtag&per_page=1" >"$tmp" 2>/dev/null; then
			# A 403 here is almost always the rate limit, which must not read as a
			# failed build.
			say "  the API did not answer (rate limit, or no network). Open it yourself:"
			say "    https://github.com/$repo_slug/actions"
			return 0
		fi
		count=$(sed -n 's/.*"total_count": *\([0-9]*\).*/\1/p' <"$tmp" | head -1)
		if [ "${count:-0}" = 0 ]; then
			waited=$((waited + 1))
			if [ "$waited" -gt "$appear_limit" ]; then
				say ""
				say "  no run for $wtag after $((appear_limit * 10))s, so the workflow probably did"
				say "  not trigger. The release workflow fires on tags matching 'portable-v*';"
				say "  a tag outside that pattern starts nothing here (and a bare vX.Y.Z would"
				say "  start upstream cortex's own release machinery instead)."
				say ""
				say "  The tag IS pushed. Check, and delete it if it was wrong:"
				say "    https://github.com/$repo_slug/actions"
				say "    git -C $repo push origin :refs/tags/$wtag"
				return 1
			fi
			[ "$last" = waiting ] || say "  waiting for the run to appear..."
			last=waiting
			sleep 10
			continue
		fi
		status=$(jget "$tmp" status)
		conclusion=$(jget "$tmp" conclusion)
		url=$(sed -n 's|.*"html_url": *"\(https://github.com/[^"]*/actions/runs/[0-9]*\)".*|\1|p' <"$tmp" | head -1)
		if [ "$status" != "$last" ]; then
			say "  $status${conclusion:+ ($conclusion)}"
			last="$status"
		fi
		if [ "$status" = completed ]; then
			say "  $url"
			if [ "$conclusion" != success ]; then
				fail "the release build concluded \"$conclusion\"; the tag exists but nothing was published"
			fi
			break
		fi
		sleep 15
	done

	# The run succeeding is not the same as the release existing with its assets on it,
	# and the second is what a user downloads.
	say ""
	if curl -fsS "$api/releases/tags/$wtag" >"$tmp" 2>/dev/null; then
		assets=$(grep -c '"browser_download_url"' <"$tmp" || true)
		say "published $wtag with $assets asset(s)"
		sed -n 's|.*"browser_download_url": *"\([^"]*\)".*|  \1|p' <"$tmp"
		# Four tarballs and checksums.txt. A short count means a platform did not upload.
		[ "$assets" = 5 ] || say "  NOTE: expected 5 (four tarballs and checksums.txt)"
	else
		say "the run finished but $wtag has no release yet; GitHub can lag a few seconds:"
		say "  https://github.com/$repo_slug/releases/tag/$wtag"
	fi
	rm -f "$tmp"
	trap - EXIT
}

prefix=portable-
say "cortex-portable release"
say ""

# ---------------------------------------------------------------- upstream version ----
#
# Read from upstream's own /releases/latest redirect, not from the pinned core module:
# core has no release tags, so its version is always a pseudo-version and says nothing
# about which Cortex RELEASE this corresponds to.
upstream_latest=$(curl -fsSI https://github.com/rossoctl/cortex/releases/latest 2>/dev/null |
	tr -d '\r' | sed -n 's|^[Ll]ocation:.*/tag/||p' | tail -1)
if [ -z "$upstream_latest" ]; then
	say "  upstream        could not be read (no network?); not checking the prefix"
else
	say "  upstream        $upstream_latest  (rossoctl/cortex's newest release)"
fi

newest=$(git tag -l "${prefix}v*" | sed "s/^${prefix}//" | sort -V | tail -1)
if [ -z "$newest" ]; then
	say "  ours            none yet"
	cur_upstream="${upstream_latest:-v0.0.0}"
	next_counter=1
else
	say "  ours            $newest"
	# Split v<upstream>-portable.N on the LAST portable marker, so an upstream
	# prerelease (v0.10.0-rc.1.portable.1) splits correctly too.
	cur_upstream=${newest%%-portable.*}
	cur_upstream=${cur_upstream%%.portable.*}
	next_counter=$((${newest##*portable.} + 1))
fi

if [ -n "$want_version" ]; then
	next="$want_version"
	say "  next            $next  (you named it)"
elif [ -n "$upstream_latest" ] && [ "$upstream_latest" != "$cur_upstream" ]; then
	# The case this check exists for. The counter belongs to an upstream version, so a
	# new upstream means counter 1 -- carrying the old counter forward would claim a
	# seventh release of something that has had none.
	next="${upstream_latest}-portable.1"
	say "  next            $next"
	say ""
	say "  NOTE: upstream moved from $cur_upstream to $upstream_latest, so the counter resets"
	say "        to 1. The scheme names the upstream Cortex a release carries; see"
	say "        internal/version. Pass --version to override."
else
	next="${cur_upstream}-portable.${next_counter}"
	say "  next            $next"
fi
tag="${prefix}${next}"
say "  tag             $tag"
say ""

# --watch is about a release that EXISTS, so it watches the newest tag rather than the
# next one -- which is what somebody who has just pushed wants, and what the computed
# "next" is deliberately not.
if [ "$mode" = watch ]; then
	wanted=${want_version:-$newest}
	if [ -z "$wanted" ]; then
		fail "there is no release to watch yet"
	fi
	watch_run "${prefix}${wanted}"
	exit 0
fi

# ------------------------------------------------------------------------- checks ----
problems=0
check() {
	if [ "$2" = ok ]; then
		printf '  [ok]   %s\n' "$1"
	else
		printf '  [FAIL] %s\n           %s\n' "$1" "$3"
		problems=$((problems + 1))
	fi
}

branch=$(git rev-parse --abbrev-ref HEAD)
head=$(git rev-parse --short HEAD)

if [ -z "$(git status --porcelain)" ]; then
	check "the working tree is clean" ok
else
	check "the working tree is clean" no \
		"$(git status --porcelain | wc -l | tr -d ' ') file(s) uncommitted; the tag would not include them"
fi

if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
	check "$tag does not exist yet" no "it already exists locally -- pick another version, or delete it"
elif git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null 2>&1; then
	check "$tag does not exist yet" no "it already exists on origin -- a release may already be published"
else
	check "$tag does not exist yet" ok
fi

if upstream_ref=$(git rev-parse -q --verify "origin/$branch" 2>/dev/null); then
	ahead=$(git rev-list --count "$upstream_ref..HEAD")
	if [ "$ahead" = 0 ]; then
		check "every commit is pushed" ok
	else
		check "every commit is pushed" no \
			"$ahead commit(s) are only local; the workflow builds the TAG, so push the branch first"
	fi
else
	check "every commit is pushed" no "origin/$branch does not exist; push the branch first"
fi

# Rule 1: no existing upstream file modified or deleted, and nothing added outside this
# directory except the release workflow. The workflow checks this too and fails the
# build; finding out here costs nothing.
base=$(cat "$root/.upstream-base")
touched=$(git diff --diff-filter=MD --name-only "$base" -- . ':(exclude)cortex-portable')
if [ -z "$touched" ]; then
	check "no upstream file is modified or deleted" ok
else
	check "no upstream file is modified or deleted" no "$(printf '%s' "$touched" | tr '\n' ' ')"
fi
added=$(git diff --diff-filter=A --name-only "$base" -- . ':(exclude)cortex-portable')
if [ "$added" = ".github/workflows/cortex-portable-release.yml" ]; then
	check "only the release workflow is added outside cortex-portable" ok
else
	check "only the release workflow is added outside cortex-portable" no \
		"found: $(printf '%s' "$added" | tr '\n' ' ')"
fi

# Toolchain and module cache, shared with local-build.sh.
# shellcheck source=scripts/goenv.sh
. "$root/scripts/goenv.sh"
cd "$root"

if [ "$skip_tests" = yes ]; then
	printf '  [skip] gofmt, vet, tidy and the tests (--skip-tests)\n'
else
	printf '  [....] gofmt, vet, tidy and every test -- about half a minute\n'
	tests_out=$(
		{
			fmt=$(gofmt -l ./cmd ./internal ./test) && [ -z "$fmt" ] || {
				echo "gofmt wants: $fmt"
				exit 1
			}
			"$GO_BIN" vet -tags "$GO_TAGS" ./... || exit 1
			"$GO_BIN" mod tidy -diff || exit 1
			"$GO_BIN" test -tags "$GO_TAGS" -p 1 -count=1 ./... || exit 1
		} 2>&1
	) && tests_ok=yes || tests_ok=no
	if [ "$tests_ok" = yes ]; then
		check "gofmt, vet, tidy and every test" ok
		# A skipped suite reads as a passing one in the summary line. Say so instead.
		skipped=$(printf '%s' "$tests_out" | grep -c 'SKIP' || true)
		[ "$skipped" = 0 ] || printf '         note: %s test(s) SKIPPED -- see below\n%s\n' \
			"$skipped" "$(printf '%s' "$tests_out" | grep 'SKIP' | sed 's/^/           /')"
	else
		check "gofmt, vet, tidy and every test" no "$(printf '%s' "$tests_out" | tail -4 | tr '\n' ' ')"
	fi
fi

say ""
if [ "$problems" -gt 0 ]; then
	fail "$problems check(s) failed; nothing was built and nothing was pushed"
fi

# -------------------------------------------------------------------------- build ----
#
# The same four platforms the release workflow builds, with the tarballs and
# checksums.txt named exactly as it names them -- so what a person downloads is testable
# before it is published rather than after. One binary per tarball; there were two until
# updating became a subcommand (docs/design.md section 7).
dist="$root/bin"
if [ "$do_build" = no ]; then
	say "  [skip] the local build (--no-build)"
else
	say "building $next for four platforms"
	mkdir -p "$dist"
	rm -f "$dist"/cortex-portable_*.tar.gz "$dist/checksums.txt"
	for p in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
		os=${p%/*}
		arch=${p#*/}
		stage="$dist/.stage-$os-$arch"
		rm -rf "$stage"
		mkdir -p "$stage"
		printf '  %s/%s\n' "$os" "$arch"
		VERSION="$next" GOOS="$os" GOARCH="$arch" GOENV_QUIET=1 \
			"$root/scripts/local-build.sh" "$next" "$stage/cortex-portable" >/dev/null
		# Also under the Makefile's own name, for anyone who has used `make release`.
		cp "$stage/cortex-portable" "$dist/cortex-portable-$os-$arch"
		tar -C "$stage" -czf "$dist/cortex-portable_${next}_${os}_${arch}.tar.gz" cortex-portable
		rm -rf "$stage"
	done
	# sha256sum is coreutils and absent on macOS; `shasum -a 256` writes the same
	# two-space format, so `shasum -c checksums.txt` verifies either.
	(cd "$dist" && if command -v sha256sum >/dev/null 2>&1; then
		sha256sum cortex-portable_*.tar.gz >checksums.txt
	else
		shasum -a 256 cortex-portable_*.tar.gz >checksums.txt
	fi)
	say ""
	(cd "$dist" && ls -lh cortex-portable_*.tar.gz checksums.txt | sed 's/^/  /')
	host="$dist/cortex-portable-$("$GO_BIN" env GOHOSTOS)-$("$GO_BIN" env GOHOSTARCH)"
	say ""
	say "  the host binary reports:"
	"$host" version | sed 's/^/    /'
	# The stamp is the thing most likely to be wrong and least likely to fail loudly.
	got=$("$host" version | head -1 | sed 's/^cortex-portable //')
	[ "$got" = "$next" ] || fail "the built binary reports $got, not $next"
	say ""
	say "  verify:  cd $dist && shasum -c checksums.txt"
fi

# --------------------------------------------------------------------------- plan ----
say ""
say "This will:"
say "  tag       $tag  ->  $head on $branch"
say "  push      that tag to origin, which starts the release workflow"
say ""
say "The workflow rebuilds all four platforms from the tag and publishes them as Latest."
say "The tarballs above are a rehearsal, not what gets published. cortex-portable's daily"
say "check begins offering the release six hours after it is published."
say ""

if [ "$approve" != yes ]; then
	say "Nothing was tagged and nothing was pushed. To do it:"
	say ""
	say "    $0 --yes${want_version:+ --version $want_version}"
	exit 0
fi

# Annotated, not signed: this project's commits and tags are unsigned by choice, and -s
# would fail wherever the signing key is not reachable.
git tag -a "$tag" -m "cortex-portable $next"
say "tagged $tag"
git push origin "$tag"
say "pushed $tag"

if [ "$watch_after" = yes ]; then
	# The push succeeded whatever the watch says, so the distinction is reported rather
	# than collapsed into this script's exit code alone.
	if watch_run "$tag"; then
		say ""
		say "done: $tag is tagged, pushed, built and published."
	else
		say ""
		say "$tag is tagged and pushed, but the watch above did not see it published."
		say "The push is not in doubt; what happened after it is."
		exit 1
	fi
else
	say ""
	say "not watching (--no-watch). To watch it later:"
	say "    $0 --watch --version $next"
fi
