// Package bottext has the forms that all bridges use in the texts to and from a
// bot, so that one bot can serve more than one bridge. The instructions are not
// here: each bridge tells the bot about its own network and its own rules.
package bottext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/cortexobscura/orca-bridges/core/secret"
)

// The bot answers with exactly one of these forms when it sends no text. No text
// that goes to a chat keeps one of the two words.
const (
	Silent = "KALI_SILENT"
	React  = "KALI_REACT"
)

// The eyes are not among them, because they mean that the bridge has a message.
var reactions = []string{"👍", "👎", "❤️", "😂", "🎉", "🙏", "✅", "❌", "🤔", "🔥", "😢"}

// Reactions returns the ones the bot can choose, with a space between them.
func Reactions() string { return strings.Join(reactions, " ") }

// FormWord finds the words of the two forms, and what looks like one.
var FormWord = regexp.MustCompile(`(?i)KALI_(SILENT|REACT)\w*`)

// Reaction returns the emoji of an answer that is exactly the react form, or "".
func Reaction(answer string) string {
	emoji, ok := strings.CutPrefix(strings.TrimSpace(answer), React+" ")
	if ok && slices.Contains(reactions, emoji) {
		return emoji
	}
	return ""
}

// Answer returns an answer with no secret and no word of a form. It is "" when
// such a word was there and nothing with a letter or a number is left. A bridge
// must call it before it cuts the text, so that no secret is in two messages.
func Answer(secrets secret.Filter, answer string) string {
	answer = secrets.Redact(secret.Clean(answer))
	if FormWord.MatchString(answer) {
		// The space keeps the text around a word from making a new one.
		answer = FormWord.ReplaceAllString(answer, " ")
		if !strings.ContainsFunc(answer, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			return ""
		}
	}
	return answer
}

// Print is a short name of a text, to find out later if another one is the same. Space
// and control characters do not count. It is made with no secret in it, so nobody can
// find one by a guess, and it goes into the state file in place of the text.
func Print(secrets secret.Filter, text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(secrets.Redact(secret.Clean(text))), " ")))
	return hex.EncodeToString(sum[:16])
}

// Data returns the data of a question as JSON on one line. Chat text in it cannot
// start a line of its own and forge a part of Orca's mail frame. The value must
// be a struct of plain fields, which always has a form in JSON.
func Data(question any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(question)
	// Claude Code puts the content of a file into a prompt that has @/path, with
	// no tool call and no question. Only chat text can have an @ here, so the
	// escape changes nothing for a reader of the JSON.
	return strings.ReplaceAll(b.String(), "@", `\u0040`)
}
