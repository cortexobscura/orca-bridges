package matrixtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
)

// The fake orca is a program of its own, which the bridge starts for each call, as
// the real one. What it knows is in a file.
const (
	childOrca = "MATRIX_PROOF_ORCA"

	orcaBot       = "00000000-0000-4000-8000-000000000001"
	orcaChat      = "00000000-0000-4000-8000-000000000002"
	orcaBox       = "term_00000000-0000-4000-8000-000000000003"
	orcaWorkspace = "/a/workspace"
)

type orcaState struct {
	// Answers has what the bot answers, by a part of the question. Hang is the name of
	// a call that never ends.
	Answers map[string]string `json:"answers"`
	Hang    string            `json:"hang"`
	// Gone says that the terminal of the mailbox is closed. Chat is what the bot wrote
	// in its chat to all questions, at the end of its turn.
	Gone bool   `json:"gone"`
	Chat string `json:"chat"`

	Calls     [][]string `json:"calls"`
	Questions []string   `json:"questions"`
	Mail      []orcaMail `json:"mail"`
	// Waits has the programs that wait for mail. The oldest one gets it.
	Waits []int `json:"waits"`
}

type orcaMail struct {
	ID      string `json:"id"`
	From    string `json:"from_handle"`
	Thread  string `json:"thread_id"`
	Body    string `json:"body"`
	Payload string `json:"payload"`
	Read    bool   `json:"was_read"`
}

// orcaScript makes the program in a folder.
func orcaScript(top string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	path := filepath.Join(top, "orca")
	script := fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' \"$@\"\n", childOrca, top, self)
	return path, os.WriteFile(path, []byte(script), 0o700) // #nosec G306 -- a program
}

// orca changes or reads what the program knows.
func orca(top string, use func(*orcaState)) error {
	lock, err := os.OpenFile(filepath.Join(top, "orca.lock"), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 G703 -- a file of the proof
	if err != nil {
		return err
	}
	for {
		err = statefile.Lock(lock, statefile.IsHeld)
		if err == nil {
			break
		}
		if !statefile.IsHeld(err) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer statefile.Release(lock)
	var s orcaState
	b, _, err := statefile.Read(filepath.Join(top, "orca.json"), "orca.json")
	if err != nil {
		return err
	}
	if len(b) > 0 {
		if err = json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	use(&s)
	return statefile.Writer{Sync: func(*os.File) error { return nil }}.Save(filepath.Join(top, "orca.json"), s)
}

func (x *place) orca(use func(*orcaState)) error { return orca(filepath.Dir(x.dir), use) }

func runOrca(top string, args []string) error {
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	if len(args) < 2 {
		return errors.New("no command")
	}
	call := args[0] + " " + args[1]
	var now orcaState
	if err := orca(top, func(s *orcaState) { s.Calls = append(s.Calls, args); now = *s }); err != nil {
		return err
	}
	if now.Hang == call {
		time.Sleep(time.Hour)
	}
	var result any
	switch call {
	case "terminal create":
		result = obj{"terminal": obj{"handle": orcaBox}}
	case "terminal show":
		result = obj{"terminal": obj{"connected": !now.Gone}}
	case "bot chats":
		result = obj{"chats": []obj{{"id": orcaChat}}}
	case "agent read":
		entries, state := []obj{}, "working"
		if now.Chat != "" {
			for i := range now.Questions {
				entries = append(entries, obj{"kind": "message", "role": "user", "text": fmt.Sprintf("a question\n[Reply: orca orchestration reply --id msg_q%d ]", i+1)})
			}
			entries, state = append(entries, obj{"kind": "message", "role": "assistant", "text": now.Chat}), "done"
		}
		result = obj{"entries": entries, "state": state}
	case "orchestration send":
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		id := ""
		err = orca(top, func(s *orcaState) {
			s.Questions = append(s.Questions, string(body))
			id = fmt.Sprint("msg_q", len(s.Questions))
			for part, answer := range s.Answers {
				if _, data, _ := strings.Cut(string(body), `{"source"`); strings.Contains(data, part) {
					s.Mail = append(s.Mail, orcaMail{ID: "msg_a" + id, From: "orca_session_id:" + orcaChat, Thread: id, Body: answer,
						Payload: `{"requestId":"` + id + `","botAnswer":{}}`})
				}
			}
		})
		if err != nil {
			return err
		}
		result = obj{"message": obj{"id": id, "to_handle": "orca_session_id:" + orcaChat}}
	case "orchestration check":
		mail := []orcaMail{}
		wait, _ := strconv.Atoi(option("--timeout-ms"))
		for end := time.Now().Add(time.Duration(wait) * time.Millisecond); ; time.Sleep(50 * time.Millisecond) {
			gone := false
			err := orca(top, func(s *orcaState) {
				if gone = s.Gone && slices.Contains(args, "--wait"); gone {
					return
				}
				if slices.Contains(args, "--wait") {
					s.Waits = slices.DeleteFunc(s.Waits, func(pid int) bool { return syscall.Kill(pid, 0) != nil })
					if !slices.Contains(s.Waits, os.Getpid()) {
						s.Waits = append(s.Waits, os.Getpid())
					}
					if s.Waits[0] != os.Getpid() {
						return
					}
				}
				for i := range s.Mail {
					if !s.Mail[i].Read || slices.Contains(args, "--all") {
						s.Mail[i].Read = true
						mail = append(mail, s.Mail[i])
					}
				}
			})
			if err != nil {
				return err
			}
			if gone {
				return json.NewEncoder(os.Stdout).Encode(obj{"ok": false, "error": obj{"code": "terminal_handle_stale"}})
			}
			if len(mail) > 0 || !time.Now().Before(end) {
				break
			}
		}
		result = obj{"messages": mail}
	default:
		return errors.New("the fake orca does not know this call")
	}
	return json.NewEncoder(os.Stdout).Encode(obj{"ok": true, "result": result})
}
