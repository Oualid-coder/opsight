SHELL := /bin/sh
BIN := $(CURDIR)/bin

# Pinned tool versions (see README, "Pinned versions").
GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION := v1.10.0

# The observed stack. It is started and read, never modified.
RELAY_DIR ?= $(HOME)/work/relay

.DEFAULT_GOAL := help

.PHONY: help
help: ## List the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "%-18s %s\n", $$1, $$2}'

$(BIN)/golangci-lint:
	GOBIN=$(BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(BIN)/govulncheck:
	GOBIN=$(BIN) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

.PHONY: build
build: ## Build opsight (MCP server) and opsight-lab (evaluations, demo) into ./bin
	go build -trimpath -o $(BIN)/opsight ./cmd/opsight
	go build -trimpath -o $(BIN)/opsight-lab ./cmd/opsight-lab

.PHONY: test
test: ## Unit tests (no network, no Docker)
	go test -race -count=1 ./...

.PHONY: test-integration
test-integration: relay-up build ## Integration tests against the real Relay stack
	go test -race -count=1 -tags integration ./...

.PHONY: lint
lint: $(BIN)/golangci-lint vuln ## gofmt, go vet, golangci-lint and govulncheck
	@test -z "$$(gofmt -l cmd internal runbooks)" || { echo "gofmt needed:"; gofmt -l cmd internal runbooks; exit 1; }
	go vet -tags integration ./...
	$(BIN)/golangci-lint run --build-tags integration ./...

.PHONY: vuln
vuln: $(BIN)/govulncheck ## Known vulnerabilities reachable from the code
	$(BIN)/govulncheck ./...

.PHONY: relay-up
relay-up: ## Start the observed stack (Relay) and wait until it is healthy
	$(MAKE) -C $(RELAY_DIR) up

.PHONY: embed-up
embed-up: ## Start the local embedding model (Ollama in Docker, pinned, 127.0.0.1 only)
	./scripts/embed-up.sh

.PHONY: embed-down
embed-down: ## Stop the local embedding model (the downloaded model is kept)
	docker compose -f deploy/ollama/compose.yml down

.PHONY: eval
eval: relay-up embed-up build ## Replay every evaluation and write reports/eval-report.md
	set -a && . $(RELAY_DIR)/var/keycloak.env && set +a && \
	RELAY_DIR=$(RELAY_DIR) $(BIN)/opsight-lab eval -out reports

.PHONY: demo
demo: relay-up embed-up build ## Start everything, break the SMS provider, show the assistant's investigation
	set -a && . $(RELAY_DIR)/var/keycloak.env && set +a && \
	$(BIN)/opsight-lab demo

.PHONY: clean
clean: ## Remove build outputs
	rm -rf $(BIN)/opsight $(BIN)/opsight-lab
