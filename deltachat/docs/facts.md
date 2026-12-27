# Delta Chat facts for a bot on core v2.73.0

Date: 2026-12-26. Core tag v2.73.0, commit `2ff20ffb`. Relay source: chatmail/relay `51f049c9`.
Binary: `deltachat-rpc-server-aarch64-macos`; its sha256 `5dc66b33…bb7a` matched the GitHub release digest before the first run.

- **Checked** means that I saw it in an experiment (E) or in a run of a core unit test (T).
- **Source** means that I read it in the code at the tag, but did not run that case.
- **Assumed** means neither.
- Paths are in chatmail/core unless they say `relay`. `rpc` means `deltachat-jsonrpc/src/api.rs`.
- The live tests used throwaway accounts on the relay cm.dctui.me. All experiments ran on macOS arm64. The Linux binaries were not run.

## The rules that follow from the facts

1. Accept a message only if `chatId` is the paired chat **and** `fromId` is the paired contact **and** `isInfo` is false. Never use the address.
2. Core tells the bot about a message once. After each start, and after `EventChannelOverflow`, read the chat and compare it with the bridge's own record.
3. For a send: save the highest message id of the chat, then send. After a restart, look for the same text above that id. Repair what stays at `state` 20 with `resend_messages`.
4. Withdraw the invite at the end of the pairing and at each start. Always make a new link and withdraw that one.
5. Set umask 077 before the child starts. Core does not protect its files.

## 1. Account

| Question | Answer | Evidence | Status |
|---|---|---|---|
| How to create one | `add_account`, `set_config(bot,"1")`, then `add_transport_from_qr("dcaccount:cm.dctui.me")`. It took 1.0 s. It also starts I/O. The address and password are random, and the relay makes the account at the first login. | E; `src/configure.rs:193`; `src/qr.rs:773` | Checked |
| Set `bot` before the transport? | Yes. Without it, core added two chats of its own (welcome and saved messages). With it, there were none. | E; `src/stock_str.rs:1214` | Checked |
| What `bot=1` changes | New chats are accepted without a request; long texts are not cut; `IncomingMsg` waits for the full download; the send rate limiter is off; `Auto-Submitted` is set, so the owner sees `isBot`; the bot does not ask for read receipts. | `src/receive_imf.rs:1166,858,2223`; `src/tools.rs:139`; `src/smtp/send.rs:30`; `src/mimefactory.rs:1159`; `src/config.rs:608` | Checked, except limiter and receipts (Source) |
| Start and stop | `start_io` and `stop_io` return at once and give no "ready" event. `start_io` returns null even when there is no network. | E | Checked |
| What is stored | `accounts.toml` (account list), `accounts.lock`, and `<uuid>/dc.db` with `-wal`, `-shm` and `dc.db-blobs/`. `dc.db` holds the messages, contacts, private key, relay password, invite tokens and send queue. | E | Checked |
| File modes | Core sets none. With umask 022, `dc.db` was 0644 and the folders 0755. With umask 077 they were 0600. A backup file was 0600 (umask was 077). | E | Checked |
| Portable? | Yes. A copy of the stopped folder at another path, and `export_backup` + `import_backup` into a new folder, gave the same bot flag, contact id, chat id and message ids. Moving to another machine or OS was not tested. | E | Checked on one machine |
| Side effect of a backup | `export_backup` sets `bcc_self=1` in the source account and leaves it on. | `src/imex.rs:577,717` | Source |
| Is the server a second copy? | No. With `bcc_self=0` (default) core deletes each message from the relay after the download. `dc.db` is then the only copy. Two machines on one account would split the messages. | E: `ImapMessageDeleted` after each message; `src/receive_imf.rs:762` | Checked (the split is Assumed) |
| Can core add other relays by itself? | Only if the account was made with `init_transports` without an account link. With `add_transport_from_qr`, `autorelay` stays off. | `src/configure.rs:210,247`; `src/autorelay.rs:152` | Source |

## 2. Pairing

| Question | Answer | Evidence | Status |
|---|---|---|---|
| The calls | Bot: `get_chat_securejoin_qr_code(account, null)`. Owner: opens the link (`secure_join`). It took 2.2 s for the bot and 2.6 s for the owner. | E | Checked |
| Events at the bot, in order | `ContactsChanged` (10), `MsgsChanged` (chat 10, info message), **`SecurejoinInviterProgress` {contactId 11, chatId 10, chatType "Single", progress 1000}**, `ContactsChanged` (11), `MsgDelivered` for a hidden message. | E | Checked |
| How the bot knows it is complete | `SecurejoinInviterProgress`. The only value is 1000. It comes after core has checked the secret and the fingerprint. The owner's side gets 400, then 1000. | `src/securejoin.rs:44,628,667`; E | Checked |
| If the bot dies before it handles this event | The event does not come again. The contact and chat exist, so the bot must look for them (`get_contact_ids`, `get_chat_contacts`). With an open invite it cannot tell from this alone who the owner is. | E: no such event after a restart | Checked (event); the rest Source |
| Is the contact id stable? | Yes, after a restart, a folder copy and a backup import. The id belongs to the key. If the owner makes a new profile without a backup, there is a new key and a new id, and a new pairing is necessary. | E; `src/contact.rs:957` | Checked; new profile Source |
| Key fingerprint call | There is no structured one. `get_contact_encryption_info` gives a text with both fingerprints; `make_vcard` gives the public key; `check_qr` on the own link gives the own fingerprint. The contact id is enough. | E | Checked |
| One use only? | No. A second account joined with the same link after the owner did, and got its own contact and an open chat. No limit or expiry field exists. | E; `src/token.rs:26` | Checked |
| Withdraw | `set_config_from_qr(<own link>)`. It removes **all** contact invites of the account. A later join gave no progress event, only the warning "invalid auth code". `check_qr` changes from `withdrawVerifyContact` to `reviveVerifyContact`. | E; `src/qr.rs:842`; `src/token.rs:99` | Checked |
| Danger | The same call on a withdrawn link makes it valid again. A new link that is withdrawn at once removes all invites, and this can be repeated. | E; `src/qr.rs:869` | Checked |

## 3. Trust

| Question | Answer | Evidence | Status |
|---|---|---|---|
| How to know that a message was encrypted and signed | Core drops every message that is not both. If a normal message is in the database, it passed. There is no field for this now. | `src/receive_imf.rs:402`; `src/mimeparser.rs:996`; T `test_thunderbird_unsigned`, `test_kd_other_key_same_addr` | Checked |
| How to know that the paired key signed it | `fromId` comes from the fingerprint of the valid signature, not from the address. So `fromId` = paired id means that the paired key signed it. | `src/receive_imf.rs:474,960`; T | Checked |
| Can a forged From get the same contact id? | No. A message signed by another key, with the owner's address inside and outside, got another contact id and another chat. | T `test_kd_other_key_same_addr` (written for this task) | Checked |
| Is the address safe to use? | No. After that message both contacts showed the **same address**. Core itself warns against lookup by address. | T; `src/contact.rs:871` | Checked |
| Can an unencrypted message arrive in the chat? | No. Core ignores it, and this relay also refuses it: `523 Encryption Needed`. | T; E | Checked |
| Does the relay stop a forged From? | Yes: `554 From header does not match envelope sender` and `553 Unauthorized use of sender address`. It cannot see the From inside the encrypted part. | E | Checked |
| Can strangers write to the bot? | Yes. Each one gets an open chat and an `IncomingMsg` event. After `block_contact` there was only `MsgsChanged`, and `get_fresh_msgs` did not list it. | E | Checked |
| Can the owner's `fromId` come in another chat? | Yes. The owner can add the bot to a group. The event had the owner's `fromId`, but another `chatId`. Others can read that group. | E | Checked |
| Forwarded text | `isForwarded` is true for text that another person wrote. The owner signed the forward, not the content. | `rpc types/message.rs` | Source |

## 4. Missed messages

| Question | Answer | Evidence | Status |
|---|---|---|---|
| Sent while the bot is off | `IncomingMsg` comes after `start_io` (1.9 s). The relay page says that messages stay 30 days. | E | Checked (30 days: relay page) |
| Killed after core stored it, before the bot handled it | **No event after the restart.** The message is in the database with `state` 10. | E, SIGKILL | Checked |
| Calls that find it (not deprecated) | `get_message_list_items(account, chat, false, false)`: all messages of the chat. `get_fresh_msgs(account)`: only `state` 10, newest first. | E | Checked |
| Which one to trust | The message list against the own record. `get_fresh_msgs` is a good shortcut, but it is empty when the chat is muted, after `marknoticed_chat`, and for each message after `markseen_msgs`. A send or reaction by the bot did not change it. | E | Checked |
| Is the highest handled id enough as a record? | No. A large message has a low id but can be complete later than a newer one. Record each id. | E: id given at the first part, `IncomingMsg` 0.6 s later | Checked; the overlap itself Assumed |
| `markseen_msgs` | Sets `state` 16 and sends a read receipt: the owner sees that the bot read it (`mdns_enabled` is 1). | E | Checked |
| Lost events | The event queue holds 10,000. Then the oldest are dropped and `EventChannelOverflow {n}` comes. An event that was read is gone. | `src/events.rs:30,75` | Source |

## 5. Partial messages, edits, deletes, quotes, reactions

| Case | What the bot gets | Evidence | Status |
|---|---|---|---|
| Large file (over 140,000 bytes) | First `MsgsChanged` with a new id, then **one** `IncomingMsg` when it is complete. Same id. | E; `src/download.rs:24` | Checked |
| Partly downloaded | `downloadState` is `Available`, and the text has a suffix such as ` [f.bin – 292.97 KiB]`. `get_fresh_msgs` lists it. Handle only `Done`. | E | Checked |
| With `download_limit` set | No `IncomingMsg` until the bot calls `download_full_message`. Default is 0 (no limit). | E | Checked |
| Edit | `MsgsChanged {chatId,msgId}` only. Same id, new `text`, `isEdited` true. No old text. The same event also comes for other changes. | E | Checked |
| Edit while the bot is off | `IncomingMsg`, then `MsgsChanged`; the first read already gave the new text. | E | Checked |
| Delete for all | `MsgDeleted {chatId,msgId}`. `get_message` then gives an error; `get_messages` gives `kind: loadingError`. | E | Checked |
| Delete while the bot is off | `IncomingMsg` and, 10 ms later, `MsgDeleted`. A `get_message` error after `IncomingMsg` is normal. | E | Checked |
| Quote | `quote.kind` is `WithMessage` (with `messageId`, `text`) or `JustText`. `parentId` is **not** a sign of a reply: core also sets it on a plain message. | E | Checked; `JustText` Source |
| Reaction on a bot message | `ReactionsChanged` and `IncomingReaction {chatId, contactId, msgId, reaction}`. | E | Checked |
| Reaction removed, or on another message | Only `ReactionsChanged`. Read `get_message_reactions`: `reactionsByContact`, or null when there are none. | E | Checked |
| Missed reaction | A reaction is not in the message list. After a kill, only `get_message_reactions` for each message shows it. | `src/reaction.rs:155,258` | Source |
| Send a reaction | `send_reaction(account, msgId, ["👀"])`: a **list**. A string gives error -32700. `[]` removes it. | E | Checked |

## 6. Sending

| Question | Answer | Evidence | Status |
|---|---|---|---|
| States | 19 draft, 20 pending, 24 failed, 26 delivered, 28 read. | `src/message.rs:1410`; E | Checked, except 24 |
| Delivered | `MsgDelivered {chatId,msgId}` and `state` 26. It means "the relay accepted it", not "the owner has it". | E; `src/smtp.rs:620` | Checked |
| Failed | `MsgFailed`, `state` 24, text in `error`. After a permanent SMTP error, or more than 6 tries with a connection. I did not cause one. | `src/smtp.rs:311,489`; `src/message.rs:2001` | Source |
| A later bounce | Not reported: a bounce is not encrypted, so core drops it. | `src/receive_imf.rs:402` | Source |
| No network | The message stays at 20 with no error and no `MsgFailed`; tries without a connection are not counted. It went out 0.8 s after the network and `maybe_network`. | E; `src/smtp.rs:445` | Checked |
| Length limit of a text | None found in core. The bot sent 9,894 and 120,000 characters, and got 9,895 in full. | E | Checked |
| A long text at the owner | The owner's app cuts it to 38 lines of 100 characters and adds `[...]`; "show full message" has the rest. So 9,894 characters became 3,662. Keep a part under about 38 lines and 3,800 characters. | E; `src/constants.rs:132`; `src/tools.rs:138` | Checked |
| Rate limit of the relay | Default in the source: 60 messages each minute, burst 10, then SMTP 450. The value on cm.dctui.me is **not known**: its info page does not say. I did not load-test it. | relay `chatmail.ini.f:15,18`; relay `test_1_basic.py:247` | Source |
| What core does at 450 | It waits 30 s, then longer, and sends again. It does not slow down first, because `bot=1` turns its limiter off. One edit or reaction is also one message. | `src/smtp.rs:349`; `src/scheduler.rs:621,652`; `src/smtp/send.rs:30` | Source |
| Does core itself send twice after a crash? | Yes, but the owner sees one. The relay accepted a message, the answer was lost, and the process was killed: core sent it again with the same Message-ID, and the owner's app removed the copy. | E | Checked |
| Double sends by the bridge | `misc_set_draft`, then `get_draft` gives the id **before** the send. Save it, then `misc_send_draft` (same id). After a crash: 19 = not sent, 20 or more = sent. A second `misc_send_draft` gives an error. A draft survives SIGKILL. There is one draft for each chat, so send one at a time. | E | Checked |
| A hole in core | SIGKILL just after `misc_send_draft`: 5 of 140 kills left the message at 20 **with no send job**. Core does not repair this after a restart. | E (offline copy); `src/chat.rs:2536,2538` | Checked |
| The repair | `resend_messages(account, [id])` made the job again. On a message that was already delivered, the owner still had one copy. So it is safe for an id that stays at 20 after a restart with a connection. | E | Checked |

## 7. The child process

| Case | What happens | Evidence | Status |
|---|---|---|---|
| stdin closed | It stops at once with code 0, also with an open `get_next_event_batch`. | E | Checked |
| Parent killed | The child ended within 1 s, because its stdin closed. No orphan. | E | Checked |
| SIGTERM, SIGINT | Code 0, at once. | E | Checked |
| stdout closed | Panic and abort (SIGABRT) at the next answer. | E | Checked |
| Second process on the folder | It tries for 3.1 s, then code 1 and "Delta Chat is already running" on stderr. The first one continues. | E; `src/accounts.rs:631` | Checked |
| SIGKILL | The lock is free at once and the next start works. The `accounts.lock` file stays; it has no meaning by itself. | E | Checked |
| Wrong folder | A folder with files but no `accounts.toml`: code 1. A missing or empty folder: core makes a **new empty** one with no error. Check that the account id exists. | E; `src/accounts.rs:92` | Checked |
| Bad requests | Unknown method -32601; wrong number of arguments -32602; wrong type -32700; error in core -1. A line that is not JSON gives -32700 with the id null. | E | Checked |
| Order of requests | Each line runs in its own task. Two requests without a wait between them have no fixed order. | `deltachat-rpc-server/src/main.rs` (receiver task) | Source |
| Network refused | `ConnectivityChanged`, warnings, and new tries with growing pauses. `get_connectivity` was 1000 (4000 = connected). The process does not end. | E | Checked |
| Connection silently dead (sleep, NAT) | `get_connectivity` still said **4000**. With `maybe_network`, a waiting message came after 15.7 s. Without it: 312.1 s, because core renews its IMAP wait every 5 minutes. A `maybe_network` call each minute would limit the delay. | E; `src/imap/idle.rs:21,113` | Checked |
| Version check | `--version` prints to **stderr**. `get_system_info` has `deltachat_core_version`. | E | Checked |

## The facts given to me, checked

| Fact | Result |
|---|---|
| `--openrpc` prints the interface | True: 175 methods. |
| `isVerified`, `showPadlock`, `isEncrypted`, `e2eeAvail`, `isKeyContact` are gone | True for 2.73.0. The changelog names 2.71.0 for all but `isVerified`, which was already gone in 2.65.0. |
| `get_chat_securejoin_qr_code_svg` is gone | True. `create_qr_svg(text)` exists. |
| `get_next_msgs`, `wait_next_msgs` are deprecated | True. The reason given: they return a message before it is complete. |
| The loop in rpc-client-go `bot.go` | True (Source, at `4fdaae6`): it ignores the error of `StartIoForAllAccounts`, and returns nil when the event call fails. |

## Decisions: what is unsafe or incomplete

No decision is impossible. Three need an addition.

1. **"Only the owner, paired by invite link"** is unsafe with the link alone. The link has many uses, and `bot=1` accepts every stranger. It needs rules 1 and 4 above. Someone who gets the link before the owner uses it can pair first, so the plan adds a code that only the operator's screen shows.
2. **"CI compares calls and fields"** does not see the two behaviours that matter most: that core drops messages that are not encrypted and signed, and that a bot gets `IncomingMsg` only for a complete message. Neither is in the OpenRPC output. The job needs a live test too, and a person must read the changes near `src/receive_imf.rs:402` at each upgrade.
3. **"The bridge keeps its own record of handled messages"** is necessary and must also cover sends (rule 3), or a crash can send twice or lose a reply.

Also: I found no downgrade path for `dc.db` in `src/sql/migrations.rs` (Source). Copy the stopped folder before an upgrade.

## Added by the review of the plan

| Question | Answer | Evidence | Status |
|---|---|---|---|
| Can an unsigned handshake message reach the owner's chat? | No. 20 messages with the owner's address and public key: 16 ignored, 4 in the trash, none in the chat. The encrypted but unsigned step `vc-request-pubkey` was not sent. | T; `src/securejoin.rs:431,491,682` | Checked; the last step Source |
| Where does a late message appear? | It gets a higher id than a newer one, and an earlier place in the list. | T | Checked |
| Is the rule of equal text right? | Yes. All items had the same text, and core was stopped 0 to 6 ms after `send_msg`: 1,943 times with SIGKILL and 1,958 times by the end of stdin. Each item was found exactly once. | E (offline copy) | Checked |
| How often did such a stop leave no send job? | 157 of 1,943 and 163 of 1,958. These stops were aimed at the send, so it is not the rate in real use. | E (offline copy); `src/chat.rs:2536,2538` | Checked |
| Does `resend_messages` take a waiting message? | Yes, although its comment says that it does not. | E; `src/chat.rs:4417`; `rpc:2336` | Checked |
| A waiting answer in a chat with a disappearing timer | It is deleted when the time is over, also when it was not sent. Its send job stays. `get_message` then gives an error. | T | Checked |
| How soon does `state` 24 come when the relay gives errors? | At the seventh try, after about 10 to 32 minutes. | `src/smtp.rs:458,489`; `src/scheduler.rs:652` | Source |
| Can a call finish after the client stopped to wait? | Yes. Each request has its own task. | `deltachat-rpc-server/src/main.rs` | Source |
| Can an id come back? | After a power cut, yes: core does not sync each write. | `src/sql.rs:765` | Source |
| Does an edit change `timestamp`? | No. | `src/chat.rs:2801` | Source |
| Are the calls the same in 2.49.0, 2.56.0, 2.65.0 and 2.73.0? | Yes, for all methods and fields that the plan names. | E, `--openrpc` | Checked |
| Does the timer of a received message start by itself? | No. It starts when the message is noticed or seen. `marknoticed_chat` starts it, and sends no read receipt for a message. | `src/receive_imf.rs:1848`; `src/ephemeral.rs:297`; `src/chat.rs:2996` | Source |

Not proven: the real send limits of the relay, `state` 24 in a live run, the Linux and Intel binaries, a move to another machine, and that a second device of the owner has the same key.

## Milestone 1: the path is proven

Date: 2026-12-26. `delta-probe live` ran on macOS arm64 with the pinned v2.73.0, between three new test accounts on cm.dctui.me. It took one minute and sent 14 messages and reactions, without the handshakes. Run it again with `go run ./cmd/delta-probe live`; it needs `sqlite3`.

| Point of the milestone | Result | How the probe knows |
|---|---|---|
| Pairing by link and code | Works | Both sides name the same two key fingerprints for the paired chat |
| A third account with the same name | Ignored | It joined first with the same link, and sent a text, then the right code after the pairing, then a text. The bot had all three. It paired with the other account, read none of the three as an order, and sent the stranger nothing |
| Three messages sent while the child was killed | Each arrived one time, in order | SIGKILL; each message was on the relay before the restart; the bot looked again for 5 seconds after the third |
| An answer that a kill left at `state` 20 | Arrived one time after `resend_messages` | After a restart, a newer message went out and this one stayed at 20. After the call, the owner had one copy |
| Text, reply and reaction | Work in both directions | Text, `quote.text` and `IncomingReaction` on both sides |
| The same in the owner's real client | Works | The owner did the whole list of `delta-probe echo` with the latest Delta Chat Desktop on 2026-12-26: link, code, text, reply, and reactions both ways. The exact version is not known. iOS was not tested |

`delta-probe echo` itself was tested with a test account that played the owner.

New facts from this work:

| Question | Answer | Evidence | Status |
|---|---|---|---|
| Which kills leave a message with no send job? | Nearly all of them come in the first millisecond after `send_msg`: 122 of 235 kills there, against 4 of 2,757 kills from 1 to 12 ms. These are kills aimed at the send, so it is not the rate in real use. | E (offline copy) | Checked |
| Can the owner write at once after opening the link? | No. Until the handshake is complete, `send_msg` gives error -1, "key is missing", and keeps no copy of the text. | E | Checked |
| Does a blocked contact give `IncomingMsg`? | No. | E | Checked |

## Milestone 2: the contract and the watch

Date: 2026-12-26.

| Question | Answer | Evidence | Status |
|---|---|---|---|
| Does core work the same on Linux? | Yes. The arm64 binary passed the contract, the tests with no network and the whole live test in a container. | E | Checked |
| Can an account move to another system? | Yes. Copies of stopped account folders from macOS worked on Linux, with the same keys. | E | Checked |
| Does an update of core keep the accounts? | Accounts that v2.72.0 had used worked with v2.73.0 in the live test. | E | Checked |
| Why did the handshake stop in two runs, with v2.72.0 and on GitHub with v2.73.0? | The other side of a new account was too fast. At the first connection of an account, core starts at the end of the inbox and never reads the mail that is there already. A request that comes before that is lost, and core does not send it again. | `src/imap/select_folder.rs:203`; E: two of two new accounts lost it when the link was used at once, and the server had one message at the first connection | Checked |
| Is it fixed in core? | Yes, on its main branch: commit `41a4c51d3` of 2026-12-22, "fetch messages that arrived before the first SELECT of a folder". It is in no release yet. The wait below can stay after that. | upstream git | Source |
| How to prevent it? | Show the link after the first `ImapInboxIdle` event. It came 0.8 s after the setup, and then the handshake worked. After this first time, mail that comes while the account is offline is read. | E | Checked |
| How to repair it? | Open the same link again. The handshake was then complete after 2.2 s. | E | Checked |

## Milestone 5: the service

Date: 2026-12-26. The built program ran as a real launchd agent on macOS 26 arm64, and as a real systemd user unit in an Ubuntu 24.04 container on arm64. It used new test accounts on cm.dctui.me, a temporary data folder with a label of its own, and a stand-in for the Orca CLI. Both systems gave the same results.

| Question | Answer | Status |
|---|---|---|
| Stop in the middle of a question, then start | The answer came while no bridge ran. The owner got it one time. A message that was sent in this time went to the bot | Checked |
| SIGKILL in the middle of a question | The service started the bridge again after 24 s (launchd) and 30 s (systemd). The owner got the answer one time | Checked |
| Stop during a send to Orca | The stop waited 6 s for the send. The question was sent one time, and its answer came after the next start | Checked |
| A bridge in a terminal, also of the version before the service | `install` and `start` are refused, and the terminal bridge goes on | Checked |
| The service comes on while a terminal bridge runs, as at a login | It gets no lock. It took over 27 s after the other one ended | Checked |
| A bridge in a terminal, or in a copy of the folder, while the service runs | Refused | Checked |
| Start at login | systemd: after a new start of the user session, the bridge ran. launchd: the agent has `RunAtLoad` and started when it was loaded; a real login was not done | systemd Checked; launchd Assumed |

Not tested: the service with a real Orca, a power cut, a sleep of the Mac under launchd, a move to another machine, and a week of use.
