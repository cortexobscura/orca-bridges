package strict

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecode(t *testing.T) {
	type inner struct {
		ID int `json:"id"`
	}
	for text, want := range map[string]string{
		`{"name":"a","list":[{"id":1},{"id":2}]}`: "",
		`{}`:                         "",
		`{"other":1}`:                "unknown field",
		`{"name":1}`:                 "cannot unmarshal",
		`{"name":"a"} {}`:            "text after the json value",
		`{"name":"a"}x`:              "text after the json value",
		`{"name":"a","name":"b"}`:    "more than one time",
		`{"name":"a","NAME":"b"}`:    "more than one time",
		`{"list":[],"li\u017ft":[]}`: "more than one time",
		`{"list":[{"id":1,"id":2}]}`: "more than one time",
		`{"name":`:                   "unexpected EOF",
		``:                           "EOF",
	} {
		var into struct {
			Name string  `json:"name"`
			List []inner `json:"list"`
		}
		if err := Decode([]byte(text), &into); want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}
}

func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadFile(path, "x", 5); err != nil || string(b) != "12345" {
		t.Errorf("got %q, %v", b, err)
	}
	if _, err := ReadFile(path, "the file", 4); err == nil || err.Error() != "the file is too large" {
		t.Errorf("got %v", err)
	}
	if _, err := ReadFile(path+"x", "x", 4); !os.IsNotExist(err) {
		t.Errorf("got %v", err)
	}
}
