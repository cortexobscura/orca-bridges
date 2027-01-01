package matrix

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Idle is for the answers with nothing in them alone: any other one can come late
// because the news did.
func TestIdle(t *testing.T) {
	const nothing = `{"next_batch":"2","device_one_time_keys_count":{"signed_curve25519":50},"device_unused_fallback_key_types":[]}`
	with := func(part string) string { return strings.Replace(nothing, "{", "{"+part+",", 1) }
	for _, one := range []struct {
		what, answer string
		wait, takes  time.Duration
		unsynced     bool
		want         time.Duration
	}{
		{"it waits", nothing, 0, 5 * time.Second, false, 5 * time.Second},
		{"it answers at once", nothing, 0, 0, false, 0},
		{"it was asked to wait", nothing, 5 * time.Second, 5 * time.Second, false, 0},
		{"the first one never asks for a wait", nothing, 30 * time.Second, 5 * time.Second, true, 5 * time.Second},
		{"a message", with(`"rooms":{"join":{"` + testRoom + `":{"timeline":{"events":[{"type":"m.room.message","event_id":"$a","sender":"@owner:example.org","content":{}}]}}}}`), 0, 5 * time.Second, false, 0},
		{"a message to the device", with(`"to_device":{"events":[{"type":"m.dummy","sender":"@a:example.org","content":{}}]}`), 0, 5 * time.Second, false, 0},
		{"an invite", with(`"rooms":{"invite":{"!other:example.org":{"invite_state":{"events":[]}}}}`), 0, 5 * time.Second, false, 0},
	} {
		t.Run(one.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := openTest(t, "https://example.org")
				c.mach.GetAccount().Shared, c.synced = true, !one.unsynced
				c.pairing = &Pairing{Room: testRoom, Word: "$word"}
				c.http.HomeserverURL.Scheme = fmt.Sprint("idle", floods.Add(1))
				http.DefaultTransport.(*http.Transport).RegisterProtocol(c.http.HomeserverURL.Scheme, answers(func() io.Reader {
					time.Sleep(one.takes)
					return strings.NewReader(one.answer)
				}))
				took := false
				err := c.Next(t.Context(), one.wait, func(b Batch) error {
					if took = true; b.Idle != one.want {
						t.Errorf("idle for %v, and not %v", b.Idle, one.want)
					}
					return nil
				})
				if err != nil || !took {
					t.Error(took, err)
				}
			})
		})
	}
}
