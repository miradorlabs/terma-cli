# End-to-end tests: real harness binaries, real provider credentials, the real terma
# binary, checked against the collection matrix. Built in the pinned Go image,
# run natively where the harnesses and their logins are.
GO_IMAGE := golang:1.27.3-bookworm@sha256:972b4110ba0f47539a975c31e52c64765e1ff19f2d74469ae4a595c6676e80a5
HOST_OS   := $(shell uname -s | tr A-Z a-z)
HOST_ARCH := $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
ROOT      := $(abspath ../..)
GO := docker run --rm -v "$(ROOT)":/src -w /src/test/e2e \
       -v terma-cli-gocache:/root/.cache/go-build -v terma-cli-gomod:/go/pkg/mod \
       -e CGO_ENABLED=0 -e GOTOOLCHAIN=auto -e GOOS=$(HOST_OS) -e GOARCH=$(HOST_ARCH) $(GO_IMAGE)

.PHONY: build tidy vet test run telemetry
tidy:
	$(GO) go mod tidy
vet:
	$(GO) sh -c 'gofmt -l . && go vet ./...'
# The terma binary the sandboxes call, and the test binary, both for this host.
build:
	$(GO) sh -c 'cd /src && go build -o test/e2e/bin/terma ./cmd/terma && cd test/e2e && go test -c -o bin/e2e.test .'
# Offline contracts exercise malformed evidence without launching harnesses.
test: build
	TERMA_E2E=0 ./bin/e2e.test -test.v -test.timeout 1m

# Real harnesses, local fixture providers, no account credentials or paid calls.
telemetry: build
	TERMA_E2E=1 TERMA_E2E_BINARY="$(CURDIR)/bin/terma" \
	 ./bin/e2e.test -test.v -test.timeout 30m \
	 -test.run '^(TestClaudeTelemetry|TestCodexTelemetry|TestClaudeInteractiveFields|TestClaudeStopFailureDelivery|TestRelay.*|TestMachineHooks.*|TestPi.*|TestOmp.*|TestOpenCode.*|TestAntigravity.*|TestDsh.*|TestHermes.*|TestDesktopGrant|TestUpgradeFrom033)$$'
# Loads test/e2e/.env.local (credentials, never committed) and runs every scenario.
# RUN=TestClaude... narrows it; ARGS adds test flags.
run: build
	@set -a; [ -f .env.local ] && . ./.env.local; set +a; \
	 TERMA_E2E=1 TERMA_E2E_BINARY="$(CURDIR)/bin/terma" PATH="$(CURDIR)/bin:$$PATH" \
	 ./bin/e2e.test -test.v -test.timeout 25m $(if $(RUN),-test.run '$(RUN)') $(ARGS); \
	 result=$$?; echo; echo "report: $(CURDIR)/report/latest.md"; exit $$result

# The machine scenarios on a fresh Linux machine (test/e2e/machine/Dockerfile): global mode
# and the core relay contracts, with real Claude Code and Codex, as a developer's
# machine would run them. terma and the test binary are built for Linux here and
# mounted in. CLAUDE_VERSION / CODEX_VERSION pick the agents; RUN narrows the scenarios.
MACHINE_IMAGE   := terma-e2e-machine
CLAUDE_VERSION  ?= 2.1.285
CODEX_VERSION   ?= 0.158.0
# The files profile (profile_files_test.go) traces each build with strace here, the Linux
# build of each harness: MACHINE_CLAUDE_VERSIONS / MACHINE_CODEX_VERSIONS pick other builds
# than the image's (a version list the suite fetches), as the reference's frequent check does.
# MACHINE_CONTRACTS are terma's checks, MACHINE_PROFILES the reference's files profiles: the
# reference's frequent check runs the checks and the profiles of the harness of each build it
# captures (MACHINE_PROFILES=TestCodexProfileFiles).
MACHINE_CONTRACTS ?= TestGlobalMode.*|TestRelayClaude|TestRelayCodex|TestRelayNegativeControls|TestRelayResumedElsewhere
MACHINE_PROFILES  ?= TestClaudeProfileFiles|TestCodexProfileFiles
MACHINE_RUN     ?= ^($(MACHINE_CONTRACTS)$(if $(MACHINE_PROFILES),|$(MACHINE_PROFILES)))$$
MACHINE_CLAUDE_VERSIONS ?= installed
MACHINE_CODEX_VERSIONS  ?= installed
LINUX_GO := docker run --rm -v "$(ROOT)":/src -w /src/test/e2e \
       -v terma-cli-gocache:/root/.cache/go-build -v terma-cli-gomod:/go/pkg/mod \
       -e CGO_ENABLED=0 -e GOTOOLCHAIN=auto -e GOOS=linux -e GOARCH=$(HOST_ARCH) $(GO_IMAGE)
.PHONY: machines machine-image
machine-image:
	docker build --build-arg CLAUDE_VERSION=$(CLAUDE_VERSION) --build-arg CODEX_VERSION=$(CODEX_VERSION) \
	 -t $(MACHINE_IMAGE):$(CLAUDE_VERSION)-$(CODEX_VERSION) machine
machines: machine-image
	# -buildvcs=false: git rejects the mounted repo's owner inside the container, and this
	# test binary carries no version anyway.
	$(LINUX_GO) sh -c 'cd /src && go build -buildvcs=false -o test/e2e/bin/linux/terma ./cmd/terma && cd test/e2e && go test -c -o bin/linux/e2e.test .'
	# seccomp and AppArmor unconfined: Codex runs tool commands in bwrap, which needs the user
	# namespaces Docker's default seccomp profile forbids and the mounts its default AppArmor
	# profile forbids ("bwrap: Failed to make / slave"). Docker Desktop applies neither. An
	# Ubuntu 24.04+ host also gives bwrap no capabilities in its user namespace ("bwrap:
	# loopback: Failed RTM_NEWADDR") until `sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`,
	# which CI's machine job runs first. SYS_PTRACE: strace follows the files profile's builds,
	# which a host's ptrace policy (Yama) may otherwise refuse inside the container.
	docker run --rm --security-opt seccomp=unconfined --security-opt apparmor=unconfined --cap-add SYS_PTRACE -v "$(CURDIR)":/work/e2e -w /work/e2e \
	 -e TERMA_E2E=1 -e TERMA_ENV=dev -e TERMA_E2E_BINARY=/work/e2e/bin/linux/terma \
	 -e TERMA_E2E_CLAUDE_VERSIONS=$(MACHINE_CLAUDE_VERSIONS) -e TERMA_E2E_CODEX_VERSIONS=$(MACHINE_CODEX_VERSIONS) \
	 -e TERMA_E2E_KNOWN_UPSTREAM=codex-session-end -e TERMA_E2E_REPORT=report/linux \
	 -e TERMA_E2E_UNCLASSIFIED -e TERMA_E2E_TRACE_DIR -e TERMA_E2E_VERSIONS_DIR=versions/linux \
	 $(MACHINE_IMAGE):$(CLAUDE_VERSION)-$(CODEX_VERSION) \
	 ./bin/linux/e2e.test -test.v -test.timeout 40m -test.run '$(if $(RUN),$(RUN),$(MACHINE_RUN))'

# The compatibility matrix (docs/COMPATIBILITY.md, docs/compat/) and the field catalog
# (docs/FIELDS.md, docs/compat/fields.json): merge the latest runs' report/compat.json —
# this machine's, and the Linux machine's from `make machines` — and this machine's field
# census, report/fields.json, into
# the history and catalog and render them. RUNS and FIELD_RUNS name other runs' files (CI's
# artefacts). The nightly job does the same on the compat-matrix branch, where both live.
RUNS ?= $(wildcard report/compat.json report/linux/compat.json)
FIELD_RUNS ?= $(wildcard report/fields.json)
CENSUS_RUNS ?= $(wildcard report/census.json)
NOTE_RUNS ?= $(wildcard report/notes.json report/linux/notes.json)
COMPATGEN = go run ./compatgen $(foreach r,$(RUNS),-run $(r)) $(foreach f,$(FIELD_RUNS),-fields $(f)) $(foreach c,$(CENSUS_RUNS),-census $(c)) $(foreach n,$(NOTE_RUNS),-notes $(n))
.PHONY: compat drift
compat:
	$(COMPATGEN)
# What the runs changed against the committed history and catalog, said in report/drift.md
# and report/slack.json (the nightly job posts it); LINK is the run's URL.
drift:
	$(COMPATGEN) -digest report -source $(if $(LINK),-link '$(LINK)')
