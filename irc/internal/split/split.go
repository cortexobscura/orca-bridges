// Package split cuts a long text into messages that a server takes.
package split

import (
	"strings"
	"unicode/utf8"
)

// A Piece is one line on the wire. A joined piece goes on in the line before it.
type Piece struct {
	Text   string
	Joined bool
}

// Limits are those of the server, in bytes: for the text of one line, for one
// message of many lines, and for its number of lines.
type Limits struct{ Line, Bytes, Lines int }

// Room is what is left for the text in a line of 512 bytes, as ergo counts it when
// it sends the line to the other side.
func Room(source, target string) int {
	return 512 - len(":"+source+" PRIVMSG "+target+" :\r\n")
}

// A Message is what goes out in one batch. before is the text between it and the
// message before it: nothing when a line was cut there, else one newline or more.
// It is not sent: the end of a message stands for it.
type Message struct {
	Before string
	Pieces []Piece
}

// Clean is the only change that Text makes to a text: each kind of line end is a
// newline, there is no zero byte and no broken character, and no newline at the start
// or the end.
func Clean(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(text)
	return strings.Trim(strings.ToValidUTF8(text, "\uFFFD"), "\n")
}

// Text cuts a text into messages, and these into lines. It cuts at a space when
// there is one, and never inside of a character. No message starts with an empty
// line, because ergo refuses a message that has only such lines. The parts, with what
// is before each, give Clean(text) again.
func Text(text string, l Limits) (messages []Message) {
	var (
		now  Message
		gap  string
		size int
	)
	flush := func() {
		if len(now.Pieces) > 0 {
			messages = append(messages, now)
		}
		now, size = Message{}, 0
	}
	for n, line := range strings.Split(Clean(text), "\n") {
		for joined := false; ; joined = true {
			head := cut(line, min(l.Line, l.Bytes))
			newline := n > 0 && !joined
			cost := len(head)
			if newline {
				cost++ // it counts too
			}
			if size+cost > l.Bytes || len(now.Pieces) == l.Lines {
				flush()
			}
			if len(now.Pieces) == 0 {
				if newline {
					gap += "\n"
				}
				if head == "" {
					break
				}
				now.Before, gap = gap, ""
				now.Pieces, size = []Piece{{head, false}}, len(head)
			} else {
				now.Pieces, size = append(now.Pieces, Piece{head, joined}), size+cost
			}
			if line = line[len(head):]; line == "" {
				break
			}
		}
	}
	flush()
	return messages
}

func cut(line string, limit int) string {
	if len(line) <= limit {
		return line
	}
	head := line[:limit]
	for len(head) > 0 && !utf8.RuneStart(line[len(head)]) {
		head = head[:len(head)-1]
	}
	if space := strings.LastIndexByte(head, ' '); space > 0 {
		head = head[:space+1]
	}
	if head == "" { // a limit smaller than one character
		_, n := utf8.DecodeRuneInString(line)
		head = line[:n]
	}
	return head
}

// Join gives the text that a client with multiline shows.
func Join(pieces []Piece) string {
	var all strings.Builder
	for i, p := range pieces {
		if i > 0 && !p.Joined {
			all.WriteByte('\n')
		}
		all.WriteString(p.Text)
	}
	return all.String()
}
