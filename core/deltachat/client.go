package deltachat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	callDeadline = 30 * time.Second
	stopDeadline = 10 * time.Second
	maxStderr    = 16 << 10
)

// MaxLine is how long an answer of core can be. Core has no limit for the text of a
// message, and anybody who can write to the account can send a long one.
const MaxLine = 16 << 20

// Client is one running core. When the child ends, by itself or not, all
// waiting and all later calls fail, and a new Client is necessary.
type Client struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stderr *tail
	out    chan []byte

	callDeadline time.Duration
	stopDeadline time.Duration

	mu      sync.Mutex
	lastID  uint64
	waiting map[uint64]chan response

	// send is held during a send_msg, and stopping is set under it, so that a
	// stop waits for an open send and no new one starts after it.
	send     sync.Mutex
	stopping bool

	done chan struct{} // closed when the child is gone and exit is set
	exit error
}

type request struct {
	Version string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type response struct {
	ID     *uint64         `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
	long   bool            // the line was over MaxLine
}

// RPCError is an error that core gave as the answer to a call.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("core error %d: %s", e.Code, e.Message) }

// Start checks that binary is the pinned core and runs it on the accounts
// folder dir. It sets the umask of this process to 077, because the child takes
// it over and core sets no file modes by itself.
func Start(binary, dir string) (*Client, error) {
	_, _, digest, err := pinned()
	if err != nil {
		return nil, err
	}
	if err := verify(binary, digest); err != nil {
		return nil, err
	}
	return start(exec.Command(binary), dir) // #nosec G204 -- its digest was checked
}

func start(cmd *exec.Cmd, dir string) (*Client, error) {
	syscall.Umask(0o077)
	// Core makes a new and empty folder without an error when this one is
	// missing. A wrong path must not look like a bot with no account.
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a folder with mode 0700", dir)
	}

	stdinRead, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = stdinRead.Close() }()
	c := &Client{
		cmd: cmd, stdin: stdin, stderr: &tail{},
		out:          make(chan []byte),
		callDeadline: callDeadline, stopDeadline: stopDeadline,
		waiting: map[uint64]chan response{},
		done:    make(chan struct{}),
	}
	cmd.Stdin = stdinRead
	cmd.Stderr = c.stderr
	cmd.Env = []string{"DC_ACCOUNTS_PATH=" + dir, "RUST_LOG=warn"}
	// A ctrl-c in the terminal must not reach the child: it stops with us.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, errors.Join(err, stdin.Close())
	}
	go c.write()
	go c.read(stdout)
	return c, nil
}

// write is a goroutine of its own, so that a child which does not read cannot
// hold a call longer than its deadline.
func (c *Client) write() {
	for {
		select {
		case line := <-c.out:
			// After a failed write the child ends, or the call meets its deadline.
			_, _ = c.stdin.Write(line)
		case <-c.done:
			return
		}
	}
}

func (c *Client) read(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, long, err := readLine(r, MaxLine)
		if err != nil {
			break
		}
		resp := response{long: long}
		if long {
			resp.ID = lineID(line)
		} else if json.Unmarshal(line, &resp) != nil {
			continue
		}
		if resp.ID == nil {
			continue
		}
		c.mu.Lock()
		answer := c.waiting[*resp.ID]
		delete(c.waiting, *resp.ID)
		c.mu.Unlock()
		if answer != nil {
			answer <- resp
		}
	}
	err := c.cmd.Wait()
	_ = c.stdin.Close()
	if err == nil {
		err = errors.New("exit status 0")
	}
	c.exit = fmt.Errorf("core ended: %w", err)
	if s := c.stderr.String(); s != "" {
		c.exit = fmt.Errorf("%w: %s", c.exit, s)
	}
	close(c.done)
}

// lineHead is how much is kept of a line that is too long.
const lineHead = 100

var idForm = regexp.MustCompile(`^\{"jsonrpc":"2\.0","id":([0-9]{1,18}),`)

// lineID reads the id at the start of a line that was cut. Without it, the call meets its
// deadline.
func lineID(head []byte) *uint64 {
	found := idForm.FindSubmatch(head)
	if found == nil {
		return nil
	}
	id, err := strconv.ParseUint(string(found[1]), 10, 64)
	if err != nil {
		return nil
	}
	return &id
}

// readLine returns the next line. Of one longer than limit it returns only the start.
func readLine(r *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, false, err
		}
		if !tooLong && len(line)+len(part) > limit {
			tooLong = true
			line = append(line, part[:min(len(part), lineHead)]...)
			line = slices.Clone(line[:min(len(line), lineHead)]) // and the rest is free
		}
		if !tooLong {
			line = append(line, part...)
		}
		if err == nil {
			return line, tooLong, nil
		}
	}
}

// call makes one call and waits for its answer. A deadline of 0 is none.
func (c *Client) call(ctx context.Context, deadline time.Duration, method string, params ...any) (json.RawMessage, error) {
	if deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deadline)
		defer cancel()
	}
	if params == nil {
		params = []any{}
	}
	answer := make(chan response, 1)
	c.mu.Lock()
	c.lastID++
	id := c.lastID
	c.waiting[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
	}()

	line, err := json.Marshal(request{"2.0", id, method, params})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	select {
	case c.out <- append(line, '\n'):
	case <-c.done:
		return nil, fmt.Errorf("%s: %w", method, c.exit)
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
	var resp response
	select {
	case resp = <-answer:
	case <-c.done:
		// The answer can be the last thing that the child wrote.
		select {
		case resp = <-answer:
		default:
			return nil, fmt.Errorf("%s: %w", method, c.exit)
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
	if resp.long {
		return nil, fmt.Errorf("%s: %w: it has more than %d MB", method, ErrAnswer, MaxLine>>20)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("%s: %w", method, resp.Error)
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("%s: the answer has no result", method)
	}
	return resp.Result, nil
}

// Done is closed when the child has ended.
func (c *Client) Done() <-chan struct{} { return c.done }

// Stop waits for an open send, then closes stdin, which is how core is told to
// end. A child that is still there after 10 seconds is killed.
func (c *Client) Stop() {
	c.send.Lock()
	c.stopping = true
	c.send.Unlock()
	_ = c.stdin.Close()
	select {
	case <-c.done:
	case <-time.After(c.stopDeadline):
		c.Kill()
	}
}

// Kill ends the child at once with SIGKILL and waits until it is gone.
func (c *Client) Kill() {
	select {
	case <-c.done: // its process id can belong to another process now
		return
	default:
	}
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.done
}

// tail keeps the last part of what the child writes to stderr.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - maxStderr; extra > 0 {
		t.buf = append(t.buf[:0], t.buf[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
