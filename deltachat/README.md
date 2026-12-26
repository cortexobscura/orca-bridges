# kali-delta

a bridge between delta chat and an orca bot, in go. one person writes to a bot in delta chat, and an orca bot answers.

**it is not ready.** you can make the account of the bot and pair it with your delta chat. it does not answer messages yet: the connection to orca and the service that starts it at login are not written. see `docs/plan.md`.

## what you need

- macos or linux, on arm64 or x86_64.
- go 1.27.5 or newer, and git.
- the host name of a [chatmail relay](https://chatmail.at/relays) that lets anyone make an account. ask its operator before you use it for a bot.
- a delta chat app with your own profile.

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

write its `config.json`. put in the host name of your relay, and the name that the bot has in delta chat:

```sh
cat > ~/.config/kali-delta/config.json <<'END'
{
  "relay": "relay.example.org",
  "display_name": "my bot"
}
END
```

| field | what it is |
| --- | --- |
| `relay` | the host name of the relay, with no `https://` |
| `display_name` | the name of the bot in delta chat |
| `bot_id` | the id of your orca bot. you can leave it out, because nothing uses it yet |

make the account:

```sh
bin/kali-delta setup
```

this needs the network and takes some seconds. when it stops halfway, run it again. when the account is there already, it changes nothing. a new relay or name in `config.json` has no effect after that.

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

## status

```sh
bin/kali-delta status
```

it says if the account is there, and if the owner is paired and still has the same key. after the pairing it also says how many messages wait, and when the last one came and went. it shows no text and no secret, and does not go online. the exit code is 1 when something is missing.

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
