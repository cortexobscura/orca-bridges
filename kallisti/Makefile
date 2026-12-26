.PHONY: check build test lint gosec vuln

check: build test lint gosec vuln

# the bridge runs on a mac, so ci on linux also proves the mac build. the output
# is thrown away, so that this never replaces the binary of a running bridge.
build:
	go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali

test:
	go test -race ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...
