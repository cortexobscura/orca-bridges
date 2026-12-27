# Matrix facts for a bot on mautrix-go

Date: 2026-12-27. This is milestone 1 of the Matrix bridge: prove the way from the owner to the bot and back, before a bridge is built on it.

| Part | Version |
|---|---|
| Library | mautrix-go at commit `b434381db8`, with goolm, its Olm in pure Go |
| Database | modernc.org/sqlite v1.64.0, pure Go |
| Homeserver | Tuwunel 2.1.1, image `sha256:9f6c4e47…9c42`, in a local container with no federation |
| Computer | macOS arm64, linux/arm64 in the container |

- **Checked** means that I saw it in a run. A name in quotes is a proof in `matrix/internal/matrix/matrixtest`.
- **Source** means that I read it in the code at the version above, but did not run that case.
- **Not tested** means neither.
- "The plan" is the plan of the bridge, which is not in this repository. Where the plan was wrong, this file counts.

`make live` runs the proofs on Tuwunel. `make test` runs the same ones, except the restart of the server, on a small homeserver in the test process, and CI does that for each pull request.

## The six proofs

In the last run on Tuwunel each kill was done 10 times: 145 runs, 0 failed.

| # | What | Result |
|---|---|---|
| 1 | The right master key pairs. A short key, a key with one other letter, the key of another user, a key that the server swaps in its first or its second answer, and an old key after a reset pair nothing. | Checked by program. **With a real Sable: not tested**, see [hand-test.md](hand-test.md) |
| 2 | A message of a signed device passes. These do not: an unsigned device, a forged sender, an event that is not encrypted, a forwarded key, a changed master key, a second event with the same place in the encryption. | Checked |
| 3 | Each device of the owner is trusted by the same chain of signatures, also after the owner resets the identity and pairs again. Nothing marks a device as "verified" by hand, and a device with such a mark is refused. | Checked |
| 4 | The bot's key goes to the signed devices of the owner. A third member and an unsigned device get nothing, also when they ask for the key. | Checked |
| 5 | Three messages that were sent while the bridge was dead arrive one time each, after a `kill -9` at each of 10 steps. A write that fails saves nothing, and the messages arrive after a new start. | Checked |
| 6 | An answer whose send was killed at one of 3 steps arrives one time, also when the homeserver was restarted or killed between. | Checked |

To see that the proofs can fail, I broke the code in 14 ways, one at a time, on the small homeserver: no transaction, the token saved first, failed writes ignored, a new transaction ID for each try, any trust accepted, and so on. A proof failed each time.

## The rules that follow from the facts

1. Pair with the pasted master key. Do not use the emoji verification of the library.
2. Let the library work on the to-device messages of one sync in **one database transaction**. Save the token last.
3. After a failed write, end the process and start again from the disk. The library only logs such an error, and its memory is then ahead of the database.
4. Give the library only the encrypted to-device messages. Never answer a request for a key.
5. Accept only the trust state "cross-signed verified", and nothing above it. Compare the owner's master key with the paired one at each message and at each send.
6. Save the transaction ID of an answer before the send, and use the same one for each try.

## What the plan assumed

| The plan | Result | Evidence | Status |
|---|---|---|---|
| A crash at any step is covered by the order "work, `state.json`, token" | **False.** It loses keys. With one transaction it is true. | see "The saves" | Checked |
| Emoji verification works in Tuwunel 2.x | **The server carries it, the library fails.** To-device: both sides showed the same emoji, but the exchange never ended well. In a room it never got as far as the emoji. | see "The pairing" | Checked |
| Tuwunel keeps transaction IDs over its own restart | **True**, after a normal restart and after a kill. The second try gives the same event. | "6 with a restart of the homeserver between" | Checked |
| How long Tuwunel keeps them | With no limit. | Tuwunel `src/service/transaction_ids/mod.rs` | Source |
| The server names the transaction of an event to the device that sent it | **True.** But the bridge does not need to look: the second try is enough on this server. | "6 killed after", with `unsigned.transaction_id` | Checked |
| The place in the encryption is needed against old messages that come back as new, and is easy to have | **True.** The library refuses a second event with the same place. But it lets the same event pass again, with its old ID, at any time. So the bridge must remember the highest index of each session once it forgets event IDs. Each message has `Session` and `Index` for this. That record is not built yet. | "2 the gate"; `crypto/sql_store.go:761` | Checked |
| The mock homeserver of the library is enough for tests with rooms | **False.** It has no rooms and no sync. The proofs use a small server of our own. | `mockserver/mockserver.go:78` | Source |
| Two copies of the folder on two computers break each other | A lock stops a second start on one computer. Two computers: open. | | Not tested |
| Whether Sable v2 sends keys to a device that is not cross-signed | The device of the bot is always cross-signed, so it does not matter to us. | | Not tested |
| How Sable shows an `m.notice`, long messages and formatted text | Part of the later test by hand, with the real answers. | | Not tested |
| 16,000 bytes are a good size for one part of an answer in Sable | The same. | | Not tested |

## The pairing

The plan wanted emoji. With mautrix-go v0.34.0 against Tuwunel 2.1.1 this did not work, in either form:

| Form | What happened | Where | Status |
|---|---|---|---|
| In a room, started by the library | The other side never sees a request. | encrypted two times, `verificationhelper.go:370` | Checked, the cause is Source |
| In a room, started by a client that does it right | The bot says "ready", gets the "start", and then nothing comes back, not even a cancel. | it looks for the exchange under the ID of the wrong event, `verificationhelper.go:177` | Checked, the cause is Source |
| By to-device messages | The emoji are the same on both sides. Then the side that confirms second fails with "master keys do not match". | `sas.go:119` | Checked, the cause is Source |

In the last form the state after the failure is also wrong. When the bot confirmed first, it had signed the owner although the exchange was cancelled. When it confirmed second, the owner's key was not signed, but the device was marked as "verified". Such a mark goes around the chain of signatures. The code of the first and the third fault was still on the main branch on 2026-12-27. There is an open issue, [mautrix/go#641](https://github.com/mautrix/go/issues/641).

So the owner copies the master key from a client instead:

1. The bot joins the encrypted room that the owner made.
2. The owner looks at the source of an own message in a **verified** client, copies `sender_identity.master_key`, and pastes it into the terminal. No key is taken from a chat message.
3. The bot asks the homeserver for the keys at that moment, and compares the whole key. Only then it signs the key and pins it.
4. The bot shows its own master key, and the owner compares it in the client.

Step 4 matters: without it a hostile homeserver could stand in for the bot and read what the owner writes. It could still not give an order.

`SignUser` alone gives the trust state "cross-signed verified" for each device that the owner has signed ("3 one signature chain"). The library's verification is not needed for it.

## The saves

The library writes the hash of a key message before the key in it. After a crash between the two, the message comes again, counts as known, and the key is lost. The order in `state.json` does not help, because the loss is inside the database.

First look, one run for each case, with a stop inside the program:

| Stopped after the write of | As in the plan | One transaction |
|---|---|---|
| hash of the message | **message lost** | read |
| Olm session | **message lost** | read |
| Olm account | **message lost** | read |
| room key | read | read |

The order now, with a real `kill -9` after each step in the proofs:

1. all to-device messages of the sync in one transaction, then the commit
2. new Olm sessions for devices whose messages could not be read
3. new one-time keys to the homeserver, outside of the transaction: a rollback must not forget a key that the server has
4. the gate
5. `state.json`
6. the token

A failed write is made by a trigger in the database that refuses it. The library goes on after such an error, so our store notes the first one, and nothing after it is saved.

### Work that the library starts by itself

A goroutine or a request inside of the transaction would be a danger. All places in the library where the encryption starts one:

| Place | When | Why it is safe |
|---|---|---|
| `machine.go:560` | a request for a room key | Only encrypted messages get to the library, so it never starts. Without this filter, "4 who gets the keys of the bot" fails. |
| `machine.go:902` | repair of one-time keys | Only from the upload, which is outside of the transaction. Its context has ended, so it stops at its first request. |
| `decryptolm.go:194` | an Olm session that is broken | Replaced by a callback that only makes a note. The work is done after the commit, for the owner alone. |
| `keysharing.go:58`, `sharing.go:65` | when we ask for a key or a secret | We never ask. |

As a second wall, the HTTP client refuses each request while the transaction is open, and the sync then fails.

## The library

| Question | Answer | Status |
|---|---|---|
| Why a commit and not v0.34.0 | v0.34.0 does not have "fix assorted security issues" (`36ac916ec6`, 2026-12-17). One of them: a later `m.room.encryption` event could make a room count as not encrypted. `b434381db8` (2026-12-21) also stops a false session key from replacing a better one. | Source |
| When to go back to a release | With the first one that has both. Releases come around the 16th of a month. | |
| No cgo | It builds for macOS and Linux on arm64 and amd64 with `CGO_ENABLED=0`. | Checked |
| Does it refuse messages without trust | No. It decrypts and tells the trust state. The gate is ours. | Checked |
| Who gets keys by default | Each device of each member. `SendKeysMinTrust` is set to "cross-signed verified". | Source |
| New device of the owner | It passes when it is signed. If the server said nothing about it, the bot asks one more time, at most each 30 seconds. | Checked |

## Tuwunel 2.1.1

| Question | Answer | Status |
|---|---|---|
| First cross-signing keys of an account | No password. | Checked |
| Other keys for the same account | It asks for the password, and refuses a wrong one. | Checked |
| Sync with a wait of 0 | It took 5 seconds. With `client_sync_timeout_min` at 0 it answers at once. The test container sets this. | Checked |
| Messages to a device after a kill of the bot | They come again until the bot uses the next token. | Checked |

## Not tested

- A real client. All owners in the proofs are the same library as the bot. A fault that both sides share would not show. [hand-test.md](hand-test.md) is the test for this.
- A server with federation, a proxy with TLS, or real delays.
- Loss of power. A `kill -9` does not lose what the system has not yet written to the disk. The database syncs at each commit.
- Edits, deletes, replies, reactions, files, a room upgrade, a sync with a gap. They belong to later milestones.
- Whether goolm is right in itself. We know of no audit.
