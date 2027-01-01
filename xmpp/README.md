# kali-xmpp

a go bridge between xmpp and an orca bot, for one to one chats.

an owner writes to the bot in a chat app, and the bot answers in the same chat. only messages from accounts of your own list reach the bot, and they are on the server of the bot. everybody else gets no answer.

status: **built, not in real use.**

- **seen to work in a lab:** the built program with a fake orca bot, against a real ejabberd 26.04 and 26.12 and a real prosody 13.0 and 0.12, each in a closed network. see [development](#development) for what that run does.
- **not tested:** a real server on the internet, the app itself, the real orca bot, long use, and all of [this list](#not-tested).

**tested with ejabberd and prosody, made for monal. other servers and clients are not tested.** what the server really does is in [docs/facts.md](docs/facts.md), and the probe that found it out is in this folder too.

## what to know before you start it

- **the bot acts as you on this machine.** an owner can order all work with a message, also a push, a merge and a deploy, with no confirmation in orca. only deletes, credentials and changes of access need one. the bridge tells the bot this rule and to share no secrets. that is a request to the model, not a control: the permission settings of the bot are the control.
- **the messages are not encrypted from end to end.** tls protects them on the way. the admin of the server can read all of them, and so can each person who can read its files. the server keeps them. so [omemo must be off](#turn-encryption-off-for-the-bot) in the chat with the bot.
- **who runs the server can write as you.** the bridge believes the server when it says who wrote a message. so use only a server that you trust as much as yourself, best your own.
- **who has the password of your account is you.** the bridge cannot see the difference.
- **an owner is an address, and nothing else.** when an account of your list is deleted and somebody else registers the same name, they are the owner. so turn open registration off, or take the address out of the list first.
- **with more than one account in `owner_accounts`, all of them are owners in full.** they share one chat with the bot. an answer goes only to the one who asked, but the bot knows all of it. put in only accounts of one person, or of people who trust each other fully.
- **the password of the bot is its whole account.** xmpp has no token with fewer rights. so the bot needs an account of its own.
- questions and answers stay in orca's own history too.

## setup

you need go 1.27.5, a running orca on this computer with a bot and with a folder as a workspace, and an account for the bot on the server where your own account is.

### the server

- a certificate that this computer trusts, for the domain of the bot. there is no option to go without tls or without this check.
- an archive that keeps all messages of the bot, `mod_mam`. in ejabberd: `mod_mam: {assume_mam_usage: true, default: always}`. use a sql database for it: with mnesia, a crash of the server can lose the newest message.
- when this archive is off, as prosody can have it for a new account, **the bridge turns it on for the account of the bot, and for no other one.** the server then keeps all messages of the bot, in plain text, for as long as its admin says. the bridge looks at each login if the archive is on. when the server has none, refuses this, or leaves somebody out of it, the bridge does not start. it never changes a list of people who are left out.
- `mod_privacy` of ejabberd, when you can. prosody has no such thing. the bridge then tells the server to drop all that comes from others than the owners. without it the bridge works, and `status` has a warning: strangers then reach the bridge, which drops what they write, but they can make it busy or end its connection. they cannot keep it from its work, because all of it is done before the bot goes online, and no question to the archive gives back what a stranger wrote. no message is lost then, but an answer can need some minutes. only with the flat files of prosody can a flood push messages out, see [below](#what-it-cannot-do).
- no open registration, see [above](#what-to-know-before-you-start-it).

### the account of the bot

make an account of its own for the bot, with a long random password that you use nowhere else. do not use your own one, and do not log in as the bot with an app: an app can publish omemo keys, and then monal encrypts with no warning. the bridge never does that.

the address of each owner can have only `a` to `z`, numbers and `. _ - + = ~` in front of the `@`.

### the bridge

1. build it at a path that stays:

   ```
   git clone https://github.com/cortexobscura/orca-bridges
   cd orca-bridges/xmpp
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-xmpp ./cmd/kali-xmpp
   ```

2. put the password in a file that only you can read. paste it after the last command, and end with enter and ctrl-d, so that it is not in the history of your shell:

   ```
   mkdir -p ~/.config/kali-xmpp && chmod 700 ~/.config/kali-xmpp
   (umask 077 && cat > ~/.config/kali-xmpp/password)
   ```

3. copy [config.example.json](config.example.json) to `~/.config/kali-xmpp/config.json` and fill it in:

   | field | value |
   |---|---|
   | `account` | the address of the bot, such as `kali@example.org` |
   | `password_file` | from step 2. the mode must be 0600 or less |
   | `owner_accounts` | 1 to 5 addresses on the domain of the bot, and not the one of the bot. each one can order all work, see [above](#what-to-know-before-you-start-it) |
   | `tls` | `direct`, which is tls from the first byte, or `starttls`. without the field it is `direct` |
   | `host` | optional: the name or the ip address of the server, when it is not the domain of the bot. the certificate must be for the domain all the same. the bridge does not look for srv records |
   | `port` | optional: without it, 5223 for `direct` and 5222 for `starttls` |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_workspace` | a folder that orca has as a workspace. the bridge opens a terminal there for the answers of the bot. keep it open and type nothing in it |
   | `state_file` | where the bridge keeps its state |
   | `orca_bin` | optional: the path of the orca cli |

   all paths are absolute.

4. check it. this calls neither orca nor the server:

   ```
   ~/.local/bin/kali-xmpp -config ~/.config/kali-xmpp/config.json -check-config
   ```

5. start it, and stop it with ctrl-c. `-v` logs more, with no text of messages:

   ```
   ~/.local/bin/kali-xmpp -config ~/.config/kali-xmpp/config.json -v
   ```

   the log must say `online`. messages from before this first login are no questions. neither are messages of a new owner from before the login that first had them in the list. the clock of the server counts.

### turn encryption off for the bot

monal turns omemo on for each new chat, and the bot cannot read omemo. so do this one time on each device:

1. add the bot as a contact. the bridge accepts the request of an owner, and then you see when the bot is online.
2. open the chat. when monal says "No OMEMO keys found", tap "Disable Encryption". or tap the name at the top, and turn encryption off in the details.

this is from the source of monal, and was not tried on a phone. when you forget it, the bot answers one time with what to do, and your message must be sent again.

## start at login

this uses launchd, so it works only on macos.

| command | what it does |
|---|---|
| `kali-xmpp install` | starts the bridge now and at each login |
| `kali-xmpp status` | says what runs, if the server is connected, what is not good and what waits, and shows the last log lines. the exit code is 1 when no bridge runs |
| `kali-xmpp stop` | stops the bridge until the next login |
| `kali-xmpp start` | starts it again |
| `kali-xmpp resume` | lets the bridge start again after it [stopped for good](#when-it-stops-for-good). it starts nothing by itself |
| `kali-xmpp uninstall` | ends the automatic start. the configuration, the password, the state and the log stay |
| `kali-xmpp plist` | prints the launchd file and changes nothing |

the log is `~/Library/Logs/kali-xmpp/kali-xmpp.log`. it has no text of messages, no password and no address of a stranger. it can have the addresses of your own list.

**an older version:** it cannot read a state file with a field that is newer. to go back, stop the bridge and remove these fields from the file `state_file`: `seen_at`, and `recent` of each entry in `owners`. for a version from before the one that turns the archive on, also `seen` and `archive_off`. nothing is lost by it. one before `noted` cannot read that field either. the bridge writes this field when the owner got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of the file `state_file`. nothing is lost: the reply still comes.

## what the owner sees

- the answer, as plain text in the same chat. a long one comes in parts of about 8000 bytes, in order. it is cut after 64 KiB.
- `No answer yet`: the bot needs longer than 10 minutes. the answer still comes within a day.
- a text, and later the answer: the bot can end its turn with a text that is only in its chat, such as "i started", and work on. the owner gets this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- `The bot is offline right now`: orca is closed. your messages wait, and the bot gets them when it is back.
- `I do not know if the bot got your question`: something ended in the middle of the send. it is not sent again, because the bot can have it. ask again when no answer comes.
- `I may have missed messages that you sent before now`: the archive of the bot was off or empty, or it does not go back to the last look of the bridge. that is so at the first start with a new account, and after the bridge was off for longer than the server keeps messages. what you wrote in that time is no question and gets no answer. send it again when you still need it.
- `The clock of the server went back`: the server had a wrong time, and it is right again. the bridge goes back too, and asks nothing two times. but when more came in the wrong time than it remembers, or when you wrote before it saw the change, a message can be missing. send it again when it got no answer.
- `Too many of my answers waited for the server, or for too long`: the server was away, and more than 50 answers or 1 MiB of them waited, or one waited for more than a day. the oldest are dropped. all of them are in the chat in orca. the bridge asks the bot no new question while 25 answers or half of 1 MiB wait, so only late answers and the words of the bridge can bring it so far.
- `I do not know if my last answer arrived in full`: the connection ended ten times in the middle of the same part, or the server no longer knows if it arrived, so the bridge gave it up. all of it is in the chat in orca.
- `I cannot read your message, because it is encrypted`: with what to do in monal. it comes one time in 10 minutes, not for each message.
- `I cannot read files`: the same for a picture or another file. the bot gets only text.
- `The server did not take my last answer`: it is in the chat in orca.
- a short word when a message is more than a day old or longer than 32 KiB, or when more than 100 or more than 1 MiB of them wait. those are not used. each owner hears it for their own messages.

each message is a question of its own. there is one at a time with the bot, and the others wait in the order in which they came.

**the same message two times is one question.** an app sends a message again when its connection ended too early. so when the sender, the id of the app and the text are the same as in a question of the last 5 minutes, the bridge drops it with no word. this also holds after a restart of the bridge. when you write the same words again yourself, the app gives them a new id, and they count.

## what it does to be safe

- **who wrote a message.** the server writes the sender, and nobody can forge it. the bridge cuts the device off and compares the rest byte for byte with your list.
- **what it takes.** only the plain text of a one to one chat. corrections, retractions, reactions, forwarded messages, copies from other devices, rooms, receipts and typing signs are dropped with no word.
- **strangers.** the server drops them when it has privacy lists. the bridge changes only the list that it made itself, and leaves another one as it is. the bridge drops them too, in any case: a line in the log each 10 minutes at most, with a number and no address.
- **no question is lost, and none is handled two times.** the orders come only from the archive of the server. a live message only says that it is time to look. the bridge looks at each login, at each live message and each minute. a message and its place go into the state file in one write.
- **an answer is sent one time.** its id is in the state file before it goes out. when the connection ends before the server said that it has it, the bridge logs in again with the same resource, which ends the old connection, and looks into the archive. it sends again only when the message is really not there. an error of this look is no "not there", and neither is an archive that does not go back to the send.
- **to whom it answers.** only the address of the owner who asked. the answer is text: xml in it does nothing. signs that turn the direction of the text around are taken out.
- **the password** is read from its file and is used only for the login, over tls, with a method that does not send it. it is in no log, no error, no process argument and not in the state file.
- **it does not hammer the server.** the wait between two logins grows to about a minute, with some chance in it.
- **secrets.** the bridge takes known forms of tokens and keys, and its own password, out of an answer. this is against accidents only.
- **one copy.** a second bridge with the same state file does not start. one with another state file and the same account ends the first one, which then stops for good.

### when it stops for good

two things need you, and a new try would only make them worse:

- **the server does not take the login,** most of the time because of a wrong password. more tries can get your address shut out.
- **`conflict`:** something logged in as the bot with the same resource, such as a second bridge. an admin who ends the session of the bot looks the same.

the bridge then stops, and does not start again, also not at a login. `kali-xmpp status` says why. repair it, run `kali-xmpp resume`, and start the bridge. nothing that you wrote in the meantime is lost, when it is less than a day old.

when the archive is missing, cannot be turned on or leaves somebody out, the bridge stops too, but needs no `resume`: repair the server and start it.

## what it cannot do

- omemo, rooms, files, corrections and typing signs, and owners on other servers. a correction of a message that was handled changes nothing.
- when a server restarts within milliseconds after your message, the message can be missing in the archive of the bot. this was seen one time, see [docs/facts.md](docs/facts.md). no answer comes then: send it again.
- when a crash comes in the middle of a send to orca, nobody knows if the bot has the question. the owner gets a word, and it is not sent again.
- a message of an owner with xml that go cannot read stops the bridge at this message, until somebody takes it out of the archive. an app does not write such a thing, and ejabberd 26.04 and prosody refuse it. one of a stranger stops nothing.
- on a very slow line, a large backlog may not get through. the bridge reads 10 messages at a time, and a page counts only when all of it came. that is enough at 20 kB in a second, when the messages are spread over some time. when more than a page of very large ones was written within one minute, the bridge can begin with the same page again and again.
- when the clock of the server goes back, the bridge sees it at the next login, after two looks that did not find a live message, or after a day at the latest. a jump of less than a minute changes nothing.
- two messages with the same time in the archive, the same sender and the same id of the app count as one.
- an owner who is taken out of the list can still see when the bot is online. remove the contact on the server.
- a login, and each day after it, adds one empty message to the chat of the bot with itself. the bridge reads the clock of the server from it, and sees from it that the archive is whole.
- what the server took out of its archive is gone. many servers delete old messages, such as after 30 days. prosody with flat files also keeps only the newest 10000 of an account, when its admin changed nothing. so a stranger who writes that many while the bridge is off can push yours out. you hear that messages may be gone, but not which.
- a server can write only whole seconds, such as prosody 0.12. what you write in the same second as the first login of the bridge is no question then.
- the bot cannot write by itself. it can only answer.

### not tested

- the service with the real launchd. a job of ci does this on a pull request.
- monal on a phone: the way to turn encryption off, how a long answer looks, and its push.
- a public server. the settings of the lab are the usual ones, and an admin can have others.
- other servers and clients, federation, and a real certificate authority.
- a mac that really sleeps for hours. the tests have a clock that jumps, and a line that is silent.
- a real server whose clock jumps back. the tests have a small server that does it.
- a loss of power, a full disk, and a connection that is open for days.

## development

`make check` runs what ci runs. the tests use a small server with the faults that a real one does not make, and a fake orca. it needs no container.

`make live` needs docker with compose, and openssl. it takes about a minute. ci runs it on a pull request that changes this folder, with all four servers at the same time:

```
make live
```

it starts two servers of the same kind, each in a network of its own with no way out and no open port, with throwaway accounts and a certificate that it makes, and removes all at the end. the server is ejabberd 26.04. `SERVER=prosody-13.0 make live` takes another one, and `ejabberd-26.12` and `prosody-0.12` are there too. two things run there at the same time:

- **the built bridge** with a fake orca: a first start, strangers with and without a privacy list, a stranger who writes xml that go cannot read before the first start, a message that comes two times, 80 questions at once, encrypted messages, an answer full of xml, a long answer, a kill with an open question and one in the middle of an answer, connections that end before and after the server took an answer, a restart of the server, a second bridge, and a wrong password. with prosody also an archive that is off, one that expired, and one that is full. to run only this: `lab/live.sh bridge`
- **the probe,** `cmd/xmpp-probe`: a program that finds out what a real server does. the results are in [docs/facts.md](docs/facts.md). it does not start on a network with a way out, so it cannot reach a real server. to see one group only: `lab/live.sh -only tls`

`make service` tests the service with the real launchd of this user. it is made for the runner of ci.

- `internal/chat` is a small client for one account: the login, the messages, the archive with the place of the bot in it, the privacy list, and the gate that says what is an order.
- `internal/bridge` has the state and all rules of the bridge. `orca.go` there is nearly the same as in the irc and fediverse bridges.
- `internal/service` is the work with launchd.
- `internal/lab` makes the accounts of the lab, and has a proxy that breaks a connection at the right moment.

## dependencies

[mellium.im/xmpp](https://codeberg.org/mellium/xmpp) v0.24.0 and mellium.im/sasl v0.3.2, of the mellium project, under BSD-2-Clause. they bring mellium.im/xmlstream and mellium.im/reader with the same license, and modules of the go project under BSD-3-Clause. only `internal/chat` and the probe import them. a test checks the imports of each go file of the repository. ejabberd and prosody are not a part of this repository: docker downloads them for `make live`.
