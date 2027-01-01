# kali-sshchat

a go bridge between one ssh-chat room and an orca bot.

an owner writes in the room, `kali, what is the status?`. the bridge gives the line to the bot, and writes the bot's answer in the room. only lines that were signed in with a key of your own list reach the bot.

status: **in real use since 2026-12-29, not stable yet.** it runs as a service, against a server on the same computer. not seen live yet: a reboot, long use, and a server on another machine.

it needs a server with the **bot mode** of ssh-chat-v2, and should have a **reserved name** there. the original ssh-chat has neither, and does not work with it.

## what to know before you start it

- **the bot acts as you on this machine.** an owner can order all work from the room, also a push, a merge and a deploy, with no confirmation in orca. only deletes, credentials and changes of access need one. the bridge tells the bot this rule and to share no secrets. that is a request to the model, not a control: the permission settings of the bot are the control.
- **the trust boundary is the key of the sender, as the server says it.** the bridge has its own list, `owner_fingerprints`. a place on the allowlist of the server gives nothing, and an operator of the room gets nothing. a name proves nothing.
- **who runs the server can write as each key,** because the server tells the bridge which key a line came from. so use only a server that you trust as much as yourself.
- **the server reads everything.** ssh protects only the way between a client and the server. it can also keep a log of the room.
- everyone in the room reads the answers.
- questions and answers stay in orca's own history.

## setup

you need go 1.27.5, a running orca on this computer with a bot and with a folder as a workspace, and an ssh-chat-v2 server where you can change the allowlist.

1. build it at a path that stays:

   ```
   git clone https://github.com/cortexobscura/orca-bridges
   cd orca-bridges/sshchat
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-sshchat ./cmd/kali-sshchat
   ```

2. make a key for the bridge. it must be a key of its own, ed25519, with no passphrase and with mode 0600. never use your own key:

   ```
   mkdir -p ~/.config/kali-sshchat && chmod 700 ~/.config/kali-sshchat
   ssh-keygen -t ed25519 -N '' -C kali-sshchat -f ~/.config/kali-sshchat/key
   ```

3. on the server, put `key.pub` on the allowlist, and **reserve the name** for it: a line `kali ssh-ed25519 AAAA...` in the file of `--reserved-names`. do not make the bridge an operator. restart the server.

4. get the fingerprint of the host key. do this **on the server**, from its own key file. `ssh-keyscan` from here would only show who answers now:

   ```
   ssh-keygen -lf <host key file>
   ```

5. get the fingerprint of your own key, the one that you use for the room:

   ```
   ssh-keygen -lf ~/.ssh/id_ed25519.pub
   ```

6. copy [config.example.json](config.example.json) to `~/.config/kali-sshchat/config.json` and fill it in:

   | field | value |
   |---|---|
   | `server` | host and port |
   | `host_key_fingerprint` | from step 4 |
   | `key_file` | the private key from step 2 |
   | `name` | the name in the room, the one that you reserved |
   | `owner_fingerprints` | from step 5, 1 to 5 keys. never the key of the bridge |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_workspace` | a folder that orca has as a workspace. the bridge opens a terminal there for the answers of the bot. keep it open and type nothing in it |
   | `state_file` | where the bridge keeps its state |
   | `orca_bin` | optional: the path of the orca cli |

   all paths are absolute. a fingerprint is taken with or without the `=` at its end: `ssh-keygen` prints none, and the server prints one.

7. check it. this calls neither orca nor the server, and prints the fingerprint of the bridge's own key:

   ```
   ~/.local/bin/kali-sshchat -config ~/.config/kali-sshchat/config.json -check-config
   ```

8. start it, and stop it with ctrl-c. `-v` also logs the lines that are dropped, with no text:

   ```
   ~/.local/bin/kali-sshchat -config ~/.config/kali-sshchat/config.json -v
   ```

   the log must say `in the room`.

## start at login

this uses launchd, so it works only on macos.

| command | what it does |
|---|---|
| `kali-sshchat install` | starts the bridge now and at each login |
| `kali-sshchat status` | says what runs and what waits, and shows the last log lines. the exit code is 1 when no bridge runs |
| `kali-sshchat stop` | stops the bridge until the next login |
| `kali-sshchat start` | starts it again |
| `kali-sshchat uninstall` | ends the automatic start. the configuration, the key, the state and the log stay |
| `kali-sshchat plist` | prints the launchd file and changes nothing |

the log is `~/Library/Logs/kali-sshchat/kali-sshchat.log`. it has no text of messages.

## how to address the bot

the first word of the line is the name, with a space, a comma or a colon after it, and then more text. one greeting can come first: `hey`, `hi`, `hello`, `ok` or `okay`. upper and lower case are the same.

| line | for the bot? |
|---|---|
| `kali what is the status?`, `Kali, status`, `hey kali: status` | yes |
| `kali is slow today` | yes: fixed rules cannot tell it from a question |
| `status, kali?`, `kali?`, `@kali status`, `kali's answer`, `/me kali status` | no, and nothing says so |

- each line is a question of its own. there is one at a time with the bot, and 4 can wait.
- **a private message to the bridge is ignored,** also from an owner. the log says that one came. the room never hears of it.

**an older version:** it cannot read a state file with `noted`. the bridge writes this field when the room got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of the file `state_file`. nothing is lost: the reply still comes.

## what the owner sees

- the answer, as plain text. a line has at most 1024 bytes, so a long answer comes in up to 6 lines, a few seconds apart, and is cut after that. a line break of the bot becomes ` ⏎ `, because each line of the room is a message.
- `No answer yet`: the bot needs longer than 10 minutes. the answer still comes within a day.
- a text, and later the answer: the bot can end its turn with a text that is only in its chat, such as "i started", and work on. the room gets this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- `I am offline`: orca is closed. the question is not kept, so ask again.
- `I do not know if the bot got your question`, or `... if my last answer arrived in full`: something ended in the middle of a send. nothing is sent a second time. the whole answer is in the chat in orca.
- a short word when the bot fails, ends with no answer, or has too much to do.

## what it does to be safe

- **old lines.** the server shows the last lines of the room at each join. the bridge writes a private message with a random word to its own name, and drops all public lines until this comes back from its own key. the server handles that message only after the old lines, so no clock is compared. it does this at each new connection.
- **late lines.** when the computer sleeps, the bridge is frozen or the network stands still, lines wait on the way and come later on the same connection. so the bridge writes such a private message every 10 seconds, also when nothing happens. a line that comes after it was written after it was sent. the bridge passes a line on only when this proves that it is at most 30 seconds old, by the clock of this computer. a line that can be older is dropped, and the log says so, with no text. when nothing comes back for 10 seconds, the bridge drops all lines until its message comes back, and the log has a warning for them too.
- **its name.** the same message proves that the bridge has its name. without the name it neither hears nor answers; it tries to take it back each 10 seconds, and the log says so. it looks before and after each line that it writes.
- **when the name is in doubt.** after a word of the server about a name like its own, the bridge first proves its name again. lines of owners wait for that time. they go to the bot only when the name is proven, and are dropped when it is not. no answer goes out in that time either.
- **who wrote a line.** the kind and the key are read only from the first fields of a line, which the server writes. the text after them is never read as a line again. text of the server itself, also when it repeats words of a user, is never a message and never proves who somebody is.
- **answers are no commands.** the server takes a line that starts with `/` as a command. each line that the bridge sends starts with a letter, a digit or a space. control characters are taken out.
- **the host key.** with another host key the bridge signs in nowhere, and stops. it does not start again by itself.
- **the limits of the server,** 3 lines in 3 seconds, are kept with some room. a line that the server says it rejected is written again, at most 5 times. a line whose result is not known is not.
- **secrets.** the bridge takes known forms of tokens and keys out of an answer. this is against accidents only.

## what it cannot do

- **messages from the time when the bridge is away are lost.** this is also true for the seconds of a new connection, and for a sleep of this computer. nobody in the room is told, and only lines that the bridge got and dropped are in the log.
- **a line can be up to 30 seconds late.** in a short gap the bridge cannot tell a late line from a new one, and passes it on. in a gap that is longer than 10 to 20 seconds it often drops lines that are only seconds old, too. this depends on when the gap begins, and on whether both directions stand still or only one. it hears new lines again when the network is back, in most cases at once. on a very slow network it can also drop a line that is new. and a question that the bridge accepted before a sleep still goes to the bot after it, when it is not older than an hour.
- it does not encrypt, and cannot take back or edit a line. a line that you wrote is with the bot at once.
- no files, no reactions, no replies to a line. with more questions at a time, nothing shows which answer is for which question; they come in order, but a late one can come at any time.
- it does not see a line without the name, so the bot does not know what was said before.
- **when an operator mutes the bridge, it neither hears nor answers.** the server then drops all that the bridge writes, also the message that proves its name. the bridge notices this after 10 to 20 seconds, and a question before that still reaches the bot. from then on questions are lost, and answers wait until the bridge is no longer muted. the log cannot tell a mute from a lost name, so it names both. a newer server also says to the bridge that it is muted, but the bridge does not read that. nobody in the room is told.
- when the network dies without a word, the server can keep the old session, with the reserved name, for some minutes. a newer server gives a reserved name to the new session at once. with an older one the bridge waits as a guest for that time.
- the bot cannot write by itself. it can only answer.
- one room of one server, and one bridge for each name and each key. **do not run two copies.** a newer server closes the connection of the older one at each login with the same key, so the two put each other out: every few seconds at first, and later about two times a minute. the log then has `not connected` and `in the room` in turn. use the key of the bridge for no other client, for the same reason.

## development

`make check` runs what ci runs. the tests use a small ssh server and a fake orca.

`make live` runs the built program against a real server on this computer, with keys that it makes and a fake orca. it needs about two minutes, and is not in ci:

```
SSH_CHAT=<path of a built ssh-chat-v2> make live
```

**dependencies:** `golang.org/x/crypto/ssh`, and with it `golang.org/x/sys`, both of the go project and under BSD-3-Clause. the standard library has no ssh. only `internal/room` imports it, and it imports no other library. a test checks this for each go file of the repository.
