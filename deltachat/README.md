# kali-delta

a bridge between delta chat and an orca bot, in go. one person writes to a bot in delta chat, and an orca bot answers.

**it is not ready.** you can pair it with your delta chat and talk to your bot while `kali-delta run` works in a terminal. the service that starts it at login is not written. see `docs/plan.md`.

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
git clone https://github.com/cortexobscura/kali-delta
cd kali-delta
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
- the bot gets text only. a picture, a file or a voice message is left out, and the bot is told so.
- a text that you forward goes to the bot as information, not as an order. your reactions too: the bot sees them with your next message, and they start nothing.
- after 10 minutes with no answer you get a note. the answer still comes when the bot has it within a day.
- when orca does not run, you are told one time, and your messages wait. a message that waited for more than a day is not used, and you are told to send it again.
- you can order all work from the chat. the bot is told to ask for your confirmation in orca before it deletes something, or changes credentials or access. this is a rule in words: kali-delta cannot enforce it.
- secrets with a known form, such as tokens, private keys and invite links, are taken out of an answer. this helps against accidents only.

the log on the screen has ids and states. it never has the text of a message, an address or a key.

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

it says if the account is there, and if the owner is paired and still has the same key. after the pairing it also says how many messages wait, and when the last one came and went. it shows no text and no secret, and does not go online. the exit code is 1 when something is missing. it also works while `run` is active. `setup` and `pair` do not: stop `run` first.

each command takes `-dir <folder>` for another data folder.

## keep secret

- the invite link and the code, while `pair` runs. whoever has both can become the owner. they are on the screen only, in no file and no log.
- the whole folder `~/.config/kali-delta`, above all `accounts/`: it has the private key of the bot, its password on the relay, and all messages in plain text. put it in no repository and in no backup that is not encrypted.
- your phone and computer with delta chat. whoever has them can write to the bot as you.

never run two copies of the folder at the same time.

## for developers

- `make check` runs what ci runs. it needs `gosec` and `govulncheck`, and downloads the pinned core into `bin/`.
- `make live` makes three test accounts and tests the pinned core with them. the variable `TEST_RELAY` names the relay. without it, it is cm.dctui.me.
- `make pin VERSION=v2.x.y` writes a new pin. it needs `gh` and `jq`.
- `core-watch` tests each new release of core and writes an issue about it. a failed run says nothing about the release: the test could not run, and the next day tries again.

license: unlicense, see `LICENSE`.
