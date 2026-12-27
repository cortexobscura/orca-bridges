# matrix

the first part of a bridge between one person on matrix and an orca bot, in encrypted rooms. **there is no bridge yet.** this folder has the way to matrix and the proofs that it holds.

| part | what it is |
|---|---|
| [docs/facts.md](docs/facts.md) | what was proved, what was wrong in the plan, and what is not tested |
| [docs/hand-test.md](docs/hand-test.md) | the test by hand with a real client, and its result |
| [internal/matrix](internal/matrix) | login, pairing, the gate, the sync loop, the send |
| [cmd/matrix-probe](cmd/matrix-probe/main.go) | runs the proofs against tuwunel, and a small echo bot for the test by hand |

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
