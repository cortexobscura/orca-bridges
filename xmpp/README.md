# xmpp

a probe for a bridge between xmpp and an orca bot. **there is no bridge yet.**

the probe finds out what a real server does, so that the bridge can be built on facts: who wrote a message, what must be ignored, and how no message is lost and none is handled two times. all results are in [docs/facts.md](docs/facts.md).

**tested with ejabberd, made for monal. other servers and clients are not tested.** the app itself is not tested either.

the bridge will be for one to one chats with the owners, on the server of the bot, over tls. rooms, files and omemo are not planned for its first version.

## development

`make check` runs what ci runs. the tests use a small server of their own, and need no container.

`make live` needs docker with compose, and openssl. it takes less than a minute, and is not in ci:

```
make live
```

it starts one ejabberd with throwaway accounts and a certificate that it makes, runs all proofs, and removes all at the end. the network has no way out and no open port. the probe does not start on a network with a way out, so it cannot reach a real server. to see one group only: `lab/live.sh -only tls`. the server is ejabberd 26.04, and `EJABBERD=26.12 make live` takes the newer one.

- `internal/chat` is a small client for one account: the login, the messages, the archive with the place of the bot in it, and the gate that says what is an order.
- `internal/lab` makes the accounts, and has a proxy that breaks a connection at the right moment.
- `cmd/xmpp-probe` has the proofs.

## dependencies

[mellium.im/xmpp](https://codeberg.org/mellium/xmpp) v0.24.0 and mellium.im/sasl v0.3.2, of the mellium project, under BSD-2-Clause. they bring mellium.im/xmlstream and mellium.im/reader with the same license, and modules of the go project under BSD-3-Clause. only `internal/chat` and the probe import them. a test checks the imports of each go file of the repository. ejabberd is not a part of this repository: docker downloads it for `make live`.
