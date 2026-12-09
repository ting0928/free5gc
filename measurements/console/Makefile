# Builds umc-console. demo.sh looks for it at measurements/console/umc-console.
#
#   make          build umc-console
#   make check    gofmt, go vet and go test -race
#   make clean    remove umc-console
#
# The build reads the PCF's config code from the NFs/pcf submodule (see go.mod).

GO ?= go
BIN := umc-console
PCF := ../../NFs/pcf

.PHONY: all build test vet fmt check clean

all: build

build: | $(PCF)/go.mod
	$(GO) build -o $(BIN) .

test: | $(PCF)/go.mod
	$(GO) test -race ./...

vet: | $(PCF)/go.mod
	$(GO) vet ./...

fmt:
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "gofmt needed: $$files" >&2; exit 1; fi

check: fmt vet test

clean:
	rm -f $(BIN)

$(PCF)/go.mod:
	@echo "NFs/pcf is empty: run 'git submodule update --init NFs/pcf' in the repository root" >&2; exit 1
