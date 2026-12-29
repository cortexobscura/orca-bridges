package room

import "time"

const (
	// The server takes 3 lines in 3 seconds, commands too. Lines can come closer
	// together there than they left here, so the bridge leaves some time.
	paceLines  = 3
	paceWindow = 3500 * time.Millisecond
	// The server also ends a connection that sends more than 32768 bytes in a minute.
	// The small lines of the bridge itself do not wait for this, so there is room.
	byteWindow = 61 * time.Second
	maxBytes   = 22000
	overhead   = 100 // of SSH, for each line
)

type sentLine struct {
	at    time.Time
	bytes int
}

// pace knows when the next line can go.
type pace struct {
	window time.Duration // paceWindow, or less in a test
	sent   []sentLine
	held   time.Time
}

// wait returns how long a line of this size must wait, when so many lines go out from
// then on. An answer waits for the limit of the bytes too.
func (p *pace) wait(now time.Time, lines, bytes int, answer bool) time.Duration {
	for len(p.sent) > paceLines && now.Sub(p.sent[0].at) >= byteWindow {
		p.sent = p.sent[1:]
	}
	wait := p.held.Sub(now)
	if n := len(p.sent) + lines - 1; n >= paceLines {
		wait = max(wait, p.sent[n-paceLines].at.Add(p.window).Sub(now))
	}
	if answer {
		sum := bytes + overhead
		for _, s := range p.sent {
			if now.Sub(s.at) < byteWindow {
				sum += s.bytes
			}
		}
		if sum > maxBytes {
			wait = max(wait, time.Second)
		}
	}
	return max(0, wait)
}

func (p *pace) add(now time.Time, bytes int) {
	p.sent = append(p.sent, sentLine{now, bytes + overhead})
}

// hold is after a refusal of the server: a whole window with no line.
func (p *pace) hold(now time.Time) { p.held = now.Add(p.window) }
