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

A person also did the test with a real client, Sable v2 on Tuwunel 2.1.1, on 2026-12-27: all steps were right, see [hand-test.md](hand-test.md).

`make live` runs the proofs on Tuwunel. `make test` runs the same ones, except the restart of the server, on a small homeserver in the test process, and CI does that for each pull request. CI also runs `make live` for each pull request that touches this folder, `core/` or the modules, and the proofs against the newest image each day.

## The six proofs

For these six, each kill was done 10 times: 167 runs, 0 failed. The last run of all proofs on Tuwunel, with one or more runs of each kill, was on 2026-12-28: 193 proofs, 0 failed.

| # | What | Result |
|---|---|---|
| 1 | The right master key pairs. A short key, a key with one other letter, the key of another user, a key that the server swaps in its first or its second answer, and an old key after a reset pair nothing. | Checked by program, and by hand with Sable v2: the right key and one with another letter, see [hand-test.md](hand-test.md) |
| 2 | A message of a signed device passes. These do not: an unsigned device, a forged sender, an event that is not encrypted, a forwarded key, a changed master key, a second event with the same place in the encryption, a device that the owner removed, also when its keys or its name come back, an edit, a notice, an emote, a sticker, a state event. | Checked |
| 3 | Each device of the owner is trusted by the same chain of signatures, also after the owner resets the identity and pairs again. Nothing marks a device as "verified" by hand, and a device with such a mark is refused. A newly signed device passes, also when the homeserver does not tell of it. | Checked |
| 4 | The bot's key goes to the signed devices of the owner. A third member and an unsigned device get nothing, also when they ask for the key. After a pairing and after each change of the devices, the next answer has a new key, so a removed device cannot read it. A device that comes back after its removal gets none. | Checked |
| 5 | Three messages that were sent while the bridge was dead arrive one time each, after a `kill -9` at each of 10 steps. A read or a write of the database that fails saves no token, and the messages arrive after a new start. | Checked |
| 6 | An answer whose send was killed at one of 3 steps arrives one time, also when the homeserver was restarted or killed between. | Checked |

To see that the proofs can fail, I broke the code in more than 200 ways, one at a time, on the small homeserver: no transaction, the token saved first, failed queries ignored, a new transaction ID for each try, any trust accepted, and so on. A proof or a test failed each time, with one exception: `AllowKeyShare`, which refuses each request for a key. No request gets that far, because the filter before it lets only encrypted messages of the owner in, and the filter has a proof.

## The rules that follow from the facts

1. Pair with the pasted master key. Do not use the emoji verification of the library.
2. Let the library work on the to-device messages of one sync in **one database transaction**. Save the token last.
3. After a failed read or write of the database, end the process and start again from the disk. The library only logs some of these errors, and its memory is then ahead of the database.
4. Give the library only the encrypted to-device messages that are from the owner. Never answer a request for a key.
5. Accept only the trust state "cross-signed verified", and nothing above it. Compare the owner's master key with the paired one at each message and at each send.
6. Remember the signing key of each device of the owner that was removed, and never trust it again. See "A removed device".
7. Save the transaction ID of an answer before the send, and use the same one for each try.

## What the plan assumed

| The plan | Result | Evidence | Status |
|---|---|---|---|
| A crash at any step is covered by the order "work, `state.json`, token" | **False.** It loses keys. With one transaction it is true. | see "The saves" | Checked |
| Emoji verification works in Tuwunel 2.x | **The server carries it, the library fails.** To-device: both sides showed the same emoji, but the exchange never ended well. In a room it never got as far as the emoji. | see "The pairing" | Checked |
| Tuwunel keeps transaction IDs over its own restart | **True**, after a normal restart and after a kill. The second try gives the same event. | "6 with a restart of the homeserver between" | Checked |
| How long Tuwunel keeps them | With no limit. | Tuwunel `src/service/transaction_ids/mod.rs` | Source |
| The server names the transaction of an event to the device that sent it | **True.** But the bridge does not need to look: the second try is enough on this server. | "6 killed after", with `unsigned.transaction_id` | Checked |
| The place in the encryption is needed against old messages that come back as new, and is easy to have | **True.** The library refuses a second event with the same place. But it lets the same event pass again, with its old ID, at any time. So the bridge must remember the highest index of each session once it forgets event IDs. Each message has `Session` and `Index` for this. `state.json` has that record now, with a floor, see "The way in of the bridge". | "2 the gate"; `crypto/sql_store.go:761` | Checked |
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

Sable v2 warned when the key of the bot had changed (by hand, 2026-12-27). At which moment and with which words was not written down, so the owner still compares the key after each new setup.

`SignUser` alone gives the trust state "cross-signed verified" for each device that the owner has signed ("3 one signature chain"). The library's verification is not needed for it.

## A removed device

The library keeps a device that is gone, with a mark, and still finds it by its key. It does not look at the mark when it tells the trust state. It also keeps the signature of the device, and knows it by the **key** of the device and not by its name. All this is a way in for a thief who has the keys of a lost phone and a new login of the account, for example by the password:

- to write with the keys of the phone, after the owner logged it out
- to bring the keys of the phone back as the keys of the new login. It then counted as signed, and got the key of the next answer.

- to log in under the **old name** of the phone, which a login may ask for, and to upload its old keys with the old signature. An honest homeserver takes this, and the signature is still valid.
- to upload other keys under the old name before the bot looks. The library then keeps the **old** keys and only marks the device with "device key mismatch". It does not look at this mark either when it tells the trust state.

To delete the signature is not enough, because the thief can bring it again. So the bot remembers the signing key of each device of the owner that was removed or that has the mismatch mark, in the table `orca_removed_key` of `crypto.db`:

- It is written in the same transaction as the new list of devices, in `PutDevices` of our store. All ways of the library to ask for devices end there. A kill leaves both or nothing, and with nothing saved the same sync comes again.
- The same transaction deletes the key of the answers, so the next answer has a new one, also when the bot was killed right after it.
- The gate looks into the table before it looks at the trust. The library asks our store for each signature (`IsKeySignedBy`), and for a key in the table the answer is no. So it does not matter how a signature came back, and a send does not give such a device a key.
- Nothing takes a key out: no restart and no new pairing. At a new pairing the thief could still be in the list with a valid signature. Only a new folder of the bot starts with an empty table.

The proofs are "2 a device that the owner removed", "2 the old keys come back under the old name", "2 other keys come under the old name" and "2 killed after a removal". They look at once, after a restart and after a new pairing.

What it costs:

- **A device that is missing from one good answer stays refused**, also when the homeserver made a mistake. The owner must log it out and in anew, which gives it new keys. The refusal has a reason of its own, `Removed`, so that the bridge can tell the owner ("2 devices that are missing in one answer").
- An answer that names **no** device of the owner would refuse all of them for good. The bot takes it for a fault: it changes nothing and saves no token. So when the owner has logged out everywhere, the bot stands still until there is a device again. In this time it also sends nothing: it remembers in the table `orca_no_device` that the last answer named none, also over a restart, and asks again at each sync ("4 no answer while the owner has no device").
- A damaged entry of a device in one answer, for example one with no identity key or with another device ID in it, counts as a missing device: this device stays refused too. (Found in a review. There is no proof for it.)
- An honest device that logs in again under its **old** name with new keys is refused for good, also when the owner signs it. The library never replaces the keys of a device that it knows. The reason is then `UnknownDevice`. Clients normally get a new name at each login. (Found in a review on Tuwunel. There is no proof for it.)
- A message that was written before the removal and is read only after it is refused too.

What it cannot stop:

- **A removal that the bot never saw.** If the thief brings the old keys back under the old name before the bot asks, for example while the bot is off, the answer looks the same as before the removal. The phone is then still a signed device.
- **A thief who comes back first after the owner logged out everywhere.** The bot saw that no device was left, but it cannot tell this from a fault of the homeserver, so it remembered no key. When the thief then logs in under the old name of the phone and brings its old keys, before the owner has a new device, the phone is trusted again: it can write, and it gets the next answer. The thief needs a login of the account for this, so a changed password stops it. When the owner comes back first, the phone is remembered and refused. (Found in a review on Tuwunel. There is no proof for it.)
- **A homeserver that hides the removal.** The bot knows the devices of the owner only from the homeserver.

In all three cases only a new identity of the owner and a new pairing help. So after the loss of a phone, change the password first and then log the phone out: without the password, the thief gets no new login.

**The first send after a start had a window, which is closed.** `Send` looks only at what the bot has saved. The owner can have logged out everywhere while the bot was off, or the process ended before it saved that the homeserver had named no device. The key of an answer would then go to the devices that the bot still knows, and one of them can be a lost phone. So `Send` refuses with `ErrNoSync` until one `Next` had a good end since `Open`. The first `Next` of a run does not wait for news, so an answer is not held up. The proof is "4 no answer before the first sync of a run". It has both cases, a first sync that fails, and a first batch that was not saved.

**A change with no answer had a window too, which is closed.** The bot could hear in a later sync that the devices of the owner had changed, and then get no answer to its question about them. `Next` ended with an error, but `Send` still worked, with the old key that a removed phone has. Now the bot saves in `orca_no_device` that the devices are not known, before it asks. `Send` refuses with `ErrNoneNamed` until an answer names a device, also after a kill. The proof is "4 no answer after a change of the devices, until a good answer".

## A device that is not known yet

A refused event can mean that the homeserver has not told of a new device. So the bot asks for the devices of the owner, and saves no token before it has a good answer.

- One answer that is newer than the batch decides about the whole batch.
- A device that is still not signed after an answer stays refused for 30 seconds with no new question. So one device that writes all the time costs one question in 30 seconds. It does not hold the token.
- For another device, the bot asks at once, but not more than one time in 2 seconds. The batch waits for that. A flood of new devices makes the bot slower, and no more.
- **Left over:** a device that wrote before it was signed, was then signed, and writes again within the 30 seconds is refused, but only if the homeserver also says nothing about the signature. Tuwunel 2.1.1 told of it each time in the proofs.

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

### A database that fails

The library only logs some errors of the database, and goes on. Its own logger does not see those of a query for one row: `dbutil/connlog.go:96` reports no error there. An earlier version of this file said that a failed write saves nothing, but for such queries this was not true. A failed write of the message index was taken for a bad message, and a failed read of a session lost the room key.

Now the bot sees the errors between Go's `database/sql` and the driver (`watch.go`). There each query of each store passes, whichever function of the library made it. The first error ends the use of the client: no commit, no token. No row is not an error. The proofs force it with triggers and with a table that is away, and a test does it for each kind of query and for both stores.

What this cannot see is a value that is whole for the database and wrong for the library, such as a damaged key.

### Work that the library starts by itself

A goroutine or a request inside of the transaction would be a danger. All places in the library where the encryption starts one:

| Place | When | Why it is safe |
|---|---|---|
| `machine.go:560` | a request for a room key | Only encrypted messages get to the library, so it never starts. The filter is there two times, in the raw answer (`mend.go`) and before the library (`sync.go`). Without the first one, `TestWhatStays` fails. "4 who gets the keys of the bot" stays right also without both and without `AllowKeyShare`. |
| `machine.go:902` | repair of one-time keys | Only from the upload, which is outside of the transaction. Its context has ended, so it stops at its first request. |
| `decryptolm.go:194` | an Olm session that is broken | Replaced by a callback that only makes a note. The work is done after the commit, for the owner alone. |
| `keysharing.go:58`, `sharing.go:65` | when we ask for a key or a secret | We never ask. |

As a second wall, the HTTP client refuses each request while the transaction is open, and the sync then fails.

## The library

| Question | Answer | Status |
|---|---|---|
| Why a commit and not v0.34.0 | v0.34.0 does not have "fix assorted security issues" (`36ac916ec6`, 2026-12-17). One of them: a later `m.room.encryption` event could make a room count as not encrypted. `b434381db8` (2026-12-21) also stops a false session key from replacing a better one. | Source |
| First upload of keys whose answer is lost | The private keys are on the disk before the upload. `Setup` sees its own key on the homeserver and goes on, also after one more start. | Checked |
| When to go back to a release | With the first one that has both. Releases come around the 16th of a month. | |
| No cgo | It builds for macOS and Linux on arm64 and amd64 with `CGO_ENABLED=0`. | Checked |
| Does it refuse messages without trust | No. It decrypts and tells the trust state. The gate is ours. | Checked |
| Who gets keys by default | Each device of each member. `SendKeysMinTrust` is set to "cross-signed verified". | Source |
| New device of the owner | It passes when it is signed, see "A device that is not known yet". | Checked |

## Tuwunel 2.1.1

| Question | Answer | Status |
|---|---|---|
| First cross-signing keys of an account | No password. | Checked |
| Other keys for the same account | It asks for the password, and refuses a wrong one. | Checked |
| Sync with a wait of 0 | It took 5 seconds. Tuwunel raises each shorter wait to `timeout_min` under `[global.client.sync]`, and the default is 5000 ms. At 0 it answers at once, and at 500 after half a second. The test container sets 0. `client_sync_timeout_min` under `[global]` is the older name. Version 2 still takes it, but not both names in one file. | Checked. That both names in one file are refused: docs of Tuwunel |
| Many logins with a password from one address | It refuses them after a while with `M_LIMIT_EXCEEDED`. The test container has a higher limit. | Checked |
| Messages to a device after a kill of the bot | They come again until the bot uses the next token. | Checked |
| A change of the members that ended a batch | It comes again, with the same event ID, as `state` of the next batch. The bridge must know that it had it, or it leaves out the first text after somebody has left. It keeps the IDs in the memory. When it starts again between the two batches, that text is left out, and the owner hears of it. | Checked, "9 a third person, and the bot out of the room" |

## For the bridge later

- A context that ends while the key store works makes the client useless. So no short timeout for one `Send` or `Next`.

## Setup and pairing of kali-matrix

The proofs with 7 and 8 at the front run the commands of the real program, in the small homeserver and on Tuwunel. Only the terminal and the client of the owner are not real.

| Question | Answer | Status |
|---|---|---|
| Can the bot choose the name of its device | Yes. So setup saves a new name, then the keys, then logs in under this name, and then saves the token. A stop at any place goes on with the same device and leaves no second one. | Checked, with a `kill -9` at 8 steps |
| When is a store lost | A login with a token always had a store before. When the store is not there, is empty or is of another device, it is lost, and the bot gets a new device. No answer of the homeserver decides this. | Checked |
| What happens to the old device | It is logged out with its own token, or with the password when the token is lost. Until then its name stays in `login.json`, and `status` tells of it. When `login.json` **and** `crypto.db` are lost, nothing here knows its name: setup only says how many other devices there are. | Checked |
| A login that the homeserver has ended | Setup logs in under the same name with the same store. Tuwunel has forgotten the keys of the device then, so setup uploads the same ones again. The identity stays the same, and the pairing too. | Checked |
| Does a second pairing need the key again | It needs an answer. The bot shows the key that the owner proved last to this identity of the bot, and asks if the owner has reset the identity or lost a device since then. Only a typed `no` takes this key, and then the homeserver must show the same one. A pasted key counts as a paste, and anything else asks again. The key is in `crypto.db`, in the table `orca_proved_key`, so this also works without `state.json`. | Checked |
| Why the question | An earlier version took the last key with no question when the homeserver showed it. After a reset, a homeserver can lie, and a thief with the password and the old private identity keys can upload the old identity again. The bot would then have paired with the key of the thief. Only the owner knows of the reset. | Checked, "8 the last key comes back after a reset", on Tuwunel with a real second upload |
| Why not take the signature of the bot for that | The bot also signed each older key of the owner. A homeserver could show such a key again after the loss of `state.json`, and a thief can have it. | Checked, "8 an old key comes back when the state file is lost" |
| What if the bot is killed with open invites, or after a join | All invites of a batch are in `state.json` before the token of the batch, and before a join. The homeserver does not tell of an invite again after the token. The next `setup` or `pair` leaves the rooms and refuses the invites. | Checked, at 5 steps with two invites |
| What if the homeserver names an invite two times | The bot takes each room of a batch one time. It never leaves the room of a pairing that is saved for an invite to that room. | Checked, "8 an invite that is named two times" |
| What if the homeserver does not take the refusal of an invite | The bot does not say that it refused it. The room stays in `state.json`, and the next `setup` or `pair` tries again. It does not stop a pairing. `joined_rooms` says nothing about an open invite, so after a failed leave the bot also asks with a sync that has no token. Only a room that is in neither answer is left. That sync takes no waiting key away. | Checked, "8 a homeserver that does not take the refusal of an invite" and "8 a failed leave loses no message" |
| How can `status` look at the key store with no lock and no change | It reads `crypto.db` and its `-wal` into the memory until both stay the same over two rounds, and sqlite works on that copy. With `mode=ro` sqlite would write to the `-shm`, and with `immutable=1` it would not see the `-wal`, where all is after a kill. It checks the pages, the name of the device, that the pickle key opens the account, and that the master key is the one in `login.json`. | Checked, also beside a process that writes all the time |
| Which devices of the owner does `status` count | Those that the paired master key stands behind, as in the answer of the homeserver now, without those in `orca_removed_key`. With none, `Send` would refuse. | Checked |

## The way in of the bridge

The proofs with 9 at the front run the loop of the bridge from the homeserver to `state.json`, with the rest of it switched off.

| Question | Answer | Status |
|---|---|---|
| How does the bridge know that it had a message | By its session and its index in the encryption. The homeserver can change neither, but it can change the time, and bring an event again. No session is ever forgotten, also none whose messages were refused or given up. | Checked |
| Can made up events fill the record or push something out of it | They push nothing out. There is room for 1,000 sessions that only had refused or given up events. When these are full, no session is new any more: the bot goes on with the ones it knows, tells the owner, and the owner pairs again. A homeserver can force that, and so can somebody with the password of the owner. An honest one needs 1,000 sessions whose key never came. | Checked, "9 a message that was given up comes back" |
| Can one event stop the loop | It could, and a stranger with any account could send it. The library reads an answer as a whole. A message to the device of the bot with a text in the place of its content made each sync fail, before and after a restart. Now the bot reads the raw answer first (`mend.go`), takes out what the library cannot read, with the same parser, and hands on only the parts that it uses. The log has the number of what is left out. | Checked, "9 a stranger sends what nobody can read", on Tuwunel, and with each kind of value at 31 places of an answer |
| What if a fault hides a message of the owner, or a new member | For an event of the room that could be one of these, a stand-in stays. For a message, the owner hears that one could not be read. For a member, the bot asks who is there. When the state of the room has such a fault, the room counts as not right. | Checked |
| What else stopped the library | A state event with no `state_key` made it panic. A room state with no member made a wrong query, which ended the use of the key store. Both came again after each start. Only a homeserver can send them, and both are changed before the library sees them. | Checked |
| Can a stranger send so much that no answer gets through | They could. Tuwunel puts all waiting messages for a device into one answer. 9,200 messages of 60 KB, sent in about a second, made it bigger than the 512 MB that the library reads, and it came again after each start. The library also gave one answer 180 seconds in all, and the bridge 60 seconds. Now the answer is read as a stream (`stream.go`), and what nobody needs never stays in the memory. The time limit is 60 seconds in which nothing comes. | Checked, "9 a stranger sends more than any answer can have", on Tuwunel with 550 MB |
| Which messages to the device stay | Only those with the type `m.room.encrypted` that the homeserver says are from the owner, up to 1 MB each. No key of the owner is lost by that. A room key comes in no other type and has a few KB. The library refuses a key when the sender in the encryption is not the sender outside of it, and the gate wants a device of the owner. The owner is known from `config.json`, also before the pairing. So a real encrypted session of a stranger does not get into `crypto.db` either. | Checked, "9 a stranger sends sealed messages with anything in them" and "2 a forged sender" |

| What does a pairing do to the one before | Until the new one is saved, nothing. The token of each batch stays in the memory, and the store keeps the old one. So a pairing that is stopped leaves all messages for the bridge. The keys are saved at once, because the homeserver gives them only one time. | Checked, "9 a pairing that ends early takes nothing from the old one" |
| What if the key of the word comes late | The pairing says that a key is missing, and goes on when it is there. | Checked |
| Where is the floor | At a word that the terminal shows and the owner writes into the room. In the session of the word, all up to its index is old. Every other session whose key the bot has at that moment is closed. The time of the homeserver plays no part. | Checked, "9 a text from before the pairing comes back as a new one" and "9 the same, from another device" |
| What does the floor not see | A session whose key **and** text the homeserver both held back until after the word. The bot has no sign of it. So nothing but a test text and the word belongs into the room before "paired". | Source |
| What is the order of the saves | The keys, in one transaction. Then `state.json` in one write: the record, the queue, what waits for a key, and what the owner must hear. Then the token. After a kill the batch comes again, and the record knows what was taken. | Checked, with a `kill -9` at 8 steps |
| Does Tuwunel give a gap back | Yes, all of it, with `/messages` from `prev_batch` back to the last token. The bridge reads at most 500 events, and stops at the word. A gap that is deeper is told to the owner. When the homeserver gives no answer, the token waits for 5 minutes, and then the gap counts as lost. | Checked |
| A message whose key comes later | It waits in `state.json`, and holds back the ones after it for 30 seconds. After that they go on without it. After 10 minutes the bot gives up, but it looks for the key once more before that, because the key can have come while the bridge was off. Then it tells the owner, at most one time in 10 minutes. What it could not tell in that time is in `state.json`, and it tells it after that. A text without its key at the first look is taken one time, also after a kill. | Checked |
| An edit or a delete | Within the quiet time of 6 seconds, the message does not go to the bot, and neither does what was written within seconds of it. This also goes for a message that waits for its key. The owner is told. The new text of an edit is never used. An edit counts only when its text is from a signed device of the owner. But the homeserver can write `m.relates_to` in the clear beside a real text, and the library takes it over when the encrypted part has none. So it can make a real text look like an edit: then this text and the one that it names are left out. A delete is not encrypted, so the homeserver can make one up too. It can only stop messages with both, and not make one. | Checked |
| A third person in the room | The bridge takes nothing until the room has only the owner and the bot again. What was written in that time is not taken later. The bot asks who is there at the start, and at each sign of a change. That answer can be newer than the batch: the join and a text are in one batch, and the leave is in the next one. So a batch must also show by itself that everybody else is gone, and what comes before the last change in it is not taken. The owner hears of that. | Checked, "9 a third person, and the bot out of the room" |
| The clock is set back | The times that lie in the future become now, so nothing waits longer than it would have from the start. | Checked, with a clock of the test |
| The owner has another master key | Nothing is taken. The room gets no word about it, because `Send` refuses too: its key could go to whoever made the new identity. The log and `status` show it. | Checked, "10 who is not heard, and who reads nothing" |
| A full disk | Nothing goes on after a save that failed. The next start gets the same batch. | Checked, with a folder that takes no file |

What limits each answer:

| Answer | Who can make it big | What stays in the memory |
|---|---|---|
| each one | | One value has at most 1 MB, a text in it too, and 200 levels. 64 MB stay in all. With more than that the answer is an error, and the log says that it is too big. |
| sync, messages to the device | any stranger | nothing of a stranger, see above |
| sync, invites | any stranger, with as many rooms and as much state as they like | The name of the room and who invited. 100 of strangers and 100 of the owner from one answer. The others are not refused, and their number is in the log. |
| sync, joined rooms | who is in the room. The bot joins only what the owner invites it to | The events. The homeserver limits how many one answer has. |
| sync, the rest | | Of the changed devices, only if the owner is one of them. Of left rooms, only the one of the pairing. No presence, no account data, no receipts. |
| `keys/query` | anybody can sign a key of the owner, if the homeserver shows that | the keys of the owner and the bot, with the signatures of these two |
| `messages` | who is in the room | 100 events are asked for at once, and 500 in all |
| `state` | who is in the room | the events, up to the 64 MB |
| one event | who wrote it | 1 MB |

Known limits:

- When somebody comes and goes within one batch, the bridge takes nothing that is before the leave, also what the owner wrote before the join. All the time that the bridge was off is one batch. The owner is told to send it again.
- The homeserver can hold the bridge with an answer that comes a few bytes at a time, because the time limit is for a standstill. Nobody else can, and the log shows nothing while it lasts.
- A homeserver can stop messages: it can leave them out, delete them, give no answer, send answers that are not JSON or too big, or fill the record. It cannot make one. It cannot bring one two times to the same pairing, as long as `state.json` is there.
- Somebody with the password of the owner can also fill the record, or send more than 64 MB of messages to the device as the owner. In the first case the bot takes nothing from new sessions until the next pairing, and in the second it takes nothing at all.
- A stranger can take the one-time keys of the bot. Until the bot has uploaded new ones, a new device of the owner cannot send it a key, and the owner hears that a message could not be read.
- A stranger can make an answer slow. The bot must read all of it, and the texts of the owner in it come after that. When the program ends before that, it begins again.
- `crypto.db` grows with each encrypted session, and nothing cleans it yet. A stranger adds nothing to it, but the homeserver, or somebody with the password of the owner, can add sessions.
- `state.json` grows by about 90 bytes for each session of the owner, which is one for about 100 messages.

## Orca and the way out

The proofs with 10 at the front run all of the bridge, with a fake Orca that is a program of its own. The tests of `internal/bridge` do the same with a clock of the test: `TestKilledAnywhere` ends the bridge at each side of each save, each call to Orca and each send, 78 places, and starts it again.

| Question | Answer | Status |
|---|---|---|
| What stops a wait for the homeserver | A result of Orca, as long as the homeserver has not begun to answer. The sync after that does not wait and is not stopped, so a slow answer always gets through, and what goes out is not older than what the homeserver knows. | Checked |
| When is a question sent | After the quiet time, a good look at the mailbox and the chat, and one more sync. When the homeserver is away for a minute, the bridge goes on without that sync. An edit or a delete that comes after it is too late. | Checked |
| A kill around a question | It is saved as open first. With no ID of Orca after a new start, nobody knows if the bot has it. It is not sent again, and the owner is told. An answer to it cannot be matched and is not sent. | Checked, "10 the bridge killed when orca has the question" |
| A kill around an answer | The question goes and all parts of the answer come in one write. Before it, the next start reads old mail and the chat again. After it, each part has its transaction ID. | Checked |
| Does the owner get a part two times | Not while the homeserver knows the transaction ID. The proofs with 6 show that Tuwunel does after a kill and a restart. How long it does is not known, so after a long time it is "at least one time". | Checked for that time |
| A kill while the bridge waits for mail | The program of Orca that waits lives on, for up to 30 seconds, and gets the answer in place of the new bridge. Orca then has it as read. So the bridge reads all mail again 45 seconds after each start, and also before it tells the owner that no answer came. That Orca gives new mail to the oldest wait is read in its program, and was not run. The fake Orca does it. | Checked, "10 an old wait for mail takes the answer" |
| Who is in the room at a send | The bot asks before each event, and then only encrypts and sends it. **The window:** somebody can come between that answer and the moment when the homeserver takes the event. That is one request, or a few when a new key goes out first. They see that the bot wrote, and a reaction, and can read no text: the key goes to the signed devices of the owner alone. | Checked, "10 a third person while the bot works", but for the window |
| What is not encrypted | The names of the events that the bot answers: the first part of an answer, and a word of the bridge about one message, have in the clear which event they reply to. The form of the encryption wants that. And the 👀 on a message of the owner. Clients expect a reaction in the clear, so the homeserver sees that the bot took a message, and could make such a reaction up. An emoji that the bot answers with can be a yes or a no, so it goes as an encrypted text. | Checked |
| Can the text of the owner be more than data | It goes to Orca through the input of the program, never as an argument. In the question it is JSON on one line, with no `@`, after the instructions. | Checked, "10 a question and its long answer" |
| An answer that is too big | A part has at most 16,000 bytes, which JSON can make two times as long and the encryption a third longer. That is less than the 65,536 of an event. After 5 parts the last one says that the answer is cut. If the homeserver still refuses an event for good, the owner is told. | Checked |
| Nothing can go out for a day | What waits is dropped after that, and the owner is told when the bridge can write again. | Checked |
| Orca hangs | Each call has a limit. The bridge takes messages meanwhile, and a stop ends the call. A send is the exception: a stop waits for it for up to a minute. | Checked, "10 orca hangs" |

## The service

`make service` runs the real program with the real launchd or systemd of the user, under a name of its own, with the small homeserver and the fake Orca. CI does that for both. The proofs with 11 end the bridge with `SIGTERM`, as both service managers do, in the small homeserver and on Tuwunel.

| Question | Answer | Status |
|---|---|---|
| A stop or a restart in the middle of a question | Nothing is lost and nothing comes two times. A send to Orca that has begun ends first, and its ID is saved. So after a stop in order, the bridge always knows if the bot has the question, which it does not after a kill. | Checked at the 10 moments of the table below, "11 the bridge stopped ..." |
| The answer comes while no bridge runs | The next start reads it. What the owner wrote meanwhile goes to the bot after that. | Checked, "11 the bridge restarted while the bot works, and the answer comes between", and with launchd and systemd |
| A stop when the homeserver has an answer, and has not said so yet | The answer stays in the outbox, and the next start sends it with the same transaction ID. | Checked, "11 the bridge stopped while the homeserver takes an answer" |
| The homeserver is off at login | The bridge stays on and tries again, with at most a minute between two tries. | Checked, "11 the homeserver is off at the start", and with launchd and systemd |
| When does the service stay off | When only a command of the owner can repair it: a setup that is not complete, no login, no pairing that fits the keys of the bot, a key store that is lost or of another device, wrong content of `state.json`, `login.json` or `crypto.db`, a login that the homeserver refused three times in a row, a copy of the folder that runs. After each other error it starts again 30 seconds later. That is also so for everything that a repair of `config.json` alone can end, and such a try makes no request to a homeserver. | Checked, `TestServiceEnds` and `TestWhatStopsTheService` |
| The homeserver refuses the login one time | The bridge stays on, and asks again after 30 seconds, and after 270 more. A good sync begins the count again, and another error does not. A stop in the pause works at once. | Checked, `TestLoginRefused...`, "11 the homeserver refuses the login one time", "11 the homeserver has ended the login" and "11 the bridge stopped in the pause after a refused login" |
| What counts as a damaged `crypto.db` | The codes 11 and 26 of sqlite (corrupt, not a database), and an account or cross-signing keys that the database gives and the library cannot read. Each other error can pass: busy, disk, full, cannot open. A `crypto.db` of a newer version is also tried again, because the newer program makes it right. | Checked, `TestOpenDamaged...`, `TestPassingErrorIsNoDamage`, `TestLoadedValue` and `TestDamageByCode` |
| Which paths systemd refuses | The path of the program can have no quote and no backslash, also when they are escaped. `install` refuses them before it ends anything. | Checked with systemd in the review, and `TestInstallFromAPathThatSystemdRefuses` |
| How soon does launchd start a bridge again | Not before 30 seconds after its last start, also when it is asked with `kickstart`: that call then waits. So `start` takes a service whose bridge has ended out of launchd and puts it in again, which starts it at once. | Checked with launchd |

## Each rule and its proof

A name with a number is a proof in `matrixtest`, on Tuwunel with real encryption. A name with `Test` is a test with a homeserver or an Orca of the test.

### A kill at each step

Each proof kills the process of the whole bridge with `SIGKILL`, and then looks at its files: a kill at another moment is a proof that fails. A new start must then give the owner one 👀 and one answer, and the bot one question. `TestKilledAnywhere` does the same at each side of each save and each call, with a clock of the test.

| The kill comes | After the new start | Proof, "10 the bridge killed ..." |
|---|---|---|
| before the message is saved | the batch comes again | "before a message is saved" |
| after the save, before the token | the batch comes again, and the record knows the message | "after a message is saved, and before the token" |
| after the token, before the question | it is in the queue, and is sent | "after the token, and before the question" |
| while the question goes to Orca | it is not sent again, and the owner is told | "right before the question goes to orca", "when orca has the question" |
| while the bot works | the bridge reads the old mail, and else the chat | "while the bot works, and an old wait has the answer", "while the bot works, and only the chat has the answer", "with an answer that is read and not saved"; and "10 an old wait for mail takes the answer" |
| after the answer is saved, before the send | it is in the outbox, and is sent | "after the answer is saved, and before its send" |
| during the send | it is sent again, with the same transaction ID | "during the send, before the key goes out", "during the send, before the text goes out" |
| after the send, before that is saved | the same, and the homeserver knows the ID | "after the send, and before that is saved"; with a restart of the homeserver too: "6 with a restart of the homeserver between" |

The proofs with 5 and 9 kill at 10 and 8 smaller steps of the way in, such as between the hash of a key and the key.

### Who is heard, and who can read

| Rule or case | Proof |
|---|---|
| only the paired room; only encrypted; only a signed device; no second event at the same place | "2 the gate" |
| only the owner | "2 a forged sender" |
| a key that was forwarded | "2 forwarded keys" |
| a key from a backup or from a file | **No proof of its own.** The bridge has no code that brings one in. The gate also takes only the source "direct", but no proof needs this condition: without it, "2 forwarded keys" is still right, because the mark for forwarded keys (`ForwardedKeys`) stops them |
| the chain of signatures, and the pinned master key | "3 one signature chain for each device, also after a reset", "8 a changed master key" |
| only a new text; not the own ones of the bot | "2 what is not a new text"; the own ones are left out before the gate, and each proof with an answer would see a loop |
| a message counts one time | `TestRecord`, `TestBatchTwice`, "9 a message that was given up comes back" |
| the key of the answers goes to signed devices of the owner alone; no request for a key is answered | "4 who gets the keys of the bot", and `TestWhatStays` for the filter |
| a new signed device works at once | "2 the gate", "3 two new devices, and a question that fails" |
| an unsigned device, also one that a thief or the server added: no order, one word for each device, it reads nothing | "10 who is not heard, and who reads nothing", `TestWhatTheOwnerHears`, "2 a forged sender" |
| the owner resets the identity | nothing goes in, the log and `status` say it: "10 who is not heard, and who reads nothing". Nothing goes out: "3 one signature chain for each device, also after a reset". Pair again: "8 a changed master key". The plan wanted a word in the room. There is none, because its key could go to whoever made the new identity |
| an event that is not encrypted | one line in the log: "10 who is not heard, and who reads nothing" |
| a message of another person | "2 a forged sender", "9 a third person, and the bot out of the room" |
| the homeserver brings an old event again | "2 the gate", "9 a text from before the pairing comes back as a new one" |
| it drops, delays or reorders | A late key: "9 the key of the word comes late", `TestKeyComesLater`. **A message that it drops for good cannot be tested: nothing shows it** |
| it makes up a delete | `TestTakenBack`: it can stop a message, and never make one |
| it changes the marks around a message, such as "this is an edit" or "this is a reply" | **No proof.** It can make a text look like an edit, and stop messages with that, see "An edit or a delete". The bridge does not use what a message replies to |
| a name, a picture and `is_direct` are never used | **No proof.** No code of the bridge reads them |
| the bot asks for no key itself | **No proof.** No code of the bridge does it |
| the log line about a message of another person | **No proof of its own.** The plan wanted a hash of the ID in it. It has only the reason |
| it names no device of the owner, or fewer | "4 no answer while the owner has no device", "2 devices that are missing in one answer" |
| it stands in the middle at the pairing | "1 a homeserver that shows another key pairs nothing". That the owner compares the key of the bot is a step of a person |

### The room

| Rule | Proof |
|---|---|
| one direct, encrypted room; the bot leaves any other | "8 the rooms that are not right, and then the right one" |
| only invites of the owner, and only while `pair` runs | the same, and "9 an invite while the bridge runs" |
| a refused invite gets one line in the log, and the bot writes nothing into that room | **No proof.** The bridge can write only into the paired room |
| never a text that is not encrypted | each proof with 10 looks at this for each event. `Put` has no way for a plain text, whatever the homeserver says of the room |
| a third person joins or is invited: nothing in or out until they are gone; the members are read again after a gap | "9 a third person, and the bot out of the room", "9 a third person whose invite nobody shows", "10 a third person while the bot works", `TestThirdPerson`. They come and go in one batch: `TestWhoIsThere`, `TestChangeThatComesAgain`. The plan wanted one word in the room when they come. There is none until they are gone, because nothing goes out while they are there. `status` shows it |
| a homeserver that hides a member | **Cannot be tested as "seen": the bot has no other source.** The member reads nothing: "4 who gets the keys of the bot" |
| another device of the bot reads nothing, and `status` counts it | "10 who is not heard, and who reads nothing" |
| a room that was upgraded: the owner is told one time, the bridge does not follow, `status` says it | "10 the room is replaced by a newer one", `TestRoomIsReplaced`. The old room still works, if the owner and the bot can both write there. If the bot cannot, no word, 👀 or answer comes, and only the log and `status` say it. The plan said "stops there", but what the owner writes there passes the same gate, and a homeserver could make the upgrade up to stop the bridge |
| the room is lost: the owner left, or the bot was banned or is out | "10 the owner leaves the room", "10 the bot is banned from the room", "9 a third person, and the bot out of the room"; the outbox stays for a day: `TestRoomIsLost` |
| a homeserver that forgets the room | **No proof of its own**, because Tuwunel has no way to ask for that. For the bridge it is the same answer as "the bot is out" |
| nothing from before the pairing | "9 a text from before the pairing comes back as a new one", "9 the same, from another device" |

## Not tested

- More than the steps of [hand-test.md](hand-test.md) with a real client. All owners in the proofs are the same library as the bot. A fault that both sides share would not show there. That test was with `matrix-probe`. `kali-matrix` itself was first used on 2026-12-28, in Sable v2 with a real homeserver and a real Orca bot: the setup, the pairing, one question and one answer worked. Later that day it ran as the service on macOS, real questions got their answers through it, and the owner did steps 3 to 8, 10 and 11 of [interop.md](interop.md#results). Steps 9 and 12 are not done, and steps 1 and 2 were not done again on that version.
- A server with federation, a proxy with TLS, or real delays.
- Loss of power. A `kill -9` does not lose what the system has not yet written to the disk. The database syncs at each commit.
- What a real client does after a room upgrade: if it still lets the owner write in the old room, and if it invites the bot into the newer one.
- How a notice of the bot looks in Sable beside a normal message: nobody wrote it down.
- The service with a real login at macOS. That launchd starts it when the file is loaded is checked, and launchd does this at each login. With systemd, a new start of the systemd of the user was checked one time by hand. A shutdown of the computer was not tried.
- A disk that is really full or broken. The proofs make them up.
- Whether goolm is right in itself. We know of no audit.
