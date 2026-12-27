package main

import "syscall"

// setSettings also drops what was typed and not read yet.
const (
	getSettings = syscall.TIOCGETA
	setSettings = syscall.TIOCSETAF
)
