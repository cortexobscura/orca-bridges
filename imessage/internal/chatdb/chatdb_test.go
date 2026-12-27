package chatdb_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb/chatdbtest"
)

func rows(t *testing.T, r chatdb.Reader, after int64) []chatdb.Row {
	t.Helper()
	got, _, err := r.Rows(t.Context(), after)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRows(t *testing.T) {
	db := chatdbtest.New(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.UTC)
	texts := []string{`it's "quoted" | 'x'; DROP TABLE message; --`, "one\ntwo\n|row|3|", "👋🏽 👩‍👩‍👧 é “curly”", "end\n", "\nCOMMIT;"}
	for _, text := range texts {
		db.Add(t, chatdbtest.Message{Text: text, Time: at})
	}
	got := rows(t, db.Reader(), 1)
	if len(got) != len(texts) {
		t.Fatalf("got %d rows", len(got))
	}
	for i, r := range got {
		if r.Text != texts[i] || !r.Readable || r.ID != int64(i+2) {
			t.Errorf("got %+v, want the text %q", r, texts[i])
		}
	}
	r := got[0]
	if r.FromMe != "0" || r.Service != "iMessage" || r.Sender != chatdbtest.Owner || r.SenderService != "iMessage" ||
		r.Receiver != chatdbtest.Bot || r.Chats != "1" || r.Chat != chatdbtest.Chat || r.Style != "45" ||
		r.Others != chatdbtest.Owner+"\n" || !r.Time().Equal(at) || len(r.GUID) != 32 {
		t.Errorf("got %+v", r)
	}
	for i, v := range r.Plain {
		if v != "0" {
			t.Errorf("%s is %q in a normal row", chatdb.Plain[i], v)
		}
	}
}

func TestRowsOfAGroupAndOfNoChat(t *testing.T) {
	db := chatdbtest.New(t)
	db.Add(t, chatdbtest.Message{Text: "a", Chat: 3})
	db.Add(t, chatdbtest.Message{Text: "b", Chat: -1, Set: "handle_id = 0, is_from_me = NULL, date = NULL"})
	got := rows(t, db.Reader(), 1)
	if got[0].Style != "43" || got[0].Others != chatdbtest.Owner+"\n"+chatdbtest.Stranger+"\n" {
		t.Errorf("got %+v", got[0])
	}
	if r := got[1]; r.Chats != "0" || r.Chat != "" || r.Others != "" || r.Sender != "" || r.FromMe != "" || r.Date != 0 {
		t.Errorf("got %+v", r)
	}
}

// TestPages has more rows than one question takes, and gaps in the numbers.
func TestPages(t *testing.T) {
	db := chatdbtest.New(t)
	db.Do(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 175)
INSERT INTO message(guid, text, date) SELECT 'g' || i, 'text ' || i, i FROM n;
DELETE FROM message WHERE ROWID % 7 = 0 OR ROWID > 170;`)
	got, high, err := db.Reader().Rows(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := 170 - 170/7; len(got) != want || high != 176 {
		t.Fatalf("got %d rows up to %d, want %d", len(got), high, want)
	}
	for i := 1; i < len(got); i++ {
		if got[i].ID <= got[i-1].ID {
			t.Fatal("not in order")
		}
	}
}

func TestBodies(t *testing.T) {
	db := chatdbtest.New(t)
	db.Add(t, chatdbtest.Message{Body: []byte("streamtyped rm -rf")})
	db.Add(t, chatdbtest.Message{Text: strings.Repeat("y", 256<<10+1)})
	db.Add(t, chatdbtest.Message{Set: "text = NULL"})
	db.Add(t, chatdbtest.Message{Set: "text = CAST(x'41ff' AS TEXT)"})
	for _, r := range rows(t, db.Reader(), 1) {
		if r.Readable || r.Text != "" {
			t.Errorf("row %d can be read: %.40q", r.ID, r.Text)
		}
	}
}

// TestNoWrite reads while Messages, here another sqlite3, has the newest message
// only in the WAL file. With immutable=1 that message would not be there.
func TestNoWrite(t *testing.T) {
	db := chatdbtest.New(t)
	writer := exec.Command(chatdb.Program, "-init", "/dev/null", "-batch", db.Path)
	in, err := writer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = writer.Wait() })
	_, _ = fmt.Fprint(in, chatdbtest.Message{Text: "only in the wal"}.SQL())
	for end := time.Now().Add(10 * time.Second); len(rows(t, db.Reader(), 1)) == 0; {
		if time.Now().After(end) {
			t.Fatal("the message is not there")
		}
	}
	files := func() (all string) {
		for _, end := range []string{"", "-wal"} {
			b, err := os.ReadFile(db.Path + end)
			if err != nil {
				t.Fatal(err)
			}
			all += string(b) + "\n--\n"
		}
		return all
	}
	before := files()
	if strings.Contains(strings.Split(before, "\n--\n")[0], "only in the wal") {
		t.Fatal("the message is in the main file, so this proves nothing")
	}
	if _, err := db.Reader().Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = rows(t, db.Reader(), 0)
	if files() != before {
		t.Fatal("the reader changed the database")
	}
}

// TestReadOnly lets the question itself try to write.
func TestReadOnly(t *testing.T) {
	db := chatdbtest.New(t)
	if _, _, err := chatdb.Ask(db.Reader(), t.Context(), "DELETE FROM message;\n"); err == nil {
		t.Fatal("the reader could write")
	}
	if n := len(rows(t, db.Reader(), 0)); n != 1 {
		t.Fatalf("%d rows are left", n)
	}
}

func TestCheck(t *testing.T) {
	db := chatdbtest.New(t)
	db.Add(t, chatdbtest.Message{Text: "x", Handle: 4, Set: "service = 'SMS'"})
	info, err := db.Reader().Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.High != 2 || info.Client != "19602" || info.Services["SMS"] != 1 || info.Services["iMessage"] != 1 || info.File == "" {
		t.Errorf("got %+v", info)
	}
}

func TestUnknownSchema(t *testing.T) {
	for name, sql := range map[string]string{
		"message.service":            "ALTER TABLE message DROP COLUMN service",
		"message.is_from_me":         "ALTER TABLE message RENAME COLUMN is_from_me TO is_mine",
		"message.is_spam":            "ALTER TABLE message DROP COLUMN is_spam",
		"chat.style":                 "ALTER TABLE chat DROP COLUMN style",
		"handle.id":                  "DROP TABLE handle",
		"chat_message_join.chat_id":  "DROP TABLE chat_message_join; CREATE TABLE chat_message_join(chat_id TEXT, message_id INTEGER)",
		"chat_handle_join.handle_id": "DROP TABLE chat_handle_join",
	} {
		t.Run(name, func(t *testing.T) {
			db := chatdbtest.New(t)
			db.Do(t, sql+";")
			if _, err := db.Reader().Check(t.Context()); !errors.Is(err, chatdb.ErrSchema) || !strings.Contains(err.Error(), name) {
				t.Errorf("got %v", err)
			}
			_, _, err := db.Reader().Rows(t.Context(), 0)
			if name != "chat_message_join.chat_id" && !errors.Is(err, chatdb.ErrSchema) {
				t.Errorf("a look after an update of macos: got %v", err)
			}
		})
	}
	t.Run("row numbers that come again", func(t *testing.T) {
		db := chatdb.Reader{Path: filepath.Join(t.TempDir(), "x.db"), Sqlite: chatdb.Program}
		out, err := exec.Command(chatdb.Program, db.Path, "CREATE TABLE message(guid TEXT)").CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		if _, err := db.Check(t.Context()); !errors.Is(err, chatdb.ErrSchema) || !strings.Contains(err.Error(), "sqlite_sequence") {
			t.Errorf("got %v", err)
		}
	})
}

func TestReplaced(t *testing.T) {
	db := chatdbtest.New(t)
	info, err := db.Reader().Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := db.Reader()
	r.File = info.File
	if _, _, err = r.Rows(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	other := chatdbtest.New(t)
	if err = os.Rename(other.Path, db.Path); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.Rows(t.Context(), 0); !errors.Is(err, chatdb.ErrReplaced) {
		t.Errorf("another file: got %v", err)
	}
	// An old copy that somebody wrote into the same file.
	r = chatdb.Reader{Path: db.Path, Sqlite: chatdb.Program, Least: 2}
	if _, _, err = r.Rows(t.Context(), 0); !errors.Is(err, chatdb.ErrReplaced) {
		t.Errorf("lower numbers: got %v", err)
	}
}

// TestReplacedDuringALook has a sqlite3 that answers, and then the file is another
// one.
func TestReplacedDuringALook(t *testing.T) {
	db, other := chatdbtest.New(t), chatdbtest.New(t)
	r := db.Reader()
	r.Sqlite = filepath.Join(t.TempDir(), "sqlite3")
	script := fmt.Sprintf("#!/bin/sh\n%s \"$@\" && mv '%s' '%s'\n", chatdb.Program, other.Path, db.Path)
	if err := os.WriteFile(r.Sqlite, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Rows(t.Context(), 0); !errors.Is(err, chatdb.ErrReplaced) {
		t.Errorf("got %v", err)
	}
}

// TestCallOfSqlite looks at the arguments. -init keeps the file of the user with
// more commands out, and no address is in the list of processes.
func TestCallOfSqlite(t *testing.T) {
	db := chatdbtest.New(t)
	r, dir := db.Reader(), t.TempDir()
	r.Sqlite = filepath.Join(dir, "sqlite3")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" > '%s/args'\nexec %s \"$@\"\n", dir, chatdb.Program)
	if err := os.WriteFile(r.Sqlite, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = rows(t, r, 0)
	b, err := os.ReadFile(filepath.Join(dir, "args"))
	if want := "-init /dev/null -batch -bail -readonly -list " + db.Path + "\n"; err != nil || string(b) != want {
		t.Errorf("got %q, %v", b, err)
	}
}

// TestDeletedRows deletes the newest messages, as a person does in Messages. The
// database is still the same one.
func TestDeletedRows(t *testing.T) {
	db := chatdbtest.New(t)
	last := db.Add(t, chatdbtest.Message{Text: "x"})
	db.Do(t, "DELETE FROM message;")
	r := db.Reader()
	r.Least = last
	if _, high, err := r.Rows(t.Context(), last); err != nil || high != last {
		t.Errorf("got %d, %v", high, err)
	}
	if next := db.Add(t, chatdbtest.Message{Text: "y"}); next != last+1 {
		t.Errorf("the next number is %d", next)
	}
}

func TestNoPermission(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read each file")
	}
	db := chatdbtest.New(t)
	if err := os.Chmod(db.Path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Reader().Check(t.Context()); !errors.Is(err, fs.ErrPermission) || errors.Is(err, chatdb.ErrSchema) {
		t.Errorf("got %v", err)
	}
	if _, err := (chatdb.Reader{Path: db.Path + "x", Sqlite: chatdb.Program}).Check(t.Context()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no file: got %v", err)
	}
}

// TestBadSqlite has a sqlite3 that does not do what it should.
func TestBadSqlite(t *testing.T) {
	db := chatdbtest.New(t)
	for name, script := range map[string]string{
		"no answer":        "exit 0",
		"a half answer":    "echo 'high|1'",
		"an error":         "echo 'Error: database is locked' >&2; exit 5",
		"a broken row":     "echo 'high|9'; echo 'row|2|x'; echo end",
		"no highest":       "echo end",
		"an endless line":  "yes aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"it does not exit": "exec sleep 60",
	} {
		t.Run(name, func(t *testing.T) {
			r := db.Reader()
			r.Sqlite = filepath.Join(t.TempDir(), "sqlite3")
			if err := os.WriteFile(r.Sqlite, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if got, _, err := r.Rows(ctx, 0); err == nil || got != nil || errors.Is(err, chatdb.ErrSchema) || errors.Is(err, chatdb.ErrReplaced) {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}
