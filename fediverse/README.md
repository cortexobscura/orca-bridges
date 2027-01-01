# kali-fedi

a go bridge between the fediverse and an orca bot, for direct posts. it uses the mastodon api.

an owner writes a direct post to the bot, from the same server or from another one, and the bot answers with a direct post. only posts from accounts of your own list reach the bot. everybody else gets no answer.

status: **in real use since 2026-12-31, not stable yet.** it runs as the launchd service of [start at login](#start-at-login) since 2027-01-01.

- **seen to work live:** with four server programs: gotosocial, mastodon, pleroma, and a second mastodon-compatible server.
- **seen to work in a lab:** the built program with a fake orca bot, against two real gotosocial 0.22.6 servers that federate with each other in a closed network. see [development](#development) for what that run does.
- **not tested:** long use, and all of [this list](#not-tested).

what the servers really do is in [docs/facts.md](docs/facts.md), and the probe that found it out is in this folder too.

## what to know before you start it

- **the bot acts as you on this machine.** an owner can order all work with a post, also a push, a merge and a deploy, with no confirmation in orca. only deletes, credentials and changes of access need one. the bridge tells the bot this rule and to share no secrets. that is a request to the model, not a control: the permission settings of the bot are the control.
- **direct posts are not encrypted.** the admins of the bot's server and of the owner's server can read all of them, and so can each person who can read the files of these servers. both servers keep them.
- **who runs one of these servers can write as you.** the bridge believes the bot's server when it says who wrote a post, and that server believes yours. so use only servers that you trust as much as yourself, best your own.
- **who has the password or a token of your account is you.** the bridge cannot see the difference.
- **with more than one account in `owner_accounts`, all of them are owners in full.** they share one chat with the bot. an answer goes only to the one who asked, but the bot knows all of it. put in only accounts of one person, or of people who trust each other fully.
- **a post that names more people goes to them too.** when you write `@kali @carol ...`, carol gets your post. the answer goes to you alone.
- **nobody may clear the notifications of the bot,** also not you when you sign in as the bot. the bridge finds your posts there, and what is cleared is lost.
- questions and answers stay in orca's own history too.

## setup

you need go 1.27.5, a running orca on this computer with a bot and with a folder as a workspace, and an account for the bot on a server with the mastodon api. the bridge was made for gotosocial, which takes posts in markdown. for other servers see [what it cannot do](#what-it-cannot-do).

### the account of the bot

make an account of its own for the bot, with a long random password that you use nowhere else. do not use your own one. mark it as a bot, and turn off what shows it to others, if your server has such settings.

the bridge needs a token of this account with four scopes, and no more:

```
read:accounts read:notifications read:statuses write:statuses
```

on gotosocial, sign in to the settings page as the bot, make an application with these scopes and with the redirect that the page offers, and ask it for a token. other servers have a page for this too, often under "development".

### the bridge

1. build it at a path that stays:

   ```
   git clone https://github.com/cortexobscura/orca-bridges
   cd orca-bridges/fediverse
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-fedi ./cmd/kali-fedi
   ```

2. put the token in a file that only you can read. paste it after the last command, and end with enter and ctrl-d, so that it is not in the history of your shell:

   ```
   mkdir -p ~/.config/kali-fedi && chmod 700 ~/.config/kali-fedi
   (umask 077 && cat > ~/.config/kali-fedi/token)
   ```

3. copy [config.example.json](config.example.json) to `~/.config/kali-fedi/config.json` and fill it in:

   | field | value |
   |---|---|
   | `server` | the address of the bot's server: `https://` and its name, and nothing after it. when the addresses have another domain than the server, this is the one of the server |
   | `certificate_file` | optional: a pem file with the only certificates that the bridge trusts, in place of those of the system. it is for a server with a private certificate |
   | `account` | the full address of the bot, such as `kali@example.org`. the token must belong to it |
   | `token_file` | from step 2. the mode must be 0600 or less |
   | `owner_accounts` | 1 to 5 full addresses, such as `you@example.org`, with no `@` in front. they can be on more than one server. each one can order all work, see [above](#what-to-know-before-you-start-it) |
   | `bot_id` | the bot's id, without `bot:`. `orca bot list` prints it |
   | `chat_id` | `new`: the bridge starts its own chat and remembers it. or the id of an open chat, but not the home chat |
   | `mailbox_workspace` | a folder that orca has as a workspace. the bridge opens a terminal there for the answers of the bot. keep it open and type nothing in it |
   | `state_file` | where the bridge keeps its state |
   | `orca_bin` | optional: the path of the orca cli |

   all paths are absolute.

4. check it. this calls neither orca nor the server:

   ```
   ~/.local/bin/kali-fedi -config ~/.config/kali-fedi/config.json -check-config
   ```

5. start it, and stop it with ctrl-c. `-v` logs more, with no text of posts:

   ```
   ~/.local/bin/kali-fedi -config ~/.config/kali-fedi/config.json -v
   ```

   the log must say `bridge started`. posts from before this first start are no questions. neither are posts of a new owner from before the start that first had them in the list.

## start at login

this uses launchd, so it works only on macos.

| command | what it does |
|---|---|
| `kali-fedi install` | starts the bridge now and at each login |
| `kali-fedi status` | says what runs, if the server answers, what is not good and what waits, and shows the last log lines. the exit code is 1 when no bridge runs |
| `kali-fedi stop` | stops the bridge until the next login |
| `kali-fedi start` | starts it again |
| `kali-fedi resume` | lets the bridge start again after [a wrong answer](#when-an-answer-goes-out-wrong) stopped it. it starts nothing by itself |
| `kali-fedi uninstall` | ends the automatic start. the configuration, the token, the state and the log stay |
| `kali-fedi plist` | prints the launchd file and changes nothing |

the log is `~/Library/Logs/kali-fedi/kali-fedi.log`. it has no text of posts, no token and no name of a stranger. it can have the addresses of your own list.

**an older version:** it cannot read a state file with `noted`. the bridge writes this field when the owner got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of the file `state_file`. nothing is lost: the reply still comes.

## what the owner sees

- the answer, as a direct post under your own one. it shows plain text, line breaks and links. a long one comes in parts with numbers, such as `(2/3)`, because parts can arrive in another order. it is cut after 64 KiB or 20 parts.
- `No answer yet`: the bot needs longer than 10 minutes. the answer still comes within a day.
- a text, and later the answer: the bot can end its turn with a text that is only in its chat, such as "i started", and work on. the owner gets this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- `The bot is offline right now`: orca is closed. your posts wait, and the bot gets them when it is back.
- `I do not know if the bot got your question`: something ended in the middle of the send. it is not sent again, because the bot can have it. ask again when no answer comes.
- `I do not know if my last answer arrived in full`: the connection ended in the middle of a post, and the server could not say later if it has it. it is not sent again. all of it is in the chat in orca.
- `I cannot read files`: your post had a picture or another file. the bot gets only the text.
- a short word when a post is more than a day old, is too long, or when more than 100 or more than 1 MiB of them wait. those are not used.

each post is a question of its own. there is one at a time with the bot, and the others wait in the order in which they came. the bridge looks for new posts each 5 seconds.

## what it does to be safe

- **who wrote a post.** at each start the bridge asks the server for each address of your list, takes only the exact one, and keeps the id of the account. from then on only the id counts, and never a name. when one address is not found, nothing starts, also not for the others. when an address belongs to another account than before, the bridge stops and says so.
- **an owner who moved.** the new account is no owner until it is in the list. `status` says that the old one has moved.
- **what it takes.** only a notification that is a mention, with a post that is direct, from the id of an owner. all else makes one line in the log with a number, and with no name and no text.
- **to whom it answers.** each post is direct, and the address of the owner who asked is the only name in it. each `@` of the bot's own text is escaped, so a name, a link or html in it is only text.
- **what the server made of it.** the bridge compares the visibility and the readers of each post with what it asked for, see [below](#when-an-answer-goes-out-wrong).
- **no question is lost, and none is handled two times.** the bridge reads down from the newest notification to its place, also through empty pages. a post and its place go into the state file in one write. the place moves only over what was done a minute before, because notifications can appear in another order than their ids.
- **an answer counts as sent** when the server gave it back. when the connection ends before that, the bridge looks under your post for 2 seconds, and sends it again only when it is not there. an error of this look is no "not there".
- **the token** is read from its file and goes only to the server of the configuration. it is in no log, no error, no process argument and not in the state file. the bridge follows no redirect. when the server refuses something with 401, 403 or 404, the bridge asks for its own account, and stops with a clear message when that is refused too.
- **the limit of the server.** after error 429, or when the server says that no request is left, the bridge waits as long as the server says, 15 minutes at most.
- **secrets.** the bridge takes known forms of tokens and keys, and its own token, out of an answer. this is against accidents only.
- **one copy.** a second bridge with the same state file does not start. do not run two with the same account.

### when an answer goes out wrong

when the server says that an answer is not direct, or that somebody else than the owner gets it, the bridge deletes it, writes `AN ANSWER WENT OUT WRONG` into the log, and stops. it does not start again after that, also not at a login, and `kali-fedi status` says why. a delete cannot take back what somebody has read.

look at the account of the bot and at the settings of its server first. then run `kali-fedi resume` and start the bridge. the owner then gets a short word that the answer was taken back. it is not sent again.

## what it cannot do

- **a server that does not read markdown.** when the server says so, the bridge does not start. when it says nothing about it, the bridge starts with a warning, and writes a sign with no width after each `@`. nobody is named then either, but an answer can show backslashes, and the sign stays in the text when you copy it.
- public posts, posts for followers, files, polls, edits and streaming. an edit of a post that was handled changes nothing, and a delete does not stop its question.
- when you delete your post before the answer comes, the answer has no place to go. the server refuses it, and it is only in the chat in orca.
- after a crash at the wrong moment, or when the server needs longer than 2 seconds for a post whose connection ended, an answer can come two times.
- when a proxy in front of the server answers with 404 while the server is away, that looks like a token that ended, and the bridge stops. start it again.
- the bridge cannot see that somebody else got your address after your account was deleted, when the server gives them the same id.
- the bot cannot write by itself. it can only answer.

### not tested

- other server programs than the four [seen to work live](#kali-fedi), and addresses with letters outside of a to z.
- a server that is away for a long time, a restart of a server, and a loss of power.
- a real wrong answer: gotosocial made none in the lab. the tests make one with a small server.
- how apps show a long answer and escaped text.
- polling over hours. it is about 60 requests in 5 minutes, of the 300 that gotosocial allows for one address.

## development

`make check` runs what ci runs. the tests use a small server with the faults that a real one does not make, and a fake orca. it needs no server.

`make live` needs docker with compose, and openssl. it takes about two minutes, and is not in ci:

```
make live
```

it starts two gotosocial servers that federate with each other, with throwaway accounts and a certificate that it makes, and removes all at the end. the network has no way out and no open port. two things run there, one after the other:

- **the built bridge** with a fake orca, and with an owner on each server: strangers and posts that are not direct, an answer full of names, a long answer, a kill with an open question, a connection that ends after the server took a post, and a token that is revoked. to run only this: `lab/live.sh bridge`
- **the probe,** `cmd/fedi-probe`: a program that finds out what real servers do. the results are in [docs/facts.md](docs/facts.md). it takes only servers with a name in `.test` and a private address, and does not start on a network with a way out. to see one group only: `lab/live.sh -only names`

the results that can differ between servers are in `lab/config.json`, under `expect`. to run the probe against another server that has the mastodon api, write a config with its results.

- `internal/masto` is a small client of the mastodon api, with the place of the bot in its notifications, the gate and the check of an answer.
- `internal/text` makes text out of html, and writes an answer so that it names nobody.
- `internal/bridge` has the state and all rules of the bridge. `orca.go` there is nearly the same as in the irc bridge.
- `internal/service` is the work with launchd, and `internal/lab` signs the accounts of the lab in.

## dependencies

`golang.org/x/net/html`, of the go project, under BSD-3-Clause. only `internal/text` and `internal/lab` import it, and a test checks the imports of each go file of the repository. gotosocial is not a part of this repository: docker downloads it for `make live`.
