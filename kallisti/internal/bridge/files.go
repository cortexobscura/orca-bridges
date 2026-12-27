package bridge

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

const (
	// The server stores at most 10 files with a message. A question has no more
	// than that either; see hear.
	maxFiles = 10
	// A question of missed messages can have more, but it must fit in one mail.
	maxLateFiles  = 30
	fileNameChars = 100
	// The longest name on the server, with each byte of it encoded, fits.
	maxFileURL = 3000
)

// file is a file of an owner's message, as the bot gets it. The bridge never
// downloads one.
type file struct {
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	// URL has a signature that opens the file with no token, so it is never in
	// the log.
	URL string `json:"url"`
}

var (
	filePath = regexp.MustCompile(`^/files/([\w-]{1,128})/([^/?#]+)(\?[\w.~%=&-]{1,512})?$`)
	fileType = regexp.MustCompile(`^[\w.+-]{1,50}/[\w.+-]{1,50}$`)
)

// files returns the files of a message that the bot may get, and how many are
// left out. Only an owner's message has some, so a member's count nowhere.
func (c Config) files(m kallisti.Message) (out []file, left int) {
	if m.AuthorID == nil || c.role(*m.AuthorID) != roleOwner {
		return nil, 0
	}
	for _, u := range m.Uploads {
		link := fileURL(c.Server, u.URL)
		if link == "" {
			continue
		}
		f := file{Name: fileName(u.Name), Size: max(0, u.Size), URL: link}
		if fileType.MatchString(u.Type) {
			f.Type = u.Type
		}
		if u.Width > 0 && u.Height > 0 {
			f.Width, f.Height = u.Width, u.Height
		}
		if out = append(out, f); len(out) == maxFiles {
			break
		}
	}
	return out, len(m.Uploads) - len(out)
}

// empty reports whether a message has no text and no file for the bot.
func (c Config) empty(m kallisti.Message) bool {
	files, _ := c.files(m)
	return strings.TrimSpace(m.Text) == "" && len(files) == 0
}

// limitFiles keeps the newest files of missed messages, and counts the others.
func limitFiles(missed []question) {
	room := maxLateFiles
	for i := len(missed) - 1; i >= 0; i-- {
		m := &missed[i]
		n := min(room, len(m.Files))
		m.FilesLeft += len(m.Files) - n
		m.Files, room = m.Files[:n], room-n
	}
}

// fileURL returns the full address of a file on the configured server, or ""
// when path is anything else. The bot can put it into a shell command, so the
// name in it is encoded again, and only plain characters are left.
func fileURL(server, path string) string {
	p := filePath.FindStringSubmatch(path)
	if p == nil || len(path) > maxFileURL {
		return ""
	}
	name, err := url.PathUnescape(p[2])
	if err != nil || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return strings.TrimRight(server, "/") + "/files/" + p[1] + "/" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20") + p[3]
}

// fileName makes a name one short line, with no character that nobody sees.
func fileName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.C, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, "\uFFFD")))
	if r := []rune(name); len(r) > fileNameChars {
		name = string(r[:fileNameChars]) + "…"
	}
	if name == "" {
		return "file"
	}
	return name
}
