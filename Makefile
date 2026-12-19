GO ?= go
BINARY ?= bin/møbius
CMD_DIR := ./cmd/mobius
PKGS := ./...
GOFILES := $(shell find cmd internal -name '*.go' -type f | sort)
GOCACHE ?= /tmp/mobius-gocache
GOMODCACHE ?= /tmp/mobius-gomodcache
VERSION ?= dev
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/sohooo/moebius/internal/buildinfo.Version=$(VERSION) -X github.com/sohooo/moebius/internal/buildinfo.Commit=$(COMMIT) -X github.com/sohooo/moebius/internal/buildinfo.Date=$(BUILD_DATE)

export GOCACHE
export GOMODCACHE

.PHONY: build test fmt fmt-check tidy run clean verify help diff-markdown comment version schema-sync schema-verify

build: $(BINARY)

$(BINARY): $(GOFILES) go.mod go.sum
	mkdir -p $(dir $(BINARY))
	$(GO) build -ldflags '$(LDFLAGS)' -o $(BINARY) $(CMD_DIR)

test:
	$(GO) test $(PKGS)

.PHONY: lab-up lab-test lab-ownership lab-status lab-down lab-doctor lab-update lab-clean lab-check
LAB_COMPOSE := docker --context colima-mobius compose -p mobius-lab -f dev/gitlab/compose.yaml
LAB := python3 -u dev/gitlab/lab.py

lab-up:
	colima start mobius --cpu 4 --memory 8 --disk 35 --arch aarch64 --vm-type vz --runtime docker \
		--activate=false --mount none --mount-inotify=false --ssh-agent=false --ssh-config=false \
		--network-address=false --network-host-addresses=false --vz-rosetta=false --binfmt=false --kubernetes=false
	$(LAB) profile
	$(LAB_COMPOSE) up -d
	$(LAB) init

lab-doctor:
	$(LAB) doctor

lab-update:
	$(LAB) update

lab-clean:
	$(LAB) clean

lab-check:
	python3 -m unittest discover -s dev/gitlab -p 'test_*.py'

lab-test: lab-doctor
	$(LAB) test

lab-ownership: lab-doctor
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -o bin/lab/mobius ./cmd/mobius
	docker --context colima-mobius build --pull --no-cache -t mobius-lab:dev -f dev/gitlab/Dockerfile bin/lab
	$(LAB) ownership

lab-status:
	$(LAB_COMPOSE) ps
	$(LAB) status

lab-down:
	$(LAB_COMPOSE) stop -t 120
	colima stop mobius

fmt:
	gofmt -w $(GOFILES)

fmt-check:
	@files="$$(gofmt -l $(GOFILES))"; \
	if [ -n "$$files" ]; then \
		printf 'gofmt needed for:\n%s\n' "$$files"; \
		exit 1; \
	fi

tidy:
	$(GO) mod tidy

run:
	./$(BINARY) diff

diff-markdown:
	./$(BINARY) diff --output-format markdown

comment:
	./$(BINARY) comment

version:
	./$(BINARY) version

verify: fmt-check test build

schema-sync:
	$(GO) run ./cmd/schema-sync

schema-verify:
	$(GO) run ./cmd/schema-sync --verify

clean:
	rm -f $(BINARY)

help:
	@printf '%s\n' \
		'build   Build the møbius binary at bin/møbius' \
		'test    Run Go tests' \
		'fmt     Format Go sources with gofmt' \
		'fmt-check Check Go source formatting without modifying files' \
		'tidy    Sync Go module dependencies' \
		'run     Run "bin/møbius diff"' \
		'diff-markdown  Run "bin/møbius diff --output-format markdown"' \
		'comment Run "bin/møbius comment"' \
		'version Run "bin/møbius version"' \
		'schema-sync Import schema sources and regenerate the embedded schema bundle' \
		'schema-verify Verify the embedded schema bundle is up to date' \
		'verify  Format, test, and build' \
		'lab-up / lab-down   Start or stop the isolated GitLab CE lab' \
		'lab-doctor / lab-update   Check the running lab or update its Docker runtime' \
		'lab-clean   Preview cleanup of retired test projects and unused build cache' \
		'lab-check / lab-test / lab-ownership   Offline checks, webhook demo, or end-to-end suite' \
		'clean   Remove the built binary'

.PHONY: vulncheck
vulncheck:
	@. scripts/security/versions.env; $(GO) run golang.org/x/vuln/cmd/govulncheck@$$GOVULNCHECK_VERSION ./...
