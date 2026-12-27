// Package strict reads the files of a bridge, and refuses what is not exactly
// right in them.
package strict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
)

// ReadFile reads a file of at most limit bytes. name is how the error calls a
// file that is larger.
func ReadFile(path, name string, limit int64) ([]byte, error) {
	// #nosec G304 -- paths come only from the operator's command line, configuration and folder.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is too large", name)
	}
	return b, err
}

// Decode accepts exactly one JSON value with no unknown and no repeated
// field.
func Decode(b []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("text after the json value")
	}
	return checkRepeats(json.NewDecoder(bytes.NewReader(b)))
}

// checkRepeats reads one valid JSON value and refuses an object that has a
// field two times. Go would keep the last one, and mix the elements of lists.
func checkRepeats(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			if t, err = d.Token(); err != nil {
				return err
			}
			name, _ := t.(string)
			if seen[foldName(name)] {
				return fmt.Errorf("the field %q is there more than one time", name)
			}
			seen[foldName(name)] = true
		}
		if err = checkRepeats(d); err != nil {
			return err
		}
	}
	_, err = d.Token() // the end of the object or list
	return err
}

// foldName gives the same text for all names that go takes for one field: it
// ignores the case, also of letters such as the long s.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		first := r
		for o := unicode.SimpleFold(r); o != r; o = unicode.SimpleFold(o) {
			first = min(first, o)
		}
		return first
	}, name)
}
