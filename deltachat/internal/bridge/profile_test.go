package bridge

import (
	"bytes"
	"image"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// drawing makes a square, or a picture with another height. No picture is in the
// repository.
func drawing(t *testing.T, kind string, side int, height ...int) []byte {
	t.Helper()
	p := image.NewPaletted(image.Rect(0, 0, side, append(height, side)[0]), palette.Plan9)
	var b bytes.Buffer
	var err error
	switch kind {
	case "png":
		err = png.Encode(&b, p)
	case "jpeg":
		err = jpeg.Encode(&b, p, nil)
	case "gif":
		err = gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{p, p}, Delay: []int{1, 1}})
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestProfile(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		put := func(name string, b []byte) {
			if err := os.WriteFile(filepath.Join(x.dir, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// step starts the bridge and returns what it changed in the account.
		step := func(what string, want ...string) {
			t.Helper()
			x.db.config = nil
			x.ok(t, func() {
				nap(5 * time.Second)
				x.current().Kill() // another start of core compares nothing again
				nap(5 * time.Second)
			})
			if !slices.Equal(x.db.config, want) {
				t.Errorf("%s: the changes are %q, want %q", what, x.db.config, want)
			}
		}
		picture := filepath.Join(x.dir, "me.gif")
		owner := *x.saved(t).Owner
		step("nothing is new")

		x.config.DisplayName, x.config.Bio, x.config.Avatar = "𝚝𝚎𝚜𝚝", "one\ntwo ü", "me.gif"
		put("me.gif", drawing(t, "gif", 8))
		step("all is new", "displayname=𝚝𝚎𝚜𝚝", "selfstatus=one\ntwo ü", "selfavatar="+picture)
		step("nothing is new")
		put("me.gif", drawing(t, "png", 8))
		step("another picture in the same file", "selfavatar="+picture)
		put("other", drawing(t, "png", 8))
		x.config.Avatar = filepath.Join(x.dir, "other")
		step("the same picture in another file")
		x.config.Bio = "new"
		step("a new bio", "selfstatus=new")

		// The account keeps its picture when the file is bad.
		for what, b := range map[string][]byte{"no picture": []byte("hello"), "an empty file": {}, "a wide one": drawing(t, "png", maxSide+1, 1), "a high one": drawing(t, "png", 1, maxSide+1)} {
			put("other", b)
			step(what)
		}
		x.config.Avatar = "missing.png"
		step("a missing file")
		x.config.Avatar = "." // a folder
		step("a folder")
		log := x.log.String()
		for _, want := range []string{"is not there or cannot be read", "no png, jpeg or gif", "too large: at most 8000 pixels"} {
			if !strings.Contains(log, want) {
				t.Errorf("the log does not say %q", want)
			}
		}
		if strings.Contains(log, x.dir) || strings.Contains(log, "two ü") {
			t.Error("the log has a path or the bio")
		}

		// Core refuses the file, and the bridge still works.
		x.config.Avatar = "me.gif"
		put("me.gif", drawing(t, "jpeg", 9))
		x.fail()["SetConfig"] = rpc("no such thing")
		step("refused", "selfavatar="+picture)
		x.out.Reset()
		if _, err := x.Status(t.Context(), &x.out); err != nil || !strings.Contains(x.out.String(), "core refused the file") {
			t.Errorf("%v: %s", err, x.out.String())
		}
		step("again after it", "selfavatar="+picture)

		// A new account of core has no picture.
		x.db.values = map[string]string{"displayname": "𝚝𝚎𝚜𝚝", "selfstatus": "new"}
		step("a new account", "selfavatar="+picture)
		x.db.values["selfavatar"] = "/blobs/another.jpg"
		step("another picture in the account", "selfavatar="+picture)
		x.config.Avatar, x.config.Bio = "", ""
		step("no settings", "selfstatus", "selfavatar")
		step("nothing is new")
		if got := *x.saved(t).Owner; got != owner {
			t.Errorf("the owner is %+v now", got)
		}
	})
}

func TestReadAvatar(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	small := drawing(t, "gif", 8)
	for name, c := range map[string]struct {
		file []byte
		want string
	}{
		"gif at the limits":  {append(slices.Clone(small), make([]byte, avatarBytes-len(small))...), ""},
		"gif of 512":         {drawing(t, "gif", 512), ""},
		"gif over the bytes": {append(slices.Clone(small), make([]byte, avatarBytes+1-len(small))...), sayStill},
		"wide gif":           {drawing(t, "gif", 513, 1), sayStill},
		"high gif":           {drawing(t, "gif", 1, 513), sayStill},
		"large png":          {drawing(t, "png", 2000), ""},
		"too many bytes":     {append(slices.Clone(small), make([]byte, maxPicture)...), "too large: at most 10 MB"},
	} {
		if err := os.WriteFile(filepath.Join(x.dir, "a"), c.file, 0o600); err != nil {
			t.Fatal(err)
		}
		x.config.Avatar = "a"
		p, problem := x.readAvatar()
		if !strings.Contains(problem, c.want) || c.want == "" && problem != "" || (p.digest == "") != strings.Contains(problem, "keeps") {
			t.Errorf("%s: got %q, %+v", name, problem, p)
		}
		x.out.Reset()
		if _, err := x.Status(t.Context(), &x.out); err != nil || c.want != "" && !strings.Contains(x.out.String(), c.want) {
			t.Errorf("%s: the status is %v, %s", name, err, x.out.String())
		}
	}
}
