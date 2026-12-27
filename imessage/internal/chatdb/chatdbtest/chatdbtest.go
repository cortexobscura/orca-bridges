// Package chatdbtest makes invented databases for the tests. It has nothing of a
// real one but the names and types of the columns.
package chatdbtest

import (
	"encoding/hex"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
)

// The invented people, and the chat of the first two.
const (
	Owner    = "owner@example.org"
	Bot      = "bot@example.org"
	Stranger = "stranger@example.org"
	Chat     = "iMessage;-;owner@example.org"
)

const schema = `PRAGMA journal_mode = WAL;
CREATE TABLE _SqliteDatabaseProperties(key TEXT, value TEXT, UNIQUE(key));
INSERT INTO _SqliteDatabaseProperties VALUES('_ClientVersion', '19602');
CREATE TABLE handle(ROWID INTEGER PRIMARY KEY AUTOINCREMENT UNIQUE, id TEXT NOT NULL, service TEXT NOT NULL, UNIQUE(id, service));
CREATE TABLE chat(ROWID INTEGER PRIMARY KEY AUTOINCREMENT, guid TEXT UNIQUE NOT NULL, style INTEGER, service_name TEXT);
CREATE TABLE chat_handle_join(chat_id INTEGER, handle_id INTEGER, UNIQUE(chat_id, handle_id));
CREATE TABLE chat_message_join(chat_id INTEGER, message_id INTEGER, PRIMARY KEY(chat_id, message_id));
CREATE TABLE message(ROWID INTEGER PRIMARY KEY AUTOINCREMENT, guid TEXT UNIQUE NOT NULL, text TEXT, attributedBody BLOB,
 handle_id INTEGER DEFAULT 0, service TEXT, destination_caller_id TEXT, date INTEGER, is_from_me INTEGER DEFAULT 0,
 is_sent INTEGER DEFAULT 0, is_delivered INTEGER DEFAULT 0, error INTEGER DEFAULT 0, is_kt_verified INTEGER DEFAULT 0,
 associated_message_type INTEGER DEFAULT 0, associated_message_guid TEXT, item_type INTEGER DEFAULT 0,
 group_action_type INTEGER DEFAULT 0, date_edited INTEGER, date_retracted INTEGER,
 cache_has_attachments INTEGER DEFAULT 0, is_audio_message INTEGER DEFAULT 0, balloon_bundle_id TEXT,
 is_spam INTEGER DEFAULT 0, was_downgraded INTEGER DEFAULT 0, is_corrupt INTEGER DEFAULT 0,
 is_auto_reply INTEGER DEFAULT 0, is_system_message INTEGER DEFAULT 0, is_service_message INTEGER DEFAULT 0,
 schedule_type INTEGER DEFAULT 0);
INSERT INTO handle(id, service) VALUES('owner@example.org', 'iMessage'), ('stranger@example.org', 'iMessage'),
 ('owner@example.org', 'SMS'), ('+15555550100', 'SMS');
INSERT INTO chat(guid, style, service_name) VALUES('iMessage;-;owner@example.org', 45, 'iMessage'),
 ('iMessage;-;stranger@example.org', 45, 'iMessage'), ('iMessage;+;chat1', 43, 'iMessage');
INSERT INTO chat_handle_join VALUES(1, 1), (2, 2), (3, 1), (3, 2);
`

// DB is an invented database.
type DB struct{ Path string }

// New makes a database with one old message in it.
func New(t testing.TB) DB {
	t.Helper()
	d := DB{filepath.Join(t.TempDir(), "chat.db")}
	d.Do(t, schema)
	d.Add(t, Message{Text: "an old message", Time: time.Now().Add(-24 * time.Hour)})
	return d
}

// Reader returns a reader of the database.
func (d DB) Reader() chatdb.Reader { return chatdb.Reader{Path: d.Path, Sqlite: chatdb.Program} }

// Do runs SQL.
func (d DB) Do(t testing.TB, sql string) string {
	t.Helper()
	out, err := d.Run(sql)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Run is Do for a program that is no test.
func (d DB) Run(sql string) (string, error) {
	cmd := exec.Command(chatdb.Program, "-init", "/dev/null", "-batch", "-bail", d.Path) // #nosec G204 -- only in tests
	cmd.Stdin = strings.NewReader(".timeout 5000\n" + sql)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("sqlite3: %w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// Message is a row to add. The zero value is a normal message of the owner that
// comes now.
type Message struct {
	Text   string
	Body   []byte // attributedBody, and then text is NULL
	Mine   bool
	Time   time.Time
	Handle int    // the row in handle, 1 without it
	Chat   int    // the row in chat, 1 without it, -1 for none
	Set    string // more columns, as in "service = 'SMS'"
}

// SQL returns the text that adds the message.
func (m Message) SQL() string {
	if m.Time.IsZero() {
		m.Time = time.Now()
	}
	if m.Handle == 0 {
		m.Handle = 1
	}
	if m.Chat == 0 {
		m.Chat = 1
	}
	text, body, mine := "CAST(x'"+hex.EncodeToString([]byte(m.Text))+"' AS TEXT)", "NULL", 0
	if m.Body != nil {
		text, body = "NULL", "x'"+hex.EncodeToString(m.Body)+"'"
	}
	if m.Mine {
		mine = 1
	}
	sql := "BEGIN IMMEDIATE;\n" + fmt.Sprintf(`INSERT INTO message(guid, text, attributedBody, handle_id, service, destination_caller_id, date, is_from_me)
VALUES(hex(randomblob(16)), %s, %s, %d, 'iMessage', 'bot@example.org', %d, %d);
`, text, body, m.Handle, m.Time.Sub(time.Unix(978307200, 0)).Nanoseconds(), mine)
	const last = "(SELECT max(ROWID) FROM message)"
	if m.Chat > 0 {
		sql += fmt.Sprintf("INSERT INTO chat_message_join VALUES(%d, %s);\n", m.Chat, last)
	}
	if m.Set != "" {
		sql += "UPDATE message SET " + m.Set + " WHERE ROWID = " + last + ";\n"
	}
	return sql + "COMMIT;\nSELECT max(ROWID) FROM message;\n"
}

// Add adds a message and returns its row number.
func (d DB) Add(t testing.TB, m Message) (id int64) {
	t.Helper()
	if _, err := fmt.Sscan(d.Do(t, m.SQL()), &id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Set changes columns of a message.
func (d DB) Set(t testing.TB, id int64, set string) {
	t.Helper()
	d.Do(t, fmt.Sprintf("UPDATE message SET %s WHERE ROWID = %d;", set, id))
}
