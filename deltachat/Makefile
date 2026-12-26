.PHONY: check build test lint gosec vuln contract live pin

check: build test lint gosec vuln contract

# the bridge will run on macos and linux, so ci proves the build for both. the
# output is thrown away.
build:
	go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-delta
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-delta
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-delta
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-delta

# the tests of a package need some seconds. a hang must fail early, with the
# stacks that go prints at its own limit and not at the limit of the ci job.
test:
	go test -race -timeout 2m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...
	go vet -tags core ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# the tests that run the pinned core, with no network account. the core is kept
# in bin/, and its digest is checked at each use.
contract:
	CORE="$$(go run ./cmd/delta-probe fetch -dir bin)" go test -tags core -count=1 -timeout 2m -run '^TestCore' ./internal/deltachat

# makes three test accounts on $TEST_RELAY, or cm.dctui.me, and sends about 25 messages.
live:
	go run ./cmd/delta-probe live

pin:
	./scripts/pin.sh "$(VERSION)"
