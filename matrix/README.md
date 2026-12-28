# matrix

a bridge between one person on matrix and an orca bot, in encrypted rooms. **it is not complete.** `kali-matrix` can set the bot up, pair it with you and show the state. it does not bring messages to the bot yet.

## what you need

- macos or linux, on arm64 or x86_64.
- go 1.27.5 or newer, and git.
- your own homeserver. it was tested with tuwunel 2.1.1, which is the oldest version that this bridge supports.
- an account for the bot on it, with a password. the bridge makes no account, and it cannot use your own one.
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
  "owner": "@owner:example.org"
}
END
```

| field | what it is |
| --- | --- |
| `homeserver` | the address of the homeserver, with `https://`. it can have another name than the matrix ids. only `127.0.0.1` may have `http://` |
| `bot` | the whole matrix id of the bot |
| `owner` | your whole matrix id |
| `bot_id`, `chat_id`, `mailbox_workspace`, `mailbox_terminal`, `orca_bin` | optional, and not used yet. they mean the same as [in kali-delta](../deltachat/README.md#setup) |

log the bot in:

```sh
bin/kali-matrix setup
```

- it asks for the password of the bot account, and shows nothing while you type. the password is not saved. for a script, `-password-file` reads it from a file with mode 600.
- it makes one new device and the keys of the bot, and prints the **master key** of the bot. this key is not secret.
- when it stops halfway, run it again. when all is there, it changes nothing and asks for nothing.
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

## status

```sh
bin/kali-matrix status
```

it says what is there. it checks that `crypto.db` is whole and has the keys of this login, and asks the homeserver if it still takes the login, if your key is the same, if you have a signed device and who is in the room. it changes nothing, and works while another kali-matrix runs. it shows no secret, no matrix id and no text.

the exit code is 0 when the setup and the pairing are complete and right, and 1 when something of them is missing or wrong. until the bridge is there, the settings that only the bridge needs, such as `bot_id`, do not count.

when it says that there were too many messages that nobody could read, somebody made them up: your homeserver, or a person with your password. change the password, look at your devices, and pair again.

## when something is lost

| what | what to do |
| --- | --- |
| `state.json` | `pair`. the bot stays in the old room, so remove it there. what waited for the bot is lost |
| `crypto.db` or `login.json` | `setup`, then `pair`. the bot is a new device with a new master key. your client can warn you, and you compare the key again. setup logs the old device out |
| the whole folder | the same, with a new `config.json`. log out the old device of the bot in a client |
| the homeserver has ended the login | `setup`. the keys and the pairing stay |
| setup says that the homeserver has other keys for this device | `crypto.db` is not the one of this login. delete it, then as in the second line |
| somebody else had the folder | delete `login.json`, `crypto.db` with its `-wal` and `-shm`, and `state.json`. change the password of the bot, log out all its devices, then `setup` and `pair`. a new login alone is not enough, because it keeps the keys |
| you have reset your identity | `pair`, and paste your new key. do not type `no` |

- when a file is damaged and not lost, the program stops and changes nothing. if the disk is well, move that file away and do what the table says.
- **never use an old copy of the folder.** the keys go forward with each message, and an old copy breaks the encryption. to move to another computer, stop the program, copy the whole folder and delete the old one.
- on one computer, two copies cannot run at the same time. on two computers nothing stops you, and both break.
- the files are not encrypted with a password. what protects them is their mode and the encryption of your disk.

## what is in this folder

| part | what it is |
|---|---|
| [docs/facts.md](docs/facts.md) | what was proved, what was wrong in the plan, and what is not tested |
| [docs/hand-test.md](docs/hand-test.md) | the test by hand with a real client, and its result |
| [cmd/kali-matrix](cmd/kali-matrix/main.go) | the program |
| [internal/bridge](internal/bridge) | the configuration, the locks, setup, pair, status, and the way of a message from the room into `state.json`. no command starts that yet |
| [internal/matrix](internal/matrix) | login, pairing, the gate, the sync loop, the send |
| [cmd/matrix-probe](cmd/matrix-probe/main.go) | runs the proofs against tuwunel, and a small echo bot for the test by hand |

## development

```
make check   # build, tests, lint, gosec, govulncheck. no server is needed
make live    # the proofs against tuwunel in a local container. needs docker
```

in ci, next to `make check`:

- `matrix-live` runs `make live` for each pull request that touches this folder, `core/` or the modules.
- `matrix-watch` runs the same proofs each day against the newest image of tuwunel. when they fail, it writes one issue, and no second one while that is open. a failed run of the workflow says nothing about the image: the test could not run, and the next day tries again.

by hand, another image than the pinned one: `go run ./cmd/matrix-probe live -image ghcr.io/matrix-construct/tuwunel:latest`.

## dependencies

only `internal/matrix` and its test package `internal/matrix/matrixtest` import code of others. a test checks this for each go file of the repository.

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
