package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const pairTime = 10 * time.Minute

// retryTime is the wait of echo after an error. Only a test changes it.
var retryTime = 5 * time.Second

// saved is state.json. An answer is saved before it is sent.
type saved struct {
	Pairing matrix.Pairing `json:"pairing"`
	Seen    []string       `json:"seen"`
	Outbox  []answer       `json:"outbox"`
}

type answer struct {
	Transaction string `json:"transaction"`
	Text        string `json:"text"`
}

func (s saved) save(dir string) error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(filepath.Join(dir, "state.json"), s)
}

func load(dir string) (s saved, err error) {
	b, found, err := statefile.Read(filepath.Join(dir, "state.json"), "state.json")
	if err == nil && found {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

// pair logs the bot in when the folder is new, and pairs it with a real client.
func pair(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	flags := newFlags("pair")
	homeserver := flags.String("homeserver", "", "")
	bot := flags.String("bot", "", "")
	owner := flags.String("owner", "", "")
	passwordFile := flags.String("password-file", "", "")
	dir := flags.String("dir", "", "")
	if err := parse(flags, args); err != nil {
		return err
	}
	if *homeserver == "" || *bot == "" || *owner == "" || *passwordFile == "" || *dir == "" {
		return errors.New("pair needs all five flags\n" + usage)
	}
	if *bot == *owner {
		return errors.New("the bot needs an account of its own")
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	password, err := readPassword(*passwordFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pairTime)
	defer cancel()
	err = matrix.LogIn(ctx, *dir, *homeserver, *bot, matrix.Known(password), matrix.Options{})
	if err != nil && !errors.Is(err, matrix.ErrLoggedIn) {
		return err
	}
	c, err := matrix.Open(ctx, *dir, matrix.Options{Owner: *owner})
	if err != nil {
		return err
	}
	defer c.Close()
	if c.User() != *bot || c.Homeserver() != *homeserver {
		return errors.New("the folder belongs to another bot or homeserver. use a new folder")
	}
	if _, err = c.Setup(ctx, matrix.Known(password)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "the master key of the bot, to compare in your client:\n\n  %s\n\n", c.MasterKey())
	_, _ = fmt.Fprintln(out, "now open a new direct, encrypted chat with the bot in your client. waiting for the invite, 10 minutes at most")
	return pairIn(ctx, c, *dir, *owner, in, out)
}

func pairIn(ctx context.Context, c *matrix.Client, dir, owner string, in io.Reader, out io.Writer) (err error) {
	room, err := follow(ctx, c, owner, out)
	if err != nil {
		return err
	}
	// a pairing that failed leaves no room behind.
	defer func() {
		if err != nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = c.Leave(ctx, room)
		}
	}()
	look, err := c.Look(ctx, room)
	if err != nil {
		return err
	}
	if !c.OnlyUs(look) {
		return errors.New("the room is not encrypted, or somebody else is in it")
	}
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	say("the bot is in the room.\n\n" +
		"in a client that is itself verified, look at the source of one of your own encrypted messages in this room.\n" +
		"copy the value of sender_identity.master_key, paste it here and press enter:\n")
	line, err := readLine(ctx, in)
	if err != nil {
		return err
	}
	p, err := c.Pair(ctx, room, strings.TrimSpace(line))
	if err != nil {
		return fmt.Errorf("not paired: %w", err)
	}
	if err = (saved{Pairing: p}).save(dir); err != nil {
		return err
	}
	say("\npaired. now compare the other way: write a message, start `matrix-probe echo`, and look at the\n"+
		"source of the answer in your client. its sender_identity.master_key must be this one:\n\n  %s\n", c.MasterKey())
	return nil
}

// follow joins the first room that the owner asks the bot into.
func follow(ctx context.Context, c *matrix.Client, owner string, out io.Writer) (room string, err error) {
	for room == "" {
		err = c.Next(ctx, 10*time.Second, func(b matrix.Batch) error {
			for _, i := range b.Invites {
				if i.From != owner {
					_, _ = fmt.Fprintln(out, "refused an invite of somebody else")
					if err := c.Leave(ctx, i.Room); err != nil {
						return err
					}
				} else if room == "" {
					if err := c.Join(ctx, i.Room); err != nil {
						return err
					}
					room = i.Room
				}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return room, nil
}

func readPassword(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator names the file
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("others can read the password file: run chmod 600 on it")
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	password := strings.TrimRight(string(b), "\r\n")
	if err == nil && password == "" {
		err = errors.New("the password file is empty")
	}
	return password, err
}

func readLine(ctx context.Context, in io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
		if errors.Is(err, io.EOF) && line != "" {
			err = nil
		}
		got <- result{line, err}
	}()
	select {
	case r := <-got:
		return r.line, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// echo answers each message that passes the gate, until ctrl-c.
func echo(ctx context.Context, args []string, _ io.Reader, out io.Writer) error {
	flags := newFlags("echo")
	dir := flags.String("dir", "", "")
	if err := parse(flags, args); err != nil {
		return err
	}
	s, err := load(*dir)
	if err != nil {
		return err
	}
	if s.Pairing.Room == "" {
		return errors.New("this folder is not paired: run matrix-probe pair")
	}
	c, err := matrix.Open(ctx, *dir, matrix.Options{Owner: s.Pairing.Owner})
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.Use(s.Pairing); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "the bot listens. ctrl-c ends it")
	for ctx.Err() == nil {
		err = echoRound(ctx, c, *dir, &s, out)
		if ctx.Err() != nil {
			break // a save that ctrl-c broke off is like one before a kill
		}
		if errors.Is(err, matrix.ErrStore) || errors.Is(err, matrix.ErrOwnerChanged) {
			return err
		}
		if err != nil {
			_, _ = fmt.Fprintf(out, "trying again in %v: %v\n", retryTime, err)
			select {
			case <-ctx.Done():
			case <-time.After(retryTime):
			}
		}
	}
	return nil
}

func echoRound(ctx context.Context, c *matrix.Client, dir string, s *saved, out io.Writer) error {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	look, err := c.Look(ctx, s.Pairing.Room)
	if err != nil {
		return err
	}
	quiet := !c.OnlyUs(look)
	if quiet {
		say("the room is not only for the owner and the bot, so the bot is quiet")
	}
	for !quiet && len(s.Outbox) > 0 {
		if _, err := c.Send(ctx, s.Outbox[0].Transaction, s.Outbox[0].Text); errors.Is(err, matrix.ErrNoSync) || errors.Is(err, matrix.ErrNoneNamed) || errors.Is(err, matrix.ErrNoDevice) {
			say("the answer waits: %v", err)
			break // only Next can hear of a device, or of its signature
		} else if err != nil {
			return err
		}
		s.Outbox = s.Outbox[1:]
		if err := s.save(dir); err != nil {
			return err
		}
		say("sent an answer")
	}
	return c.Next(ctx, 10*time.Second, func(b matrix.Batch) error {
		// no text and no whole name of an event gets on the screen.
		for _, r := range b.Refused {
			say("refused %s: %s", short(r.Event), r.Reason)
		}
		for _, m := range b.Messages {
			if slices.Contains(s.Seen, m.Event) {
				continue
			}
			s.Seen = append(s.Seen, m.Event)
			if quiet {
				say("passed %s, but the bot is quiet", short(m.Event))
				continue
			}
			say("passed %s: %d characters", short(m.Event), len([]rune(m.Text)))
			s.Outbox = append(s.Outbox, answer{Transaction: "probe-" + rand.Text(), Text: "echo: " + m.Text})
		}
		return s.save(dir)
	})
}

func short(event string) string {
	sum := sha256.Sum256([]byte(event))
	return hex.EncodeToString(sum[:4])
}
