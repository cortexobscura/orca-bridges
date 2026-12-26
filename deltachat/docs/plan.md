# plan: delta chat to orca bot

The owner writes in Delta Chat. The Orca bot "kali" answers there. This plan needs the owner's approval before anyone writes code.

The main idea against upstream changes: **use few calls, trust no event, and let CI find a change before we take it.** The bridge uses 17 methods and 10 message fields. All of them are the same in core v2.49.0, v2.56.0, v2.65.0 and v2.73.0.

Marks for each claim about Delta Chat:

- **[run]**: checked with the official macOS arm64 binaries on 2026-12-26. The sha256 of each one matched its GitHub release.
- **[read]**: checked in the source. Without another name, it is `chatmail/core` v2.73.0.
- **[assumed]**: not checked. The first milestone or an open question covers it.

No live message was sent for this plan.

## 1. architecture

There are two processes:

- `kali-delta`, the bridge, in Go. launchd or systemd starts it.
- `deltachat-rpc-server`, the official core. It is a child of the bridge. It has the keys and the messages, and talks to the relay.

The Orca CLI runs for a moment for each call, as in kali.

| package | work |
| --- | --- |
| `cmd/kali-delta` | the commands `run`, `setup`, `pair`, `status`, `post` and the service commands |
| `internal/deltachat` | starts the child, makes the rpc calls, has the contract |
| `internal/orca` | the Orca CLI, copied from kali |
| `internal/bridge` | the gate, the queue, the state, the texts |
| `internal/service` | the native service, copied from kali |

**From the owner to the bot.** Phone, relay, core database. The bridge lists the message ids of the owner's chat and finds a new one. It reads the message and checks the sender. It saves the message in its state file, and reacts with 👀. Then it sends the text to the bot as an Orca question.

**From the bot to the owner.** The bot replies to the question. The bridge reads the reply from its Orca mailbox. It cuts the text into parts and saves them in its outbox. It gives one part at a time to the core. The core encrypts and sends it, and tries again when the network is away.

One goroutine owns the state, as in kali. All others make one outside call and hand back the result.

## 2. the rpc client

### methods

Each parameter and result type of these methods is equal in the four releases. **[run]** Parameters go by position only. A call by name is refused. **[run]**

| method | why | when a release drops it |
| --- | --- | --- |
| `get_system_info` | version at the start, then a sign of life | no upgrade |
| `get_all_account_ids`, `is_configured` | find the one account | no upgrade |
| `get_contact_encryption_info` | the key of the owner, see section 4 | no upgrade |
| `create_chat_by_contact_id` | gives the 1:1 chat with the owner | no upgrade |
| `start_io` | go online | no upgrade |
| `get_message_ids` | **the source of truth for new messages** | no upgrade |
| `get_message` | read one message, and the state of our own | no upgrade |
| `send_msg` | send text, as a reply | no upgrade |
| `send_reaction` | 👀 and the bot's reactions | works with no reactions |
| `get_next_event_batch` | wake up at once | works, but looks only each 30 seconds |
| `get_connectivity` | show in `status` and the log if the relay is away | works, `status` says "unknown" |
| `add_account`, `set_config`, `add_transport_from_qr` | setup only | the running bridge does not care |
| `get_chat_securejoin_qr_code`, `set_config_from_qr` | make and withdraw the invite link | the running bridge does not care |

"No upgrade" means: the contract check is red, and we stay on the pinned version until the code is changed. The pinned binary never changes, so nothing can go missing in a running bridge.

We never call `init_transports`. It lets the core add up to three public relays by itself. **[read: configure.rs:247, autorelay.rs:24]** `add_transport_from_qr` adds only the relay that we name. **[read: qr.rs:762]**

### events

- `IncomingMsg` only means "look now". Its fields `chatId` and `msgId` are used in `pair` alone.
- `IncomingReaction` (`chatId`, `contactId`, `msgId`, `reaction`) is the only source for the owner's reactions.

The bridge ignores all other events. The core keeps 10,000 events and then drops the oldest. **[read: events.rs:30]** A lost event costs us at most 30 seconds, because the bridge also reads the list by itself.

This also avoids `get_next_msgs` and `wait_next_msgs`. Both are deprecated since 2026-04. **[read: jsonrpc api.rs:642, 672]**

### fields

- `Message`: `chatId`, `fromId`, `text`, `viewType`, `isInfo`, `isForwarded`, `downloadState`, `timestamp`, `state`, and `quote.text`. The types are equal in the four releases. **[run]**
- `MessageData`, to send: `text`, `quotedMessageId`. Equal. **[run]**
- `get_system_info`: `deltachat_core_version`.

A missing required field is an error, never a zero value. The message is then not handled, and the bridge stops with a clear text. Only `quote` may be empty. Unknown fields, events and enum values are ignored.

Config keys: `bot=1`, `displayname`. With `bot=1`, the core does not cut long texts that arrive. **[read: tools.rs:139]**

### transport and limits

- One JSON object for each line, on stdin and stdout. Logs go to stderr. **[read: rpc-server main.rs]**
- The server works on calls at the same time, so answers can come in another order. A waiting event call does not block others. **[run]** The client matches answers by id, and sends one message at a time.
- Each call has a deadline of 30 seconds, except the event call.
- One line can have at most 16 MiB. The client drops a longer line and goes on. The call for it then reaches its deadline. After three such tries the message counts as too large, and the owner is told.
- The child gets a small fixed environment, umask 077, and its own process group. Stderr goes to the log, cut to a fixed size.

### when the child dies or hangs

- **It dies.** All waiting calls fail. The bridge starts it again after 1 second, then 2, up to 60. The state and the Orca side go on.
- **It hangs.** `get_system_info` runs each 30 seconds. After two missed deadlines the bridge closes stdin, sends SIGTERM after 10 seconds, and SIGKILL after 10 more.
- **The bridge dies.** The child sees the end of stdin and exits by itself. **[run]** So no orphan keeps the account.
- **Two at once.** A second server on the same folder refuses to start. **[run]** The bridge then waits and tries again.
- **Wrong checksum.** The bridge refuses to start the binary, and stops.

## 3. the contract check

`internal/deltachat/contract.json` lists what section 2 names: methods with parameters and results, fields with types, events, enum values. We write it by hand.

`cmd/core-check` runs `deltachat-rpc-server --openrpc` and compares:

- **red**: a method, field, event or enum value of ours is gone; a type, the order or the number of parameters is different.
- **yellow**: the text of one of our methods now says "deprecated".
- **ignored**: everything new that we do not use.

`internal/deltachat/pin.json` has the version and one sha256 for each of the four platforms. It is built into the bridge. The bridge checks the binary against it at each start.

Two CI places use the check:

- Each pull request checks the pinned binary.
- `core-watch.yml` runs each day. When there is a new release, it downloads the binary and checks the digest from GitHub. Then it runs the contract check and the tests of section 8 that need the real binary. It writes one issue for that release: green, yellow or red, the differences, and the "breaking" lines of the changelog. This job alone may write issues. It cannot write code.

The schema cannot show a change in behaviour. That is why the watch job runs the real tests too.

**How the pin changes.** `make pin VERSION=v2.x.y` writes the new version and digests. That is a normal pull request, and the owner merges it. Nothing updates by itself. Before the service takes a new core, the operator stops it and copies the data folder, because the database may not open in an older core. **[assumed]** We update about once a month, or at once for a security fix. The core had four releases between 15 and 21 December 2026.

The lowest version we accept is v2.70.0. Since then the core drops unencrypted messages. **[read: CHANGELOG 2.70.0]**

## 4. trust

### pairing

1. The operator stops the service and runs `kali-delta pair` on the Mac.
2. It prints an invite link and a random code of 8 characters. Both are good for 10 minutes.
3. The owner opens the link in Delta Chat, and sends the code as the first message.
4. The contact that sent the right code, in a 1:1 chat, is the owner. The bridge saves this and withdraws the link.

The code is needed because the link alone is weak. Anyone who has the link can use it, more than once, until it is withdrawn. **[read: securejoin.rs, token.rs]** The code was only on the screen of the Mac. Five wrong codes end the pairing.

The link and the code go to the terminal only, never to the log.

### what identifies the owner

The bridge saves three values:

- the **contact id** of the owner in the core database;
- the **key fingerprint** of the owner;
- the **key fingerprint** of the bot's own account.

**A message counts only when `fromId` is the owner's contact id, `chatId` is the 1:1 chat with that contact, and `isInfo` is false.** Name and address are never used.

### why another sender cannot fake it

- The core drops a message that is not encrypted and signed. "Encrypted" means here: it also has a valid signature. **[read: receive_imf.rs:402, mimeparser.rs:997]**
- The core finds the contact by the fingerprint of the key that made the signature, not by the address. **[read: receive_imf.rs:904-980, contact.rs:1043]** Another key gives another contact id, also with the same name and address.
- One kind of message, for the invite handshake, may pass with no signature. It gets a contact with an empty fingerprint, so it is not the owner. **[read: receive_imf.rs:402, contact.rs:1043]**

So `isVerified` and `showPadlock` are not needed. Our code replaces the first, and the core itself does the work of the second.

**One gap, and how we close it.** The contact id is a number in a local database. An earlier core update gave contacts new ids when it changed to keys. **[read: sql/migrations.rs:36, 621]** A new, empty database also starts to count again. So at each start the bridge asks for the encryption info of the saved contact, and compares both fingerprints. If one is different, it stops and asks for a new pairing. It takes only the hex blocks from that text, because the words can change.

What stays: whoever has the owner's unlocked phone or key is the owner.

### other cases

| case | what happens |
| --- | --- |
| a message from another person | no answer, no reaction, no question to the bot; one log line with the contact id |
| the owner writes in a group with the bot | ignored, because the answer would go to the group |
| an unencrypted message | the core drops it; the bridge never sees it |
| a second device, or a restored backup, of the owner | same key, so nothing to do **[assumed]** |
| the owner's address or relay changes | same key, so same contact **[read: receive_imf.rs:979]** |
| a new account or a new key | a stranger; run `pair` again on the Mac |
| the owner edits a message after the bridge took it | the edit is ignored |
| a forwarded message | goes to the bot marked as "information, not an order" |
| an image, file or voice | the text of it goes to the bot, with a note that a file was left out; with no text, the owner is told "text only" |

Deletes, credentials and access changes need a confirmation in Orca. As in kali, this is a rule in the text that the bot gets. The bridge cannot enforce it.

## 5. delivery

### the durable record

`state.json` is written as in kali: a new file, sync, rename, sync of the folder. It has the pairing, the handled message ids, a floor, the queue, the open and late questions, and the outbox.

New messages are the ids in the chat that are above the floor and not handled. Message ids only grow. **[read: sql/tables.sql, AUTOINCREMENT]** The code message of the pairing is the first floor. A message that is not fully downloaded waits for the next look.

### a crash at each step

| the crash comes | after the restart |
| --- | --- |
| before the message is saved | the list shows it again |
| after the save, before the question | it is in the queue, and is sent |
| while the question goes to Orca | nobody knows if it arrived; it is **not** sent again, and the owner is told |
| while the bot works | the bridge also reads old mail and the chat, and finds the answer |
| after the answer is saved, before `send_msg` | it is in the outbox, and is sent |
| during `send_msg` | see below |
| after `send_msg` | the core has it in its own queue and sends it |

`send_msg` takes no id of ours, so a second call would send a second message. Before each call, the bridge saves the highest message id of the chat. After a crash it looks for its own message (`fromId` 1) with the same text above that id. If it is there, it was sent. If not, it is sent now.

The outbox keeps an item until its `state` is 26 or 28 (delivered or read). 24 means failed. The core gives up after about six tries on a working connection. **[read: smtp.rs:489]** Then the bridge logs an error and tries one more time after 10 minutes. This item can arrive two times. That is better than a lost answer.

Two small gaps stay. A power cut can lose the last write of the core, because it syncs less often than we do. **[read: sql.rs:765]** The check of `state` finds this. And a crash of the core between two of its own writes can leave a message that never goes out. `status` shows an item that waits for more than 10 minutes.

### when something is down

- **The bridge or the Mac is down.** The relay keeps messages for 30 days, says its own info page. **[read: cm.dctui.me/info.html, 2026-12-26]** After the start, messages up to 24 hours old go to the bot as one bundle, with their times. For older ones the owner is told to send them again. Nothing is dropped in silence.
- **Orca is down.** As in kali: the owner is told one time, the messages wait, and then they go as one bundle.
- **The relay is down.** The core tries again by itself. **[read: scheduler.rs:648]**

### double answers

- One question is open at a time. Each Orca question id is answered one time, and then removed in the same write that fills the outbox.
- A late answer counts for one day.
- A lock on the state file and the core's own lock stop a second bridge on one Mac. Nothing stops a copy on a second Mac. The move in section 7 covers that.

### long answers and limits

- An app cuts a text for display after 38 lines of 100 characters. **[read: constants.rs:132, tools.rs:79]** So a part has at most 3,000 characters and 30 such lines.
- An answer has at most 5 parts. Then comes a note that it was cut. The first part is the reply to the question.
- The relay software allows 60 messages a minute and 10 at once by default. A reaction is also a message. **[read: chatmail/relay 51f049c, config.py:31]** The values on cm.dctui.me are **[assumed]** to be the same.
- The bridge sends at most one message each 2 seconds. Over the limit the relay says "450", and the core tries again. **[read: chatmail/filtermail, outbound.rs:76]**

## 6. what comes from kali

We copy from kali, and the commit message says so.

| from kali | what we do |
| --- | --- |
| `internal/orca/*` | copy with no change |
| `internal/bridge/state.go` | copy; add the pairing, the floor and the new outbox item; remove server and channel |
| `internal/bridge/offline.go` | copy; one owner, no names |
| `internal/bridge/bridge.go` | copy the loop, the target, the mail and the late answers; replace the server calls |
| `internal/bridge/config.go` | copy the strict reader; new, smaller fields |
| `internal/bridge/text.go` | copy the JSON body, the `@` escape, `KALI_SILENT` and `KALI_REACT`; new instructions for a private chat; new limits for parts |
| `internal/bridge/post.go` | copy, as `kali-delta post` |
| `internal/service/*` | copy; new label; add a systemd user unit for Linux |
| the test files of these | copy, with a fake Delta Chat side |
| `Makefile`, `.github/workflows/check.yml`, `release.yml` | copy; `release.yml` stays disabled |

**Left out:** `internal/kallisti`, `internal/github`, `members.go`, most of `hear.go` (mentions, names, unaddressed messages), `cmd/orca-probe`, and the filter for calls to the whole channel. From `hear.go` we keep only the short wait that joins messages sent close together.

**The token filter** is still in work in kali. We copy it when it is merged there. It does not block us, because this chat is private and encrypted. The bot is still told to send no secrets.

The bridge uses the same bot as kali, but its own chat and its own mailbox terminal in Orca. The two bridges share nothing.

## 7. accounts and data

All is in `~/.config/kali-delta/`, mode 0700:

| path | content | secret |
| --- | --- | --- |
| `config.json` | the bot id, the workspace, limits | no |
| `state.json` | pairing, record, waiting texts | yes |
| `accounts/` | the core's folder: private key, relay password, messages in plain text | **yes** |
| `core/<version>/` | the pinned binary | no |

Files have mode 0600. The core made its files with 0600 and its folder with 0700 under umask 077. **[run]** The bridge refuses to start when the folder is open to others.

`kali-delta setup` makes the account one time, from `DCACCOUNT:cm.dctui.me`, with `bot=1`. The test accounts live in another folder and never in this one.

**Backup.** Stop the service, copy the whole folder to an encrypted place, start it again. The state and the database belong together, so we never copy only one. A copy of the files needs no rpc call. Do this after pairing and before each core update.

**Move to another Mac.** Stop and uninstall the service on the old Mac. Copy the folder. Rename it on the old Mac, so that it cannot start there. Install on the new Mac, and set the new Orca workspace. No new pairing is needed. Two running copies would both answer.

**Unused accounts.** The relay software deletes an account with no login for 90 days by default. **[read: chatmail/relay 51f049c, config.py:37]** A bridge that is off for longer can lose its account.

## 8. tests

1. **Fake rpc server.** A small Go program on stdin and stdout. It can answer in another order, answer late, send a line that is too long, hang, die, and drop a field. It runs all rows of the crash table. It runs in each pull request.
2. **Real binary, no network.** Start, version, contract, errors, lock, end of stdin, file modes. It runs in each pull request, on Linux. The macOS binary is checked by hand before a pin change.
3. **Real binary with the relay.** Two new test accounts for each run: one is the bot, one plays the owner with `secure_join`. Pair, text, reply, reaction, a stranger, and a kill of the child and of the bridge. It runs in `core-watch.yml` and by hand with `make live`, never in a normal pull request. It has no stored password.
4. **Interop with the owner's own client.** A list of about ten steps in `docs/interop.md`, done by hand by the owner: pair, text, long answer, reply, both ways of a reaction, an edit, a second device. We write down the client and its version. We do it before the first real use, and again when a core update is yellow or changes one of these paths.

CI jobs as in kali: `build`, `test`, `lint`, `gosec`, `vuln`. New: `contract` (test 2) and `core-watch`.

## 9. milestones

Each one is a small pull request. The owner merges it.

1. **Prove the path.** The pin, the small client, and `cmd/delta-probe`. *Done means:* on cm.dctui.me, a test account pairs by link and code. A third account with the same name is ignored. Three messages sent while the child was killed arrive one time each. Text, reply and reaction arrive in the owner's real client. The result is in `docs/design.md`. **If the contact id or the list does not work as sections 4 and 5 say, we stop and change the plan.**
2. **Contract and CI.** `contract.json`, `core-check`, the CI jobs, `core-watch.yml`. *Done means:* v2.73.0 is green, and a contract with a removed field such as `showPadlock` is red. The watch job wrote one issue in a test run.
3. **Orca code.** Copy `internal/orca` and its tests. *Done means:* the tests pass, and a diff to kali shows only the module path.
4. **Setup and pair.** The config, `setup`, `pair`, `status`, the check of the fingerprints. *Done means:* tests cover a wrong code, a late code, a stranger, a changed key and a new database.
5. **Record and gate.** The state file and the list of new messages, with no bot yet. *Done means:* each crash row before the question passes with the fake server.
6. **Question and answer.** The loop with Orca, the outbox, the parts, the 👀. *Done means:* all crash rows pass, and one real question gets one real answer.
7. **Outages.** Orca away, child away, late messages, `kali-delta post`. *Done means:* each case of "when something is down" has a test.
8. **Service.** launchd, systemd, the log, backup and move. *Done means:* it starts at login on macOS, and a reboot in the middle of a question loses nothing.
9. **Interop and first real use.** *Done means:* the owner finished the list of test 4, and the bridge ran for one week with no lost and no double message.

After that: the token filter, files and images, voice, groups.

## 10. risks, alternatives, open questions

### risks

- **A change in behaviour with the same schema.** The real tests in the watch job are the answer. They cannot find everything.
- **A core update that changes contact ids.** The start check finds it. The cost is a new pairing.
- **An old pin.** A new client of the owner may stop working with an old core. The daily issue keeps us from falling far behind.
- **The bot has the owner's tools.** A stolen, unlocked phone can give orders to it. The confirmation in Orca limits the worst.
- **One relay.** If cm.dctui.me is away, the chat is away. This is a choice: more relays mean more places that see who writes to whom.
- **The relay does not check all incoming mail for encryption**, says its info page. The core does, so we do not depend on the relay.

### rejected

| alternative | why not |
| --- | --- |
| a Go or Python library for Delta Chat | it changes with each upstream change; the loop in `rpc-client-go` ignores the error of `StartIo` and ends with no error when the event stream fails **[read: v2/deltachat/bot.go:71, 90, at 4fdaae6]** |
| `get_next_msgs` and `last_msg_id` | deprecated; a second record beside ours |
| events as the source of truth | they are lost at a crash or an overflow |
| the owner's address in the config | an address is not a proof |
| pairing by link alone | the first one with the link wins |
| code made from the OpenRPC file | hundreds of types for 17 calls; each release would change it |
| automatic core updates | this is how the earlier bot broke |
| `export_backup` of the core | one more call, and it does not have our state |

### open questions for the owner

1. **Is a short code after the invite link fine?** It is one more step at pairing. *Recommendation: yes.*
2. **What does your reaction on a message of the bot do?** *Recommendation:* the bot gets it as information with your next message. It starts no work, and it is never a "yes". The bridge can miss a reaction while it is down.
3. **Which client do you use, and on which core version?** We need it for milestones 1 and 9. *Recommendation:* name one client as the one we test.
4. **How old may a message be and still start work?** *Recommendation:* 24 hours. kali has 10 minutes, but a private chat is not a busy channel.
5. **What are the send limits of cm.dctui.me, and may GitHub's machines make test accounts there each day?** *Recommendation:* keep the default limits, and allow it. If not, test 3 runs only by hand on your Mac.
6. **Do you want read receipts?** *Recommendation:* no. The 👀 already says that the bridge has the message, and this saves one more method.
