# plan: delta chat to orca bot

The owner writes in Delta Chat. The Orca bot "kali" answers there. This plan needs the owner's approval before anyone writes code.

The main idea against upstream changes: **use few calls, trust no event, and let CI find a change before we take it.** The bridge uses 20 methods and 11 message fields, and one more of the message info. All of them are the same in core v2.49.0, v2.56.0, v2.65.0 and v2.73.0.

Marks for each claim about Delta Chat:

- **[run]**: seen in a test with the official macOS arm64 binary, or with core's own unit tests, on 2026-12-26. The details are in `facts.md`.
- **[read]**: checked in the source. Without another name, it is `chatmail/core` v2.73.0.
- **[assumed]**: not checked.

## 1. architecture

There are two processes. `kali-delta` is the bridge, in Go. launchd or systemd starts it. `deltachat-rpc-server` is the official core, a child of the bridge. It has the keys and the messages, and talks to the relay. The Orca CLI runs for a moment for each call, as in kali.

| package | work |
| --- | --- |
| `cmd/kali-delta` | the commands `run`, `setup`, `pair`, `status` and the service commands |
| `core/deltachat`, at the top of the repository | starts the child, makes the rpc calls, has the contract |
| `core/orca` | the Orca CLI, shared with kali |
| `core/mailbox` | the place for the next question, and the look at a question whose answer did not come by mail; shared with kali |
| `core/bottext` | the forms of the texts to and from the bot; shared with kali |
| `internal/bridge` | the gate, the queue, the state, the texts, the filter for secrets |
| `internal/service` | when the native service starts and stops; the work with launchd and systemd is in `core/service` |

**From the owner to the bot.** Phone, relay, core database. The bridge lists the message ids of the owner's chat and finds a new one. It reads the message and checks the sender. It saves the message in its state file, and reacts with 👀. Then it sends the text to the bot as an Orca question.

**From the bot to the owner.** The bot replies to the question. The bridge reads the reply from its Orca mailbox. It removes secrets, cuts the text into parts and saves them in its outbox. It gives one part at a time to the core. The core encrypts and sends it.

One goroutine owns the state, as in kali.

## 2. the rpc client

### methods

The types of all parameters and results are equal in the four releases. Parameters go by position only. **[run]**

| method | why | when a release drops it |
| --- | --- | --- |
| `get_all_account_ids`, `is_configured` | find the one account | no upgrade |
| `get_contact_encryption_info` | the key of the owner, see section 4 | no upgrade |
| `create_chat_by_contact_id` | gives the 1:1 chat with the owner | no upgrade |
| `start_io` | go online | no upgrade |
| `get_message_ids` | **the source of truth for new messages**, and the sign of life | no upgrade |
| `get_message` | read one message, and the state of our own | no upgrade |
| `send_msg` | send text, as a reply | no upgrade |
| `resend_messages` | repair an answer that the core keeps or gave up | no upgrade |
| `get_chat_securejoin_qr_code`, `set_config_from_qr` | make and withdraw the invite link | no upgrade |
| `maybe_network` | wake the connection after sleep | works, but can be deaf for 5 minutes |
| `marknoticed_chat`, `get_message_info_object` | disappearing messages, see section 5 | works, but the messages of the owner do not disappear on the computer |
| `send_reaction` | 👀 and the bot's reactions | works with no reactions |
| `get_next_event_batch` | wake up at once | works, but looks only each 30 seconds |
| `add_account`, `add_transport_from_qr` | setup only | the running bridge does not care |
| `get_config`, `set_config` | setup, and the name, avatar and bio at the start of `run` | works, but the profile stays as it is |

"No upgrade" means: we stay on the pinned version until the code is changed. The checksum fixes the version, so nothing can go missing in a running bridge.

We never call `init_transports`. It lets the core add up to three public relays by itself. **[read: configure.rs:247, autorelay.rs:24]** `add_transport_from_qr` adds only the relay that we name. **[read: qr.rs:762]**

### events

- `IncomingMsg` only means "look now". Its fields `chatId` and `msgId` are used in `pair`, and for the log line about a stranger.
- `ImapInboxIdle` means that the account is connected and has read its inbox. `pair` waits for it. After a start or a sleep, a question waits for it too, for a minute at most.
- `IncomingReaction` (`chatId`, `contactId`, `msgId`, `reaction`) is the only source for the owner's reactions.
- `ReactionsChanged` (`chatId`, `contactId`, `msgId`) comes for each change, also before each `IncomingReaction`. When the owner takes a reaction back, it is the only event **[run]**. So it makes the bridge forget the stored one.

The bridge ignores all other events. A lost event costs at most 30 seconds, because the bridge also reads the list by itself.

This also avoids `get_next_msgs` and `wait_next_msgs`, which are deprecated. **[read: jsonrpc api.rs:642, 672]**

### fields

- `Message`: `chatId`, `fromId`, `text`, `viewType`, `isInfo`, `isForwarded`, `isEdited`, `downloadState`, `timestamp`, `state`, and `quote.text`.
- `MessageInfo`: `ephemeralTimestamp`.
- `MessageData`, to send: `text`, `quotedMessageId`.

The types are equal in the four releases. **[run]** A missing required field is never read as a zero value: the bridge stops with a clear text. Only `quote` may be empty. Unknown fields, events and enum values are ignored.

Config keys: `bot=1`, `displayname`, `selfavatar`, `selfstatus`. The core keeps an avatar as it is up to 60,000 bytes and 512 pixels, so a GIF moves; it makes a still JPEG of a larger GIF, with no error. The other side gets the name and the avatar with the next message or reaction, and the bio with the next message. **[run]** With `bot=1`, the core does not cut long texts that arrive, and adds no chats of its own. **[run]**

### transport and limits

- One JSON object for each line, on stdin and stdout. Logs go to stderr. **[run]**
- The server works on calls at the same time, so answers can come in another order. A waiting event call does not block others. **[run]** The client matches answers by id, and sends one message at a time.
- Each call has a deadline of 30 seconds, except the event call.
- One line can have at most 16 MiB. The client drops a longer line, and the call for it ends at once with an error. For one message this counts like a refusal of core, so it holds neither the pairing nor the other messages.
- **One rule for each error of `get_message`**, also a deadline: try again at the next look. When the id is gone from the list, the owner deleted the message, and the bridge skips it. After three errors it counts as handled, and the owner is told.
- The child gets a small fixed environment, umask 077, and its own process group. Stderr goes to the log, cut to a fixed size.

### when the child dies or hangs

- **It dies.** All waiting calls fail. The bridge starts it again after 1 second, then 2, up to 60. When the system refuses to start it, the bridge stops after eight tries. A missing binary or a wrong digest stops it at once.
- **It hangs.** The look at the list runs each 30 seconds. After two missed deadlines the bridge stops the child.
- **To stop it**, the bridge waits for an open `send_msg`, closes stdin, and sends SIGKILL after 10 seconds.
- **The Mac slept.** When the clock jumped between two ticks, the bridge calls `maybe_network`. A message then came after 16 seconds, and after 312 without the call. **[run]** A connection that dies with no sleep can still cost about 5 minutes. `status` shows the time of the last message and the last delivery, because the core can say "connected" when it is not. **[run]**
- **The bridge dies.** The child sees the end of stdin and exits by itself. **[run]**
- **Two at once.** A second server on the same folder refuses to start. **[run]**

## 3. the contract check

`core/deltachat/contract.json` lists what section 2 names: methods with parameters and results, fields with types, events, enum values.

One Go test runs `deltachat-rpc-server --openrpc` and compares. It is red when something of ours is gone, or when a type, the order or the number of parameters is different. It ignores the rest.

`core/deltachat/pin.json` has the version and one sha256 for each of the four platforms. It is built into the bridge. The bridge checks the binary against it at each start, and stops when it is another one.

Two CI places run the test:

- Each pull request checks the pinned binary.
- `core-watch.yml` runs each day. When there is a new release, it downloads the binary and checks the digest from GitHub. Then it runs this test and the others of section 8 that need the real binary. It writes one issue for that release: green or red, the differences, and the "breaking" lines of the changelog. It may write issues, but no code.

The watch job runs the live test too, because the schema cannot show a change in behaviour. One example: `resend_messages` takes a waiting message **[run]**, but its comment in the source says that it does not. **[read: jsonrpc api.rs:2336]**

**How the pin changes.** `make pin VERSION=v2.x.y` writes the new version and digests. That is a normal pull request. Nothing updates by itself. Before the service takes a new core, the operator stops it and copies the data folder, because we found no way back to an older core. **[read: sql/migrations.rs]** We update about once a month, or at once for a security fix.

The lowest version we accept is v2.70.0. Since then the core drops unencrypted messages. **[read: CHANGELOG 2.70.0]**

## 4. trust

### pairing

1. The operator stops the service and runs `kali-delta pair` on the Mac.
2. It waits until core has read the inbox the first time (`ImapInboxIdle`), because a handshake that comes before that is lost. **[run]** Then it shows an invite link and a random code of 8 characters. Both are good for 10 minutes.
3. The owner opens the link in Delta Chat, and sends the code as the first message.
4. The contact that sent the right code, in a 1:1 chat, is the owner. The bridge saves this.
5. The bridge withdraws the invite, also when the pairing failed.

The code is needed because the link alone is weak. Anyone who has the link can use it, more than once, until it is withdrawn. **[run]** The code was only on the screen of the Mac.

**To withdraw, the bridge always makes a new link and withdraws that one.** This removes all invites of the account. A second withdrawal of the same link would open it again. **[run]** The bridge does this at the end of `pair` and at each start, so a crash in `pair` leaves no open invite.

The link and the code go to the terminal only, never to the log.

### what identifies the owner

The bridge saves the **contact id** of the owner in the core database, and the **key fingerprint** of the owner.

**A message counts only when `fromId` is the owner's contact id, `chatId` is the 1:1 chat with that contact, and `isInfo` is false.** Name and address are never used.

### why another sender cannot fake it

- The core drops a message that is not encrypted and signed. **[run]**
- The core finds the contact by the fingerprint of the key that made the signature, not by the address. Another key with the owner's address got another contact id and another chat. **[run]**
- Messages of the invite handshake may have no signature. The core never puts such a message in a chat. 20 forged ones, with the owner's address and public key, left nothing in the owner's chat. **[run]**

So `isVerified` and `showPadlock` are not needed.

**One gap, and how we close it.** The contact id is a number in a local database. An earlier core update gave contacts new ids when it changed to keys. **[read: sql/migrations.rs:36, 621]** A new, empty database also starts to count again. So at each start the bridge asks for the encryption info of the saved contact, and compares the fingerprint. If it is different, it stops and asks for a new pairing. A refused call is no proof: a new database gives an error, but a fault of the disk gives the same one. So the bridge starts the core again with the normal pauses, and stops at the eighth error with no good start between them, after two minutes or more. It is not online in this time. It reads only the hex blocks of that text.

### other cases

| case | what happens |
| --- | --- |
| a message from another person | no answer, no reaction, no question to the bot; one log line with the contact id |
| the owner writes in a group with the bot | ignored, because the answer would go to the group **[run]** |
| an unencrypted message | the core drops it; the bridge never sees it **[run]** |
| a second device, or a restored backup, of the owner | same key, so nothing to do **[assumed]** |
| the owner's address or relay changes | same key, so same contact **[read: receive_imf.rs:979]** |
| a new account or a new key | a stranger; run `pair` again on the Mac |
| the owner edits or deletes a message while it waits | it does not go to the bot, and the owner is told to write it again; see section 5 |
| the owner edits or deletes a message that the bot has | nothing happens |
| a forwarded message | goes to the bot marked as "information, not an order" |
| an image, file or voice | its text goes to the bot, with a note that a file was left out; with no text, the owner is told "text only" |
| a call | a normal message with a text of core **[read: calls.rs:432]**; the owner is told "text only" |
| a download that is not complete after 5 minutes | the same: its text, with the note |

Deletes, credentials and access changes need a confirmation in Orca. This is a rule in the text for the bot, as in kali. The bridge cannot enforce it.

## 5. delivery

### the durable record

`state.json` is written as in kali: a new file, sync, rename, sync of the folder. It has the pairing, the handled message ids with their `timestamp`, a floor, the queue, the open and late questions, and the outbox.

New messages are the ids in the chat that are above the floor and not handled. A late message gets a higher id, but an earlier place in the list, so the bridge always reads the whole list. **[run]** The code message of the pairing is the first floor. The floor never passes an id that is not handled, and stays about 100 messages behind: after a power cut a new message can get an id below the newest one, and must not look like an old one. A message that is not fully downloaded waits for the next look.

After a power cut, the core can give an old id to a new message. So after a start and after an event, the bridge compares the `timestamp` of a handled id too. Another time means a new message. An edit does not change it. **[read: chat.rs:2801]**

### a crash at each step

| the crash comes | after the restart |
| --- | --- |
| before the message is saved | the list shows it again |
| after the save, before the question | it is in the queue, and is sent |
| while the question goes to Orca | nobody knows if it arrived; it is **not** sent again, and the owner is told |
| while the bot works | the bridge also reads old mail and the chat, and finds the answer |
| while the bot works, and the old wait for mail lives on | Orca gives new mail to the oldest wait; the bridge reads all mail again 45 seconds after its start, and finds the answer |
| after the answer is saved, before `send_msg` | it is in the outbox, and is sent |
| during `send_msg` | see below |
| after `send_msg` | the core has it; the bridge calls `resend_messages` when it still waits |

`send_msg` takes no id of ours, so a second call would send a second message. Before each call, the bridge saves the highest message id of the chat. After a crash it looks for its own message (`fromId` 1) with the same text above that id. If it is there, it was given to the core. If not, it is sent now. The comparison ignores characters that nobody sees, because the core takes some of them out of a text that it sends. **[read: chat.rs:2416]** This was right in 3,901 of 3,901 tests. **[run]**

A `send_msg` that reaches its deadline can still finish later. So the bridge first stops the child, and then looks.

**Given to the core is not sent.** About 8% of these stops left a message at `state` 20 with no send job, also with a normal end of stdin. The core never repairs this. **[run]** So:

- `state` 26 or more: the relay has it. The item leaves the outbox. It does not prove that the owner has it.
- `state` 20 after a start: the bridge calls `resend_messages` one time for this start, before it gives the core anything new, so the parts of an answer stay in order. The message keeps its Message-ID, so the owner sees one copy. **[run]**
- `state` 24: the core gave up, after six failed tries or a hard error. **[read: smtp.rs:311, 489]** The bridge calls `resend_messages` each 30 minutes for one day. Then it tells the operator in the log and in `status`.
- The id is known, but the message is gone: a disappearing timer removed it. It counts as given to the core, and is not sent again. **[run]**

**Known gaps:**

- A power cut can take the last writes of the core, because it syncs less often than we do. **[read: sql.rs:765]** The core deletes a message from the relay after the download, so a message of the last seconds can be lost.
- A crash in `send_msg`, in a chat with a disappearing timer, can give a double answer when the time is over before the look.

### when something is down

- **The bridge or the Mac is down.** The relay keeps messages for 30 days, says its info page. After the start, messages up to 24 hours old go to the bot as one bundle, with their times. For older ones the owner is told to send them again.
- **Orca is down.** As in kali: the owner is told one time, the messages wait, and then they go as one bundle. When Orca runs but the mailbox or the chat does not work, the owner is told after 2 minutes; the time in which Orca did not run does not count. While a message waits, only a good send ends the outage. While none waits, the bridge looks for Orca each minute, sends nothing and makes no mailbox, and a good look ends it. The pause between two looks for an answer is 15 seconds at most while Orca does not run. A message that waits for more than 24 hours is dropped, and the owner is told.
- **Only the mail check fails.** Questions still reach the bot, but no answer comes back. After 2 minutes of failures with another cause than an Orca that does not run, the owner is told one time. A good check ends this, and so does the end of the last question that waits. So a later question can bring the word again.
- **A turn of the bot fails.** Orca 1.4.323 says so only in the text of its notice. **[read]** `TurnFailed` looks for this text, so with another wording the turn counts as one that only ended. The text that is in the chat is not sent. The owner is told, and the question stays with the late ones, so a mailed answer still counts for one day. The bridge does not ask again: it no longer has the text of the question, and the bot may have done a part of the work. When the mailbox is gone too, there is no notice. When the chat then does not work for 2 minutes and shows no good end of the turn, the owner is told to ask again. This is the same when the chat no longer shows the question: Orca gives 100 entries at most, so a long turn pushes its own question out. A mailed answer still counts for the day, because the mailbox can come back. **One limit:** when the mailbox stays away and the turn goes on later, for example after a usage limit, its answer is only in the chat. It is not sent, because the bridge cannot tell it from the rest of the failed turn. The log has a line for it.
- **All messages that wait go as one question**, at most 50 with 100,000 characters. So it is the same after an outage, after a restart, and when the owner writes while the bot works.
- **The network is away.** The core waits and sends later. **[run]** It says nothing about that, so the bridge writes one warning when a message waits in the core and the relay takes none for 10 minutes, and one line when it takes one again or none waits any more. The time with no core and a sleep do not count. `status` shows since when the oldest message for the owner waits. With no message that waits, for example when only a 👀 cannot go out, the bridge does not see it. When the relay answers with errors, `state` 24 comes after 10 to 32 minutes, and the rule above helps. **[read: scheduler.rs:652]**

### a message that was taken back

The owner decided on 2026-12-27: a message that is edited while it waits is dropped, as one that is deleted. The new text is never used. This replaces the first decision, to ignore an edit.

`ask` reads the list and each waiting message again as its last step before the send (`reread` in `takeback.go`). A message is dropped when its id is gone from the list, when the id has another `timestamp`, or when `isEdited` is true and the text is another one. The text alone says nothing, because the end of a download changes it too.

- **One look and no events.** `MsgDeleted` and `MsgsChanged` do not come again after a restart, so the look is necessary anyway. The price: the text of a deleted message stays in the state file until its turn, and the word to the owner comes only then.
- **After a start or a sleep**, core knows of a delete only when it has read the relay. So the send waits for `ImapInboxIdle`, which comes after each such read **[read: scheduler.rs:562]**, for a minute at most.
- **Never in silence.** After a power cut an id can also be gone, and then the queue had the only copy. So there is always one word to the owner and one log line.
- **Messages within 3 seconds of each other** are one thought, and are dropped together.
- **A failed read** sends nothing and is tried again. A message that core refuses to read for 5 minutes in a row counts as gone, so that it does not stop the others.
- **A look counts only while core is up to date.** When the machine slept or core ended during the calls to Orca, the look is made again.
- **An owner who writes without a pause** does not hold the send: after 15 seconds the messages that were looked at go, and the later ones go with the next question.
- **Known limits.** A change between the look and the send, or one that did not reach the computer, is not seen. The bridge believes the list of core: with a list that is cut, all waiting messages that are missing in it are dropped, with one word to the owner. We know no way to such a list but a power cut.

### disappearing messages

Core starts the timer of a message that came in only when it is noticed or seen. **[read: receive_imf.rs:1848, ephemeral.rs:297]** So a look calls `marknoticed_chat` at its end, when it found nothing new, nothing waits for the bot, and no question is on its way to Orca. This also starts the timers of the messages from before. It sends no read receipt. **[read: chat.rs:2996]**

A message that waits has no timer, so its end cannot look like a delete by the owner. One case is left: a message that comes between the list and the call. Its `state` is not 10 then. For such a one the bridge saves the end of the timer (`expires` in the queue). When it is gone after that time, the bot still gets it, and when it is gone before, the owner deleted it. Each look at the chat notes a delete before the end, so a question that goes much later knows it too.

**Known limits,** all for a message that came in this short moment:

- The owner deletes it, and no look runs between the delete and the end of the timer, because the bridge is down, the machine sleeps, or less than 30 seconds are left. Then it counts as expired, and the bot gets it.
- The bridge stops before the next look, for longer than the timer. Then the message is gone before the bridge ever saw it, and nobody hears of it.

### double answers

- One question is open at a time. Each Orca question id is answered one time, and then removed in the same write that fills the outbox. The one exception is a text from the chat of the bot, see the next point.
- **A text from the chat closes nothing for a reply by mail.** The bot can end its turn with a note, such as "I started", and reply later. So the same write that fills the outbox puts the question with the late ones, with `ended` and with `noted`, a short print of the text. The first reply within a day goes out, and closes the question. A reply with the same text closes it in silence, and so does one with nothing to send. The print is made after the redaction, so it says nothing about a secret. Such a question holds nothing up: it is not open, it brings no word about a fault, and it goes first when more than 20 are late. Its end after a day is silent. When the mailbox is gone, no reply can come, so the question ends at the next look.
- A late answer counts for one day. The word about it to the owner names this limit, and the log has a line when a question reaches it. When the bridge was off for longer, it first reads the mail that came in this time. Only when no answer is there, the owner is told to ask again. A read that keeps failing holds this for 10 minutes at most. Later too, the bridge reads all mail before it says that no answer came or forgets a late question, and a read that fails holds that for 2 minutes at most. **Known limit:** when the mail can be read only after that, an answer in it to a question older than a day is lost.
- Only the first reply to a question is sent. The log has one warning for a question that gets another one. The bridge sees that reply only when it reads mail for another question, and it knows answered questions only since its last start.
- A lock in the data folder and the core's own lock stop a second bridge on one Mac. A copy of the folder has its own locks, so there is one more lock for each account, in the cache folder of the user. Section 7 covers a second Mac.

### long answers and limits

- An app cuts a text for display after 38 lines of 100 characters. **[run]** So a part has at most 3,000 characters and 30 such lines.
- An answer has at most 5 parts. Then comes a note that it was cut. Only the first part quotes the message of the owner.
- The relay software allows 60 messages a minute and 10 at once by default. A reaction is also a message. **[read: chatmail/relay 51f049c, config.py:31]** We take the same values for cm.dctui.me. **[assumed]**
- The bridge sends at most one message each 2 seconds, and no read receipts.

## 6. what comes from kali

We copy from a version of kali that has the fixes for outages and deadlines. This was the plan for the first version. The two bridges now share the orca client, the work with launchd and systemd, the log file, the writing and the lock of the state file, the filter for secrets, the strict reader, the look at the mailbox and the chat, and the forms of the texts to and from the bot in `core/`.

| from kali | what we do |
| --- | --- |
| `internal/orca/*` | copy with no change |
| `internal/bridge/state.go` | copy; add the pairing, the floor and the new outbox item; remove server and channel |
| `internal/bridge/offline.go` | copy; one owner, no names |
| `internal/bridge/bridge.go` | copy the loop, the target, the mail and the late answers; replace the server calls |
| `internal/bridge/config.go` | copy the strict reader; new, smaller fields |
| `internal/bridge/text.go` | copy the JSON body, the `@` escape, `KALI_SILENT`, `KALI_REACT` and `redact`; new instructions for a private chat; new limits for parts |
| `internal/service/*` | copy; new label; add a systemd user unit for Linux |
| the test files of these, with `secret_test.go` | copy, with a fake Delta Chat side |
| `Makefile`, `.github/workflows/check.yml`, `release.yml` | copy; `release.yml` stays disabled |

**Left out:** `internal/kallisti`, `internal/github`, `members.go`, `hear.go`, `post.go`, `cmd/orca-probe`, and the filter for calls to the whole channel.

**The filter for secrets** comes with the first answer of the bot. `redact` runs before a text is cut, so no secret is in two parts. It finds only secrets with a fixed form, and the bot is still told to send none.

The bridge uses the same bot as kali, but its own chat and its own mailbox terminal in Orca.

## 7. accounts and data

All is in `~/.config/kali-delta/`, mode 0700:

| path | content | secret |
| --- | --- | --- |
| `config.json` | the relay, the display name, the avatar, the bio, the bot id, the chat, the mailbox | no |
| `state.json` | pairing, record, waiting texts | yes |
| `accounts/` | the core's folder: private key, relay password, messages in plain text | **yes** |
| `core/<version>/` | the pinned binary | no |

Files have mode 0600. The core made its files with 0600 and its folder with 0700 under umask 077. **[run]** The bridge refuses to start when the folder is open to others.

`kali-delta setup` makes the account one time, from `dcaccount:` and the relay of `config.json`, with `bot=1`. The relay and the names have no default. Test accounts live in another folder.

**Backup.** Stop the service, copy the whole folder to an encrypted place, start it again. Never copy only the state or only the database. Do this after pairing and before each core update.

**Move to another Mac.** Uninstall the service on the old Mac. Copy the folder, and rename the old one, so that it cannot start there. Install on the new Mac, and set the new Orca workspace. No new pairing is needed. The ids stay the same in a copied folder. **[run]** Two running copies would split the messages. **[assumed]**

**Unused accounts.** The relay software deletes an account with no login for 90 days by default. **[read: chatmail/relay 51f049c, config.py:37]**

## 8. tests

1. **Fake rpc server.** A small Go program on stdin and stdout. It can answer in another order, answer late, send a line that is too long, hang, die, drop a field, and lose a message. It runs all rows of the crash table and each rule for `state`. It runs in each pull request.
2. **Real binary, no network.** Start, version, contract, errors, lock, end of stdin, file modes. It runs in each pull request, on Linux. We run it by hand on macOS before a pin change.
3. **Real binary with the relay.** Three new test accounts for each run: one is the bot, one plays the owner with `secure_join`, one is a stranger. In `core-watch.yml`, the pinned core first sends a message between the last two, so that a relay that is away does not look like a bad release. Pair, text, reply, reaction, a stranger, `resend_messages`, and a kill of the child and of the bridge. It runs in `core-watch.yml` and by hand with `make live`, never in a normal pull request.
4. **Interop with the owner's own client.** A list of about ten steps in `docs/interop.md`, done by hand by the owner: pair, text, long answer, reply, both ways of a reaction, an edit, a second device. We do it before the first real use, and again when a core update changes one of these paths.

CI jobs as in kali: `build`, `test`, `lint`, `gosec`, `vuln`. New: `contract` (test 2) and `core-watch`.

## 9. milestones

Each one is a small pull request. The owner merges it.

1. **Prove the path.** The pin, the small client, and `cmd/delta-probe`. *Done means:* on cm.dctui.me, a test account pairs by link and code. A third account with the same name is ignored. Three messages sent while the child was killed arrive one time each. An answer that a kill left at `state` 20 arrives one time after `resend_messages`. Text, reply and reaction arrive in the owner's real client. The result is in `docs/facts.md`. **If this does not work as sections 4 and 5 say, we stop and change the plan.**
2. **Contract and CI.** `contract.json`, its test, the CI jobs, `core-watch.yml`. *Done means:* v2.73.0 is green, and a contract with a removed field such as `showPadlock` is red. The watch job wrote one issue in a test run.
3. **Setup and pair.** The config, `setup`, `pair`, `status`, the check of the fingerprint. *Done means:* tests cover a wrong code, a late code, a stranger, a changed key, a new database, and a crash in `pair` that leaves no open invite.
4. **The full loop.** `internal/orca`, the state file, the gate, the queue, the outbox, `redact`, outages and late answers. It can be some pull requests, but the first bot answer comes with `redact`. *Done means:* each crash row, each rule for `state` and each case of "when something is down" has a test. The tests of `redact` pass. One real question gets one real answer.
5. **Service and first use.** launchd, systemd, the log, backup and move, the list of test 4. *Done means:* it starts at login on macOS. A normal restart in the middle of a question loses nothing. A power cut loses only what section 5 names. The bridge ran for one week with no lost or double message.

After that: files and images, voice, groups. Also a `post` command, when the owner misses it.

## 10. risks, alternatives, open questions

### risks

- **A change in behaviour with the same schema.** The live test finds some of them. It cannot test that the core drops unsigned messages, because the relay refuses them first. **[run]** So a person reads the changes near `receive_imf.rs:402` at each update.
- **An old pin.** A new client of the owner may stop working with an old core.
- **The bot has the owner's tools.** Whoever has the owner's unlocked phone or key is the owner. The confirmation in Orca limits the worst.
- **One relay.** If cm.dctui.me is away, the chat is away. More relays would mean more places that see who writes to whom.

### rejected

| alternative | why not |
| --- | --- |
| a Go or Python library for Delta Chat | it changes with each upstream change; the loop in `rpc-client-go` ignores the error of `StartIo` and ends with no error when the event stream fails **[read: v2/deltachat/bot.go:71, 90, at 4fdaae6]** |
| events as the source of truth | they are lost at a crash or an overflow |
| the owner's address in the config | an address is not a proof |
| code made from the OpenRPC file | hundreds of types for 17 calls; each release would change it |

### open questions for the owner

1. **Is a short code after the invite link fine?** *Recommendation: yes.*
2. **What does your reaction on a message of the bot do?** *Recommendation:* the bot gets it as information with your next message. It starts no work, and it is never a "yes". The bridge can miss a reaction while it is down.
3. **Which client do you use, and on which core version?** We need it for milestones 1 and 5. *Recommendation:* name one client as the one we test.
4. **How old may a message be and still start work?** *Recommendation:* 24 hours. kali has 10 minutes.
5. **May GitHub's machines make test accounts on cm.dctui.me each day?** *Recommendation:* yes. If not, test 3 runs only by hand on your Mac.
