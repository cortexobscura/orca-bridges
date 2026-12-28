.PHONY: check build test lint gosec vuln fuzz claude live

check: build test lint gosec vuln

# the program for macos and linux. the output is thrown away.
build:
	go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/orca-peer
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/orca-peer
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/orca-peer
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/orca-peer

# no network, no model and no orca: all of them have a stand-in.
test:
	go test -race -timeout 2m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...
	go vet -tags live ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# half a minute of random input for each reader.
fuzz:
	go test ./internal/message -run '^$$' -fuzz FuzzDecode -fuzztime 30s
	go test ./internal/message -run '^$$' -fuzz FuzzCut -fuzztime 30s
	go test ./internal/job -run '^$$' -fuzz FuzzList -fuzztime 30s

# the real claude code with an invented key, and a server on this computer in the
# place of the api. run it before another version goes into `tested`.
claude:
	ORCA_PEER_CLAUDE="$$(command -v claude)" go test -count=1 -v -run TestNothingPrivate ./internal/model

# the built program with real accounts over their relay, on macos. ORCA_PEER_LIVE is a
# folder outside of a repository, see cmd/orca-peer/live_test.go. it needs about six minutes.
live:
	go test -tags live -count=1 -v -timeout 15m -run '^TestLive' ./cmd/orca-peer
