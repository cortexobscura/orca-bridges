# kali-delta

a bridge between delta chat and an orca bot, in go. see `docs/plan.md`. the bridge itself is not there yet: `cmd/delta-probe` proves the way with test accounts.

- `make check` runs what ci runs. it downloads the pinned core into `bin/`.
- `make live` makes three test accounts on cm.dctui.me and tests the pinned core there.
- `make pin VERSION=v2.x.y` writes a new pin. it needs `gh` and `jq`.
- `core-watch` tests each new release of core and writes an issue about it. a failed run says nothing about the release: the test could not run, and the next day tries again.

license: unlicense, see `LICENSE`.
