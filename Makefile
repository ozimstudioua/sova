VERSION ?= $(shell cat VERSION)
GO      ?= $(shell command -v go || echo $(HOME)/.local/go/bin/go)
REPO    ?= https://github.com/ozimstudioua/sova
LDFLAGS := -s -w -X sova/internal/buildinfo.Version=$(VERSION) -X sova/internal/buildinfo.Repo=$(REPO)
DIST    := dist
VM      ?= zerg@127.0.0.1
VM_PORT ?= 2222

.PHONY: all web build test dist release publish ship shots deploy-vm clean

all: dist

web:
	cd web && npm ci --no-fund --no-audit && npm run build

build: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(DIST)/linux-amd64/sova ./cmd/sova
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(DIST)/linux-arm64/sova ./cmd/sova

test:
	cd web && npm test
	$(GO) vet ./...
	$(GO) test ./...

# Release archives: sova-VERSION-linux-ARCH.tar.gz with the installer inside.
dist: build
	@set -e; for arch in amd64 arm64; do \
	  d=$(DIST)/sova-$(VERSION)-linux-$$arch; rm -rf $$d; mkdir -p $$d/systemd; \
	  cp $(DIST)/linux-$$arch/sova deploy/install.sh deploy/sova.env LICENSE $$d/; \
	  cp deploy/systemd/*.service $$d/systemd/; \
	  for f in sova install.sh sova.env LICENSE; do [ -s $$d/$$f ] || { echo "missing $$d/$$f"; exit 1; }; done; \
	  ls $$d/systemd/*.service >/dev/null; \
	  tar -C $(DIST) --owner=0 --group=0 --numeric-owner -czf $$d.tar.gz sova-$(VERSION)-linux-$$arch; \
	  echo "built $$d.tar.gz"; \
	done

# Files for a GitHub release vVERSION of $(REPO) (made by .github/workflows/release.yml):
#   sova-VERSION-linux-{amd64,arm64}.tar.gz  SHA256SUMS  install.sh  latest
# The workflow publishes them as a draft; `make publish` signs SHA256SUMS on
# the maintainer's computer and publishes the release (see docs/RELEASING.md).
# Servers then install with: curl -fsSL $(REPO)/releases/latest/download/install.sh | bash -
RELEASE_KEYS = $(shell grep -v '^\#' internal/release/keys.txt | awk 'NF {print $$1}' | tr '\n' ' ')

release: dist
	@[ -n "$(strip $(RELEASE_KEYS))" ] || { echo "internal/release/keys.txt has no key: run go run ./cmd/sova-release keygen"; exit 1; }
	@set -e; r=$(DIST)/release; rm -rf $$r; mkdir -p $$r; \
	cp $(DIST)/sova-$(VERSION)-linux-*.tar.gz $$r/; \
	(cd $$r && sha256sum sova-*.tar.gz > SHA256SUMS); \
	echo $(VERSION) > $$r/latest; \
	sed -e 's|@REPO@|$(REPO)|g' -e 's|@RELEASE_KEYS@|$(strip $(RELEASE_KEYS))|g' deploy/get.sh > $$r/install.sh; \
	echo "release files in $$r"

# Sign the draft release vVERSION made by the workflow and publish it.
publish:
	deploy/publish-release.sh $(VERSION)

# The whole release in one go: make ship (next patch), make ship V=minor,
# make ship V=0.4.0. See deploy/release.sh.
ship:
	deploy/release.sh $(V)

# Screenshots for the product site from the demo server: make shots S="sites plans"
shots:
	node deploy/shots/shots.mjs $(S)

# Install the amd64 build on the local test VM.
deploy-vm: dist
	scp -P $(VM_PORT) -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
	  $(DIST)/sova-$(VERSION)-linux-amd64.tar.gz $(VM):/tmp/
	# Unpacked by root into a private folder (no site owner can swap the
	# installer before it runs) and removed afterwards: the file watch
	# would report it otherwise.
	ssh -p $(VM_PORT) -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR $(VM) \
	  'set -e; d=$$(sudo mktemp -d); sudo tar -xzf /tmp/sova-$(VERSION)-linux-amd64.tar.gz --no-same-owner -C "$$d"; rm -f /tmp/sova-$(VERSION)-linux-amd64.tar.gz; \
	   sudo "$$d/sova-$(VERSION)-linux-amd64/install.sh"; sudo rm -rf "$$d"'

clean:
	rm -rf $(DIST)
