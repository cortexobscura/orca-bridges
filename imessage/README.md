# imessage

the first part of a bridge between one person on imessage and an orca bot, through apple's messages on a mac. **there is no bridge yet, and nothing was tested on a live account.** this folder has a probe: a small program that answers its paired owner with numbered, fixed texts, and counts what arrives. the plan is [issue 13](https://github.com/cortexobscura/orca-bridges/issues/13).

| part | what it is |
|---|---|
| [docs/facts.md](docs/facts.md) | what was read, what was proved, and what is open |
| [docs/hand-test.md](docs/hand-test.md) | the test by hand on a real mac, not done yet |
| [internal/chatdb](internal/chatdb) | reads the database of messages, and never writes to it |
| [internal/gate](internal/gate) | decides which row is an order of the owner |
| [internal/messages](internal/messages) | sends through `osascript`, and lists the accounts |
| [internal/probe](internal/probe) | pairing, answers, the state on the disk, the report |
| [cmd/imessage-probe](cmd/imessage-probe/main.go) | the commands |

```
make check                                 # build, tests, lint, gosec, govulncheck
make fuzz                                  # one minute of random input for the decoder
make sign IDENTITY="name of a certificate" # the signed program for the test by hand
```

`make check` uses invented databases and a false `osascript`. no test opens the database of the user, starts messages, sends something or speaks to launchd. it needs `/usr/bin/sqlite3`, which macos has.

in ci, the tests run on linux and on macos. on macos, foundation itself writes the samples for the decoder, and the two scripts are compiled. they are not run there.

only the standard library of go is used, with no cgo.
