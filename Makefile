.PHONY: build install test check

# Builds ./pipod in the repo root, where the bash script used to live, so
# existing aliases and symlinks keep working.
build:
	go build -o pipod ./cmd/pipod

# Installs pipod into $GOBIN (default ~/go/bin).
install:
	go install ./cmd/pipod

test:
	go test ./...

check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }
	go vet ./...
	go test ./...
