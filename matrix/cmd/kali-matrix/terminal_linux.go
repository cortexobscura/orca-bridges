package main

// syscall has these for some processors only. They are TCGETS and TCSETSF, and
// the second one also drops what was typed and not read yet.
const (
	getSettings = 0x5401
	setSettings = 0x5404
)
