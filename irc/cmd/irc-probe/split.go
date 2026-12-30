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

// split cuts a text into messages, and these into lines. It cuts at a space when
// there is one, and never inside of a character.
func split(text string, l limits) (messages [][]piece) {
	var (
		now  []piece
		size int
	)
	flush := func() {
		// ergo refuses a message of empty lines.
		for len(now) > 0 && now[0].text == "" {
			now = now[1:]
		}
		if len(now) > 0 {
			messages = append(messages, now)
		}
		now, size = nil, 0
	}
	text = strings.ToValidUTF8(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(text), "\uFFFD")
	for line := range strings.SplitSeq(text, "\n") {
		for joined := false; ; joined = true {
			head := cut(line, min(l.line, l.bytes))
			cost := len(head)
			if !joined && len(now) > 0 {
				cost++ // the newline counts too
			}
			if size+cost > l.bytes || len(now) == l.lines {
				flush()
				cost = len(head)
			}
			now, size = append(now, piece{head, joined && len(now) > 0}), size+cost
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
