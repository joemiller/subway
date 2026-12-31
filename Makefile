VERSION ?= $(shell git describe --tags --always --dirty)

.PHONY: build test lint

build:
	go build -ldflags "-X main.version=$(VERSION)" -o subway .

test:
	go test -race ./...

lint:
	golangci-lint run
	shellcheck bin/xdg-open
