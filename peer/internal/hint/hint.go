// Package hint writes the commands of this program into texts for its owner, so that they
// work when they are copied: with the name that the program was started with, and with the
// folder when one was given.
package hint

import (
	"fmt"
	"regexp"
	"strings"
)

// These are set one time, at the start of the program.
var program, folder = "orca-peer", ""

// Program sets the name that the owner started the program with.
func Program(name string) { program = Quote(name) }

// Folder sets the folder that the owner gave with -dir. "" is none.
func Folder(path string) {
	folder = ""
	if path != "" {
		folder = Quote(path)
	}
}

// Command is one command, such as pair, with its words after the folder.
func Command(name string, words ...string) string {
	all := []string{program, name}
	if folder != "" {
		all = append(all, "-dir", folder)
	}
	for _, word := range words {
		all = append(all, Quote(word))
	}
	return strings.Join(all, " ")
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote makes one word for a shell.
func Quote(word string) string {
	if plain.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// Clean changes a text, but not the folder in its commands: the owner gave that one, and a
// command with another folder does not work.
func Clean(text string, change func(string) string) string {
	if folder == "" {
		return change(text)
	}
	// Not the folder alone: a short one could be in the middle of a secret.
	part := " -dir " + folder
	parts := strings.Split(text, part)
	for i := range parts {
		parts[i] = change(parts[i])
	}
	return strings.Join(parts, part)
}

type failure struct {
	format   string
	commands []string
}

// Error is an error that names commands, such as "pair -new", one for each %s. It can be
// made before the folder is known, because the text is made when somebody reads it.
func Error(format string, commands ...string) error { return &failure{format, commands} }

func (f *failure) Error() string {
	var all []any
	for _, command := range f.commands {
		words := strings.Fields(command)
		all = append(all, Command(words[0], words[1:]...))
	}
	return fmt.Sprintf(f.format, all...)
}
