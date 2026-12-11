VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
PREFIX  ?= /usr/local
SYSCONFDIR ?= /etc
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build mcp-client test lint install install-user uninstall dist clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/terminal-share ./cmd/terminal-share

# A stand-in for the Agent that calls the MCP tools (see docs/testing.md).
mcp-client:
	go build -o bin/mcp-client ./local-test/mcp-client

test:
	go test -race ./...

lint:
	test -z "$$(gofmt -l .)" || (gofmt -l . && false)
	go mod tidy -diff
	go vet ./...
	GOOS=darwin go vet ./...

# System-wide install from source (run with sudo): the binary plus
# /etc/terminal-share/config.toml and conf.d/. An existing config.toml is kept.
install: build
	mkdir -p $(DESTDIR)$(PREFIX)/bin $(DESTDIR)$(SYSCONFDIR)/terminal-share/conf.d
	install -m 755 bin/terminal-share $(DESTDIR)$(PREFIX)/bin/terminal-share
	test -e $(DESTDIR)$(SYSCONFDIR)/terminal-share/config.toml || \
		install -m 644 internal/config/default.toml $(DESTDIR)$(SYSCONFDIR)/terminal-share/config.toml
	install -m 644 packaging/conf.d-README $(DESTDIR)$(SYSCONFDIR)/terminal-share/conf.d/README

# Install for the current user only, no root needed (~/.local/bin). The
# built-in defaults are used; customise with ~/.config/terminal-share/.
install-user: build
	mkdir -p $(HOME)/.local/bin
	install -m 755 bin/terminal-share $(HOME)/.local/bin/terminal-share
	@echo "Installed ~/.local/bin/terminal-share. Optional: terminal-share service install"

uninstall:
	rm -f $(DESTDIR)$(PREFIX)/bin/terminal-share

# Snapshot release binaries (Linux + macOS, amd64 + arm64) and checksums in dist/ (needs goreleaser).
dist:
	goreleaser release --snapshot --clean

clean:
	rm -rf bin dist
