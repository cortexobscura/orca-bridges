package matrixtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// The child is a small bridge in a process of its own, which kills itself with
// SIGKILL at a step. The variables say where.
const (
	childDir  = "MATRIX_PROOF_DIR"
	childStep = "MATRIX_PROOF_STEP"
	childNth  = "MATRIX_PROOF_NTH"
	// with a command, the child is kali-matrix, see bridge.go.
	childCommand = "MATRIX_PROOF_COMMAND"
	childShared  = "MATRIX_PROOF_SHARED"
	childAnswer  = "MATRIX_PROOF_ANSWER"
	// childWord ends the pairing of a child.
	childWord = "wordword"
)

// record is the state.json of the child.
type record struct {
	Pairing matrix.Pairing `json:"pairing"`
	Want    int            `json:"want"`
	Seen    []string       `json:"seen"`
	Texts   []string       `json:"texts"`

	Transaction string `json:"transaction"`
	Answer      string `json:"answer"`
	Sent        string `json:"sent"`
}

func (r record) save(dir string) error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(filepath.Join(dir, "state.json"), r)
}

func load(dir string) (r record, err error) {
	b, _, err := statefile.Read(filepath.Join(dir, "state.json"), "state.json")
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	return r, err
}

// Child runs the child when this process is one. A program that runs the proofs
// calls it first.
func Child() {
	if top := os.Getenv(childOrca); top != "" {
		if err := runOrca(top, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir := os.Getenv(childDir)
	if dir == "" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM) // as the program
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := child(ctx, dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		cancel()
		os.Exit(1)
	}
	os.Exit(0)
}

// killer returns the function that ends this process at its step.
func killer() func(string) {
	nth, _ := strconv.Atoi(os.Getenv(childNth))
	return func(name string) {
		if name != os.Getenv(childStep) {
			return
		}
		if nth--; nth <= 0 {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
}

func child(ctx context.Context, dir string) error {
	step := killer()
	if os.Getenv(childStops) != "" {
		step = stopper()
	}
	if command := os.Getenv(childCommand); command != "" {
		return commandChild(ctx, dir, command, step)
	}
	r, err := load(dir)
	if err != nil {
		return err
	}
	c, err := matrix.Open(ctx, dir, matrix.Options{Owner: r.Pairing.Owner, Step: step})
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.Use(r.Pairing); err != nil {
		return err
	}
	for len(r.Seen) < r.Want {
		err = c.Next(ctx, time.Second, func(b matrix.Batch) error {
			if len(b.Refused) > 0 {
				return fmt.Errorf("refused: %s", b.Refused[0].Reason)
			}
			for _, m := range b.Messages {
				if !slices.Contains(r.Seen, m.Event) {
					r.Seen, r.Texts = append(r.Seen, m.Event), append(r.Texts, m.Text)
				}
			}
			step("before state")
			if err := r.save(dir); err != nil {
				return err
			}
			step("state")
			return nil
		})
		if err != nil {
			return err
		}
	}
	if r.Answer != "" && r.Sent == "" {
		if err = c.Next(ctx, 0, func(matrix.Batch) error { return nil }); err != nil {
			return err
		}
		if r.Sent, err = c.Send(ctx, r.Transaction, r.Answer); err != nil {
			return err
		}
		return r.save(dir)
	}
	return nil
}

// spawn runs the child, and reports whether it was killed.
func spawn(ctx context.Context, dir, step string, nth int, more ...string) (killed bool, err error) {
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, self) // #nosec G204 -- this program again
	cmd.Env = append(os.Environ(), childDir+"="+dir, childStep+"="+step, childNth+"="+strconv.Itoa(nth))
	cmd.Env = append(cmd.Env, more...)
	out, err := cmd.CombinedOutput()
	if failed, ok := errors.AsType[*exec.ExitError](err); ok {
		if status, ok := failed.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
			return true, nil
		}
		return false, fmt.Errorf("the child failed: %s", out)
	}
	return false, err
}
