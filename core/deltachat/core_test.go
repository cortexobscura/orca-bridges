//go:build core

package deltachat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color/palette"
	"image/gif"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests run the real pinned binary, with no network. "make contract"
// downloads it and sets CORE.

func coreBinary(t *testing.T) string {
	t.Helper()
	path := os.Getenv("CORE")
	if path == "" {
		t.Fatal("CORE does not name the binary, use make contract")
	}
	_, _, digest, err := pinned()
	if err == nil {
		err = verify(path, digest)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCoreContract(t *testing.T) {
	out, err := exec.Command(coreBinary(t), "--openrpc").Output()
	if err != nil {
		t.Fatal(err)
	}
	var core openrpc
	if err := json.Unmarshal(out, &core); err != nil {
		t.Fatal(err)
	}
	for _, d := range readContract(t).differences(core) {
		t.Error(d)
	}

	// The comparison itself must see each kind of change.
	for want, change := range map[string]func(c contract){
		"Message.showPadlock is gone":            func(c contract) { c.Read["Message"]["showPadlock"] = "boolean" },
		"Message.state is uint32 and not string": func(c contract) { c.Read["Message"]["state"] = "string" },
		"Message.error can be missing":           nil,
		"MessageQuote.messageId is gone":         func(c contract) { c.Read["MessageQuote"]["messageId"] = "uint32" },
		"MessageData.color is gone":              func(c contract) { c.Sent["MessageData"]["color"] = "string?" },
		"MessageQuote needs the new field kind":  func(c contract) { c.Sent["MessageQuote"] = c.Read["MessageQuote"] },
		"the type Padlock is gone":               func(c contract) { c.Read["Padlock"] = nil },
		"the method get_next_msgs_old is gone":   func(c contract) { c.Methods["get_next_msgs_old"] = c.Methods["add_account"] },
		`start_io has the parameters ["accountId uint32"] and not []`: func(c contract) {
			m := c.Methods["start_io"]
			m.Params = nil
			c.Methods["start_io"] = m
		},
		`get_message has the parameters ["accountId uint32" "msgId uint32"] and not ["msgId uint32" "accountId uint32"]`: func(c contract) {
			slices.Reverse(c.Methods["get_message"].Params)
		},
		"add_account returns uint32 and not null": func(c contract) {
			m := c.Methods["add_account"]
			m.Result = "null"
			c.Methods["add_account"] = m
		},
		"the event IncomingPadlock is gone":   func(c contract) { c.Events["IncomingPadlock"] = nil },
		"IncomingMsg.text is gone":            func(c contract) { c.Events["IncomingMsg"]["text"] = "string" },
		"DownloadState has no value Finished": func(c contract) { c.Enums["DownloadState"] = []string{"Finished"} },
	} {
		c := readContract(t)
		if change == nil {
			// Core has a field like this, but none that is not null.
			s := core.Components.Schemas["Message"]
			s.Properties["error"] = schema{Type: "string"}
			c.Read["Message"]["error"] = "string"
		} else {
			change(c)
		}
		if got := c.differences(core); !slices.Contains(got, want) {
			t.Errorf("want %q, got %q", want, got)
		}
	}
}

func TestCoreVersion(t *testing.T) {
	version, _, _, err := pinned()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(coreBinary(t), "--version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != strings.TrimPrefix(version, "v") {
		t.Errorf("got %q, %v; want %s", out, err, version)
	}
}

func TestCoreOffline(t *testing.T) {
	binary, dir, ctx := coreBinary(t), t.TempDir(), t.Context()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	open := func() *Client {
		t.Helper()
		c, err := Start(binary, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Kill)
		return c
	}
	c := open()
	account, err := c.AddAccount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"bot": "1", "displayname": "x"} {
		if err := c.SetConfig(ctx, account, key, value); err != nil {
			t.Error(err)
		}
	}
	if ok, err := c.IsConfigured(ctx, account); ok || err != nil {
		t.Errorf("a new account is configured: %v, %v", ok, err)
	}

	// An error of core is an RPCError, and the server goes on.
	_, err = c.Message(ctx, account, 12345)
	for _, err := range []error{err, c.SetConfig(ctx, account, "no-such-key", "1"), c.StartIO(ctx, 99)} {
		if _, ok := errors.AsType[*RPCError](err); !ok {
			t.Errorf("got %v and not an error of core", err)
		}
	}

	// A second server on the folder ends, and the first one does not notice.
	second := open()
	if _, err := second.AccountIDs(ctx); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("the second server: %v", err)
	}
	if ids, err := c.AccountIDs(ctx); err != nil || !slices.Equal(ids, []uint32{account}) {
		t.Errorf("the first server: %v, %v", ids, err)
	}

	files := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err == nil && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has the mode %o", d.Name(), info.Mode().Perm())
		}
		files++
		return err
	})
	if err != nil || files < 4 {
		t.Errorf("found %d files, %v", files, err)
	}

	// The end of stdin ends it, with an open event call too.
	events := make(chan error)
	go func() {
		for {
			if _, err := c.Events(ctx, account); err != nil {
				events <- err
				return
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)
	c.Stop()
	if err := <-events; !strings.Contains(err.Error(), "exit status 0") {
		t.Errorf("after the end of stdin: %v", err)
	}

	// The lock of a killed server does not stop the next one.
	c = open()
	if _, err := c.AccountIDs(ctx); err != nil {
		t.Error(err)
	}
	c.Kill()
	if ids, err := open().AccountIDs(ctx); err != nil || !slices.Equal(ids, []uint32{account}) {
		t.Errorf("after a kill: %v, %v", ids, err)
	}
}

// TestCoreLongMessage: core keeps a text of any length. The answer over MaxLine must still
// have its id at the start, or a call for it only ends at its deadline.
func TestCoreLongMessage(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := Start(coreBinary(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Kill)
	account, err := c.AddAccount(ctx)
	if err == nil {
		err = c.SetConfig(ctx, account, "bot", "1") // for others, core cuts a long text
	}
	if err != nil {
		t.Fatal(err)
	}
	for size, want := range map[int]error{1 << 20: nil, MaxLine + 1: ErrAnswer} {
		id, err := get[uint32](ctx, c, "add_device_message", account, fmt.Sprint("size ", size), map[string]any{"text": strings.Repeat("a", size)})
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if _, err := c.Message(ctx, account, id); !errors.Is(err, want) || time.Since(begin) > callDeadline/2 {
			t.Errorf("%d bytes: %v after %s", size, err, time.Since(begin))
		}
		// It can be deleted without being read.
		if err := c.Delete(ctx, account, id); err != nil {
			t.Error(err)
		}
		if _, err := c.Message(ctx, account, id); err == nil {
			t.Error("the message is still there")
		}
	}
}

// movie is an animated GIF. noise fills it, so that it gets large.
func movie(t *testing.T, side, frames int, noise bool) []byte {
	t.Helper()
	g := gif.GIF{}
	x := uint32(1)
	for n := range frames {
		p := image.NewPaletted(image.Rect(0, 0, side, side), palette.Plan9)
		for i := range p.Pix {
			if p.Pix[i] = uint8(n * 40); noise {
				x = x*1664525 + 1013904223
				p.Pix[i] = uint8(x >> 24)
			}
		}
		g.Image, g.Delay = append(g.Image, p), append(g.Delay, 10)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Core sends its own copy of the avatar. A small animated GIF must stay as it
// is, and the limits must be the ones that the bridge warns about.
func TestCoreKeepsAnAnimatedAvatar(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := Start(coreBinary(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Kill)
	account, err := c.AddAccount(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	small := movie(t, 64, 4, false)
	for name, x := range map[string]struct {
		file        []byte
		same, fails bool
	}{
		"small":         {small, true, false},
		"512 pixels":    {movie(t, 512, 3, false), true, false},
		"513 pixels":    {movie(t, 513, 3, false), false, false},
		"60000 bytes":   {append(slices.Clone(small), make([]byte, 60_000-len(small))...), true, false},
		"60001 bytes":   {append(slices.Clone(small), make([]byte, 60_001-len(small))...), false, false},
		"much noise":    {movie(t, 200, 3, true), false, false},
		"only a header": {small[:20], false, true},
		"not an image":  {[]byte("hello"), false, true},
	} {
		path := filepath.Join(t.TempDir(), "a picture ü.gif")
		if err := os.WriteFile(path, x.file, 0o600); err != nil {
			t.Fatal(err)
		}
		err := c.SetConfig(t.Context(), account, "selfavatar", path)
		if x.fails {
			if _, ok := errors.AsType[*RPCError](err); !ok {
				t.Errorf("%s: got %v", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		copied, err := c.Config(t.Context(), account, "selfavatar")
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(copied)
		if err != nil {
			t.Fatal(err)
		}
		if same := bytes.Equal(got, x.file); same != x.same {
			t.Errorf("%s: core kept the file: %v", name, same)
		}
		if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, x.file) {
			t.Errorf("%s: core changed the file of the owner: %v", name, err)
		}
	}
	if err := c.UnsetConfig(t.Context(), account, "selfavatar"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"selfavatar", "selfstatus"} { // core has no text of its own
		if v, err := c.Config(t.Context(), account, key); v != "" || err != nil {
			t.Errorf("%s is %q, %v", key, v, err)
		}
	}
	bio := "erste zeile ü\n\n-- 𝚣𝚠𝚎𝚒"
	if err := c.SetConfig(t.Context(), account, "selfstatus", bio); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Config(t.Context(), account, "selfstatus"); v != bio || err != nil {
		t.Errorf("the bio is %q, %v", v, err)
	}
}
