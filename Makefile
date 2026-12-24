BINARY := oclean
VERSION ?= dev
COVERAGE_MIN ?= 85
VERSION_LDFLAGS := -X oclean/internal/oclean.Version=$(VERSION)
GOVULNCHECK_VERSION ?= v1.11.0
STATICCHECK_VERSION ?= v0.8.2
GOSEC_VERSION ?= v2.30.0
ACTIONLINT_VERSION ?= v1.7.12

.PHONY: build release release-check test test-race vet fmt fmt-check cover smoke security staticcheck check-scripts ci-local clean

build:
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BINARY) ./cmd/oclean

release:
	go build -ldflags "-s -w $(VERSION_LDFLAGS)" -o $(BINARY) ./cmd/oclean

release-check: release
	@version="$(VERSION)"; \
	case "$$version" in \
		v[0-9]*.[0-9]*.[0-9]*) ;; \
		*) echo "VERSION must be a v-prefixed SemVer tag (for example VERSION=v0.1.0)" >&2; exit 1 ;; \
	esac; \
	got="$$(./$(BINARY) --version)"; \
	if [ "$$got" != "oclean $$version" ]; then \
		echo "version mismatch: got '$$got', want 'oclean $$version'" >&2; exit 1; \
	fi; \
	./$(BINARY) --help >/dev/null; \
	./$(BINARY) analyze --help >/dev/null; \
	./$(BINARY) vacuum --help >/dev/null; \
	ver="$${version#v}"; \
	if ! awk -v ver="$$ver" 'index($$0, "## [" ver "]") == 1 { found = 1 } END { exit found ? 0 : 1 }' CHANGELOG.md; then \
		echo "CHANGELOG.md has no [$$ver] section" >&2; exit 1; \
	fi; \
	echo "release check passed for $$version"

test:
	go test ./...

test-race:
	go test -race -shuffle=on ./... -count=1

vet:
	go vet ./...

fmt:
	gofmt -w .

fmt-check:
	@files="$$(gofmt -l .)"; \
	if [ -n "$$files" ]; then \
		echo "Files need gofmt:"; \
		echo "$$files"; \
		exit 1; \
	fi

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out
	@total="$$(go tool cover -func=coverage.out | awk '/^total:/ {gsub("%", "", $$3); print $$3}')"; \
	awk -v total="$$total" -v min="$(COVERAGE_MIN)" 'BEGIN { \
		if (total + 0 < min + 0) { \
			printf "coverage %.1f%% is below required %s%%\n", total, min; \
			exit 1; \
		} \
		printf "coverage %.1f%% meets minimum %s%%\n", total, min; \
	}'

smoke: build
	./$(BINARY) --version
	./$(BINARY) --help >/dev/null
	./$(BINARY) analyze --help >/dev/null
	./$(BINARY) vacuum --help >/dev/null

security:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...
	go run github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION) -exclude-dir=.agents ./...

staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

check-scripts:
	@for script in scripts/*.sh; do sh -n "$$script"; done
	shellcheck scripts/*.sh
	sh scripts/test-package-release.sh
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) .github/workflows/*.yml

ci-local: fmt-check vet test-race cover smoke check-scripts

clean:
	rm -f $(BINARY)
