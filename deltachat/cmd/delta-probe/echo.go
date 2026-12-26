package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/cortexobscura/kali-delta/internal/deltachat"
)

// maxEcho is the limit of the plan for one part of an answer.
const maxEcho = 3000

func echo(ctx context.Context, binary, dir string) error {
	bot := &party{binary: binary, dir: filepath.Join(dir, "bot"), name: "kali-delta probe", bot: true}
	defer bot.stop()
	fmt.Println("starting the test bot on cm.dctui.me")
	if err := bot.start(ctx); err != nil {
		return err
	}
	o, err := bot.invite(ctx, func(link, code string) {
		fmt.Printf("\ninvite link:\n%s\n\ncode: %s\n\n", link, code)
		fmt.Printf("open the link in Delta Chat and send the code as the first message, before %s.\n",
			time.Now().Add(inviteTime).Format("15:04"))
		fmt.Println("do not give the link or the code to anyone.")
	})
	if err != nil {
		return err
	}
	fmt.Println("\npaired. the link and the code do not work any more. ctrl-c ends the bot.")
	if _, err := bot.say(ctx, o.chat, "paired. send a text, reply to a message of mine, and react to one.", 0); err != nil {
		return err
	}

	in := inbox{o, map[uint32]bool{}}
	tick := time.NewTicker(lookPause)
	defer tick.Stop()
	last := time.Now().Round(0) // the wall clock, which goes on during a sleep
	for {
		messages, err := in.look(ctx, bot, bot.account)
		for _, m := range messages {
			if err := bot.answer(ctx, o.chat, m); err != nil {
				return endOf(ctx, err)
			}
			fmt.Println("answered a message")
		}
		if err != nil {
			return endOf(ctx, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			now := time.Now().Round(0)
			if now.Sub(last) > 2*lookPause {
				if err := bot.MaybeNetwork(ctx); err != nil {
					return endOf(ctx, err)
				}
			}
			last = now
		case e, ok := <-bot.events:
			if !ok {
				return endOf(ctx, errors.New("core ended"))
			}
			if e.Kind == deltachat.IncomingReaction && e.ContactID == o.contact && e.ChatID == o.chat {
				if _, err := bot.say(ctx, o.chat, "your reaction: "+e.Reaction, e.MsgID); err != nil {
					return endOf(ctx, err)
				}
				fmt.Println("answered a reaction")
			}
		}
	}
}

// endOf makes ctrl-c a normal end.
func endOf(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// answer reacts to a message and sends its text back as a reply.
func (p *party) answer(ctx context.Context, chat uint32, m incoming) error {
	if err := p.react(ctx, m.id, "👀"); err != nil {
		return err
	}
	_, err := p.say(ctx, chat, echoText(m.Message), m.id)
	return err
}

func echoText(m deltachat.Message) string {
	text := "echo: " + m.Text
	if m.Text == "" {
		text = "echo: no text, only " + m.ViewType
	}
	if m.Quote != nil {
		text += "\n\nyou replied to: " + m.Quote.Text
	}
	if r := []rune(text); len(r) > maxEcho {
		text = string(r[:maxEcho]) + " [cut]"
	}
	return text
}
