.PHONY: check build test lint gosec vuln live

check: build test lint gosec vuln

# the bridge is for macos, and also builds on linux. the output is thrown away.
build:
	go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-sshchat
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-sshchat
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-sshchat
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-sshchat

# the tests of a package need some seconds. a hang must fail early, with the
# stacks that go prints at its own limit and not at the limit of the ci job.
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

# the built program against a real ssh-chat-v2 on this computer, with keys that are
# made for the test and a fake orca. SSH_CHAT is the path of the built server. it
# needs less than two minutes.
live:
	go test -race -tags live -count=1 -v -timeout 10m -run '^TestLive' ./internal/room
