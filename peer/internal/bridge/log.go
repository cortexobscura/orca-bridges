package bridge

import (
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
)

// LogPath is the log file of a folder.
func LogPath(dir string) string { return filepath.Join(dir, "log", "orca-peer.log") }

// maxValue is how much of a text one value in the log can have.
const maxValue = 300

// secrets has the forms that core or the peer could bring into the log, besides the
// common ones: links that open something, and the address of an account.
var secrets = secret.New(
	`(?i)(?:https?://)?i\.delta\.chat/\S*`,
	`(?i)openpgp4fpr:\S*`,
	`(?i)dc(?:account|login):\S*`,
	`[\w.+-]+@[\w-]+(?:\.[\w-]+)+`,
)

// NewLog writes to the log file and to also. A line has a time and a reason. Each text in
// it is quoted when it has a character that a terminal does not show as it is, so that
// nobody can fake a line, and it is cut and has no secret of a known form.
func NewLog(dir string, also io.Writer) (*slog.Logger, func() error, error) {
	file, err := logfile.Open(LogPath(dir))
	if err != nil {
		return nil, nil, err
	}
	return newLogger(io.MultiWriter(file, also)), file.Close, nil
}

// maxError is how much of an error the terminal shows.
const maxError = 1000

// CleanError is the text of an error for the terminal, in one line, with no secret and
// with nothing that changes the terminal.
func CleanError(err error) string {
	text := strings.ReplaceAll(cut(hint.Clean(err.Error(), secrets.Redact), maxError), "\n", "; ")
	var line strings.Builder
	for _, r := range text {
		if unicode.IsPrint(r) {
			line.WriteRune(r)
		} else {
			line.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	return line.String()
}

func cut(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return text
}

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		var text string
		switch v := a.Value.Resolve(); v.Kind() {
		case slog.KindString:
			text = v.String()
		case slog.KindAny:
			if _, level := v.Any().(slog.Level); level {
				return a
			}
			text = fmt.Sprint(v.Any())
		default:
			return a
		}
		return slog.String(a.Key, cut(secrets.Redact(text), maxValue))
	}}))
}
