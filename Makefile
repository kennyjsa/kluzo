# Single entry point for build and quality checks (docs/development.md).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

.PHONY: build web eval dist test test-integration lint arch vuln check clean

# The web (web/, ADR 0016) builds only when it exists; Go builds and tests use the embedded placeholder.
web:
	@if [ -f web/package.json ]; then cd web && npm ci && npm run build && npm test; else echo "no web/ yet"; fi

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/kluzo ./cmd/kluzo

# A/B of the code map (docs/research/code-map-ab.md): make eval [SET=...] [OUT=...] [ARGS=--prepare]
SET ?= docs/research/eval/code-map.yaml
OUT ?= eval
eval: build
	bin/kluzo eval $(SET) --out $(OUT) $(ARGS)

dist:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o dist/kluzo-$$os-$$arch ./cmd/kluzo || exit 1; \
	done

test:
	go test -race -count=1 -timeout 14m ./...

test-integration:
	go test -tags integration -count=1 ./...

lint:
	go vet ./...
	golangci-lint run

arch:
	go test -count=1 ./internal/archtest/

vuln:
	govulncheck ./...

check: lint arch test

clean:
	rm -rf bin dist
