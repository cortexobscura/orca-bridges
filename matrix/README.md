# matrix

the first part of a bridge between one person on matrix and an orca bot, in encrypted rooms. **there is no bridge yet.** this folder has the way to matrix and the proofs that it holds.

| part | what it is |
|---|---|
| [docs/facts.md](docs/facts.md) | what was proved, what was wrong in the plan, and what is not tested |
| [docs/hand-test.md](docs/hand-test.md) | the test by hand with a real client, not done yet |
| [internal/matrix](internal/matrix) | login, pairing, the gate, the sync loop, the send |
| [cmd/matrix-probe](cmd/matrix-probe/main.go) | runs the proofs against tuwunel, and a small echo bot for the test by hand |

```
make check   # build, tests, lint, gosec, govulncheck. no server is needed
make live    # the proofs against tuwunel in a local container. needs docker
```

## dependencies

only `internal/matrix` and its test package import code of others. a test checks this for the whole repository.

- [mautrix-go](https://github.com/mautrix/go) and [go-util](https://github.com/mautrix/go-util), under the MPL-2.0. their source is at these links, in the versions of `go.mod`. no file of them is copied or changed here.
- [modernc.org/sqlite](https://gitlab.com/cznic/sqlite), under BSD-3-Clause.

these bring more modules into the binary:

| license | modules |
|---|---|
| BSD-3-Clause | filippo.io/edwards25519, github.com/google/uuid, github.com/remyoudompheng/bigfft, golang.org/x/crypto, exp, net, sys and text, modernc.org/libc, mathutil and memory |
| MIT | github.com/dustin/go-humanize, mattn/go-colorable, mattn/go-isatty, ncruces/go-strftime, rs/zerolog, tidwall/gjson, match, pretty and sjson |
| Apache-2.0 | github.com/petermattis/goid |

who gives a binary to others must add the notices of all of them. modernc.org/libc also has notices of the code that it was made from. there is no such binary yet.

mautrix-go is pinned to a commit after v0.34.0, because that release does not have its later security fixes. see [docs/facts.md](docs/facts.md).
