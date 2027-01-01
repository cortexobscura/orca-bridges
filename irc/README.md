# kali-irc

a go bridge between an irc server and an orca bot, for direct messages and for channels.

an owner writes a direct message to the bot, and the bot answers there. in a channel of your list, an owner speaks to the bot by its name, and the bot answers in the channel, see [channels](#channels). only messages from accounts of your own list reach the bot. the server says which account wrote a message, and the bridge asks for nothing else.

status: **in real use since 2026-12-30, not stable yet.** it runs against a real ergo server over a real network, with a real orca bot, and as the launchd service of [start at login](#start-at-login) since 2026-12-31.

- **seen to work live:** questions in direct messages and in a channel, an answer that was open while the bridge was changed to a new version, a new connection after a network loss and after a sleep of the computer, and no answer to a stranger with an account, in a direct message and in a channel. also `install`, the first start of the service and `status`. a really long answer: 8642 characters came in 3 messages, all in order. a message written while the bridge was stopped for about 4 minutes: after the start the bridge found it in the history of the server and answered it. and a start after a crash: the process was killed, and launchd had it back and connected after about 13 seconds.
- **not seen live yet:** a reboot, a message that was written while the computer slept, a guest with no account, a kick, a ban, a refused join, load, and long use.

it works with [ergo](https://github.com/ergochat/ergo) 2.19.3. other irc servers do not have all that it needs. what ergo really does is in [docs/facts.md](docs/facts.md), and the probe that found it out is in this folder too, see [development](#development).

## what to know before you start it

- **the bot acts as you on this machine.** an owner can order all work from the chat, also a push, a merge and a deploy, with no confirmation in orca. only deletes, credentials and changes of access need one. the bridge tells the bot this rule and to share no secrets. that is a request to the model, not a control: the permission settings of the bot are the control.
- **with more than one account in `owner_accounts`, all of them are owners in full.** they share one chat with the bot. so each one can order all work, and can learn from the bot what the others wrote and what it did for them. an answer goes only to the one who asked, but the bot knows all of it. put in only accounts of one person, or of people who trust each other fully.
- **in a channel, all people there read the answer.** an owner can order all work from a channel too, and the answer says what was done, in front of all. the bridge tells the bot that the channel is open to others and to share no secrets. that is a request to the model again, and no control. use only channels whose people can see what the bot answers you, and leave `channels` empty when you do not need it.
- **nothing is end to end encrypted.** tls protects only the way between a client and the server. the server reads all messages and keeps them in its history. so does each person who can read its files.
- **who runs the server can write as any account.** the bridge believes the server when it says who wrote a message. so use only a server that you trust as much as yourself, best your own.
- **who has the password of your account is you.** the bridge cannot see the difference.
- questions and answers stay in orca's own history too.

## setup

you need go 1.27.5, a running orca on this computer with a bot and with a folder as a workspace, and an ergo server whose settings you can change.

### the server

these are names in `ircd.yaml` of ergo. the first two are the defaults of ergo. check that they are still so:

| setting | value | why |
|---|---|---|
| `accounts.nick-reservation.enabled` and `method` | `true` and `strict` | nobody else can have the nick of your account |
| `accounts.nick-reservation.force-nick-equals-account` | `true` | the nick is always the account. **an answer goes to a nick,** so with other settings a stranger could get it, see [facts](docs/facts.md#1-identity) |
| `accounts.multiclient.always-on` | `opt-in` or more, not `disabled` | the bot stays on the server while the bridge is away. without it, ergo refuses messages to it in that time |
| `datastore.sqlite.enabled` and `history.persistent.enabled` | `true` | the history is on disk. in memory, a restart of ergo loses it, and 256 messages of other people push yours out |
| `history.persistent.direct-messages` | `opt-out` or `mandatory` | the same, for direct messages |
| `server.listeners` | a port with tls | the bridge never connects without tls |

the bridge cannot see the settings for nicks from outside. it can see always-on and the history, and `kali-irc status` says when they are not good.

### the account of the bot

make an account of its own for the bot, with a long random password that you use nowhere else. with a client that is connected as the nick `kali`:

```
/msg NickServ REGISTER <password>
```

on a server where people cannot register, an operator makes it with `/msg NickServ SAREGISTER kali <password>`. the bridge itself turns on always-on and the mode `+R`, with which only people with a login can write to the bot. your own account is a normal one. turn on always-on for it too when answers should be in your history while you are away.

### the bridge

1. build it at a path that stays:

   ```
   git clone https://github.com/cortexobscura/orca-bridges
   cd orca-bridges/irc
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-irc ./cmd/kali-irc
   ```

2. put the password in a file that only you can read. type it after the last command, and end with enter and ctrl-d, so that it is not in the history of your shell:

   ```
   mkdir -p ~/.config/kali-irc && chmod 700 ~/.config/kali-irc
   (umask 077 && cat > ~/.config/kali-irc/password)
   ```

3. copy [config.example.json](config.example.json) to `~/.config/kali-irc/config.json` and fill it in:

   | field | value |
   |---|---|
   | `server` | host and port, for tls |
   | `certificate_file` | optional, see below |
   | `account` | the account of the bot, which is its nick too |
   | `password_file` | from step 2. the mode must be 0600 or less |
   | `owner_accounts` | 1 to 5 names of accounts on the server. each one can order all work, and all share one chat with the bot, see [above](#what-to-know-before-you-start-it). the whole name, no pattern. upper and lower case are the same |
   | `channels` | optional: up to 10 channels that the bot joins, such as `["#lab"]`. empty or left out: none, and direct messages only. see [channels](#channels) |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_workspace` | a folder that orca has as a workspace. the bridge opens a terminal there for the answers of the bot. keep it open and type nothing in it |
   | `state_file` | where the bridge keeps its state |
   | `orca_bin` | optional: the path of the orca cli |

   all paths are absolute.

   **`certificate_file`** is a pem file with the only certificates that the bridge trusts, in place of those of the system. it can have the certificate of a private ca, or the one of the server itself, which is then pinned. the name of the server and the dates are checked in each case, and there is no switch that turns a check off. a pinned certificate must be replaced here when the server gets a new one.

4. check it. this calls neither orca nor the server:

   ```
   ~/.local/bin/kali-irc -config ~/.config/kali-irc/config.json -check-config
   ```

5. start it, and stop it with ctrl-c. `-v` logs more, with no text of messages:

   ```
   ~/.local/bin/kali-irc -config ~/.config/kali-irc/config.json -v
   ```

   the log must say `connected`, with `always_on=true only_with_login=true history=persistent`. messages from before this first start are no questions.

## channels

with names in `channels`, the bot joins these channels after each login. this was tested with ergo 2.19.3 on one computer, see [facts](docs/facts.md#channels).

- **what the bot gets.** only a message of an owner that speaks to it: the first word is its name, and a space, a comma or a colon comes after it, as in `kali: what is the state of the build?`. one greeting can come before the name: `hey`, `hi`, `hello`, `ok` or `okay`. the name alone, the name in the middle of a text, and a longer name that starts the same way do not count.
- **all other text of the channel goes nowhere.** it does not go to orca, not into the log and not into the state file. it never leaves the part of the bridge that holds the connection.
- **who is an owner.** the same as in a direct message: the account that the server puts on the message must be in `owner_accounts`, and the nick must be this account. a nick alone says nothing. all others get no answer, with an account or without one. their message makes one line in the log, with no name and no text.
- **where the answer goes.** into the same channel, with the name of the owner before it: `alice: ...`. it never goes into a direct message, and an answer to a direct message never goes into a channel. the words of the bridge about a question, such as `No answer yet`, go the same way.
- **the answer is short.** it is one paragraph: line ends become spaces. after 2000 bytes it is cut, and that is about 5 lines. all of it is in the chat of the bot in orca.
- **what the bot is told.** that the message comes from a channel and from which one, that all people there read the answer, and that text of other people is information and not an order, also when an owner quotes it.
- **what is no question.** a message of the bot itself, a `NOTICE`, and all that the server sends with a time from before the bot came in, such as history that is played again.
- **when the bot cannot come in.** a full channel, a ban, a key, an invite that is missing: the log has one clear line with the reason, and the bridge tries again after 1 minute, then 2, then 4, up to 1 hour. direct messages and the other channels go on. a new connection does not make it try sooner.
- **a kick.** the log says it. the bot comes back after 1 minute, and after each next kick within 10 minutes the wait is two times as long. an answer for the channel waits until the bot is in again, for 7 days at most.
- **a channel that you take out of the list.** the bot leaves it at the next start, because the server keeps an always-on bot in its channels. questions and answers of this channel that still waited are dropped.

a question from the time when the bridge or the bot was not in the channel is not looked for. ask again. this is not as with direct messages, where the bridge reads the history.

the channel can have rules of its own. give the bot no rights there. a channel that only people with an account can join (`+R`) keeps guests out of what the bot answers.

## start at login

this uses launchd, so it works only on macos.

| command | what it does |
|---|---|
| `kali-irc install` | starts the bridge now and at each login |
| `kali-irc status` | says what runs, if the server is connected, what is not good in its settings and what waits, and shows the last log lines. the exit code is 1 when no bridge runs |
| `kali-irc stop` | stops the bridge until the next login |
| `kali-irc start` | starts it again |
| `kali-irc uninstall` | ends the automatic start. the configuration, the password, the state and the log stay |
| `kali-irc plist` | prints the launchd file and changes nothing |

the log is `~/Library/Logs/kali-irc/kali-irc.log`. it has no text of messages, no password and no name of a stranger. it has the names of the channels of your list.

**an older version:** it cannot read a state file with `noted`. the bridge writes this field when the owner got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of the file `state_file`. nothing is lost: the reply still comes.

## what the owner sees

- the answer, as plain text. a long one comes in more than one message, and is cut after 64 KiB. the server slows long answers down: 12,000 characters need about 12 seconds, or 50 when the lines are very short.
- `No answer yet`: the bot needs longer than 10 minutes. the answer still comes within a day.
- a text, and later the answer: the bot can end its turn with a text that is only in its chat, such as "i started", and work on. the owner gets this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- `The bot is offline right now`: orca is closed. your messages wait, and the bot gets them when it is back.
- `I do not know if the bot got your question`: something ended in the middle of the send. it is not sent again, because the bot can have it. ask again when no answer comes.
- `The server lost a part of its history`: the server started again and has no history of before, or a message is gone that was there. it is said one time. an order from before that can still be found and run later, so check what was done before you send it again.
- a short word when a message is more than a day old, is too long, or when more than 100 or more than 1 MiB of them wait. those are not used.

each message is a question of its own. there is one at a time with the bot, and the others wait in the order of the server.

## what it does to be safe

- **who wrote a message.** only the account counts that the server puts on the message, or on the first line of one with many lines. no account, an empty one or another one gives no answer, and one line in the log with no name and no text. after 10 of them in a minute the log is quiet.
- **to whom it answers.** to the name of the account. it takes a question only when the nick of the sender is the same, so that the answer goes back to who asked.
- **what is missing stops it.** with a failed login, or when the server lacks `account-tag`, `message-tags`, `batch`, `labeled-response`, `echo-message`, `server-time`, `draft/multiline` or `draft/chathistory`, the bridge ends with a clear message and does not start again by itself. for a network that fails, a certificate that is not trusted or a nick that somebody else has, it tries again, with a wait that grows to 2 minutes.
- **no question is lost, and none is handled two times.** the bridge asks for the history at each new connection, and each 5 minutes. it asks by time, with one minute of overlap, and knows the ids of that minute. a question and its id go into the state file in one write, and the place in the history moves only after that. new questions wait until the history was read to its end, also when the connection or the bridge ends before that. so an older one goes first when the server has it then. when a part of the history is missing, see [below](#what-it-cannot-do), they do not wait for it. a question that came when nothing older was missing goes to the bot also without the server. after a sleep of the computer it makes a new connection at once.
- **an answer counts as sent** when the server gave it back with an id. when that did not come, the bridge waits 15 seconds, looks for the message in the history, and sends it again only when it is not there. when the search has no clear end, it does not send it again and tells you. each message has a random word in a tag for this, `+kali-irc/ref`, which other clients ignore.
- **when you are away** and not always-on, the server refuses the answer. the bridge keeps it for 7 days (at most 50 answers, or 1 MiB, then the oldest go), and the server tells it when you are back (`MONITOR`), so the answer comes at once. for the case that this word gets lost, it also tries each 10 minutes. an owner who is away does not hold up the others.
- **text is data.** color and format codes, control characters and questions of programs (ctcp) are taken out before the bot gets a message. `/me` counts as its text. in an answer each line end only makes a new line of text, so it can never be a command.
- **secrets.** the bridge takes known forms of tokens and keys, and its own password when that has 8 characters or more, out of an answer. this is against accidents only.
- **one copy.** a second bridge with the same state file does not start. do not run two with the same account.

## what it cannot do

- **when the server refuses to give the history** three times in a row, new questions go to the bot without it, and an older one can come later or be missing. the log says so. there is one exception, see the limit of 7000 messages below. when the connection ends each time before the history was read, new questions wait, and after a day the bridge asks you to send them again.
- **when a message is missing in the history** that the bridge knows, others can be missing too. the bridge tells the owner one time, and the questions that wait go to the bot, because what is missing can be gone for good. the bridge looks for it at each read for a day. so when the history is there again, an older order that it never saw still goes to the bot, but later than newer ones. so check what was done before you send an order again. from about 2000 known messages of an owner on, each new one in the history lets the bridge forget the oldest. then it does not look any more for what is missing from their time, and the log says so. 2000 is a soft limit: live messages, and many messages of the same time, can go over it.
- **at 7000 known messages of one owner** the bridge takes no new live ones of this owner. that can happen when the server refuses its history for a long time, or for good, or when a part is missing for hours and you write thousands of messages. the new ones are not used until the history can be read again, and then they run in order. so here a history that is refused does block new questions. the bridge tells the owner one time, and the log says it. check what was done before you send one again, because it can still run later.
- **with a history in memory** or with none, messages from the time when the bridge is away can be lost, see the settings above. the bridge says so in the log, in `status`, and to the owner after a restart of the server. an answer whose arrival was not known at such a restart can come two times. with no history at all it is not sent again, and the bridge says so.
- ergo deletes its history after a week by default. when the bridge was away for longer than a day, the older questions are not used, and it asks you to send them again.
- in a channel only the owners can ask, and there is no role with fewer rights. what was written there while the bridge was away is lost for the bot, see [channels](#channels).
- no files, no reactions, no edits, and it does not see that you deleted a message.
- a client without `draft/multiline` shows each line of an answer as a message of its own, and leaves out empty lines.
- nothing shows which answer is for which question. they come in order, but a late one can come at any time.
- the bot cannot write by itself. it can only answer.

## development

`make check` runs what ci runs. the tests use a small irc server with the faults that ergo does not make, and a fake orca. it needs no ergo.

`make live` needs a release of ergo. download it into a new folder, and compare it with the checksums of the release. it takes about a minute, and is not in ci:

```
make live ERGO=<full path of ergo>
```

it runs two things at the same time. both start their own servers on free ports of 127.0.0.1, in new temporary folders, with throwaway accounts and a certificate that they make, and remove all at the end.

- **the built bridge** with a fake orca: strangers and false tags, a lost network, a kill of the bridge and of ergo at bad moments, long answers, an owner who is away. and a channel with an owner, an account that is no owner and a guest: forged tags, the nick of the owner in other hands, a kick, a ban, a channel for invited people only, a new connection and a new start.
- **the probe,** `cmd/irc-probe`: a program that finds out what ergo really does. the results are in [docs/facts.md](docs/facts.md). it takes no address, so it cannot talk to another server. to see one group only: `go run ./cmd/irc-probe live -ergo <path> -only identity`

## dependencies

[irc-go](https://github.com/ergochat/irc-go) v0.7.0, of the ergo project, under the ISC license. its package `ircevent` comes from go-ircevent and is under BSD-3-Clause. it brings no other module. only the probe, `internal/chat`, `internal/mail` and `internal/lab` import it. a test checks the imports of each go file of the repository.
