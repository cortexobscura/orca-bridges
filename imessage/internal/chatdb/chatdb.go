// Package chatdb reads the database of Apple's Messages, and never writes to
// it. It runs the sqlite3 of the system, so the program needs no cgo and no
// library.
package chatdb

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Errors that do not go away by themselves. Each other error can be a busy
// database, or a missing permission, and a later look can work.
var (
	ErrSchema   = errors.New("the database has another form than the known one")
	ErrReplaced = errors.New("the database is not the one of the pairing any more")
)

// Program is the sqlite3 of macOS.
const Program = "/usr/bin/sqlite3"

const (
	lookTime = 30 * time.Second
	pageSize = 50
	// A page has at most so many texts and bodies, in hex.
	maxOutput = pageSize*4*maxBody + 1<<20
)

// Plain names the columns that tell a normal new text from all else. A row with
// another value than the normal one is no question of the owner.
var Plain = [...]string{
	"associated_message_type", "associated_message_guid", // a reaction
	"item_type", "group_action_type", // an event of a chat
	"date_edited", "date_retracted",
	"cache_has_attachments", "is_audio_message", "balloon_bundle_id", // a file, a card of an app
	"is_spam", "was_downgraded", "is_corrupt",
	"is_auto_reply", "is_system_message", "is_service_message", "schedule_type",
}

// maybeNull has the columns that have no default in the schema of Apple, so that
// NULL is normal there too. Texts count as 0 when there is none.
var (
	maybeNull = []string{"date_edited", "date_retracted"}
	texts     = []string{"associated_message_guid", "balloon_bundle_id"}
)

// Row is one message. A number is the text that the database gives, "" for NULL,
// so a new value is never taken for a known one. Rows can be compared with ==.
type Row struct {
	ID                    int64
	GUID, FromMe, Service string
	Sender, SenderService string
	Receiver              string
	Date                  int64 // nanoseconds since 2001
	Chats, Chat, Style    string
	Others                string // the other people of the chat, with a line end after each
	Plain                 [len(Plain)]string
	Text                  string
	Readable              bool
	Delivery              Delivery
}

// Delivery is what changes in a row after it was written.
type Delivery struct {
	Sent, Delivered, Error string
	// Verified is is_kt_verified. Apple does not say what it means.
	Verified string
}

// Time is when the message was sent, as the database has it.
func (r Row) Time() time.Time { return time.Unix(978307200, r.Date) }

// Stable returns the part of a row that must not change any more before a
// decision.
func (r Row) Stable() Row {
	r.Delivery = Delivery{}
	return r
}

// Downgraded reports whether the message went out in another way than iMessage,
// or whether that is not known.
func (r Row) Downgraded() bool { return r.Plain[slices.Index(Plain[:], "was_downgraded")] != "0" }

// Reader reads one database.
type Reader struct {
	Path string
	// Sqlite is Program, or what a test has in its place.
	Sqlite string
	// File is the identity that the database must have, or "" for any. Least is
	// the highest row number that it had before.
	File  string
	Least int64
}

// needed are the columns that the look reads, with their type.
var needed = map[string]map[string]string{
	"message": func() map[string]string {
		all := map[string]string{
			"ROWID": "INTEGER", "guid": "TEXT", "text": "TEXT", "attributedBody": "BLOB", "handle_id": "INTEGER",
			"service": "TEXT", "destination_caller_id": "TEXT", "date": "INTEGER", "is_from_me": "INTEGER",
			"is_sent": "INTEGER", "is_delivered": "INTEGER", "error": "INTEGER", "is_kt_verified": "INTEGER",
		}
		for _, c := range Plain {
			all[c] = "INTEGER"
			if slices.Contains(texts, c) {
				all[c] = "TEXT"
			}
		}
		return all
	}(),
	"handle":            {"ROWID": "INTEGER", "id": "TEXT", "service": "TEXT"},
	"chat":              {"ROWID": "INTEGER", "guid": "TEXT", "style": "INTEGER"},
	"chat_message_join": {"chat_id": "INTEGER", "message_id": "INTEGER"},
	"chat_handle_join":  {"chat_id": "INTEGER", "handle_id": "INTEGER"},
	// Only a table with AUTOINCREMENT is here. Then no row number comes again.
	"sqlite_sequence": {"name": "", "seq": ""},
}

// Info is what Check found. It has no text and no address.
type Info struct {
	File     string
	High     int64          // the highest row number that there ever was
	Client   string         // the version that Messages writes into the database
	Services map[string]int // how many messages each service has
}

// Check compares the form of the database with the known one.
func (r Reader) Check(ctx context.Context) (Info, error) {
	info := Info{Services: map[string]int{}}
	var sql strings.Builder
	for table := range needed {
		fmt.Fprintf(&sql, "SELECT 'column', '%s', hex(name), upper(type) FROM pragma_table_info('%[1]s');\n", table)
	}
	lines, file, err := r.ask(ctx, sql.String())
	if err != nil {
		return info, err
	}
	found := map[string]string{}
	for _, l := range lines {
		if len(l) != 4 {
			return info, fmt.Errorf("%w: the list of its columns", ErrSchema)
		}
		name, _ := unhex(l[2])
		found[l[1]+"."+name] = l[3]
	}
	var wrong []string
	for table, columns := range needed {
		for name, kind := range columns {
			if is, ok := found[table+"."+name]; !ok || is != kind {
				wrong = append(wrong, table+"."+name)
			}
		}
	}
	if len(wrong) > 0 {
		slices.Sort(wrong)
		return info, fmt.Errorf("%w: missing or of another type: %s", ErrSchema, strings.Join(wrong, ", "))
	}
	lines, info.File, err = r.ask(ctx, highest+
		"SELECT 'client', hex(value) FROM _SqliteDatabaseProperties WHERE key = '_ClientVersion';\n"+
		"SELECT 'service', hex(service), count(*) FROM message GROUP BY service;\n")
	if err != nil {
		return info, err
	}
	if info.File != file {
		return info, ErrReplaced
	}
	for _, l := range lines {
		switch {
		case l[0] == "high" && len(l) == 2:
			info.High, err = strconv.ParseInt(l[1], 10, 64)
		case l[0] == "client" && len(l) == 2:
			info.Client, _ = unhex(l[1])
		case l[0] == "service" && len(l) == 3:
			name, _ := unhex(l[1])
			info.Services[name], err = strconv.Atoi(l[2])
		default:
			err = errors.New("an unknown line")
		}
		if err != nil {
			return info, fmt.Errorf("the answer of sqlite3: %w", err)
		}
	}
	return info, nil
}

const highest = "SELECT 'high', coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'message'), 0);\n"

// Rows returns all messages with a higher number than after, in their order, and
// the highest number that there ever was. It looks by number and not by date,
// because an old message can arrive late.
func (r Reader) Rows(ctx context.Context, after int64) (rows []Row, high int64, err error) {
	for {
		lines, _, err := r.ask(ctx, highest+fmt.Sprintf(rowsQuery, after, pageSize))
		if err != nil {
			return nil, 0, err
		}
		if len(lines) == 0 || len(lines[0]) != 2 || lines[0][0] != "high" {
			return nil, 0, errors.New("the answer of sqlite3 has no highest number")
		}
		if high, err = strconv.ParseInt(lines[0][1], 10, 64); err != nil {
			return nil, 0, err
		}
		if high < r.Least || high < after {
			return nil, 0, ErrReplaced
		}
		for _, l := range lines[1:] {
			row, err := parse(l)
			if err != nil {
				return nil, 0, err
			}
			rows, after = append(rows, row), row.ID
		}
		if len(lines)-1 < pageSize {
			return rows, high, nil
		}
	}
}

// number returns a number of the database as it is, "" for NULL, and "?" for a
// value of another kind.
func number(column string) string {
	return "CASE typeof(" + column + ") WHEN 'integer' THEN " + column + " WHEN 'null' THEN '' ELSE '?' END"
}

// All texts are in hex, so no text of a message can look like the end of a field.
var rowsQuery = func() string {
	fields := []string{
		"'row'", "m.ROWID", "hex(m.guid)", number("m.is_from_me"), "hex(m.service)", "hex(h.id)", "hex(h.service)",
		"hex(m.destination_caller_id)", number("m.date"),
		"(SELECT count(*) FROM chat_message_join x WHERE x.message_id = m.ROWID)", "hex(c.guid)", number("c.style"),
		"(SELECT group_concat('+' || coalesce(hex(o.id), ''), '') FROM chat_handle_join y LEFT JOIN handle o ON o.ROWID = y.handle_id" +
			" WHERE y.chat_id = c.ROWID)",
		number("m.is_sent"), number("m.is_delivered"), number("m.error"), number("m.is_kt_verified"),
	}
	for _, c := range Plain {
		switch {
		case slices.Contains(texts, c):
			fields = append(fields, "coalesce(m."+c+", '') <> ''")
		case slices.Contains(maybeNull, c):
			fields = append(fields, number("coalesce(m."+c+", 0)"))
		default:
			fields = append(fields, number("m."+c))
		}
	}
	size := fmt.Sprintf("max(coalesce(length(CAST(m.text AS BLOB)), 0), coalesce(length(m.attributedBody), 0)) <= %d", maxBody)
	for _, c := range []string{"m.text", "m.attributedBody"} {
		fields = append(fields, "CASE WHEN "+size+" THEN hex("+c+") ELSE '' END")
	}
	return "SELECT " + strings.Join(fields, ", ") + ` FROM message m
LEFT JOIN handle h ON h.ROWID = m.handle_id
LEFT JOIN chat c ON c.ROWID = (SELECT min(z.chat_id) FROM chat_message_join z WHERE z.message_id = m.ROWID)
WHERE m.ROWID > %d ORDER BY m.ROWID LIMIT %d;
`
}()

func parse(l []string) (r Row, err error) {
	broken := errors.New("the answer of sqlite3 has a broken row")
	const before = 17
	if len(l) != before+len(Plain)+2 || l[0] != "row" {
		return r, broken
	}
	if r.ID, err = strconv.ParseInt(l[1], 10, 64); err != nil {
		return r, broken
	}
	// A date that is no number is older than each pairing.
	r.Date, _ = strconv.ParseInt(l[8], 10, 64)
	ok := true
	text := func(field string) string {
		s, good := unhex(field)
		ok = ok && good
		return s
	}
	r.GUID, r.FromMe, r.Service, r.Sender, r.SenderService, r.Receiver =
		text(l[2]), l[3], text(l[4]), text(l[5]), text(l[6]), text(l[7])
	r.Chats, r.Chat, r.Style = l[9], text(l[10]), l[11]
	for i, one := range strings.Split(l[12], "+") {
		if i > 0 {
			r.Others += text(one) + "\n"
		}
	}
	r.Delivery = Delivery{Sent: l[13], Delivered: l[14], Error: l[15], Verified: l[16]}
	copy(r.Plain[:], l[before:])
	plain, body := text(l[before+len(Plain)]), text(l[before+len(Plain)+1])
	if !ok {
		return r, broken
	}
	if plain != "" {
		r.Text, r.Readable = whole([]byte(plain))
	} else {
		r.Text, r.Readable = decodeBody([]byte(body))
	}
	return r, nil
}

func unhex(s string) (string, bool) {
	b, err := hex.DecodeString(s)
	return string(b), err == nil
}

// ask runs questions as one read of the database and returns the lines of the
// answer, split in fields. The questions go in through stdin, so no address is
// in the list of processes.
func (r Reader) ask(ctx context.Context, sql string) (lines [][]string, file string, err error) {
	path, err := filepath.Abs(r.Path)
	if err != nil {
		return nil, "", err
	}
	if file, err = identity(path); err != nil {
		return nil, "", err
	}
	if r.File != "" && r.File != file {
		return nil, "", ErrReplaced
	}
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	// -init keeps the file ~/.sqliterc out. There is no immutable=1: it would not
	// read the newest messages, which are in the WAL file.
	cmd := exec.CommandContext(ctx, r.Sqlite, "-init", "/dev/null", "-batch", "-bail", "-readonly", "-list", path) // #nosec G204 -- fixed, but for a test
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(".timeout 1000\nPRAGMA query_only = ON;\nPRAGMA trusted_schema = OFF;\nBEGIN;\n" +
		sql + "COMMIT;\nSELECT 'end';\n")
	out, faults := &limited{max: maxOutput}, &limited{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, faults
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, "", fmt.Errorf("sqlite3: %w", ctx.Err())
	}
	if err != nil || faults.Len() > 0 {
		return nil, "", fault(faults.String(), err)
	}
	text, whole := strings.CutSuffix(out.String(), "end\n")
	if !whole {
		return nil, "", errors.New("the answer of sqlite3 has no end")
	}
	for line := range strings.Lines(text) {
		lines = append(lines, strings.Split(strings.TrimSuffix(line, "\n"), "|"))
	}
	if now, err := identity(path); err != nil {
		return nil, "", err
	} else if now != file {
		return nil, "", ErrReplaced
	}
	return lines, file, nil
}

// fault names an error of sqlite3 with words of our own: its text can have a
// part of the question.
func fault(text string, err error) error {
	for _, known := range []string{"no such column", "no such table", "file is not a database"} {
		if strings.Contains(text, known) {
			return fmt.Errorf("%w: sqlite3 says: %s", ErrSchema, known)
		}
	}
	for _, known := range []string{"unable to open", "authorization denied", "not permitted", "database is locked", "busy", "malformed", "disk I/O error"} {
		if strings.Contains(text, known) {
			return fmt.Errorf("sqlite3 says: %s", known)
		}
	}
	return fmt.Errorf("sqlite3 failed: %w", errors.Join(err, errors.New("with an unknown message")))
}

// identity opens the file, which needs the permission, and names it.
func identity(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator names the file
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("macos does not let this program read the database: full disk access is missing: %w", err)
		}
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the database is not a file")
	}
	return name(info)
}

// limited is a buffer that fails when it gets too much.
type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(b []byte) (int, error) {
	if l.Len()+len(b) > l.max {
		return 0, io.ErrShortBuffer
	}
	return l.Buffer.Write(b)
}
