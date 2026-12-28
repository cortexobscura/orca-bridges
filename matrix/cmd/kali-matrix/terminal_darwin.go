package main

import "syscall"

// setSettings also drops what was typed and not read yet.
const (
	getSettings = syscall.TIOCGETA
	setSettings = syscall.TIOCSETAF
)

// noKey turns a key of the terminal off.
const noKey = 0xff

// stopKeys are ctrl-z, and ctrl-y, which stops a program when it reads.
var stopKeys = []int{syscall.VSUSP, syscall.VDSUSP}
