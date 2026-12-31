VERSION ?= $(shell git describe --tags --always --dirty)

.PHONY: build test cov lint

build:
	go build -ldflags "-X main.version=$(VERSION)" -o subway .

test:
	go test -race -coverprofile=cover.out ./...

cov: test
	go tool cover -html=cover.out

lint:
	golangci-lint run
	shellcheck bin/xdg-open
