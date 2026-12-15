.PHONY: build build-docker build-vm install install-docker install-vm test check

build: build-docker build-vm

build-docker:
	go build -o pipod ./cmd/pipod

build-vm:
	go build -o pipod-vm ./cmd/pipod-vm

install: install-docker install-vm

install-docker:
	go install ./cmd/pipod

install-vm:
	go install ./cmd/pipod-vm

test:
	go test ./...

check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }
	go vet ./...
	go test ./...
