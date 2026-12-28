.PHONY: check build test lint gosec vuln live

check: build test lint gosec vuln

# the bridge will run on macos and linux, with no cgo. the output is thrown away.
build:
	CGO_ENABLED=0 go build ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/matrix-probe
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/matrix-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/matrix-probe
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/matrix-probe
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-matrix
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-matrix
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/kali-matrix
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/kali-matrix

# the proofs with real encryption, on a small homeserver in the process. they wait
# most of the time, so 12 run at once also with fewer cores, as in make live.
# the limit is for each package. the job of ci has 6 minutes, with the build in it.
test:
	go test -race -parallel 12 -timeout 4m ./...

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...

gosec:
	gosec ./...

vuln:
	govulncheck ./...

# the same proofs against tuwunel. it needs docker, and removes its container.
live:
	CGO_ENABLED=0 go run ./cmd/matrix-probe live
