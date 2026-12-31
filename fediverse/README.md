# the fediverse: only a probe

a bridge between the fediverse and an orca bot is planned here. an owner will write a direct post to the bot, and the bot will answer with a direct post.

**there is no bridge yet.** this folder has only the probe, a program that finds out what real servers do. the results are in [docs/facts.md](docs/facts.md).

## development

`make check` runs what ci runs. it needs no server.

`make live` runs the proofs, in about a minute. it needs docker with compose, and openssl, and is not in ci:

```
make live
```

it starts two gotosocial servers that federate with each other, with throwaway accounts and a certificate that it makes, and removes all at the end. the network has no way out and no open port. to see one group only: `lab/live.sh -only names`

the probe itself, `cmd/fedi-probe`, starts no server. it takes only servers with a name in `.test` and a private address, and does not start on a network with a way out. so it cannot talk to a real server.

- `internal/masto` is a small client of the mastodon api, with the place of the bot in its notifications, the gate and the check of an answer.
- `internal/text` makes text out of html, and writes an answer so that it names nobody.
- `internal/lab` reads the config and signs the accounts in.

the results that can differ between servers are in `lab/config.json`, under `expect`. to run the probe against another server that has the mastodon api, write a config with its results.

## dependencies

`golang.org/x/net/html`, of the go project, under BSD-3-Clause. only `internal/text` and `internal/lab` import it, and a test checks the imports of each go file of the repository. gotosocial is not a part of this repository: docker downloads it for `make live`.
