package secret

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxFile is more than any password or token has.
const maxFile = 1 << 10

// ReadFile reads a file that has one secret on one line, such as a password. Only its
// owner may read the file. name is how an error calls it. No error has a part of the
// content.
func ReadFile(path, name string) (string, error) {
	// #nosec G304 -- the path is operator configuration.
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New(name + ": must be a regular file that only its owner can read (chmod 600)")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	text := strings.TrimRight(string(b), "\r\n")
	if text == "" || len(b) > maxFile || !utf8.ValidString(text) || strings.ContainsFunc(text, unicode.IsControl) {
		return "", errors.New(name + ": must have exactly one line, with the secret and nothing else")
	}
	return text, nil
}
