package main

import (
	"strings"
	"unicode/utf8"

	"github.com/ergochat/irc-go/ircmsg"
)

// A piece is one line on the wire. A joined piece goes on in the line before it.
type piece struct {
	text   string
	joined bool
}

// limits are those of the server, in bytes: for the text of one line, for one
// message of many lines, and for its number of lines.
type limits struct{ line, bytes, lines int }

// room is what is left for the text in a line of 512 bytes, as ergo counts it when
// it sends the line to the other side.
func room(source, target string) int {
	return 512 - len(":"+source+" PRIVMSG "+target+" :\r\n")
}

// A message is what goes out in one batch. before is the text between it and the
// message before it: nothing when a line was cut there, else one newline or more.
// It is not sent: the end of a message stands for it.
type message struct {
	before string
	pieces []piece
}

// clean is the only change that split makes to a text: each kind of line end is a
// newline, there is no zero byte and no broken character, and no newline at the start
// or the end.
func clean(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(text)
	return strings.Trim(strings.ToValidUTF8(text, "\uFFFD"), "\n")
}

// split cuts a text into messages, and these into lines. It cuts at a space when
// there is one, and never inside of a character. No message starts with an empty
// line, because ergo refuses a message that has only such lines. The parts, with what
// is before each, give clean(text) again.
func split(text string, l limits) (messages []message) {
	var (
		now  message
		gap  string
		size int
	)
	flush := func() {
		if len(now.pieces) > 0 {
			messages = append(messages, now)
		}
		now, size = message{}, 0
	}
	for n, line := range strings.Split(clean(text), "\n") {
		for joined := false; ; joined = true {
			head := cut(line, min(l.line, l.bytes))
			newline := n > 0 && !joined
			cost := len(head)
			if newline {
				cost++ // it counts too
			}
			if size+cost > l.bytes || len(now.pieces) == l.lines {
				flush()
			}
			if len(now.pieces) == 0 {
				if newline {
					gap += "\n"
				}
				if head == "" {
					break
				}
				now.before, gap = gap, ""
				now.pieces, size = []piece{{head, false}}, len(head)
			} else {
				now.pieces, size = append(now.pieces, piece{head, joined}), size+cost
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

func messagesOf(target string, pieces []piece) (lines []ircmsg.Message) {
	for _, p := range pieces {
		m := ircmsg.MakeMessage(nil, "", "PRIVMSG", target, p.text)
		if p.joined {
			m.SetTag(concat, "")
		}
		lines = append(lines, m)
	}
	return lines
}

// joinPieces gives the text that a client with multiline shows.
func joinPieces(pieces []piece) string {
	var all strings.Builder
	for i, p := range pieces {
		if i > 0 && !p.joined {
			all.WriteByte('\n')
		}
		all.WriteString(p.text)
	}
	return all.String()
}
