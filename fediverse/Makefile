.PHONY: check build test lint gosec vuln live

check: build test lint gosec vuln

# the output is thrown away.
build:
	CGO_ENABLED=0 go build -o /dev/null ./...
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/fedi-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/fedi-probe

# this needs no server. what needs real ones is in `make live`.
test:
	go test -race -timeout 2m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# all proofs of docs/facts.md, on two real gotosocial servers in docker that no other
# computer can reach, and that can reach no other one. it needs about a minute.
live:
	./lab/live.sh
