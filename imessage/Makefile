.PHONY: check build test lint gosec vuln probe sign fuzz

check: build test lint gosec vuln

# the probe runs on macos alone, with no cgo. the output is thrown away. linux is
# only for the tests.
build:
	CGO_ENABLED=0 go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/imessage-probe
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/imessage-probe

# all databases are invented, and no test speaks to messages. it needs
# /usr/bin/sqlite3, which macos has.
test:
	go test -race -timeout 3m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

fuzz:
	go test ./internal/chatdb -run '^$$' -fuzz FuzzDecodeBody -fuzztime 1m

# the program for the test by hand, see docs/hand-test.md. another BUILD makes
# another program.
BUILD ?= 1
probe:
	CGO_ENABLED=0 go build -trimpath -ldflags '-X main.build=$(BUILD)' -o ../dist/imessage-probe ./cmd/imessage-probe

# gives it a signature that is the same after each build, so that macos keeps the
# permissions: make sign IDENTITY="name of the certificate"
sign: probe
	@test -n "$(IDENTITY)" || { echo 'name a certificate: make sign IDENTITY="..."'; exit 1; }
	codesign --force --identifier com.github.cortexobscura.imessage-probe --sign "$(IDENTITY)" ../dist/imessage-probe
	codesign --display --requirements - ../dist/imessage-probe
