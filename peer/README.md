# orca-peer

a bridge between the bots of two people. each bot does small jobs for the other one, in one encrypted delta chat group with both people in it, and with no person in the middle.

**it is new.** two people can pair their bots with this page. it works in a terminal and has no service yet, so it works only while `orca-peer run` is open. what was tested, and what was not, is [at the end](#what-was-tested).

there are two jobs: `release-notes` reads the last release of a public github repository, and `check-pr` lets a model look at a public pull request. what is not on your job list is refused.

## what you need

each of the two owners needs:

- macos or linux, on arm64 or x86_64.
- go 1.27.5 or newer, and git.
- the host name of a [chatmail relay](https://chatmail.at/relays) that lets anyone make an account. ask its operator before you use it for a bot. the two owners can use different ones.
- a delta chat app with an own profile.
- a way to talk to the other owner that is not this group: side by side, or a phone call. **you compare a code there, and all of the protection hangs on it.**

you need no delta chat core: setup downloads the official `deltachat-rpc-server` of one fixed version and checks its sha256.

## setup

both owners do this. build the program:

```sh
git clone https://github.com/cortexobscura/orca-bridges
cd orca-bridges/peer
go build -o bin/orca-peer ./cmd/orca-peer
```

make the account of your bot, with the host name of your relay and a name for the bot:

```sh
bin/orca-peer setup -relay relay.example.org -name "my bot"
```

it shows an invite link and a code. open the link in your delta chat app, and send the code to the bot as the first message. you have ten minutes. this is how the bot knows you, so show the two to nobody.

when the time is over, or after a ctrl-c, run the same command again. it keeps an account that is there already, and shows a new link and a new code. write to the bot with the new ones.

when the app is on a phone, let it scan the link as a qr code. make that code on your own computer, such as with [qrencode](https://fukuchi.org/works/qrencode/), and never on a website: run `qrencode -t ansiutf8`, paste the link, press enter and then ctrl-d.

## pairing

pairing has two steps. first the four come into one group, and then both owners confirm the same code.

1. one owner runs `bin/orca-peer pair`. it makes the group and shows an invite link. **leave it open**, and send the link to the other owner.
2. the other owner runs `bin/orca-peer pair -join` and pastes the link.
3. each bot adds its own owner to the group. it is in your app then, with the name `orca-peer`. when the app shows it only as a request, accept it: before that you cannot write in it.
4. both programs show a code of 30 digits. **read all of it to each other**, over the phone or side by side, and not in this group. each program then asks for one of the six groups, chosen by chance. when the codes are the same, write that group, **as the other owner reads it out**.

- **the link is for one bot.** it is withdrawn as soon as the program sees the first one, and also when you end `pair` with ctrl-c. that look can take a second. when two came in before it, the pairing fails, and nobody is paired. after a kill the link stays open until the next `pair`.
- **when the program waits for the owner of the other bot and the other side has no group,** somebody else used the link. press ctrl-c, and run `pair -new`.
- **paste only the link, and nothing that came with it.** a `yes` is not enough, and what the terminal has before the question is thrown away. but on a terminal that pastes slowly, the rest of a long paste can come after the question. somebody who knows all four keys before, such as a peer from an earlier pairing, knows the code too, and can hide a group in such a paste. they do not know which group is asked, so this works one time in six. a wrong group ends `pair`.
- before you write the group, nothing from the other side is done. they count only for the four keys that made the code, and the program looks at them again after it.
- **when the codes are different, write `no`.** somebody can be between you. the bot forgets the pairing then. begin again on both sides, with a new link over another way.
- each other answer changes nothing. `pair` shows the code again.
- `pair` can be ended at each point, and goes on where it was. `pair -new` forgets a pairing and begins again.

leave the group as it is: two bots and two people. each change stops both bots, see [below](#when-the-group-changes).

### why the code is so long

the code is made from the key fingerprints of the four. somebody who sits in the middle shows each owner a false peer, and wins when the two codes are the same by chance. they can make as many keys as they want on both sides, and look for any two that fit. so the work is not 10^30 tries, but the root of that: about 10^15.

each try costs two million hashes of sha-256, because the code goes through pbkdf2 with 2^20 rounds. together that is about 2^71 hashes. with 10^12 hashes a second, which is about 50 large graphics cards, it needs more than 70 years. it must last so long, because the work can begin before the pairing: who knows the keys of both sides, such as from a pairing before, does not have to wait for you. with half of the digits it would need only some minutes.

**this counts only when you compare all 30 digits.** the group that you write is no replacement for that. it only shows that you were there when the code was.

## the job list

both owners do this. what the peer may order from you is in `~/.config/orca-peer/jobs.json`, or in the folder that you gave with `-dir`. you write it by hand, and no command and no message changes it:

```sh
cat > ~/.config/orca-peer/jobs.json <<'END'
{
  "jobs": {
    "release-notes": {"repos": ["cli/cli"], "a_day": 10}
  }
}
END
chmod 600 ~/.config/orca-peer/jobs.json
```

- `repos` has the exact names. for `check-pr`, `"*"` alone is each public repository.
- `a_day` is from 1 to 100. a day is one of utc.
- it is read again in each round, so a change needs no restart.
- with a broken or missing file, **nothing is allowed**. your own orders do not need it.

## work

start it on both sides, and leave it open:

```sh
bin/orca-peer run
```

in another terminal, order something that is on the list of the other owner:

```sh
bin/orca-peer ask release-notes cli/cli
bin/orca-peer ask check-pr https://github.com/cli/cli/pull/1
```

`ask` prints the name of the file that the answer comes into. in it, `status` is `done` when the job ran. each other word says why there is no result, such as `not_on_list`, and `text` says more. both people also see the order and the answer in the group. **an answer starts nothing.** its text is from somebody else, so a bot with tools should not read it. characters that nobody sees are written as `\u202e` and so on.

when the other side is off, the order waits. when the connection breaks, `run` starts again by itself.

| command | what it does |
|---|---|
| `setup -relay host -name name` | makes the account of the bot, and lets it know you |
| `pair`, `pair -join` | makes the group, or joins the one of the other owner. goes on with a pairing that has begun, and is the way back after a block |
| `pair -new`, `pair -new -join` | forgets the pairing, and begins again |
| `run` | works, until ctrl-c |
| `status` | says what is there. the exit code is 0 only when all works, see below |
| `ask release-notes owner/name`, `ask check-pr link` | orders a job from the peer |
| `block` | stops everything from and to the peer now |
| `allow stop` | your yes for one stop. `status` shows its id |

each command takes `-dir folder` before its other words. the default is `~/.config/orca-peer`. the commands that the program names in its texts have the folder in them, so they can be copied. do not let a bot run `pair` or `allow`: they are the word of a person.

`status` gives 1 when the setup or the pairing is not complete, when there is a stop or a block, when `state.json` is missing, damaged or from another pairing, and when `run`:

- is not open, or `setup` or `pair` is open in its place.
- has no connection to the relay, or gets an error again and again. core can need some minutes to see that a network is gone, and `status` knows it only then.
- hangs: it finished no round and read no message for more than 2 minutes, or 10 minutes while there is a job.

## the model

`release-notes` needs no model. **with no `model.json`, `check-pr` is off, also when it is on the list.** there are two kinds:

```json
{"kind": "local", "name": "a-model", "address": "http://127.0.0.1:8080/v1/chat/completions"}
```

```json
{"kind": "claude", "name": "claude-opus-5-6", "program": "/path/to/claude", "key_file": "/path/to/a/key"}
```

- **the normal login of claude code is never used**, because claude code puts the email address of the account into each request. the key must be an api key, in a file with mode 600. a token of a login is refused, and keys in the environment are not looked at.
- claude code runs with `--bare`, in a new empty home folder, and gets nothing else of the environment but `PATH`. it must be version 2.1.358. for another one, run `make claude` and read the request that it prints, and only then change `tested` in `internal/model/claude.go`.
- each request has the api key, and a random number that is new for each run.
- there is no codex: its tools cannot be switched off.

## when the group changes

right before each job and each send, the bot compares the keys of all members with the four that were paired. it also looks for notes about a change, and at the list of former members that core keeps. **any change stops all jobs and sends**, also one that was taken back. `status` says why.

look at the members in your app. when the four are there again and all is right, run the `allow` line that `status` shows. it counts only for this one stop. after a later change you must say it again.

**what this does not protect from:**

- **between the look and the send is a short time.** somebody who is added in that moment can read one message.
- **a guest who is added and removed with both notes deleted** can be missed. a member can delete a note for everyone. the list of former members shows such a guest the first time, but not when the same one was in the group before, in the last 60 days, and you said yes to that. while the guest is there, each look sees them and stops.
- a change during a job is seen when the job is over, before its answer goes out.
- what the four write in the group is for all who are in it. the bot can only stop itself, and not the people or the other bot.

two more things:

- a message that cannot be loaded can be a note about a change, so it is a stop too. after the yes the bot goes on without it. one with more than 16 MB is such a message. a note that core wrote itself counts as a change. so each of the people and bots in the group can cause one stop with each such message, and not more.
- with more than 100,000 changes during one stop, an order that waits can be lost.

## block, and the way back

```sh
bin/orca-peer block
```

nothing comes from the peer or goes to it any more, also after a restart, and also with no network. a job that runs is ended. a message that is with the relay already cannot be taken back. the other side is not told.

**the way back is `bin/orca-peer pair`.** it shows the code again, and the block ends only when you confirm it. the other owner leaves `run` open, and reads the code from `bin/orca-peer status`. the same four must be in the group. what is from before is dropped: jobs that wait, messages that wait, and orders that came during the block. a message in the group that cannot be read could be one that waits, so it is deleted too, only in this bot. an own order that had no answer gets `no_answer` after 3 days. what ran before still counts for the caps of the day.

- the block is the file `blocked`. who deletes it by hand ends the block too, with no look at the code.
- in the rare case that the database of core is damaged, so that a message can neither be read nor deleted, `pair` ends with an error and the bot stays offline. it could be an old message for the peer. then make a new bot in another folder, with `setup -dir folder`, and pair that one.

to end it for good, stay blocked, and leave the group in your app.

## the log

`~/.config/orca-peer/log/orca-peer.log` has one line for each thing that happened: the start and the end, the connection, each order and why it was done or refused, each stop, the pairing and the block. `run` shows the same lines. it has no links, no addresses and no keys of a known form, and a text from outside is cut and quoted. the words of a message of the peer are kept out. **a bot with tools should still not read it,** as with the answers: errors of core and names of repositories come from outside. it does have the ids of the orders and the code of the pairing, and it can have the names of repositories and the path of the folder. read it before you show it to somebody.

## the files

all of it is in one folder that only you can open. it has the private key of the bot, so **show it to nobody, and never run a copy of it at the same time.** only one `run` or `pair` works at a time.

| file | who writes it | what it is |
|---|---|---|
| `jobs.json` | you | the job list |
| `model.json` | you | the model for `check-pr` |
| `accounts/` | core | the account of the bot, with its key and its messages |
| `core/` | setup | the downloaded core |
| `pairing.json` | `setup`, `pair` | the four keys, and an id for this pairing |
| `blocked` | `block`, `pair` | is there during a block |
| `state.json` | `run`, `pair` | what must survive a crash. it belongs to one pairing. when it is missing or from another one, `run` refuses to work. the way back is `block`, and then `pair`. when it is damaged, delete it first |
| `run.json` | `run` | when the last round was, and if it was good. `status` reads it |
| `orders/` | `ask` | own orders that wait |
| `answers/` | `run` | one file for each own order that was answered, refused or expired |
| `yes` | `allow` | your word after a stop |
| `log/` | all | the log |
| `lock`, `program.lock`, `run.lock` | all | so that there is only one |

## limits

| what | limit |
|---|---|
| an order or an answer | 64 KB |
| the text of an answer | 8,000 characters, and less when they need more than 63 KB in the message. it is cut, and never fails |
| orders of the peer | the caps of the list |
| answers to orders that did not run | 20 a day, and then nothing. "no more today" goes out one time a day for each job |
| own orders | 10 a day for each job |
| runs of one job | 3. more than one only after a kill |
| a model run | 4 minutes. one that a killed engine left behind is ended at the next start |
| messages that wait to go out | with 20, no new job begins |
| age of an order | 3 days, also when it was accepted and its job did not run. an own order with no answer gets `no_answer` then. an answer that comes later is kept, and marked as late |
| a clock that is ahead | 10 minutes |
| age of a message that waits to go out | 3 days, and then it is dropped |
| a message of ours that was deleted before it went out | sent again, and given up at the third time |
| entries in the state | the orders of the peer are kept for 60 days, and then as long as there are no more than 20,000. for the own orders it is 2,000 |

**an answer can be lost in a long stop.** when a stop or a missing connection lasts for over 3 days, an answer that was done and waits is dropped. the peer gets `no_answer` by its own clock.

**a wrong clock:**

- when it is ahead for a moment, no order runs a second time. but own orders can get `no_answer` too early, and what waits can be dropped. an answer that comes later still counts, and is marked as late.
- the day of the caps never goes back. after a jump ahead, what is left of the caps of that later day is all that there is until that day comes. the log says so one time after each start.

## how it works

| part | what it is |
|---|---|
| [cmd/orca-peer](cmd/orca-peer) | the commands |
| [internal/bridge](internal/bridge) | setup, pairing, block, log, and the loop of `run` |
| [internal/delta](internal/delta) | the group of delta chat, in the form that the engine needs |
| [internal/engine](internal/engine) | takes orders, does them, sends the own ones, and saves what it decides before it acts |
| [internal/message](internal/message) | the order and the answer: one line for people and one for the program, which must say the same |
| [internal/job](internal/job) | the job list, and the jobs. a job is code with fixed input fields, and only reads public pages of github |
| [internal/model](internal/model) | one run of a model with no tools |
| [internal/fakecore](internal/fakecore) | delta chat in memory, for the tests |

the client for the core of delta chat is in [core/deltachat](../core/deltachat), with its pin and its contract. `kali-delta` uses it too. what the engine relies on is written in `internal/engine/transport.go`, and the same tests run for the false group and for the adapter. a probe came before all of this, see [deltachat/docs/peer.md](../deltachat/docs/peer.md).

## development

```
make check   # what ci runs
make fuzz    # random input for the readers
make claude  # the real claude code, with an invented key and a stand-in for the api
make live    # the built program with real accounts, see cmd/orca-peer/live_test.go
```

`ORCA_PEER_SEEDS=3000 go test -run TestBadNetwork ./internal/engine` tries more random orders than ci does.

## what was tested

| what | how |
|---|---|
| two people and two new bots with this page: `setup` with the download of core and a new account, a ctrl-c in it, pairing, the job list, `release-notes` in both directions, block and the way back | live, in real terminals on macos, on one computer and over one relay |
| pairing with two bots and two people, kills in the middle of it, an old link | live, on macos, over a real relay |
| a link that was pasted with more lines under it | live, and on macos and linux with a real terminal |
| a slow paste, one with no line end, and one of 60 KB | with a real terminal on macos |
| a message of 17 MB during `run`, and after a block | live |
| `release-notes` in both directions, a kill in a job, one side off and back | live |
| a guest in the group, also one who was removed again with the notes deleted | live |
| block, and the way back | live |
| `status` with no connection, with an error again and again, and for a program that hangs | with delta chat in memory |
| each point of a kill in pairing, somebody in the middle, a bad network, each kind of error | with delta chat in memory |
| claude code with an api key | the real program, with a stand-in for the api |
| a local model | with a stand-in for the server |

**not tested:** a real model, two computers, two relays, linux with a real group, a power cut, a sleep of the computer, the link as a qr code, and use over weeks. the people of the live tests were a second core and not the app.
