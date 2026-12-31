package text

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// blank has no width. It keeps a line that has nothing on it.
const blank = "\u200b"

var (
	address = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+[^\s<>"'` + "`" + `.,;:!?)\]}*_~]`)
	marker  = regexp.MustCompile(`^(\d{1,9})([.)])`)
)

// Markdown writes text so that a server that reads markdown shows it as it is, with all
// its line breaks, and sees no mention, no html and no tag in it. A link to a web page
// stays a link. The result is longer than the text.
func Markdown(text string) string {
	lines := strings.Split(clean(text), "\n")
	for i, line := range lines {
		lines[i] = markdownLine(line)
	}
	// each line break is a hard one, and no line is empty, so all is one paragraph.
	return strings.Join(lines, "\\\n")
}

// Guarded is Markdown for a server that does not say if it reads markdown: it holds also
// when the server takes the text as plain text. The reader can then see the backslashes.
func Guarded(text string) string {
	return strings.ReplaceAll(Markdown(text), "@", "@"+blank)
}

func markdownLine(line string) string {
	if strings.TrimSpace(line) == "" {
		return blank
	}
	rest := strings.TrimLeft(line, " \t")
	var b strings.Builder
	for _, r := range line[:len(line)-len(rest)] {
		b.WriteString(map[rune]string{' ': "\u00a0", '\t': "\u00a0\u00a0\u00a0\u00a0"}[r])
	}
	if m := marker.FindStringSubmatch(rest); m != nil {
		b.WriteString(m[1] + `\` + m[2])
		rest = rest[len(m[0]):]
	}
	for rest != "" {
		place := address.FindStringIndex(rest)
		if place == nil {
			escape(&b, rest)
			break
		}
		escape(&b, rest[:place[0]])
		b.WriteString("<" + strings.ReplaceAll(rest[place[0]:place[1]], "@", "%40") + ">")
		rest = rest[place[1]:]
	}
	return b.String()
}

func escape(b *strings.Builder, text string) {
	space := false
	for _, r := range text {
		switch {
		case r == ' ' && space:
			b.WriteRune('\u00a0') // more than one space would become one
			continue
		case strings.ContainsRune("\\`*_[]<>#@&~|!+-=:", r):
			b.WriteByte('\\')
		}
		space = r == ' '
		b.WriteRune(r)
	}
}

// Quiet writes text for a server that takes it as plain text, so that it sees no mention:
// a sign with no width comes after each @ that could start one.
func Quiet(text string) string {
	text = clean(text)
	var b strings.Builder
	before := ' '
	for i, r := range text {
		b.WriteRune(r)
		if r == '@' && !unicode.IsLetter(before) && !unicode.IsDigit(before) && i+1 < len(text) {
			b.WriteString(blank)
		}
		before = r
	}
	return b.String()
}

// clean leaves only one kind of line break, and no broken character.
func clean(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "\ufffd"), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\r' {
			return '\n'
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text)
}

// Split cuts text into parts that have at most limit characters after write. It cuts at
// an empty line, else at a line break, else at a space, else between two characters. The
// parts together are the text, less the spaces and line breaks at the cuts.
func Split(text string, limit int, write func(string) string) []string {
	text = strings.TrimRight(strings.TrimLeft(clean(text), "\n"), " \n\t")
	var parts []string
	for text != "" {
		end := fit(text, limit, write)
		if end < len(text) {
			end = place(text[:end], text[end:])
		}
		if end == 0 {
			return nil // the limit is smaller than one character
		}
		part := strings.TrimRight(text[:end], " \n\t")
		if part != "" {
			parts = append(parts, part)
		}
		text = text[end:]
		if strings.HasPrefix(text, " ") && !strings.HasSuffix(part, "\n") {
			text = strings.TrimPrefix(text, " ")
		}
		text = strings.TrimLeft(text, "\n")
	}
	return parts
}

// fit gives how many bytes of text have room.
func fit(text string, limit int, write func(string) string) int {
	low, high := 0, len(text)
	for low < high {
		middle := (low + high + 1) / 2
		if utf8.RuneCountInString(write(text[:whole(text, middle)])) <= limit {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return whole(text, low)
}

// whole moves end back to the start of a character.
func whole(text string, end int) int {
	for end > 0 && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return end
}

// place gives the best cut in what has room. A cut in the first half wastes too much.
func place(room, rest string) int {
	for _, at := range []string{"\n\n", "\n", " "} {
		if strings.HasPrefix(rest, at) {
			return len(room)
		}
		if i := strings.LastIndex(room, at); i > len(room)/2 {
			return i
		}
	}
	// not before a sign that belongs to the character in front of it.
	for end := len(room); end > 0; {
		next, _ := utf8.DecodeRuneInString((room + rest)[end:])
		last, size := utf8.DecodeLastRuneInString(room[:end])
		if !unicode.Is(unicode.M, next) && next != '\u200d' && last != '\u200d' && !(next >= 0x1f3fb && next <= 0x1f3ff) {
			return end
		}
		end -= size
	}
	return len(room)
}
