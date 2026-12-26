# kali

a go bridge between a kallisti chat user and an orca bot.

a user writes `@kali <question>` or `kali <question>` in one channel, or replies to a message from `kali`. the bridge gives an owner's question to the bot, and posts the bot's answer as a reply. a member gets a few fixed commands that the bridge answers itself. only registered user ids in the configuration get an answer, each with its role.

status: first version. it can run by hand, or start by itself at login. [docs/design.md](docs/design.md) has the reasons, the test results and the security design.

## what to know before you start it

- the bot acts as you on this mac. an owner has the reach of that bot, so give this role to yourself only. a member never reaches it. a person who controls the chat server can write as that id.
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
   | `users` | registered user ids, each with the role `owner` or `member`; see [roles](#roles). never add the id of a bot |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_terminal` | the handle from step 3 |
   | `state_file` | where the bridge keeps its state |
   | `mailbox_workspace` | optional: a folder that orca has as a workspace. with it, the bridge makes a new mailbox terminal there when the old one is gone. automatic start needs it. `mailbox_terminal` can then be empty |

   all paths are absolute. other optional fields are `public_repositories`, `direct_address`, `orca_bin` and `limits`; see below.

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

## roles

| role | what this user can do |
|---|---|
| `owner` | ask the bot anything, through orca. work that is hard to undo still needs a confirmation in orca |
| `member` | the commands `help`, `status` and `prs`. nothing else: no question to the bot, no work, no private details |
| each other id | nothing, and no reply |

**slow mode must be off in the channel when there are members.** it counts all posts of the bridge's account, so a reply to a member makes the next answer to an owner wait. when the server answers that there are too many posts (http 429), members get no replies for an hour. do not make the bridge's account a moderator to avoid slow mode: its token would get more power.

a role belongs to a registered user id. it changes only in the configuration file, and after a restart of the bridge. a name, a role on the chat server, or text in a message changes nothing. an unknown role, an id or a field that is there two times, the id 0 or an empty list stops the start.

```json
"users": [
  {"id": 1001, "role": "owner"},
  {"id": 1002, "role": "member"}
],
"public_repositories": ["example/project"]
```

the ids are examples. what a member can write, after `@kali` or `kali,`, or as a reply to a message from `kali`:

| command | answer |
|---|---|
| `help`, or nothing | the list of commands |
| `status` | that the bridge runs, and since when |
| `prs` or `pull requests` | the open pull requests of `public_repositories`, at most 5 each, with the state of their checks |
| other text | the list of commands. the text goes nowhere |

- the bridge reads `public_repositories` (at most 5) from the public github api with no credentials, so it cannot see a private one. one that github does not show is counted in the answer and not named; the log names it.
- results are kept for 5 minutes. github allows 60 calls each hour for one address, and a repository needs up to 11. when the calls are used up, the last result is shown with its time, for an hour at most.

**the older field `allowed_user_ids` still works** and means the same as before: each id is an owner. a configuration has `users` or `allowed_user_ids`, and both together stop the start. to change it, replace `"allowed_user_ids": [1001]` with `"users": [{"id": 1001, "role": "owner"}]`. a version from before the roles refuses the new fields, so change them back before you go back to one. when a member got a reply, also remove `own_member_messages` from the state file.

## start at login

this uses launchd, the service manager of macos. it runs as you, only while you are logged in, and gets no `ORCA_*` variables.

1. do the steps above, set `mailbox_workspace`, and put the configuration at `~/.config/kali/config.json`. another path works with `-config <file>` on each command.
2. if a bridge runs in a terminal, stop it there with ctrl-c. two bridges cannot use one state file.
3. build the program at a path that stays. launchd keeps this path, so do not use a worktree:

   ```
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali ./cmd/kali
   ```

4. check it, look at the launchd file, and install:

   ```
   ~/.local/bin/kali -config ~/.config/kali/config.json -check-config
   ~/.local/bin/kali plist
   ~/.local/bin/kali install
   ~/.local/bin/kali status
   ```

| command | what it does |
|---|---|
| `kali install` | writes `~/Library/LaunchAgents/com.github.cortexobscura.kali.plist` and starts the bridge, now and at each login |
| `kali status` | says if a bridge runs, if the automatic start is on, how many questions are open, and shows the last log lines. the exit code is 1 when no bridge runs |
| `kali stop` | stops the bridge, also one in a terminal. it starts again at the next login |
| `kali start` | starts it again after a stop |
| `kali uninstall` | ends the automatic start. your configuration, token, state and log stay |
| `kali plist` | prints the launchd file and changes nothing |

a stop waits for a send to orca that has begun, for a minute at most.

for a new version: `kali stop`, build to the same path, `kali start`. an older version cannot read a state file with the new mailbox fields or `own_messages`.

the log is `~/Library/Logs/kali/kali.log`. at 1 mib it moves to `kali.log.1`, and three old files stay. the report of a program crash goes to `kali.log.crash`.

## how to address the bot

a message from an owner is a question, and one from a member can be a command, when one of these is true:

1. **mention:** it has `@kali`, not in a quote or in code.
2. **name:** its first word is `kali`, and a space, a comma or a colon and more text follow. one greeting can come first: `hey`, `hi`, `hello`, `ok` or `okay`. quoted lines (`>`) at the start are skipped.
3. **reply:** it is a reply to a message that this bridge posted, and it has text.

| message | question? |
|---|---|
| `kali what is the status?`, `Kali, status`, `hey kali: status` | yes |
| `kali is slow today` | yes: fixed rules cannot tell it from a question |
| `i asked kali yesterday`, `status, kali?`, `kali` | no |
| `kali's answer was wrong`, `kallisti is down`, `kali-bridge is down` | no |
| `> kali, status`, `"kali, status"`, `` `kali, status` `` | no |
| a reply to `kali`: `and the other one?` | yes |
| a reply to `kali`: `@reminderbot what do you think?` | no |

a message that starts with `@` and another name, also after a greeting or quoted lines, is for that account: rules 2 and 3 do not apply.

the name is the `username` of the config. `"direct_address": false` turns rules 2 and 3 off; the default is `true`. the rules only decide if a message is a question. who may ask, and what, is in `users`.

the bridge knows its newest 1000 answers to owners and its newest 1000 replies to members by id. a reply to a message from before this version, or from before a new state file, needs a mention.

## what the user sees

- a 👀 reaction: the bridge has the question.
- the answer, as a reply. a long answer comes in more than one message, and is cut after 6000 characters.
- "no answer yet": the bot needs longer than 10 minutes. the answer still comes if it arrives in one day.
- "i do not know if the bot got your question": the bridge or orca stopped in the middle of the send. the bridge never sends a question two times.
- a short refusal: too many questions, too long, or the bot is offline.

this is for an owner. a member gets one reply and no reaction.

## limits

the defaults of `limits`:

| field | default |
|---|---|
| `question_chars` | 2000 |
| `questions_per_minute`, `questions_per_hour` | 6, 60 for each owner |
| `member_commands_per_minute`, `member_commands_per_hour` | 4, 30 for each member; at most 10, 60 |
| `waiting_questions` | 4 |
| `answer_wait_seconds` | 600 |
| `answer_chars` | 6000 |
| `missed_message_seconds` | 600: after a break, older messages are ignored |

## when it stops

the bridge ends with an error that names the cause when it needs you: the token is refused or may not post, the account does not see the channel, or the state cannot be saved. a lost connection is repaired by itself.

started by launchd, it also behaves like this:

- **a crash or another error:** it starts again after 30 seconds.
- **the token or the channel is refused:** a new start cannot repair this, so it stays stopped. `kali status` shows the reason. repair it, then `kali start`.
- **the server or orca is not there yet:** it waits and tries again. until orca is there, a question gets "the bot is offline".

when the mailbox terminal is gone:

- **with `mailbox_workspace`:** the next question makes a new terminal with the name `kali-bridge`, at most one each minute. the answer to a question that was open is read from the bot's chat, when the bot has finished. no question is sent again. an old `kali-bridge` tab can stay in orca; you can close it.
- **without it:** each new question is refused. make a terminal, change `mailbox_terminal`, and start the bridge again.

logs have ids, sizes, times and error codes, and no message text. each decision has the user id, the role and `access=allow` or `access=refuse`. `-v` also logs dropped messages from the channel, such as those of users with no role. the state file has the text of waiting questions and of answers that are not posted yet.

## development

```
make check
```

this runs `build`, `test`, `lint`, `gosec` and `vuln`, the same targets as ci. the last two need the tools and versions that `.github/workflows/check.yml` installs.

the release workflow is turned off. `.github/workflows/release.yml` says how to turn it on.

`cmd/orca-probe` sends real test messages to a bot; see the design.
