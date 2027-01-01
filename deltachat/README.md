# kali-delta

a bridge between delta chat and an orca bot, in go. one person writes to a bot in delta chat, and an orca bot answers.

**it is new.** it works in a terminal and as a service that starts at login, and is in normal daily use, as a service since 2026-12-26. `docs/plan.md` says how it works and what can go wrong.

## what you need

- macos or linux, on arm64 or x86_64.
- go 1.27.5 or newer, and git.
- the host name of a [chatmail relay](https://chatmail.at/relays) that lets anyone make an account. ask its operator before you use it for a bot.
- a delta chat app with your own profile.
- [orca](https://github.com/stablyai/orca) on the same computer, with a bot of yours, and one project or folder open in it as a workspace. setup and pairing work without it.

you need no delta chat core: setup downloads the official `deltachat-rpc-server` of one fixed version and checks its sha256.

## setup

build the program:

```sh
git clone https://github.com/cortexobscura/orca-bridges
cd orca-bridges/deltachat
go build -o bin/kali-delta ./cmd/kali-delta
```

make the data folder. only you may open it, or the program stops:

```sh
mkdir -p ~/.config
mkdir -m 700 ~/.config/kali-delta
```

write its `config.json`. put in the host name of your relay, the name that the bot has in delta chat, the id of your bot, and the folder of a workspace:

```sh
cat > ~/.config/kali-delta/config.json <<'END'
{
  "relay": "relay.example.org",
  "display_name": "my bot",
  "bot_id": "00000000-0000-4000-8000-000000000001",
  "mailbox_workspace": "/a/folder/of/yours"
}
END
```

| field | what it is |
| --- | --- |
| `relay` | the host name of the relay, with no `https://` |
| `display_name` | the name of the bot in delta chat |
| `avatar` | optional. a png, jpeg or gif file: a full path, or a name in the data folder |
| `bio` | optional. a text about the bot, at most 500 characters and 10 lines. a new line is `\n` |
| `bot_id` | the id of your orca bot, without `bot:`. `orca bot list` prints it |
| `mailbox_workspace` | the full path of a folder that orca has as a workspace. `orca worktree list` prints them. kali-delta opens a terminal there with the title "kali-delta mailbox", which gets the answers of the bot. it opens a new one when that one is gone. leave it open and type nothing in it |
| `chat_id` | optional. `new`, which is the default, lets kali-delta start a chat of its own with the bot and stay in it. when orca closes that chat, it starts another one. to use a chat that you have, put in its id from `orca bot chats --bot <name>`. the home chat of a bot is refused |
| `mailbox_terminal` | optional. the handle of a terminal that you made for the answers, `term_` and an id. you need it only when you set no `mailbox_workspace` |
| `orca_bin` | optional. the full path of the orca program, when it is not found by itself |

`setup` and `pair` need only the first two. on macos the orca program is `/Applications/Orca.app/Contents/Resources/bin/orca`, on linux it is `orca-ide`.

make the account:

```sh
bin/kali-delta setup
```

this needs the network and takes some seconds. when it stops halfway, run it again. when the account is there already, it changes nothing. a new relay in `config.json` has no effect after that. a new name does, see [name, picture and bio](#name-picture-and-bio).

## pair

run this in a terminal:

```sh
bin/kali-delta pair
```

1. it shows an invite link and a code. both are good for 10 minutes.
2. open the link in delta chat. in delta chat desktop, copy the link, click the qr button above the chat list, then "scan qr code" and "paste".
3. send the code as your first message. the program says "paired".

if the chat still says "establishing connection" after a minute, open the same link again. if the time is over, run `pair` again: it makes a new link and a new code.

the person who sent the code is the owner. the bot knows the owner by the key, not by the name or address. to change the owner, run `pair` again. the old owner stays until the new code was right. after you make a new delta chat profile, you must pair again.

## run

```sh
bin/kali-delta run
```

now write to the bot. it works until you press ctrl-c. nothing gets lost while it does not run: the relay keeps your messages, and kali-delta its answers.

- 👀 on your message means that kali-delta has it. what you write within some seconds, or while the bot works, goes to the bot as one question.
- the bot gets text only. a picture, a file or a voice message is left out, and the bot is told so. for a call you get "I can read text only".
- a text that you forward goes to the bot as information, not as an order. your reactions too: the bot sees them with your next message, and they start nothing. one that you take back before is forgotten.
- after 10 minutes with no answer you get a note. the answer still comes when the bot has it within a day. after that it is not used, and only the log says so.
- the bot can end its turn with a text that is only in its chat, such as "i started", and work on. you get this text at once, and the first reply that comes within a day after it. when the reply is the same text again, it is not sent. the next question does not wait for it.
- only the first reply of the bot to a question comes to you. when the bridge sees another one, the log has a warning.
- when the bridge cannot read the answers of the bot for 2 minutes while orca runs, you are told one time. when nothing waits for an answer any more and a later question meets the same fault, you are told again.
- when orca says that the turn of the bot failed, you are told so, and you do not get the half text that it left. an answer that still comes within a day is sent to you. kali-delta does not ask again by itself, because the bot may have done a part of the work.
- when orca does not run, you are told one time, and your messages wait. a message that waited for more than a day is not used, and you are told to send it again.
- you can order all work from the chat. the bot is told to ask for your confirmation in orca before it deletes something, or changes credentials or access. this is a rule in words: kali-delta cannot enforce it.
- secrets with a known form, such as tokens, private keys and invite links, are taken out of an answer. this helps against accidents only.

to run it without a terminal, see [start at login](#start-at-login).

when the relay takes no message of the bot for 10 minutes, the log has one warning, and one line when the relay takes one again or none waits any more. while nothing waits for you, a relay that is away leaves no line.

the log on the screen has ids and states. it never has the text of a message, an address or a key.

## when you delete or edit a message

kali-delta reads your message again just before the bot gets it. **a message that you deleted or edited until then does not go to the bot.** this holds for each wait: behind another question, while orca is closed, and over a restart.

- you get one short word about it, and write again what you still need. the new text of an edit is never used.
- what you wrote within 3 seconds before or after it is left out too, because the rest can mean something else without it. your other messages still go.
- **a message that the bot has already cannot be taken back.** stop the bot in orca.
- the delete must reach your computer first. after a start or a sleep, a question waits until core has read the relay, for a minute at most. with no network, kali-delta cannot know of a delete, and the message goes to the bot.
- the text of a deleted message stays in `state.json` until its turn comes, for a day at most.

## disappearing messages

when you set a timer in the chat, your messages also go away on the computer. the time starts there when the bot has your message, and not while it waits, so it can end some time later than on your phone. **the chat of the bot in orca keeps the text.** kali-delta cannot change that. a backup of the folder keeps what was there at that time.

## name, picture and bio

change `display_name`, `avatar` or `bio` in `config.json` and start `run` again. the account, the chat and the pairing stay the same. kali-delta changes only what is different.

- you see the new name and picture with the next thing that the bot sends you, also a 👀, and the new bio with its next text.
- to take the picture or the bio away, remove the setting. core has no text of its own: with no `bio`, the profile of the bot has none.
- **a gif moves only when it has at most 60000 bytes and at most 512 pixels on each side.** then your app gets exactly this file. core makes a still picture of a larger one, and `status` and the log warn you.
- a png or jpeg can be larger, up to 10 mb and 8000 pixels. core makes it smaller.
- when the file is missing or is no picture, the bot keeps the picture that it has, and `status` and the log say so.

## status

```sh
bin/kali-delta status
```

it says if the account is there, and if the owner is paired and still has the same key. after the pairing it also says how many messages wait, since when the oldest one for you waits, and when the last one came and went. then it says if a bridge runs and who started it, if the [service](#start-at-login) is on, and shows the last lines of its log. it shows no text and no secret, and does not go online. the exit code is 1 when something is missing or no bridge runs. it also works while a bridge runs. `setup` and `pair` do not: use `kali-delta stop` first.

each command takes `-dir <folder>` for another data folder.

## start at login

the service runs as you, with launchd on macos and with systemd on linux. it starts when you log in, and again 30 seconds after a crash.

1. do the [setup](#setup) and [pair](#pair), and see one answer of your bot with [run](#run).
2. **stop the bridge in the terminal with ctrl-c.** `install` refuses while it runs.
3. build the program at a path that stays, because the service keeps this path:

   ```sh
   mkdir -p ~/.local/bin
   go build -trimpath -o ~/.local/bin/kali-delta ./cmd/kali-delta
   ```

4. install the service and look at it:

   ```sh
   ~/.local/bin/kali-delta install
   ~/.local/bin/kali-delta status
   ```

   macos says that a new item can run in the background. leave it on in system settings, general, login items.

| command | what it does |
| --- | --- |
| `install` | writes the service file and starts the bridge, now and at each login |
| `stop` | stops the bridge, also one in a terminal. the service starts again at the next login |
| `start` | starts the service again after a stop |
| `uninstall` | ends the service. the data folder and the log stay |
| `plist` | prints the file for launchd or systemd and changes nothing |

- a stop waits for a question that is on its way to orca, for a minute at most. nothing gets lost: an answer that comes in this time is there after the start.
- **a new version, or a change in `config.json`:** `stop`, build to the same path, `start`.
- when something needs you, such as a new pairing, the service stays off. `status` shows the reason. repair it, then `start`. when core cannot read the key of the owner, or the system does not start core, this can be a short fault: the bridge tries 8 times, for 2 minutes or more, and only then stays off. another key stops it at once.
- **the log** is `~/Library/Logs/kali-delta/kali-delta.log`, on linux `~/.local/state/kali-delta/kali-delta.log`. at 1 mib it moves to `.log.1`, and three old files stay. the report of a program crash goes to `.log.crash`.
- **linux:** set `orca_bin` in `config.json`, because the service can have another `PATH` than your terminal. the service ends when you log out. without systemd, let the service manager of the host start `kali-delta run`.
- **an older version:** it cannot read a state file with `mail_warned`. the bridge writes this field only while it cannot read the answers of the bot. to go back at such a time, `stop`, and remove the field from `state.json`. the same is true for `noted`, which is there when you got a text from the chat of the bot and a reply can still come, for a day at most: remove it from each entry in `late`. nothing is lost: the reply still comes.
- each data folder has a service of its own. for another folder, use `-dir` on each command. its log has a number in the name.

**two bridges never work with one account at the same time.** a second one in the same folder ends with an error. when you start a bridge in a terminal and the service comes on later, the service waits and takes over within 30 seconds after yours ends. a copy of the folder, such as a backup, is refused while the other one runs. this protects one user on one computer. nothing protects a second computer, see [move](#move-to-another-computer).

## backup

do this after the pairing, and before each new version of core:

```sh
kali-delta stop
cp -Rp ~/.config/kali-delta <a new folder in an encrypted place>
kali-delta start
```

copy the whole folder, never only `state.json` or only `accounts/`. it has secrets, see [below](#keep-secret).

to use a backup, stop the bridge, move the present folder away and put the whole backup in its place. **an old backup is a last way out.** it does not know what happened after it: messages that came later are lost for the bot, because core deletes them from the relay, and what was still waiting in the backup can be sent again.

## a new version of core

a new version of kali-delta can bring a new core. there is no way back to an older core, so make a [backup](#backup) first:

1. `kali-delta stop`, and copy the folder.
2. build the new version to the same path.
3. `kali-delta setup`. it downloads the new core and keeps the account.
4. `kali-delta start`, then do the short list in `docs/interop.md`.

## move to another computer

**two computers with one account split your messages, and nothing stops them.** so the old one ends first.

1. on the new computer, install orca with your bot, and build kali-delta of the same version or a newer one.
2. on the old one, wait until `kali-delta status` says `waiting: 0 for the bot, 0 for the owner` and has no line `open:`.
3. on the old one: `kali-delta uninstall`. `status` must say that no bridge runs. then rename the folder, so that it cannot start by mistake:

   ```sh
   mv ~/.config/kali-delta ~/.config/kali-delta.moved
   ```

4. copy this folder over an encrypted way to `~/.config/kali-delta` on the new computer, with its modes, for example with `scp -rp`. it must have mode 700.
5. there, change `mailbox_workspace`, and `bot_id`, `avatar` and `orca_bin` if they are different. `orca bot list` prints the id. set `chat_id` to `new`, and remove `mailbox_terminal`.
6. `kali-delta setup`, which gets the core for this computer, then `kali-delta install`. you do not pair again.
7. write one message. exactly one answer must come. then delete the old folder.

## keep secret

- the invite link and the code, while `pair` runs. whoever has both can become the owner. they are on the screen only, in no file and no log.
- the whole folder `~/.config/kali-delta`, above all `accounts/`: it has the private key of the bot, its password on the relay, and all messages in plain text. put it in no repository and in no backup that is not encrypted.
- your phone and computer with delta chat. whoever has them can write to the bot as you.

never run two copies of the folder at the same time, see [move](#move-to-another-computer).

## for developers

- `make check`, in this folder, runs what ci runs for this bridge. the code that the bridges share is in `../core`, with checks of its own. it needs `gosec` and `govulncheck`, and downloads the pinned core into `bin/`.
- `docs/interop.md` is the list to do by hand with a real delta chat app.
- `make live` makes three test accounts and tests the pinned core with them. the variable `TEST_RELAY` names the relay. without it, it is cm.dctui.me.
- `make pin VERSION=v2.x.y` writes a new pin. it needs `gh` and `jq`.
- `core-watch` tests each new release of core and writes an issue about it. a failed run says nothing about the release: the test could not run, and the next day tries again.

license: unlicense, see `LICENSE`.
