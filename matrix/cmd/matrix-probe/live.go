package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

// pinned is v2.1.1. the digest is the one of the list for all platforms.
const (
	tuwunel    = "ghcr.io/matrix-construct/tuwunel"
	pinned     = tuwunel + "@sha256:9f6c4e472b63fb0be4c81ad346c32cd596adc9a4370e7b455a7d4c481d869c42"
	pinnedName = "2.1.1"
	testToken  = "throwaway"
)

func live(ctx context.Context, args []string, _ io.Reader, _ io.Writer) error {
	flags := newFlags("live")
	runs := flags.Int("runs", 3, "")
	only := flags.String("only", "", "")
	image := flags.String("image", pinned, "")
	if err := parse(flags, args); err != nil {
		return err
	}
	if !strings.HasPrefix(*image, tuwunel+":") && !strings.HasPrefix(*image, tuwunel+"@") {
		return errors.New("the image must be one of " + tuwunel)
	}
	s, err := startServer(ctx, *image)
	if err != nil {
		return err
	}
	// also after ctrl-c, when ctx has ended.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := docker(ctx, "rm", "--force", "--volumes", s.id); err != nil {
			fmt.Println("remove the container yourself:", s.id)
		}
	}()
	if err = s.wait(ctx); err != nil {
		return err
	}
	version, err := s.get(ctx, "/_tuwunel/server_version")
	if err != nil {
		return err
	}
	fmt.Println("the server says:", version)
	if *image == pinned && !strings.Contains(version, `"`+pinnedName+`"`) {
		return errors.New("this is not tuwunel " + pinnedName)
	}
	return report(ctx, matrixtest.Proofs(matrixtest.Env{URL: s.url, Token: testToken, Restart: s.restart, Runs: *runs, Flood: flood}), *only)
}

// flood makes an answer of about 550 MB. The library reads 512 MB at most.
const flood = 9200

// report runs the proofs, some at a time, and prints a line for each.
func report(ctx context.Context, proofs []matrixtest.Proof, only string) error {
	var (
		group         sync.WaitGroup
		lock          sync.Mutex
		wrong, number int
		places        = make(chan bool, 8)
	)
	run := func(p matrixtest.Proof) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		start := time.Now()
		err := p.Run(ctx)
		lock.Lock()
		defer lock.Unlock()
		number++
		if err != nil {
			wrong++
			fmt.Printf("FAIL %-62s %v\n", p.Name, err)
			return
		}
		fmt.Printf("ok   %-62s %.1fs\n", p.Name, time.Since(start).Seconds())
	}
	for _, alone := range []bool{false, true} {
		for _, p := range proofs {
			if p.Alone != alone || !strings.HasPrefix(p.Name, only) {
				continue
			}
			if alone {
				run(p)
				continue
			}
			places <- true
			group.Go(func() { defer func() { <-places }(); run(p) })
		}
		group.Wait()
	}
	fmt.Printf("%d proofs, %d failed\n", number, wrong)
	if wrong > 0 || number == 0 {
		return errors.New("not proved")
	}
	return nil
}

type server struct{ id, url string }

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).Output() // #nosec G204 -- the arguments are of this file
	if err != nil {
		if failed, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("docker %s: %s", args[0], failed.Stderr)
		}
	}
	return strings.TrimSpace(string(out)), err
}

// startServer starts a new, empty tuwunel, which only this computer can reach
// and which talks to no other homeserver. The caller waits for it and removes it.
func startServer(ctx context.Context, image string) (*server, error) {
	// the port stays the same over a restart, so docker must not choose it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	address := l.Addr().String()
	if err = l.Close(); err != nil {
		return nil, err
	}
	pull := "always" // a name such as latest moves
	if image == pinned {
		pull = "missing"
	}
	args := []string{"run", "--detach", "--pull", pull, "--label", "orca-bridges=matrix-probe", "--publish", address + ":8008"}
	for _, v := range []string{
		"SERVER_NAME=example.org", "DATABASE_PATH=/var/lib/tuwunel", "ADDRESS=0.0.0.0", "PORT=8008",
		"ALLOW_REGISTRATION=true", "REGISTRATION_TOKEN=" + testToken, "ALLOW_FEDERATION=false", "TRUSTED_SERVERS=[]",
		// a sync with no wait takes 5 seconds without this.
		"CLIENT__SYNC__TIMEOUT_MIN=0",
		// all people of the proofs log in from one address.
		"RATE_LIMITING__LOGIN__ADDRESS__BURST_COUNT=1000",
	} {
		args = append(args, "--env", "TUWUNEL_"+v)
	}
	id, err := docker(ctx, append(args, image)...)
	if err != nil {
		return nil, err
	}
	return &server{id, "http://" + address}, nil
}

func (s *server) wait(ctx context.Context) error {
	for range 150 {
		if _, err := s.get(ctx, "/_matrix/client/versions"); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("tuwunel does not answer")
}

func (s *server) get(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+path, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- the container of this program
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return string(b), err
}

func (s *server) restart(ctx context.Context, hard bool) error {
	how := [][]string{{"restart", s.id}}
	if hard {
		how = [][]string{{"kill", "--signal", "KILL", s.id}, {"start", s.id}}
	}
	for _, args := range how {
		if _, err := docker(ctx, args...); err != nil {
			return err
		}
	}
	return s.wait(ctx)
}

func newFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

func parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if flags.NArg() > 0 {
		return errors.New("too many arguments\n" + usage)
	}
	return nil
}
