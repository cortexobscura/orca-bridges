# matrix

a bridge between one person on matrix and an orca bot, in encrypted rooms. you write to the bot, it gets your message in orca, and its answer comes back as a reply. **it is new:** it is in its first week of real use, which runs until 2027-01-04. on 2026-12-28 the service ran on macos with a real bot, one owner used it in sable v2, and real questions got their answers through it. part of [the list by hand](docs/interop.md#results) is done. the rest was tested with made up accounts and a fake orca. it works in a terminal and as a service that starts at login. [the first real question](docs/first-question.md) is a list of all steps, and says which ones change the account of the bot.

## what you need

- macos or linux, on arm64 or x86_64.
- go 1.27.5 or newer, and git.
- your own homeserver. it was tested with tuwunel 2.1.1, which is the oldest version that this bridge supports. one setting of it makes the bridge faster, see [a faster homeserver](#a-faster-homeserver).
- an account for the bot on it, with a password. the bridge makes no account, and it cannot use your own one.
- [orca](https://github.com/stablyai/orca) on the same computer, with a bot, and a workspace where the bridge can open a terminal. the bridge gets its mail there.
- a client that can show the source of a message with the key of its sender. it was tested by hand with sable v2, see [docs/hand-test.md](docs/hand-test.md). the client must itself be verified.

## setup

build the program:

```sh
git clone https://github.com/cortexobscura/orca-bridges
cd orca-bridges/matrix
go build -o bin/kali-matrix ./cmd/kali-matrix
```

make the data folder and its `config.json`. only you may read them, or the program stops:

```sh
mkdir -p ~/.config
mkdir -m 700 ~/.config/kali-matrix
(umask 077; cat > ~/.config/kali-matrix/config.json) <<'END'
{
  "homeserver": "https://matrix.example.org",
  "bot": "@bot:example.org",
  "owner": "@owner:example.org",
  "bot_id": "00000000-0000-4000-8000-000000000000",
  "mailbox_workspace": "/path/to/a/workspace"
}
END
```

| field | what it is |
| --- | --- |
| `homeserver` | the address of the homeserver, with `https://`. it can have another name than the matrix ids. only `127.0.0.1` may have `http://` |
| `bot` | the whole matrix id of the bot |
| `owner` | your whole matrix id |
| `bot_id`, `mailbox_workspace` | the bot in orca, and where its mailbox terminal opens. as [in kali-delta](../deltachat/README.md#setup) |
| `chat_id`, `mailbox_terminal`, `orca_bin` | optional, and the same as in kali-delta |

`setup` and `pair` work without the settings for orca, and `run` needs them

log the bot in:

```sh
bin/kali-matrix setup
```

- it asks for the password of the bot account, and shows nothing while you type. the password is not saved. for a script, `-password-file` reads it from a file with mode 600.
- it makes one new device and the keys of the bot, and prints the **master key** of the bot. this key is not secret.
- when it stops halfway, run it again. when all is there, it changes nothing and asks for nothing.
- **an account that has cross-signing keys already gets new ones**, and its other clients are no longer verified. best is an account that nothing else uses.
- when you kill it hard (`kill -9`) at the password, the terminal goes on hiding what you type. type `stty sane` and enter. `pair` and `run` change nothing in the terminal.
- when it says that the account has more devices, log out those that you do not know in a client. an account from a registration in a client has one.

## pair

a matrix id proves nothing alone, because the homeserver writes it. so you give the bot your master key by hand. run this in a terminal:

```sh
bin/kali-matrix pair
```

1. it prints the master key of the bot, and waits for 10 minutes at most.
2. in your client, open a **new** direct, encrypted chat with the bot, with nobody else in it. the bot joins.
3. write something, and open the source of your message. in `sender_identity`, look that `verified` is true, copy the value of `master_key`, and paste it into the terminal.
4. the program shows a **word**. write it into the room, from the same client. it marks the place in the encryption where the pairing begins: what you wrote before it never goes to the bot, also when the homeserver brings it later as new.
5. the program says "paired", and the bot writes into the room. **open the source of that message too: its `sender_identity.master_key` must be the key in the terminal.** if it is another one, somebody stands between you and the bot. do not use this pairing.

until the program says "paired", write nothing but a test text and the word. a text that comes right after the word is dropped, and the program says so. a homeserver that holds back both a text and its key from this time could still bring them later, and the bot could not tell.

another device of yours that already wrote in this chat before the word is not heard in it: the bot tells you so. write from the device that sent the word, or pair again in a new chat.

the bot refuses an invite of anybody else. it leaves a room that is not encrypted or that has a third member, and waits for another chat. it also leaves the room when the key was wrong, when the time is over and after ctrl-c. after a kill, the next `setup` or `pair` does it, also for invites that were still open.

you can pair again at any time, always with a new chat. the old pairing stays until the new one is complete, and when you stop before that, nothing of the old chat is lost. after it the bot leaves the old room. messages of the old chat that waited for the bot are dropped, and the program says how many.

a pairing that was made before there was a word does not count any more: `status` says so. pair again.

the program then shows your master key of the last pairing, and asks if you have reset your identity or lost a device since then. **type `no` only when neither has happened.** the bot then takes this key again. in any other case, copy your key from your client and paste it. the homeserver cannot answer this for you: it, or somebody who has your password and a stolen device, can show your old key again. when you typed `no` and the program says that the homeserver shows another key, stop there, unless you did reset your identity.

at the end the program prints the master key that it took as yours.

## run

```sh
bin/kali-matrix run
```

it works until ctrl-c, and writes its log to the terminal. the log has no text, no matrix id, no room and no key. to run it without a terminal, see [start at login](#start-at-login).

- **you write a text.** the bot reacts with 👀 when it has it safe on the disk. after 6 seconds with nothing new from you, all that waits goes to the bot as one question.
- **you edit or delete a message** before the bot has it: the bridge leaves it out, with what you wrote within seconds of it, and tells you. after that it changes nothing.
- **the answer** is a reply to your last message, as plain text. a long one comes in up to 5 parts, and says when something is cut. an answer that is one emoji comes as a text, because the homeserver can read a reaction.
- **no answer after 10 minutes:** the bridge says so, and the next question can go. an answer that comes within a day still reaches you.
- **a text, and later the answer.** the bot can end its turn with a text that is only in its chat, such as "i started", and work on. you get this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- **secrets** that have a known form are taken out of an answer, and `[removed]` is in their place. so are the token and the store key of the bot. this is against accidents, and not against a bot that wants to tell one.
- **what the bridge itself says** starts with `[bridge]` and is a notice (`m.notice`). an answer of the bot is never one.
- **orca is off:** you are told one time, and your messages wait for up to a day.
- **somebody else is in the room**, or was invited: nothing goes in or out, and the bridge also says nothing about it in the room. `status` shows it. when they are gone, the answers that waited come, and you are told to send again what you wrote meanwhile.

- **you upgrade the room:** the bridge does not follow, because the homeserver could have made that up. it tells you one time, and still works in the old room, but only if both you and the bot can write there. an upgrade can take that right from the bot. then the bot can still get your question, but you get no 👀, no answer and no word: only the log and `status` say why. run `pair`, and invite the bot into the newer room.
- **the room is lost**, because you left it or the bot was put out: what waits for you stays for a day, and `status` says why. run `pair`, and open a new chat.
- **you write from a device that you have not verified:** the bot does not get it, and you are told one time for each device. after a reset of your identity, nothing goes in or out until you pair again. the bridge says nothing about that in the room, because the new identity could be of somebody else.

a reply to a message brings only its own text to the bot, and not what it answers. a client that writes the old text as a quote (`> ...`) into the new one sends the quote too, with the matrix id in it. files, pictures and reactions do not reach the bot.

### a faster homeserver

before a question goes to the bot, and before a part of an answer goes to you, the bridge asks the homeserver what is new, with a wait of 0. so it hears of an edit, a delete or a device that was logged out in time. tuwunel does not answer at once when nothing is new: it raises each shorter wait to its `timeout_min`, and the default is 5000 milliseconds. so in a quiet room each of these requests takes 5 seconds. a part of an answer comes 5 seconds later, and a question can wait for more than one of them.

the setting is in the configuration file of tuwunel:

```toml
[global.client.sync]
timeout_min = 0
```

as a variable of the environment it is `TUWUNEL_CLIENT__SYNC__TIMEOUT_MIN=0`. when your file has the older name `client_sync_timeout_min`, change the value there and do not add the new name: tuwunel refuses two names for one setting.

**the tradeoff:** it counts for the whole server, and for each client that uses the older `/sync`, as this bridge does. sliding sync does not use it. the 5 seconds protect the server from a client that asks again and again with no wait. with 0, such a client gets each answer at once and can ask much more often. on a server for you alone, 0 is right. on a server with other users, a small value such as 500 is an option: each of these requests then takes half a second.

the bridge works with each value. when such a request takes about 5 seconds, the log has one warning in each run.

### when it is not sure

the bridge can end at any moment, also in the middle of a send.

| what | how often | why |
| --- | --- | --- |
| a question reaches the bot | **at most** one time | orca has no name for a question that would let the bridge ask if it is there. when it cannot know, it does not send again, and tells you. then an answer to this question does not reach you: it is in the chat of the bot in orca |
| a part of an answer reaches you | one time, as long as the homeserver remembers the name of a send. after that **at least** one time | the bridge saves the name first and uses it for each try. tuwunel knew it also after a restart. how long it does is not known |
| an answer goes from orca to the disk | one time | the question stays open until all parts of its answer are saved, in the same write. after a hard kill it can come up to a minute later, because an old call to orca can have taken it |

### what it cannot promise

- **a message that the homeserver holds back.** nobody sees that it is missing. your sign is that there is no 👀.
- **who talks to whom and when.** the homeserver sees that, and also 👀 and which message an answer belongs to. it sees no text.
- **your unlocked phone.** who has a verified device of yours is you, for the bot. after a loss, change your password first, then log the device out, and look that `status` still counts the right number of devices.
- **a careful bot.** the bot is told to ask you in orca before it deletes something or changes access. the bridge cannot enforce that.
- **an answer after a question that nobody knows about.** see the table above.

### what is not tested

with a real client, a real bot and a real orca: a device that you have not verified, and a new login to the computer, which are steps 9 and 12 of [the list by hand](docs/interop.md). also federation, a loss of power, weeks of work without a stop, and two computers with the same folder. more is in [docs/facts.md](docs/facts.md#not-tested).

## status

```sh
bin/kali-matrix status
```

it says what is there, if a bridge runs and who started it, and if the [service](#start-at-login) is there and on. then it shows the last lines of the log of the service. it checks that `crypto.db` is whole and has the keys of this login, and asks the homeserver if it still takes the login, if your key is the same, if you have a signed device and who is in the room. it changes nothing, and works while another kali-matrix runs. it shows no secret, no matrix id and no text.

it also says what waits, since when a question is open, and since when orca or the homeserver cannot be reached.

| line | what it tells you |
| --- | --- |
| `now` | a `setup` or a `pair` that works in this folder at the moment |
| `login`, `keys`, `bot key` | the login of the bot and its keys. each of these can ask for `setup` |
| `owner`, `owner key` | the pairing, and if the homeserver still shows your key. **CHANGED** means that you or somebody else made a new identity |
| `room` | if the room is encrypted and has you and the bot alone |
| `waiting`, `question`, `late` | what is on its way in both directions |
| `reply` | the bot gave you a text from its chat, and a reply can still come. nothing waits for it |
| `bot`, `answers`, `network`, `silence` | something is away or in the way now. with none of these lines, all is well |
| `bridge` | if a bridge runs, as which process, and if the service started it |
| `service` | if the service is installed, and if it is on |
| `log` | the log of the service, or why it cannot be written |

the exit code is 0 when the setup, the pairing and the settings for orca are complete and right **and a bridge runs**, as in the other bridges. it is 1 when something is missing or wrong, when the homeserver gives no answer, or when no bridge runs.

**the log** has one line for each step of a message. `message` is the id of the event, and `question` the id in orca:

| line | what it means |
| --- | --- |
| `message taken` | it is safe on the disk. 👀 follows |
| `question sent` | the bot has it |
| `answer`, then `sent` for each part | the answer is there, and the homeserver has it |
| `event ignored`, `message refused` | it was not from you, not encrypted, or from a device that you have not verified. `reason` says which |
| `a message waits for its key` | your client did not send the key yet |
| `the homeserver waits before it says that there is nothing new` | comes one time in each run. each question and each answer takes seconds longer than it must, see [a faster homeserver](#a-faster-homeserver) |
| `no good sync`, `the bot cannot be reached` | the homeserver or orca is away. the bridge tries again by itself |
| a line with `level=ERROR` | something was lost or needs you |

when it says that there were too many messages that nobody could read, somebody made them up: your homeserver, or a person with your password. change the password, look at your devices, and pair again.

## start at login

the service runs as you, with launchd on macos and with systemd on linux. it starts when you log in, and again 30 seconds after a crash.

1. do the [setup](#setup) and [pair](#pair), and see one answer of your bot with [run](#run).
2. **stop the bridge in the terminal with ctrl-c.** `install` refuses while it runs.
3. build the program at a path that stays, because the service keeps this path:

   ```sh
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-matrix ./cmd/kali-matrix
   ```

4. install the service and look at it:

   ```sh
   ~/.local/bin/kali-matrix install
   ~/.local/bin/kali-matrix status
   ```

   macos says that a new item can run in the background. leave it on in system settings, general, login items.

| command | what it does |
| --- | --- |
| `install` | writes the service file and starts the bridge, now and at each login |
| `stop` | stops the bridge, also one in a terminal. the service starts again at the next login |
| `start` | starts the service again after a stop |
| `restart` | stops the service and starts it again. when it could not start, for example after a wrong edit of `config.json`, it says so and the running bridge goes on |
| `uninstall` | ends the service. the data folder and the log stay |
| `plist` | prints the file for launchd or systemd and changes nothing |

- **a stop or a restart in the middle of a question loses nothing.** a stop waits for a question that is on its way to orca, for a minute at most. an answer that comes while no bridge runs is there after the start, and what you write in that time too.
- **with no homeserver at login,** the bridge stays on and tries again, at least once a minute.
- **after a change in `config.json`:** `restart`.
- **when something needs you**, the service stays off or tries again, see [below](#what-the-service-does-after-an-error).
- `setup` and `pair` need the folder for themselves. `stop` first, and `start` after them.
- **the log** is `~/Library/Logs/kali-matrix/kali-matrix.log`, on linux `~/.local/state/kali-matrix/kali-matrix.log`. at 1 mib it moves to `.log.1`, and three old files stay. the report of a program crash goes to `.log.crash`.
- **linux:** the path of the program must have no quote (`"` or `'`) and no backslash, because systemd refuses it. `install` says so, and an installed service goes on. set `orca_bin` in `config.json`, because the service can have another `PATH` than your terminal. the service ends when you log out. without systemd, let the service manager of the host start `kali-matrix run`.
- each data folder has a service of its own. for another folder, use `-dir` on each command. its log has a number in the name.

### what the service does after an error

`status` shows the last reason.

| what is wrong | what the service does |
| --- | --- |
| an error in `config.json`: no valid json, a wrong or missing setting such as `bot_id`, no `orca_bin` when orca is not found by itself, another `owner`, `bot` or `homeserver` than before | tries again each 30 seconds, and asks no homeserver until it is right. the repair is enough. for a new owner, `pair`. for another bot, use a new folder |
| a wrong mode of the folder or of a file in it | the same |
| `state.json`, `login.json` or `crypto.db` cannot be read or written at the moment: the disk is full or has an error, too many files are open, another program has the file | the same |
| another kali-matrix works in the folder | the same, until that one ends |
| the homeserver or orca is off | stays on, and tries again by itself |
| the homeserver refuses the login | stays on, and tries again after 30 seconds and after 270 more, because one refusal is no proof. a good answer begins the count again. after the third refusal in a row, **it stays off:** `setup`, then `start` |
| the setup is not complete, or `login.json` or `crypto.db` is not there or is the one of another device | **stays off:** `setup`, and `pair` when it says so, then `start` |
| no pairing, or one that does not fit the keys of the bot | **stays off:** `pair`, then `start` |
| `state.json`, `login.json` or `crypto.db` is damaged | **stays off:** see [when something is lost](#when-something-is-lost), then `start` |
| a copy of the folder runs on this computer | **stays off:** end the copy and delete the old one of the two, then `start` |

when it stays off, it also comes back at the next login, and ends again if nothing was repaired.

when you start a bridge in a terminal and the service comes on later, the service waits and takes over within 30 seconds after yours ends.

## a new version, and the way back

these commands need `~/.local/bin` in your `PATH`. if it is not there, run `export PATH="$HOME/.local/bin:$PATH"` in this terminal first.

1. `kali-matrix stop`.
2. get the new version, and build it to the same path.
3. `kali-matrix start`, and then `status`. the login and the pairing stay.

**the way back** is the same with the old version, on the present folder. **do not put an old copy of the folder in its place**, see [below](#when-something-is-lost). two things can be in the way:

- a version from before the service does not know the command that the service calls. do `uninstall` before you go back to one, and use `run`.
- an older version cannot read a state file with `noted`. the bridge writes this field when you got a text from the chat of the bot and a reply can still come, for a day at most. the older version then stops with an error and changes nothing. to go back at such a time, stop the bridge and remove `noted` from each entry in `late` of `state.json`. nothing is lost: the reply still comes.
- a new version can change `crypto.db` or `state.json` in a way that an old one cannot read. then the old one stops with an error about that file and changes nothing. go forward again, or begin anew with the old one: delete `login.json`, `state.json` and `crypto.db` with its `-wal` and `-shm`, then `setup` and `pair`. what waited is lost, and the bot has a new master key. log its old device out in a client.

## move to another computer

these commands need `~/.local/bin` in your `PATH`. if it is not there, run `export PATH="$HOME/.local/bin:$PATH"` first, on each of the two computers.

**two computers with one folder break the encryption, and nothing stops them.** so the old one ends first.

1. on the new computer, install orca with your bot, and build kali-matrix of the same version or a newer one.
2. on the old one, wait until `kali-matrix status` has no line `waiting`, `question` or `late`. a line `reply` is no reason to wait, but a reply that comes after the move is only in the chat in orca.
3. on the old one: `kali-matrix uninstall`. `status` must say that no bridge runs. then rename the folder, so that it cannot start by mistake:

   ```sh
   mv ~/.config/kali-matrix ~/.config/kali-matrix.moved
   ```

4. copy this folder over an encrypted way to `~/.config/kali-matrix` on the new computer, with its modes. **the target must not exist yet**, or the copy lands inside of it:

   ```sh
   ssh new-computer 'mkdir -p ~/.config; ls -d ~/.config/kali-matrix'   # must say that there is none
   scp -rp ~/.config/kali-matrix.moved new-computer:.config/kali-matrix
   ```

   the folder must have mode 700 there, and its files 600.
5. there, change `mailbox_workspace`, and `bot_id` and `orca_bin` if they are different. set `chat_id` to `new`, and remove `mailbox_terminal`.
6. `kali-matrix install`, then `status`. you do no setup and no pairing.
7. write one message. exactly one answer must come. then delete the folder on the old computer, and never start it again.

## when something is lost

`stop` the service first, and `start` it when you are done. the service can be off already, because it ends when it needs you.

| what | what to do |
| --- | --- |
| your key: you have no verified device any more, and no recovery key | reset your identity in your client, which makes a new key. then `pair`, and paste the new one. do not type `no` |
| one device of yours | change your password, then log the device out. the pairing stays. `status` must count one signed device less |
| `state.json` | `pair`. the bot stays in the old room, so remove it there. what waited for the bot is lost |
| `crypto.db` or `login.json` | `setup`, then `pair`. the bot is a new device with a new master key. your client can warn you, and you compare the key again. setup logs the old device out |
| the whole folder | the same, with a new `config.json`. log out the old device of the bot in a client |
| the homeserver has ended the login | `setup`. the keys and the pairing stay |
| setup says that the homeserver has other keys for this device | `crypto.db` is not the one of this login. delete it, then as in the second line |
| somebody else had the folder | delete `login.json`, `crypto.db` with its `-wal` and `-shm`, and `state.json`. change the password of the bot, log out all its devices, then `setup` and `pair`. a new login alone is not enough, because it keeps the keys |
| you have reset your identity | `pair`, and paste your new key. do not type `no` |

- when a file is damaged and not lost, the program stops and changes nothing. if the disk is well, move that file away and do what the table says.
- **never use an old copy of the folder.** the keys go forward with each message, and an old copy breaks the encryption. so a backup of the folder is of no use, and there is none to make. how to take the folder to another computer is [above](#move-to-another-computer).
- on one computer, two copies cannot run at the same time. on two computers nothing stops you, and both break.
- the files are not encrypted with a password. what protects them is their mode and the encryption of your disk.

## what is in this folder

| part | what it is |
|---|---|
| [docs/facts.md](docs/facts.md) | what was proved, what was wrong in the plan, and what is not tested |
| [docs/hand-test.md](docs/hand-test.md) | the test by hand with a real client, and its result |
| [docs/first-question.md](docs/first-question.md) | the steps to the first real question |
| [docs/interop.md](docs/interop.md) | the list to do by hand with a real client and the service, and its results so far |
| [cmd/kali-matrix](cmd/kali-matrix/main.go) | the program |
| [internal/bridge](internal/bridge) | the configuration, the locks, setup, pair, status, and the bridge: the way in, orca, and the way out |
| [internal/service](internal/service) | the service for launchd and systemd |
| [internal/matrix](internal/matrix) | login, pairing, the gate, the sync, the send |
| [cmd/matrix-probe](cmd/matrix-probe/main.go) | runs the proofs against tuwunel, and a small echo bot for the test by hand |

## development

```
make check   # build, tests, lint, gosec, govulncheck. no server is needed
make live    # the proofs against tuwunel in a local container. needs docker
make service # the service with your real launchd or systemd, under a name of its own
```

in ci, next to `make check`:

- `matrix-live` runs `make live` for each pull request that touches this folder, `core/` or the modules.
- `matrix-service` runs `make service` for the same pull requests, on macos and on linux.
- `matrix-watch` runs the same proofs each day against the newest image of tuwunel. when they fail, it writes one issue, and no second one while that is open. a failed run of the workflow says nothing about the image: the test could not run, and the next day tries again.

by hand, another image than the pinned one: `go run ./cmd/matrix-probe live -image ghcr.io/matrix-construct/tuwunel:latest`.

## dependencies

in this bridge, only `internal/matrix` and its test package `internal/matrix/matrixtest` import code of others. a test checks this for each go file of the repository.

- [mautrix-go](https://github.com/mautrix/go) and [go-util](https://github.com/mautrix/go-util), under the MPL-2.0. their source is at these links, in the versions of `go.mod`. no file of them is copied or changed here.
- [modernc.org/sqlite](https://gitlab.com/cznic/sqlite), under BSD-3-Clause.

these bring more modules into the binary. [licenses.txt](licenses.txt) names each module with its license files. a test compares it with the program, so ci fails when a module is new or gone, or when the text of a license has changed.

who gives a binary to others must add the notices of all of them. modernc.org/libc also has notices of the code that it was made from. there is no such binary yet.

mautrix-go is pinned to a commit after v0.34.0, because that release does not have its later security fixes. see [docs/facts.md](docs/facts.md).

### how to update mautrix-go

there is no advisory feed for it: security fixes are normal lines in its changelog, and `govulncheck` does not know them. so a person reads. one pull request for each update, with nothing else in it.

1. read the [changelog](https://github.com/mautrix/go/blob/main/CHANGELOG.md) from the version in `go.mod` to the new one, and the commits that touch `crypto/`. look for changes of the trust state, of who gets a key, and of the order of the saves.
2. `go get maunium.net/go/mautrix@<version>` and `go mod tidy`.
3. `make check`. when `licenses.txt` is not right any more, read the new license and correct the line.
4. `make live`.
5. correct the version and the places in the library that [docs/facts.md](docs/facts.md) names.

**the pin on a commit** goes back to a release with the first one that has `b434381db8`, which also has the fixes before it. for a release `v0.x.0`, this must print 0:

```
gh api repos/mautrix/go/compare/b434381db85b...v0.x.0 --jq .behind_by
```

a new image of tuwunel is a pull request of its own too: change `pinned` and `pinnedName` in [cmd/matrix-probe/live.go](cmd/matrix-probe/live.go), and run `make live`.
