# irc

**there is no irc bridge yet.** this folder has a probe: a program that finds out what the irc server [ergo](https://github.com/ergochat/ergo) really does for a bot that takes orders in direct messages. the results are in [docs/facts.md](docs/facts.md).

## run the probe

1. download a release of ergo into a new folder, and compare it with the checksums of the release.
2. run all proofs, with the full path of the program:

   ```
   make live ERGO=<path of ergo>
   ```

   to see one group only: `go run ./cmd/irc-probe live -ergo <path> -only identity`

the probe starts its own servers on free ports of 127.0.0.1, in a new temporary folder, with the default settings of ergo except those that a proof names. it makes a certificate and trusts only this one. it makes throwaway accounts, and removes everything at the end. it takes no address, so it cannot talk to another server.

## development

`make check` runs what ci runs. it needs no ergo: the test of the proofs is skipped without `IRC_PROBE_ERGO`, which `make live` sets.

## dependencies

only `cmd/irc-probe` imports code of others: [irc-go](https://github.com/ergochat/irc-go) v0.7.0, of the ergo project, under the ISC license. its package `ircevent` comes from go-ircevent and is under BSD-3-Clause. it brings no other module. a test checks the imports of each go file of the repository.
