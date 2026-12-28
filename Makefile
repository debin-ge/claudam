# claudam build entry points. `make ci` is the whole local CI
# (08 §2.10: the repository is local-only for now).

GO        ?= go
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X claudam/internal/version.Version=$(VERSION)
BIN       := bin
# Built with the current toolchain (an installed binary may be older than go.mod).
STATICCHECK ?= $(GO) run honnef.co/go/tools/cmd/staticcheck@v0.8.2
SCRIPTS   := $(patsubst deploy/agent/%,%,$(wildcard deploy/agent/*.sh deploy/agent/tests/*.sh))

.PHONY: all ci vet lint test test-race build claudam-gw claudam-ap agent control image shellcheck test-scripts test-systemd test-install-shell test-rename gwlab aplab caplab s3lab weblab portallab metricslab hostlab release-package host-deploy golden clean check-public web-tools web-install web-check web-types web-image web-dev web-e2e web-e2e-run e2e-pages tenant-install tenant-same tenant-check tenant-types tenant-preview tenant-e2e tenant-e2e-run

all: build

ci: vet lint test-race build shellcheck test-scripts test-systemd test-install-shell test-rename web-check tenant-check web-e2e tenant-e2e

vet:
	$(GO) vet ./...
	$(GO) vet -tags fakeresource ./...

lint:
	$(STATICCHECK) ./...
	$(STATICCHECK) -tags fakeresource ./...

test:
	$(GO) test ./...

# The fake resource only exists under the fakeresource build tag (06 M1):
# the binary installed on a real host never contains it.
test-race:
	$(GO) test -race -tags fakeresource ./...

# claudam-gw is embedded into claudam-agent, so it is built first (10 M4).
claudam-gw:
	@if [ -d cmd/claudam-gw ]; then CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o internal/guest/assets/claudam-gw ./cmd/claudam-gw; \
	else echo "cmd/claudam-gw not written yet (M4); skipping"; fi

# claudam-ap is embedded the same way, for the access point template (10 M8-03).
claudam-ap:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o internal/guest/assets/claudam-ap ./cmd/claudam-ap

agent: claudam-gw claudam-ap
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/linux-amd64/claudam-agent ./cmd/claudam-agent

control:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/claudam-control ./cmd/claudam-control

build: agent control

# claudam-control image for arm64 and amd64; it carries the agent binaries that
# claudam-control registers and signs at startup (03 §5).
image: agent
	docker buildx build --platform linux/arm64,linux/amd64 -f deploy/Dockerfile -t claudam-control:$(VERSION) .

# The release package's scripts and test/hostlab's wrappers.
LAB_SCRIPTS = deploy/release/package.sh deploy/release/assemble.sh test/hostlab/files/apt-get test/hostlab/files/systemctl \
	test/hostlab/files/useradd test/hostlab/files/psql test/hostlab/files/timedatectl test/hostlab/files/hostlab-sampler

shellcheck:
	@if command -v shellcheck >/dev/null; then shellcheck deploy/agent/*.sh deploy/agent/tests/*.sh deploy/rename-claudam.sh deploy/tests/*.sh web/dev.sh $(LAB_SCRIPTS); \
	elif docker info >/dev/null 2>&1; then docker run --rm -v "$(CURDIR)/deploy/agent:/mnt:ro" -w /mnt koalaman/shellcheck:stable $(SCRIPTS) && \
		docker run --rm -v "$(CURDIR)/deploy:/mnt:ro" -w /mnt koalaman/shellcheck:stable rename-claudam.sh tests/rename-claudam.sh && \
		docker run --rm -v "$(CURDIR)/web:/mnt:ro" -w /mnt koalaman/shellcheck:stable dev.sh && \
		docker run --rm -v "$(CURDIR):/mnt:ro" -w /mnt koalaman/shellcheck:stable $(LAB_SCRIPTS); \
	else echo "shellcheck unavailable; skipping"; fi

# The rollback scripts run under dash with util-linux flock, as on the PVE
# host; they never call the agent binary (04 §9.4, §11).
SCRIPT_IMAGE ?= debian:trixie-slim
test-scripts:
	@if docker info >/dev/null 2>&1; then docker run --rm -v "$(CURDIR)/deploy/agent:/a:ro" $(SCRIPT_IMAGE) sh /a/tests/run.sh; \
	else sh deploy/agent/tests/run.sh; fi

# The units and rollback scripts under a real systemd: a Debian 13
# container with systemd as PID 1 (10 §6; M3-07, M3-11).
test-systemd:
	go test -tags systemdtest -count=1 ./test/systemd/

# The one-time switch of a control plane from cc-platform to claudam
# (09 §10.1): against throwaway Compose projects with their own data.
test-rename:
	@if docker info >/dev/null 2>&1; then sh deploy/tests/rename-claudam.sh; \
	else echo "docker unavailable; skipping test-rename"; fi

# The work VM's install shell (04 §7.3a) against a real sh, flock, setsid,
# timeout and python3 in an Ubuntu 24.04 container (06 §3, M10-04).
test-install-shell:
	@if docker info >/dev/null 2>&1; then $(GO) test -tags installshtest -count=1 -run '^TestInContainer' ./internal/guest/; \
	else echo "docker unavailable; skipping test-install-shell"; fi

# The gateway lab (10 M4-01): QEMU software emulation on this Mac; slow, by
# hand only, not part of ci. Needs `brew install qemu` and network access.
gwlab: claudam-gw
	go test -tags gwlab -count=1 -v -timeout 150m -run '^TestGatewayLab$$' ./test/gwlab/

# The access point template lab (10 M8-04): the Access recipe and the
# embedded claudam-ap in the same QEMU setup; by hand only, not part of ci.
aplab: claudam-ap
	go test -tags gwlab -count=1 -v -timeout 120m -run '^TestAccessLab$$' ./test/gwlab/

# The claudam-ap lab (10 M8-03): the real claudam-ap in a privileged alpine:3.24
# container (Docker); by hand only, not part of ci. Needs network access.
caplab:
	$(GO) test -tags caplab -count=1 -v -timeout 15m ./test/caplab/

# The backup upload lab (10 M7-07): the real upload against versitygw with
# TLS in Docker, downloaded and opened with the recovery key; by hand
# only, not part of ci. Needs Docker and network access.
s3lab:
	$(GO) test -tags s3lab -count=1 -v -timeout 15m ./test/s3lab/

# The web admin (11 §4.2, §7). Every npm step runs in a container that sees
# only web/admin/ (and, for the type generation, the OpenAPI file read-only);
# only the install has network. The Go side never needs Node.
WEB_TOOLS := claudam-web-tools
WEB_RUN   := docker run --rm -v "$(CURDIR)/web/admin:/w" -v claudam-web-pnpm-store:/pnpm-store -w /w
WEB_API   := -v "$(CURDIR)/api/public/openapi.yaml:/openapi.yaml:ro"

web-tools:
	docker build -q --target tools -t $(WEB_TOOLS) web >/dev/null

# By the lockfile only; dependencies run no install scripts (pnpm-workspace.yaml).
web-install: web-tools
	$(WEB_RUN) $(WEB_TOOLS) pnpm install --frozen-lockfile

# Types up to date with the OpenAPI file, type check, lint, unit tests, build
# and the build output check. Skipped without Docker, like shellcheck.
web-check:
	@if docker info >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory web-install && \
		$(WEB_RUN) --network none $(WEB_API) $(WEB_TOOLS) pnpm run check; \
	else echo "docker unavailable; skipping web-check"; fi

# Regenerate src/api/schema.d.ts after changing api/public/openapi.yaml.
web-types: web-tools
	$(WEB_RUN) --network none $(WEB_API) $(WEB_TOOLS) pnpm run types

# The web image with both sets of pages, with the same version as
# claudam-control (09 §10).
web-image:
	docker build --build-arg VERSION=$(VERSION) -t claudam-web:$(VERSION) web

# The dev server against the control plane on this computer, read-only
# (11 §8.1); WRITES=1 lets changes through. Stop with Ctrl-C: the session
# is revoked.
web-dev: web-install
	WRITES=$(WRITES) web/dev.sh

# Whole-page checks (11 §8.2): Playwright against the built web image, with
# /api/ answered from src/fixtures/ in the browser. Playwright runs in the
# web container's network namespace (the page is on claudam.localhost, a secure
# context), on an internal network: no control plane, no internet.
# Part of ci; skipped without Docker. E2E names the container and network
# (claudam-web-$(E2E)) and the image tag (claudam-web:$(E2E)): another checkout on
# this computer runs it at the same time with E2E=<another name>.
PLAYWRIGHT_IMAGE := mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5
E2E ?= e2e
E2E_NAME := claudam-web-$(E2E)
web-e2e:
	@if docker info >/dev/null 2>&1; then $(MAKE) --no-print-directory web-e2e-run; \
	else echo "docker unavailable; skipping web-e2e"; fi

web-e2e-run: web-install
	$(MAKE) --no-print-directory e2e-pages PAGES=admin

# The tests of web/$(PAGES) against the web image: admin is on its port
# 8080, tenant on 8081.
e2e-pages:
	docker build -q --build-arg VERSION=e2e -t claudam-web:$(E2E) web >/dev/null
	@docker rm -f -v $(E2E_NAME) >/dev/null 2>&1; docker network rm $(E2E_NAME) >/dev/null 2>&1; true
	docker network create --internal $(E2E_NAME) >/dev/null
	docker run -d --rm --name $(E2E_NAME) --network $(E2E_NAME) \
		--read-only --tmpfs /config:uid=10002,gid=10002,mode=0700 --tmpfs /data:uid=10002,gid=10002,mode=0700 \
		--cap-drop ALL --security-opt no-new-privileges claudam-web:$(E2E) >/dev/null
	@for i in $$(seq 30); do docker exec $(E2E_NAME) wget -q -O /dev/null http://127.0.0.1:8080/ 2>/dev/null && break; sleep 0.5; done
	docker run --rm --init --ipc=host --network container:$(E2E_NAME) -v "$(CURDIR)/web/$(PAGES):/w" -w /w \
		$(PLAYWRIGHT_IMAGE) node node_modules/@playwright/test/cli.js test; \
		status=$$?; docker rm -f -v $(E2E_NAME) >/dev/null; docker network rm $(E2E_NAME) >/dev/null; exit $$status

# The user portal (12 §8), like the web admin: every npm step in a container
# that sees only web/tenant/ (and the OpenAPI file, for the types), without
# network after the install.
TENANT_RUN := docker run --rm -v "$(CURDIR)/web/tenant:/w" -w /w
TENANT_API := -v "$(CURDIR)/api/user/openapi.yaml:/openapi.yaml:ro"

tenant-install: web-tools
	$(TENANT_RUN) -v claudam-web-pnpm-store:/pnpm-store $(WEB_TOOLS) pnpm install --frozen-lockfile

# The copied components, colours and helpers are the web admin's (08 §2.19).
tenant-same:
	diff -r web/admin/src/components/ui web/tenant/src/components/ui
	diff -r web/admin/src/styles web/tenant/src/styles
	@for f in index.css lib/utils.ts lib/time.ts; do cmp web/admin/src/$$f web/tenant/src/$$f || exit 1; done

tenant-check: tenant-same
	@if docker info >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory tenant-install && \
		$(TENANT_RUN) --network none $(TENANT_API) $(WEB_TOOLS) pnpm run check; \
	else echo "docker unavailable; skipping tenant-check"; fi

# Regenerate src/api/schema.d.ts after changing api/user/openapi.yaml.
tenant-types: web-tools
	$(TENANT_RUN) --network none $(TENANT_API) $(WEB_TOOLS) pnpm run types

# One file to open with a double click: web/tenant/dist-preview/index.html.
tenant-preview: tenant-install
	$(TENANT_RUN) --network none $(WEB_TOOLS) pnpm run preview

# Every scene of the preview, and the real pages in the web image with
# /api/ answered in the browser. Not at the same time as web-e2e: the container
# has the same name.
tenant-e2e:
	@if docker info >/dev/null 2>&1; then $(MAKE) --no-print-directory tenant-e2e-run; \
	else echo "docker unavailable; skipping tenant-e2e"; fi

tenant-e2e-run: tenant-preview
	$(MAKE) --no-print-directory e2e-pages PAGES=tenant

# The web container lab (10 M9-03): a separate Compose project from
# deploy/compose.yaml with its own ports, keys and database; checks the
# response headers, the Host header through Caddy, the networks and the
# images. By hand only, not part of ci. Needs Docker and `make agent`.
weblab:
	$(GO) test -tags weblab -count=1 -v -timeout 20m ./test/weblab/

# The user portal end to end in Chromium, Firefox and WebKit (12 §10, §11):
# the assembled control plane, both sets of pages behind a real Caddy with
# HTTPS, a fake mail server and a fake Google. By hand only, not part of ci.
# Needs Docker Desktop. PORTALLAB_ONLY=<project> runs one browser's tests.
portallab: tenant-install
	PLAYWRIGHT_IMAGE=$(PLAYWRIGHT_IMAGE) $(GO) test -tags portallab -count=1 -v -timeout 30m ./test/portallab/

# Replays rrddata recorded on a real host (pvesh get …/rrddata, kept out of
# git in .local/) through the simulated PVE, the agent program and
# claudam-control (M14-19); writes control's answers to $(RRD)/out/.
metricslab:
	CLAUDAM_RRD_DIR=$(abspath $(RRD)) $(GO) test -tags metricslab -count=1 -v -timeout 10m ./test/metricslab/

# The release package (08 §2.17, 09 §13.1): dist/<VERSION>/claudam-<VERSION>-
# linux-<ARCH>.tar.gz and SHA256SUMS, built in pinned images; the same
# script runs in .github/workflows/release.yml. ARCH=arm64 only for
# test/hostlab on an arm64 computer; the host is amd64.
ARCH ?= amd64
release-package:
	VERSION=$(VERSION) ARCH=$(ARCH) GOTAGS=$(GOTAGS) bash deploy/release/package.sh

# Upgrade the control plane on the host (09 §13.7): claudam-deploy upgrade,
# from this computer over SSH, with .local/deploy.env.
host-deploy:
	@if [ -z "$(filter command line,$(origin VERSION))" ]; then echo "make host-deploy VERSION=<version>" >&2; exit 2; fi
	$(GO) run ./cmd/claudam-deploy upgrade --version $(VERSION)

# The deployer lab (10 M12-07, 06 M12 hostlab rows): Debian 13 containers
# with systemd and sshd, a fake GitHub serving packages built here, the real
# deployer against them. Slow, by hand only, not part of ci; needs Docker
# and network access (Debian packages, images).
hostlab: agent
	$(GO) test -tags hostlab -count=1 -v -timeout 90m ./test/hostlab/

# Regenerate golden digests. Only when a digest change is intended AND a
# migration keeps old values valid (02 §1.2).
# Before every push to the public repository (control-plane-on-host.md
# section 12): no real host address, node name, domain, provider, proxy
# address or personal e-mail in anything git would commit.
check-public:
	sh deploy/public/check.sh

golden:
	$(GO) test ./internal/resources/ -run TestGolden -update
	$(GO) test ./internal/guest/gwapi/ -run TestConfigDigestGolden -update
	$(GO) test ./internal/guest/apapi/ -run 'TestConfigDigestGolden|TestAccountDigestGolden' -update

clean:
	rm -rf $(BIN) internal/guest/assets/claudam-gw internal/guest/assets/claudam-ap
