# cortex-portable
#
# One binary that runs Cortex against your own agent traffic and writes only into one
# directory you approve.

# The portable version IS the upstream version it was built from, with a -portable.N
# suffix only when there is more than one portable release of one upstream version.
# See internal/version for the scheme and why ordering needs a tuple compare.
#
# UPSTREAM is the upstream release tag, or "main". UPSTREAM_COMMIT is the commit of the
# core module this links. Both are stamped into the binary; unstamped builds say "dev"
# and report the commit from their own build info, so they cannot lie about it.
VERSION        ?= dev
UPSTREAM       ?= main
UPSTREAM_COMMIT ?= $(shell GOWORK=off go list -m -f '{{.Version}}' github.com/rossoctl/cortex/core 2>/dev/null | sed 's/.*-//')

# The plugins the generated config names. Pinned as a literal rather than read from
# cortex's scripts/profile-tags, because a build must not depend on having a cortex
# checkout -- cortex is a dependency of this module, not a sibling of it. The config
# template and this list have to agree: a tag dropped here yields a binary that
# rejects its own config at boot, which internal/live's tests catch.
# Read from .build-tags so the Makefile, the README and anybody running go by hand all
# use one list. A tag dropped from it yields a binary that rejects its own config at
# boot, which internal/live's tests catch.
TAGS := $(shell cat .build-tags)

# CGO off everywhere, exported so every recipe and every sub-shell inherits it. The
# only cgo dependency in cortex's core is the cpex plugin, which sits behind a build
# tag this project never sets -- which is what makes a single static binary per
# platform possible. Setting it per-command instead left the host build reaching for a
# C toolchain it does not need.
export CGO_ENABLED := 0

# GOWORK=off, exported for every recipe.
#
# This directory is a module of its own, and when it sits inside a cortex checkout it
# is NOT one of the modules go.work lists -- so a bare `go build` here fails with
# "contained in a module that is not one of the workspace modules". Go suggests
# `go work use .`, which would EDIT go.work, and this project's rule is that it
# modifies no existing file of the cortex repository. Turning the workspace off is the
# version of that fix which touches nothing.
#
# It is also correct outside a checkout, where there is no workspace to turn off.
export GOWORK := off

BUILDFLAGS := -tags $(TAGS) -trimpath
VPKG := github.com/aslom/cortex-portable/internal/version
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X $(VPKG).portable=$(VERSION) \
	-X $(VPKG).upstream=$(UPSTREAM) \
	-X $(VPKG).upstreamCommit=$(UPSTREAM_COMMIT)

PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

.PHONY: build
build:
	go build $(BUILDFLAGS) -ldflags="$(LDFLAGS)" -o bin/cortex-portable ./cmd/cortex-portable

.PHONY: release
release:
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; \
	  echo "building $$os/$$arch"; \
	  GOOS=$$os GOARCH=$$arch go build $(BUILDFLAGS) \
	    -ldflags="$(LDFLAGS)" -o bin/cortex-portable-$$os-$$arch ./cmd/cortex-portable || exit 1; \
	done
	@ls -lh bin/

.PHONY: test
test:
	go test $(BUILDFLAGS) ./...

# The end-to-end tests bind the fixed 47800-47804 block, so they cannot run in
# parallel with each other or with a running server. -p 1 keeps packages sequential.
.PHONY: test-e2e
test-e2e:
	go test $(BUILDFLAGS) -p 1 -count=1 ./test/...

.PHONY: check
check: build
	gofmt -l ./cmd ./internal ./test
	go vet $(BUILDFLAGS) ./...
	go mod tidy -diff
	go test $(BUILDFLAGS) -p 1 -count=1 ./...

# Regenerate the embedded CA. Read scripts/gen-ca.sh first: rotating it re-points
# every client configured against the old one, and every already-downloaded binary
# keeps the old one.
.PHONY: ca
ca:
	./scripts/gen-ca.sh

.PHONY: clean
clean:
	$(RM) -r bin
