.PHONY: check build test lint gosec vuln live live-probe live-bridge service

check: build test lint gosec vuln

# the output is thrown away.
build:
	CGO_ENABLED=0 go build -o /dev/null ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-xmpp
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-xmpp
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/xmpp-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-xmpp
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/xmpp-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-xmpp

# this needs no server. what needs a real one is in `make live`.
test:
	go test -race -timeout 2m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# all proofs of docs/facts.md, and the built bridge with a fake orca, each on a real server
# in docker that no other computer can reach, and that can reach no other one. the two parts
# run at the same time, and need about a minute. the server is ejabberd 26.04, and
# SERVER=prosody-13.0 takes another one. lab/live.sh has the list.
live:
	$(MAKE) -j2 live-probe live-bridge

live-probe:
	./lab/live.sh

live-bridge:
	./lab/live.sh bridge

# the service with the real launchd of this user. it adds an agent with a name of its own
# for about a minute, and removes it. it touches no other one.
service:
	KALI_XMPP_REAL_SERVICE=1 go test -count=1 -timeout 4m -v -run TestRealService ./cmd/kali-xmpp
