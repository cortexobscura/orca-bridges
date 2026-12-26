# kali

a go bridge between a kallisti chat user and an orca bot.

an allowed user writes `@kali <question>` in one channel. the bridge gives the question to the bot, and posts the bot's answer as a reply. only the registered user ids in the allowlist can reach the bot.

status: first version, started by hand. [docs/design.md](docs/design.md) has the reasons, the test results and the security design.

## what to know before you start it

- the bot acts as you on this mac. an allowed user id has the reach of that bot. a person who controls the chat server can write as that id.
- everyone in the channel can read the answers.
- the bridge tells the bot to do nothing that is hard to undo and to share no secrets. this is a request to the model, not a control. the permission settings of the bot are the control.
- questions and answers stay in orca's own history.

## setup

you need go 1.27.5, a running orca, and a kallisti account for the bridge that sees the channel.

1. build it:

   ```
   go build -o bin/kali ./cmd/kali
   ```

2. in kallisti, as the bridge's account, make a token in settings, account, access tokens. turn on "may post". save the token in a file outside this repository that only you can read:

   ```
   mkdir -p ~/.config/kali && chmod 700 ~/.config/kali
   touch ~/.config/kali/token && chmod 600 ~/.config/kali/token
   open -e ~/.config/kali/token
   ```

3. make a terminal in orca that is the bridge's mailbox. keep it open, type nothing in it, and start no agent in it:

   ```
   /Applications/Orca.app/Contents/Resources/bin/orca terminal create --worktree path:<a folder that orca has as a workspace> --title kali-bridge --keep-open --json
   ```

   keep the `handle` from the output. it starts with `term_`.

4. copy the example and fill it in. `config.json` is ignored by git.

   ```
   cp config.example.json config.json
   ```

   | field | value |
   |---|---|
   | `token_file` | the file from step 2 |
   | `username` | the chat name of the bridge's account, without `@` |
   | `channel_id` | the id of the one channel |
   | `allowed_user_ids` | registered user ids that may ask. never add the id of a bot |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_terminal` | the handle from step 3 |
   | `state_file` | where the bridge keeps its state |

   all paths are absolute. optional fields are `orca_bin` and `limits`; see below.

5. check it offline. this calls neither orca nor the server:

   ```
   bin/kali -config config.json -check-config
   ```

6. look without acting. this reads the channel, and checks the chat and the terminal in orca. it posts nothing, sends nothing to the bot, reads no mail and writes no state. write a message with `@kali` and see it in the log:

   ```
   bin/kali -config config.json -dry-run
   ```

7. start it. stop it with ctrl-c:

   ```
   bin/kali -config config.json
   ```

## what the user sees

- a 👀 reaction: the bridge has the question.
- the answer, as a reply. a long answer comes in more than one message, and is cut after 6000 characters.
- "no answer yet": the bot needs longer than 10 minutes. the answer still comes if it arrives in one day.
- "i do not know if the bot got your question": the bridge or orca stopped in the middle of the send. the bridge never sends a question two times.
- a short refusal: too many questions, too long, or the bot is offline.

## limits

the defaults of `limits`:

| field | default |
|---|---|
| `question_chars` | 2000 |
| `questions_per_minute`, `questions_per_hour` | 6, 60 for each user |
| `waiting_questions` | 4 |
| `answer_wait_seconds` | 600 |
| `answer_chars` | 6000 |
| `missed_message_seconds` | 600: after a break, older messages are ignored |

## when it stops

the bridge ends with an error that names the cause when it needs you: the token is refused or may not post, or the state cannot be saved. a lost connection is repaired by itself.

if the mailbox terminal was closed, make a new one and change `mailbox_terminal`. answers to questions that were open go to the old one, so ask those again.

logs have ids, sizes, times and error codes, and no message text. `-v` also logs dropped messages from the channel, by id. the state file has the text of waiting questions and of answers that are not posted yet.

## development

```
make check
```

this runs `build`, `test`, `lint`, `gosec` and `vuln`, the same targets as ci. the last two need the tools and versions that `.github/workflows/check.yml` installs.

the release workflow is turned off. `.github/workflows/release.yml` says how to turn it on.

`cmd/orca-probe` sends real test messages to a bot; see the design.
