# kali

a go bridge between a kallisti chat user and an orca bot.

an owner writes in one channel, with or without the name `kali`. the bridge gives the message to the bot, and posts the bot's answer as a reply. a message that is clearly for `kali` always gets an answer; for each other one the bot decides if it says something. a member gets a few fixed commands that the bridge answers itself. only registered user ids in the configuration get an answer, each with its role.

status: first version. it can run by hand, or start by itself at login. [docs/design.md](docs/design.md) has the reasons, the test results and the security design.

## what to know before you start it

- the bot acts as you on this machine. an owner has the reach of that bot, so give this role to yourself only. a member never reaches it. a person who controls the chat server can write as that id.
- everyone in the channel can read the answers.
- **the trust boundary is the registered user id with the role `owner`.** from chat, an owner can order all work, also a push, a merge and a deploy, with no confirmation in orca. only deletes, credentials and changes of access need a confirmation in orca.
- the bridge tells the bot this rule, and to share no secrets. this is a request to the model, not a control. the permission settings of the bot are the control.
- questions, answers and the messages of owners that the bot gets stay in orca's own history. by default, the bot gets each message that an owner writes in the channel, but not one that is for another person. see [messages with no clear address](#messages-with-no-clear-address).

## setup

you need:

- go 1.27.5.
- a running orca on this computer, with a bot, and with a project or folder as a workspace.
- two registered kallisti accounts that see the channel: one for the bridge, and your own, which becomes the owner. the account of the bridge can never be the owner. it must have joined the server one time.

1. build it:

   ```
   git clone https://github.com/cortexobscura/orca-bridges
   cd orca-bridges/kallisti
   go build -o bin/kali ./cmd/kali
   ```

2. in kallisti, as the bridge's account, make a token in settings, account, access tokens. turn on "may post". save the token in a file outside this repository that only you can read:

   ```
   mkdir -p ~/.config/kali && chmod 700 ~/.config/kali
   touch ~/.config/kali/token && chmod 600 ~/.config/kali/token
   nano ~/.config/kali/token
   ```

   paste the token, save and close. each text editor works.

3. run the setup in a terminal, with orca open:

   ```
   bin/kali setup
   ```

   it writes `~/.config/kali/config.json`, or the file that you name with `-config`. you type no id:

   - it asks for the address of the server and for the file with the token. `-server` and `-token-file` answer this too. it never takes the token itself.
   - it lists the channels that the account sees, your bots and your workspaces. type the number or the whole name. a part of a name shows a shorter list, and you choose from that. **choose a channel that you trust,** see below.
   - in the workspace, the bridge later opens a terminal for the answers of the bot. the list has only the main ones. `all` shows the further worktrees too, which can go away.
   - it shows the channel, the bot and the workspace together. **after your yes, it posts one message in the channel.** any other answer posts nothing and goes back to the choice of the channel. the stored message tells it the name and the id of its own account, and that the token may post there. the server has no other way to ask for this.
   - it shows a code. post it in the channel, as the account that will be the owner. the message must have only the code. then it shows a second code: post that too, as the same account. each minute without a code, it says in which channel it waits. it does not look into other channels.
   - it shows the registered id that posted both codes, and its name. this id gets full control of the bot. only a whole `yes` counts. see [how to compare the id](#how-to-compare-the-id).
   - it checks the configuration, writes it with mode 0600, and on macos offers [the start at each login](#start-at-login). for that, build the program at a path that stays, before you run the setup.

   | a code | |
   |---|---|
   | time | it ends after 10 minutes |
   | use | it works one time. the first message that has it anywhere, also after an edit, uses it up. when that message has something else in it, or its author cannot be the owner, the setup ends and says why |
   | place | only the chosen channel counts, and only messages from after the start of the setup |
   | author | only a registered id that the server verified. never a post with a token or a webhook, the account of the bridge, or an edited message. the second code must come from the id of the first one |
   | wrong codes | the fifth one ends the setup |

   **what is left:** a person who can delete the messages of others in the channel could delete both of your codes and post them again. so choose a channel where you trust the moderators, or one with only you and the bridge, and look at the id before you say yes. it must be the account that you used. a bot that signs in with a password looks like a person to the server.

   when something fails or you press ctrl-c, no configuration is written, and you can start again with new codes. the messages of the setup stay in the channel, and you can delete them there.

   an existing configuration is replaced only after a yes, and then all of it is new, also members and limits. stop its bridge first. one named `config.json` gets the state file `state.json` next to it, and another name such as `test.json` gets `test.state.json`. when that state file is there already, the bridge does not answer messages from before the end of the setup.

4. look without acting. this reads the channel, and checks the chat and the terminal in orca. it posts nothing, sends nothing to the bot, reads no mail and writes no state. write a message with `@kali` and see it in the log:

   ```
   bin/kali -config ~/.config/kali/config.json -dry-run
   ```

   before the first start there is no terminal yet. then this looks if orca has the workspace, and the log says that a start without `-dry-run` makes the terminal.

5. start it, when the setup did not. stop it with ctrl-c:

   ```
   bin/kali -config ~/.config/kali/config.json
   ```

members and the other optional fields are added in the file by hand; see [roles](#roles).

### how to compare the id

the chat app shows a registered id in one place only: server settings (the gear next to the name of the server), "registered users". there it is the number after the name, such as `#1001`. only an admin of the server sees this list. this was read in the source of kallisti, version `811bcaf`, and not tried in the app.

**an account that is no admin cannot see its own id anywhere in the app.** then ask an admin for the number, or look that both of your messages with the codes are still in the channel: another person can only take your place by deleting them.

### setup by hand

without `kali setup`, do steps 1 and 2 above, and then:

1. make a terminal in orca that is the bridge's mailbox. keep it open, type nothing in it, and start no agent in it:

   ```
   /Applications/Orca.app/Contents/Resources/bin/orca terminal create --worktree path:<a folder that orca has as a workspace> --title kali-bridge --keep-open --json
   ```

   keep the `handle` from the output. it starts with `term_`.

2. copy the example and fill it in. `config.json` is ignored by git.

   ```
   cp config.example.json config.json
   ```

   | field | value |
   |---|---|
   | `token_file` | the file with the token |
   | `username` | the chat name of the bridge's account, without `@` |
   | `channel_id` | the id of the one channel |
   | `users` | registered user ids, each with the role `owner` or `member`; see [roles](#roles). never add the id of a bot |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_terminal` | the handle from step 1. the zeros of the example are refused |
   | `state_file` | where the bridge keeps its state |
   | `mailbox_workspace` | optional: a folder that orca has as a workspace. with it, the bridge makes a new mailbox terminal there when the old one is gone. automatic start needs it. `mailbox_terminal` can then be empty |

   all paths are absolute. other optional fields are `public_repositories`, `direct_address`, `unaddressed_messages`, `offline_message`, `orca_bin` and `limits`; see below.

3. check it offline. this calls neither orca nor the server:

   ```
   bin/kali -config config.json -check-config
   ```

4. look without acting. this reads the channel, and checks the chat and the terminal in orca. it posts nothing, sends nothing to the bot, reads no mail and writes no state. write a message with `@kali` and see it in the log:

   ```
   bin/kali -config config.json -dry-run
   ```

5. start it. stop it with ctrl-c:

   ```
   bin/kali -config config.json
   ```

## roles

| role | what this user can do |
|---|---|
| `owner` | ask the bot anything and order all work, through orca. only deletes, credentials and changes of access need a confirmation in orca |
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

the ids are examples. what a member can write, after `@kali` or `kali`, or as a reply to a message from `kali`:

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

this uses launchd, the service manager of macos, so it is not for [linux](#linux). it runs as you, only while you are logged in, and gets no `ORCA_*` variables.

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
| `kali status` | says if a bridge runs, if the automatic start is on, how many questions are open, if the log cannot be opened, and shows the last log lines. an error in the configuration comes at the end. the exit code is 1 when no bridge runs or something is wrong |
| `kali stop` | stops the bridge, also one in a terminal, and also when the configuration has an error. it starts again at the next login |
| `kali start` | starts it again after a stop, with the configuration from the installation |
| `kali uninstall` | ends the automatic start. your configuration, token, state and log stay |
| `kali plist` | prints the launchd file and changes nothing |
| `kali post` | posts a text in the channel; see [messages that the bot starts](#messages-that-the-bot-starts) |

a stop waits for a send to orca that has begun, for a minute at most.

`kali install` and `kali start` wait up to 10 seconds for a running bridge. if none comes, they say `no bridge runs, see kali status` and end with exit code 1. the automatic start stays on, so launchd still tries it each 30 seconds. they can also report success when the server refuses the token, because the bridge then runs and tries again for some minutes: look at `kali status` after a start.

for a new version, wait until `kali status` says that no question waits. then: `kali stop`, build to the same path, `kali start`. an older version cannot read a state file with the new mailbox fields or `own_messages`.

to go back to a version from before `unaddressed_messages`, remove that field and the two `unaddressed_*` limits from the configuration. also remove `offline_message` and the two `offline_*` limits. the state file needs a change only when a question is in it, or `outage`: then remove `outage`, and remove `first_message_id`, `message_ids`, `unaddressed`, `last`, `said`, `ended`, `missed`, `lost`, `catch_up`, `failed`, `noted`, `files` and `files_left_out` from each entry in `queue`, `open` and `late`.

an older version also refuses `unlinked` in the state file. it is there only while an answer without its reply link waits to be posted: remove it from each entry in `outbox`.

it also cannot read a state file with `noted`. the bridge writes this field when the channel got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of the state file. nothing is lost: the reply still comes.

the log is `~/Library/Logs/kali/kali.log`. at 1 mib it moves to `kali.log.1`, and three old files stay. the report of a program crash goes to `kali.log.crash`.

## move to another mac

only one bridge can run for one chat account. two bridges do not see each other, and both answer. so the old one ends before the new one starts.

1. **prepare the new mac.** orca runs there, with the bot, and has the folder for `mailbox_workspace` as a workspace. build the program there, as in step 3 of [start at login](#start-at-login), from the same version as on the old mac or a newer one. the program and the state file belong together: an older version refuses a state file with fields that it does not know, for example `warned` in `outage`.
2. **wait until no work is open on the old mac.** `~/.local/bin/kali status` must say `questions: 0 waiting, 0 with the bot. messages not posted yet: 0`. with a new installation of orca, the answer to an open question is lost.
3. **end the bridge on the old mac:**

   ```
   ~/.local/bin/kali uninstall
   ~/.local/bin/kali status
   ```

   it must say `bridge: not running` and `automatic start: not installed`. if a bridge still runs in a terminal, stop it with `~/.local/bin/kali stop`.
4. **copy three files to the new mac:** the configuration, the token, and the file in `state_file`. do not copy `state.json.lock` and the folder `state.json.post`. with "remote login" on at the new mac, and all three files in `~/.config/kali`:

   ```
   ssh <new mac> 'mkdir -p ~/.config/kali && chmod 700 ~/.config/kali'
   cd ~/.config/kali && scp -p config.json token state.json <new mac>:.config/kali/
   ssh <new mac> 'cd ~/.config/kali && chmod 600 config.json token state.json'
   ```

   the token is a secret: do not send it by chat or mail.
5. **change the configuration on the new mac:**

   | field | orca is a new installation | orca has the data of the old mac |
   |---|---|---|
   | `bot_id` | the new id, from `orca bot list` | look with the same command; it can stay |
   | `chat_id` | `new` | it can stay |
   | `mailbox_terminal` | `""`: the bridge makes a new terminal | `""` too |
   | `mailbox_workspace` | a folder that orca has as a workspace there | the same, if the folder is there |
   | `token_file`, `state_file`, `orca_bin` | change the paths when the user name or a folder is another one | the same |

   `server`, `username`, `channel_id`, `users` and the token stay. the state file belongs to this server and this channel.
6. **start it on the new mac,** and look at the last lines of the log in the status:

   ```
   ~/.local/bin/kali -config ~/.config/kali/config.json -check-config
   ~/.local/bin/kali install
   ~/.local/bin/kali status
   ```

   the check does not ask orca. if the log says `orca is not ready`, it also says why.
7. **write one test question** in the channel, such as `kali, are you there?`. one answer must come, and not two.
8. **delete the state file and the token on the old mac,** so that no old copy can be used again.

messages from the time between step 3 and step 6 get an answer only when they are not older than `missed_message_seconds`, 10 minutes by default.

**never put an old copy of the state file back.** a test showed that the bot then gets the same order two times. so there is no automatic backup of it.

**without a state file the bridge starts new.** it makes a new chat in orca when `chat_id` is `new`, it knows nothing of open questions and of answers that are not posted yet, and a reply to an old answer needs a mention. messages from before the start are not answered. this is safe, so when you are not sure about a state file, start without one.

**after a restart of the mac,** the bridge starts only when you log in. with filevault, someone must type the password at the mac first.

**after an update of orca,** run the probe one time, in the folder of this repository. it sends one harmless message to the bot, in a new chat, and must end with `pong` as `answer_preview`. it needs a terminal of its own and not the one of the bridge, because it reads the mail of that terminal: make it as in step 1 of the [setup by hand](#setup-by-hand) with the title `kali-probe`, and close it after.

```
go run ./cmd/orca-probe -bot <bot id> -terminal <handle of kali-probe> -chat new
```

## linux

the bridge also builds and runs on linux, amd64 and arm64. it runs natively, next to the orca that it uses. the steps of the [setup](#setup) are the same, with these differences:

- **the orca cli:** without `orca_bin`, the bridge takes `orca-ide` from `PATH`, and then `orca`. on linux the app installs its cli as `orca-ide`, because `orca` can be the screen reader of gnome. if that is the only one you have, set `orca_bin` to the absolute path of the cli. use the same cli in the setup: `-orca-bin` names it.
- **the setup:** `kali setup` works, and does not offer the automatic start. at its end it prints the line that starts the bridge.
- **automatic start:** `kali install`, `uninstall`, `start` and `plist` need launchd and end with an error. run the bridge in the foreground with `kali -config <file>`, or under the service manager of the host, as the same user as orca. this repository has no unit file for one.
- **`kali status`, `kali stop` and `kali post`** work. after `kali stop` the bridge ends with exit code 0; your service manager decides if it starts again.
- **the log** goes to stderr. there is no log file, and `kali status` shows no log lines.
- the bridge does not pass `XDG_CONFIG_HOME` to the cli, so orca must have its data in `~/.config/orca`.

**tested:** ci runs all tests on linux/amd64, with a fake orca and a fake chat server, and builds linux/arm64. the tests run the setup in a pseudo-terminal there. **not tested:** a real orca on linux, the real chat server from linux, and a run under a service manager.

## how to address the bot

a message from an owner is clearly a question, and one from a member can be a command, when one of these is true:

1. **mention:** it has `@kali`, not in a quote or in code.
2. **name:** its first word is `kali`, and a space, a comma or a colon and more text follow. one greeting can come first: `hey`, `hi`, `hello`, `ok` or `okay`. quoted lines (`>`) at the start are skipped.
3. **reply:** it is a reply to a message that this bridge posted, and it has text or, from an owner, a file.

| message | clear address? |
|---|---|
| `kali what is the status?`, `Kali, status`, `hey kali: status` | yes |
| `kali is slow today` | yes: fixed rules cannot tell it from a question |
| `i asked kali yesterday`, `status, kali?`, `kali` | no |
| `kali's answer was wrong`, `kallisti is down`, `kali-bridge is down` | no |
| `> kali, status`, `"kali, status"`, `` `kali, status` `` | no |
| a reply to `kali`: `and the other one?` | yes |
| a reply to `kali`: `@reminderbot what do you think?` | no |

a message that starts with `@` and another name, also after a greeting or quoted lines, is for that account: rules 2 and 3 do not apply.

**one thought in several messages:** the bridge waits until an owner wrote nothing for 6 seconds, for 15 seconds at most, and gives the messages to the bot as one question. one clear address counts for all of them. the answer replies to the last one.

the name is the `username` of the config. `"direct_address": false` turns rules 2 and 3 off; the default is `true`. the rules only decide if a message is clearly a question. who may ask, and what, is in `users`.

the bridge knows its newest 1000 answers to owners and its newest 1000 replies to members by id. a reply to a message from before this version, or from before a new state file, needs a mention.

### messages with no clear address

each other message of an owner goes to the bot too, marked as not clearly addressed: `what is the status, kali?`, `kali?`, or one with no name. the bot answers, reacts with one emoji, or stays silent, and it is told to stay silent when it is not sure.

- these messages stay with the bridge: one that starts with `@` and another name, and a reply to a message that is not from `kali`, unless it has `@kali` or starts with `kali`. a reply to your own message counts as such a reply too, because the bridge cannot tell whose it is.
- the channel sees no 👀 and no word about a failure. the log has it. one failure is told: the turn of the bot failed, and [the second attempt](#when-the-turn-of-the-bot-fails) gave no answer either.
- they have their own rate, and a clear question goes before them.
- a message of a member or of another person never gets to the bot.
- `"unaddressed_messages": false` turns this off. the default is `true`, because the owner decided that the bot takes part in the channel, only owners can cause it, and a wrong guess is a silent one. the cost is a turn of the bot for each such thought.

### what the bot gets with a question

- up to 10 earlier messages of the last hour, each cut at 300 characters: only those of owners and of `kali`. replies to members are left out. they are marked as information.
- the files of the message: name, type, size, width and height if known, and the full url on your server. **the bridge downloads nothing**; the bot can do it. the url works for about a day. a message with a file and no text counts as one with text: the rules of address, role and rate are the same.
- at most 10 files with a question, and 30 with all messages from the time when orca was closed. the bot hears how many are left out, also when the url of a file is not one of your server. a message from that time that had only files, and loses them all, counts as one that is gone. of the files of an earlier message, the bot gets only the number.
- the files of a member never reach the bot.

## what the user sees

- a 👀 reaction: the bridge has the question.
- the answer, as a reply, or one emoji as a reaction, for example for a "thanks". a long answer comes in more than one message, and is cut after 6000 characters.
- "no answer yet": the bot needs longer than 10 minutes. the answer still comes if it arrives in one day.
- a text from the chat of the bot, and later the answer: the bot can end its turn with a text such as "i started", and work on. the user gets this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not posted. this is only for a message that is clearly for the bot.
- "the bot ended its turn, but i cannot read its answer from here": the bot worked for so long that orca no longer shows the bridge your question. the answer can be in the chat in orca. please ask again.
- "i do not know if the bot got your question": the bridge or orca stopped in the middle of the send. the bridge does not send it again.
- "the bot could not answer, because its turn failed": see [when the turn of the bot fails](#when-the-turn-of-the-bot-fails).
- a short refusal: too many questions, or too long.
- an answer that is no reply: its question was deleted, or the server did not take the answer as a reply.
- "the server refused a message of mine": the server did not take an answer, or a word of the bridge, in any form. the answer is in the chat in orca.
- the offline message; see [when orca is closed](#when-orca-is-closed).

this is for a clear question of an owner. a member gets one reply and no reaction.

## when you delete or edit a message

the bridge reads your message again just before the bot gets it. **an edit in the quiet time is a repair:** in the 6 seconds after your last message, 15 at most, in which the bridge [collects one thought](#how-to-address-the-bot), you can correct a message, and the bot gets the new text and the files that are left. **a message that you deleted, or edited later, does not go to the bot, with its text and its files,** and not as context for a later question either. a delete counts at any time until then, and a late edit in each wait: behind another question, while orca is closed, before a second attempt, and over a restart.

- **a repaired message is looked at as if it was new:** who wrote it, its length, who it is for, and its files. when the new text is too long, or has no text after the mention, you get the usual refusal. when it is for another account, or has no clear address and the bridge does not take such messages, it does not go to the bot and there is no word. the bot also gets the new text as context for a later question.
- **the times of the server count,** and not when the bridge hears of the edit. so an edit in the quiet time is also good when the message must wait after it, and an edit later never is. after a break of the connection the quiet time can be over before the bridge has the message; an edit is then too late. a message that was edited before the bridge has it is ignored, with no word.
- **only a message that the bridge already took can be repaired.** one that it refused, or that was for another name, is not read again, so write it again and do not edit it:
  - `@kaly deploy`, corrected to `@kali deploy`, gives nothing.
  - `@kali deploy` and a second message `@bob but not to production`, corrected to be for `kali`, give the bot only `deploy`.
  - a part of a thought that was written and edited in a break of the connection is left out, with no word, and **the rest of the thought still goes to the bot.**
- **deleted:** no word about it. **edited after the quiet time:** you get "you changed or deleted a message before the bot could work on it, so i left it out. please write it again." the new text is not used. for a message with no clear address there is no word. when the first turn of the bot failed and had the message already, the text says that this turn can have done a part of it.
- **one thought in several messages** is left out whole when one of them is deleted, or edited after the quiet time, with the same text as a reply to a part that is still there. a part that you repaired takes its new text. a repaired part that is not for the bot any more is left out alone. messages that waited for a closed orca are looked at one by one, and the others still go.
- **an order that the bot has already cannot be taken back.** stop it in orca: a new message can wait until the bot has answered. only a second attempt after a failed turn does not happen then.
- when the chat server does not answer, the question waits.

## when the turn of the bot fails

when orca says that a turn failed, the bridge asks the bot the same question one more time, about 5 seconds later and only when the chat does not work. the bot is told that this is a second attempt, and to check what the first turn already did. an answer to either one counts, and the channel gets one answer. when the second turn fails too, an owner gets "the bot could not answer, because its turn failed. please ask again.", also for a message with no clear address. a question that is already too old to send (10 minutes with no clear address, else 2 hours) is not asked again, and gets the same text.

## when orca is closed

- **one message for each outage.** the first message of an owner, with or without the name, gets the `offline_message`. later ones get no text until orca is back.
- **the messages wait.** when orca is back, the bot gets all of them as one question, in order, each with its time. it decides what still needs an answer, and gives one reply. the bridge looks for orca at least each 15 seconds.
- at most 20 messages wait, for 6 hours at most, and the time that the mac sleeps counts. the oldest ones go first, and the bot hears how many are gone. a restart of the bridge keeps them.
- **`kali help`, `kali status` and `kali prs` work for an owner** in this time, with no model. they need a clear address. they do not go to the bot. the answer first waits for one check of orca, because the bridge reads your message again after it: normally short, 30 seconds at most.
- a message that perhaps reached the bot is not sent again, as always.
- **when orca is back but its mailbox or chat is not usable,** the messages still wait. after about 2 minutes the channel gets one message that the owner must check the bridge, and the log names the cause.

the text is in the configuration. `{user}` is the place for the name of the person; a name with other characters than letters, numbers, `_` and `-` becomes `there`. the text cannot call `@everyone` or `@here`. the default is:

```json
"offline_message": "Hey {user}, sorry, I am offline right now. I will look at your messages when I am back."
```

## messages that the bot starts

each chat of the bot can post in the channel, for example when a worker is done:

```
~/.local/bin/kali post < message.txt
~/.local/bin/kali post -file message.txt
```

- the running bridge posts the text. the command waits and prints `posted, message ids [...]`, or ends with exit code 1 and says why the text is not posted, or that it can be in the channel.
- `-config <file>` is necessary when the configuration is not at `~/.config/kali/config.json`. each question tells the bot the full command.
- the text goes through a local socket in the folder `<state_file>.post`, which only your user can open. the path of the socket can have about 100 characters; when it is too long, the log says `kali post does not work`.
- the text can have `answer_chars` characters. it is split like an answer, and cannot call `@everyone` or `@here`.
- 4 posts each minute and 30 each hour, for all callers together.
- a reply to such a post is a clear address.
- do not put a secret or a private path in the text. other people read the channel.

## limits

the defaults of `limits`:

| field | default |
|---|---|
| `question_chars` | 2000 |
| `questions_per_minute`, `questions_per_hour` | 6, 60 for each owner |
| `member_commands_per_minute`, `member_commands_per_hour` | 4, 30 for each member; at most 10, 60 |
| `unaddressed_per_minute`, `unaddressed_per_hour` | 4, 40 for messages with no clear address, of all owners together; a restart sets the count to 0 |
| `waiting_questions` | 4; the same number holds separately for messages with no clear address |
| `answer_wait_seconds` | 600 |
| `answer_chars` | 6000, which is also the maximum |
| `missed_message_seconds` | 600: after a break of the connection to the server, older messages are ignored. of the newer ones, the newest 1000 of the channel are read; the log warns when there were more |
| `offline_messages`, `offline_message_seconds` | 20, 21600 (6 hours): how many messages of owners wait for a closed orca, and for how long; at most 50, 86400 |

## when it stops

the bridge ends with an error that names the cause when it needs you: the token is refused or may not post, the account does not see the channel, or the state cannot be saved. a lost connection is repaired by itself.

started by launchd, it also behaves like this:

- **a crash or another error:** it starts again after 30 seconds.
- **the token or the channel is refused:** one refusal of the token can be a fault of the server, so the bridge tries three times in 5 minutes. then it stays stopped, because a new start cannot repair this. `kali status` shows the reason. repair it, then `kali start`.
- **the server or orca is not there yet:** it waits and tries again. until orca is there, messages of owners wait; see [when orca is closed](#when-orca-is-closed).

when the mailbox terminal is gone:

- **with `mailbox_workspace`:** the next question makes a new terminal with the name `kali-bridge`, at most one each minute. the answer to a question that was open is read from the bot's chat, when the bot has finished. no question is sent again. an old `kali-bridge` tab can stay in orca; you can close it.
- **without it:** each new question is refused. make a terminal, change `mailbox_terminal`, and start the bridge again.

when a fixed `chat_id` closes, each new question is refused too. change `chat_id` to `new` or to an open chat, and start the bridge again. with `new` the bridge starts another chat by itself.

logs have ids, sizes, times and error codes, and no message text. each decision has the user id, the role and `access=allow` or `access=refuse`. `-v` also logs dropped messages from the channel, such as those of users with no role. the log never has the url of a file. the state file has the text and the files, with their urls, of waiting questions, also those that wait for orca, of questions that the bot has and that can need a second attempt (for one day at most), and of answers that are not posted yet. a message that is only a code of `kali setup`, such as `kali-AB2CD-EF3GH`, never goes to the bot: the log says so, without the code.

## development

```
make check
```

in this folder, this runs `build`, `test`, `lint`, `gosec` and `vuln`, the same targets as ci. the last two need the tools and versions that `.github/workflows/check.yml`, at the top of this repository, installs.

the release workflow is turned off. `.github/workflows/release.yml`, also at the top, says how to turn it on.

`cmd/orca-probe` sends real test messages to a bot; see the design.

## license

this is free and unencumbered software, released into the public domain under the [unlicense](LICENSE).
