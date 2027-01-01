# Single entry point for build and quality checks (docs/development.md).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

.PHONY: build eval dist test test-integration lint arch vuln check clean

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

# Floor of the total coverage of make test (ADR 0031, #69): the total measured
# in CI when the floor was added, rounded down, minus one.
COVER_MIN = 79

test:
	go test -race -count=1 -timeout 14m -coverprofile=cover.out ./...
	@total=$$(go tool cover -func=cover.out | awk '/^total:/ { sub("%", "", $$3); print $$3 }'); \
	echo "total coverage: $$total% (floor $(COVER_MIN)%)"; \
	awk -v t="$$total" -v m="$(COVER_MIN)" 'BEGIN { exit !(t + 0 >= m + 0) }' || \
		{ echo "total coverage $$total% is below COVER_MIN $(COVER_MIN)%"; exit 1; }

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
	rm -rf bin dist cover.out
