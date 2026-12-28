package main

import "syscall"

// syscall has these for some processors only. They are TCGETS and TCSETSF, and
// the second one also drops what was typed and not read yet.
const (
	getSettings = 0x5401
	setSettings = 0x5404
)

// noKey turns a key of the terminal off.
const noKey = 0

// stopKeys has ctrl-z.
var stopKeys = []int{syscall.VSUSP}
