.PHONY: check build test lint gosec vuln live

check: build test lint gosec vuln

# the output is thrown away.
build:
	CGO_ENABLED=0 go build -o /dev/null ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/irc-probe
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/irc-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/irc-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/irc-probe

# this needs no server. the proofs on a real ergo are in `make live`.
test:
	go test -race -timeout 2m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# all proofs of docs/facts.md on a real ergo of this computer. ERGO is the full path
# of the program. it needs about a minute.
live:
	IRC_PROBE_ERGO="$(ERGO)" go test -race -count=1 -v -timeout 4m -run '^TestLive$$' ./cmd/irc-probe
