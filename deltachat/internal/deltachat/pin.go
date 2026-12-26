// Package deltachat runs the official deltachat-rpc-server as a child process
// and makes the few calls that the bridge needs.
package deltachat

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
)

//go:embed pin.json
var pinJSON []byte

// pin is the one release of core that this code accepts.
type pin struct {
	Version string            `json:"version"`
	SHA256  map[string]string `json:"sha256"`
}

func readPin() (pin, error) {
	var p pin
	if err := json.Unmarshal(pinJSON, &p); err != nil {
		return pin{}, fmt.Errorf("pin.json: %w", err)
	}
	return p, nil
}

// platform names a build as the release files of core do.
func platform(goos, goarch string) (string, error) {
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[goarch]
	system := map[string]string{"darwin": "macos", "linux": "linux"}[goos]
	if arch == "" || system == "" {
		return "", fmt.Errorf("no pinned core for %s/%s", goos, goarch)
	}
	return arch + "-" + system, nil
}

// pinned returns the version, the name of the release file and its digest for
// this machine.
func pinned() (version, asset, digest string, err error) {
	p, err := readPin()
	if err != nil {
		return "", "", "", err
	}
	name, err := platform(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", "", "", err
	}
	return p.Version, "deltachat-rpc-server-" + name, p.SHA256[name], nil
}

// verify fails when the file is not the pinned binary.
func verify(path, digest string) error {
	f, err := os.Open(path) // #nosec G304 -- the operator names the binary
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != digest {
		return fmt.Errorf("%s is not the pinned core: its sha256 is %s, not %s", path, got, digest)
	}
	return nil
}

const releases = "https://github.com/chatmail/core/releases/download/"

// maxBinary is far above the 17 MB of a release file.
const maxBinary = 100 << 20

// Version is the pinned release, such as v2.73.0.
func Version() string {
	p, err := readPin()
	if err != nil {
		panic(err) // pin.json is a part of this program, and a test reads it
	}
	return p.Version
}

// Path is where Fetch puts the pinned core in dir.
func Path(dir string) (string, error) {
	_, asset, _, err := pinned()
	return filepath.Join(dir, asset), err
}

// Fetch downloads the pinned core into dir, unless it is there, and returns its
// path. The file gets its name, and may be executed, only after its digest was
// right.
func Fetch(ctx context.Context, dir string) (string, error) {
	version, asset, digest, err := pinned()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, asset)
	if verify(path, digest) == nil {
		return path, nil
	}
	return fetch(ctx, releases+version+"/"+asset, digest, path)
}

func fetch(ctx context.Context, url, digest, path string) (_ string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download of core: %s", resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(path), "download-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	_, err = io.Copy(f, io.LimitReader(resp.Body, maxBinary))
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if err = verify(f.Name(), digest); err != nil {
		return "", err
	}
	if err = os.Chmod(f.Name(), 0o700); err != nil { // #nosec G302 -- it must be executable
		return "", err
	}
	return path, os.Rename(f.Name(), path)
}
