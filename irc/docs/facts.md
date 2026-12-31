# IRC facts for a bot on ergo

Date: 2026-12-29. This was step 1 of the bridge between IRC and an Orca bot: find out what a real server does, before a bridge is built on it. The bridge came after it, see [the README](../README.md), which also says what was seen in real use.

| Part | Version |
|---|---|
| Server | ergo 2.19.3, the release for macOS arm64, sha256 `da260ce9…9835` |
| Server, second run | ergo 2.19.1, the release for macOS arm64, sha256 `1bd97a09…d787`. All proofs gave the same results |
| Library | irc-go v0.7.0, package `ircevent` |
| Computer | macOS arm64, all on 127.0.0.1 with TLS |

- **Checked** means that I saw it in a run of `make live`. All of it is a proof in `irc/cmd/irc-probe`, and fails there when it changes.
- **Source** means that I read it in the code at the version above, but did not run that case.
- **Not tested** means neither.
- "The plan" is the plan of the bridge, which is not in this repository.
- The settings are the defaults of ergo, except where a line names another one. Proofs that send many messages turn the speed limit off, except those about speed. The proof of the forged tags has free nicks and SQLite.

The two versions act the same here, but 2.19.1 is not as safe: by the changelog of ergo, 2.19.2 closed ways to stop or slow down the server, one with multiline messages and one with the SQLite history. So use the newest release.

## The short answers

1. **Identity:** the account tag is right in all cases, and no client could forge it. A nick says nothing. But an answer goes to a nick, and with other settings than the defaults a stranger can hold that nick.
2. **No tag or no login:** a failed login is an error. A missing `account-tag` is not: the program must look by itself. The reconnect loop of irc-go never stops after a failed login.
3. **Missed messages:** they are kept, with account, id and time. A place in the history must be a time and not an id. In memory, a stranger can push the messages of the owner out.
4. **Long answers:** count bytes, not characters. Ergo slows a fast bot down, and loses nothing. One message has 4096 bytes and 100 lines at most.
5. **A dead connection:** the client sees it only by its own ping. A new connection is a second session of the same account, and works at once.

## 1. Identity

| What | Result |
|---|---|
| A message of a client that is logged in has the tag `account`, with the name as it was registered. A login as `oWNER` gives `account=Owner`. | Checked, with the default nicks and with `force-nick-equals-account: false` |
| A message of a client with no login has no `account` tag at all. | Checked |
| A client sends `account=`, `+account=`, `msgid=` or `time=` as a tag, a false sender before the command, or the tag on a multiline batch and its lines. The bot gets the real account or none, a new id and the time of the server, live and in the history. | Checked, for a client with no login and for one with another account |
| `+account=alice` does arrive, as the tag `+account`. That is another name than `account`. A program must not remove the plus. | Checked |
| A carriage return inside of a line: ergo ends the connection, and the line does not arrive. | Checked |
| An account whose owner ended it: a login to it fails, and a client with no login cannot take its nick. | Checked. That only an operator can free the name is from the source |

**Who can have the nick of the owner, `alice`:**

| Settings | No login | Another account |
|---|---|---|
| default | no, also when the owner is away | no, its nick is always its account |
| `force-nick-equals-account: false` | no, also when the owner is away | no, also when the owner is away |
| and `nick-reservation.enabled: false` | **yes, when the owner is away** | **yes, when the owner is away** |

Checked. In the last row the bot gets a message from the nick `alice` with no tag, or with the tag of the other account.

**Look-alikes are easy.** `alice_` and `a1ice` are free for a client with no login, and `a1ice` can also be registered as an account. The tag then says `a1ice`. A cyrillic `а` is refused, because the default `casemapping` allows ASCII only. So compare the whole name, with no difference of ASCII case, and nothing looser. Checked.

**An answer can go to a stranger.** A message goes to a nick, and not to an account. With `force-nick-equals-account: false`, the owner asked as `phone` and left. A guest took the nick `phone`, and got the answer of the bot. Checked. With the defaults this cannot happen when the bot writes to the name of the account, because only that account can have this nick. The server does not tell a client which settings it has, as far as I found.

**In a multiline message only the first line, `BATCH`, has account, id and time.** The lines inside have none. Checked. When no handler takes the batch, irc-go gives out each line alone (source), so a program that listens for `PRIVMSG` only sees lines of nobody.

## 2. No account tag, no login

| What | Result |
|---|---|
| The server refuses `account-tag`: `Connect` of irc-go gives **no error**. Only `AcknowledgedCaps()` shows it. The messages then have no account. | Checked, with a filter in front of ergo. Ergo itself has no setting to turn it off (source) |
| A wrong password, or no such account: `Connect` gives an error with code 904, and the connection is closed. | Checked |
| A server with no login (`authentication-enabled: false`): an error too, but its text speaks of a timeout. | Checked |
| Another certificate than the pinned one: an error before the login, so the password is not sent. | Checked, the order is from the source |
| `Loop` of irc-go after a failed login: it tries again for ever and returns no error. 30 times in 3 seconds, with a wait of 0.1 seconds between. The default is 2 minutes. | Checked |

Messages can arrive before `Connect` returns (source). So the check of the capabilities must come before the first message is used, and not only after `Connect`.

## 3. Missed messages

| What | Result |
|---|---|
| The account of the bot is not always-on and the bot is away: the sender gets error 401, and nothing is kept. | Checked |
| It is always-on: messages are kept. `CHATHISTORY` gives them with the account, the same id as live, and the time. Multiline messages stay in one part. | Checked |
| Nothing is replayed by itself after a login, with `draft/chathistory` on. | Checked |
| `CHATHISTORY TARGETS` names each nick that wrote. | Checked |
| `AFTER` with a time leaves out all messages of that millisecond. Two messages in one millisecond had the same time, and `AFTER` gave none of them. | Checked |
| `AFTER` with an id that the server no longer has gives an **empty list and no error**, also when there are newer messages. | Checked, after a restart with the history in memory |

**A sure way for one time each.** Keep a time, and the ids of the messages near it. Ask for the history from one minute before the newest message, and drop the ids that are known. Read the whole history before this time moves on, because live messages come before the old ones after a login. In the proof, the owner sent 200 messages while the bot went away and came back about 20 times, and each was handled one time. Checked. The proof keeps the ids in memory: that a program saves them before it acts is not tested here.

**A restart of ergo:**

| History | Stop or kill | What is left |
|---|---|---|
| in memory (default) | stop | **nothing from before.** Messages after the restart are kept |
| SQLite, with `datastore.sqlite.enabled` and `history.persistent.enabled` | stop, and `kill -9` | all, with account, id and time |

Checked. The release has SQLite in it. A loss of power is not tested.

- **The bot can see a restart.** The line 003 has the time of the start of ergo, and it changes. Checked. So with a history in memory, a bridge can say that messages may be lost.
- **A kill soon after always-on was turned on:** ergo then does not know the bot until its next login, and refuses messages with 401. Checked. Ergo saves this each 30 minutes and at a normal stop (source).
- **Strangers can delete the messages of the owner.** In memory, ergo keeps 256 direct messages for the bot, of all people together. After 256 messages of a guest, the one of the owner was gone. With SQLite it was still there. Checked. The answers of the bot count too (source).
- **Mode `+R` on the bot** refuses messages from clients with no login, with error 477, also after a restart. Checked. It is no help against accounts, and by default anyone can register one.
- Ergo deletes the history after 1 week, and gives 1000 messages for one question (source).

**The answers can be lost too.** When the owner is away and not always-on, the bot gets 401 and the answer is kept nowhere. When the owner is always-on, it is in the history of the owner. The bot finds it in its own history too, with the same id and with the bot as the account. Checked.

## 4. Long answers

| Limit | Value |
|---|---|
| Text in one line | 512 bytes less the sender, the target and 14 more. It was 469 bytes here. `MaxMessageLength` of irc-go gives the same number, once it knows the host name of the bot (`FetchUserHost`) |
| One byte more | error 417, and nothing arrives. Ergo does not cut it |
| One multiline message | 4096 bytes with the newlines, and 100 lines |
| One byte or one line more | `FAIL BATCH`, and nothing arrives. This error has **no label**, so a program that waits for the answer to its label waits until its own limit |
| A line that is not UTF-8 | `FAIL … INVALID_UTF8`, and it does not arrive |

Checked.

**With and without multiline.** A client with it gets one message for each batch. A client without it gets each line alone, and only the first one has an id. With `account-tag`, each of these lines has the account. Empty lines are left out, and it cannot see that a long line goes on. So cut at a space. Checked.

**Speed.** After 5 fast commands, ergo takes 2 each second. It does this by reading slower, so nothing is lost and the bot needs no clock of its own. A multiline message counts as 1 command for each 512 bytes, or as 60 bytes for each line when that is more. The time until ergo took all of it, on a fresh connection:

| Answer | Bytes | Messages | Lines | Time |
|---|---|---|---|---|
| 4000 characters, ASCII, one paragraph | 4000 | 1 | 9 | 0.0 s |
| 12000 characters, the same | 12000 | 4 | 26 | 12.0 s |
| 4000 characters with many short lines | 4000 | 3 | 294 | 10.5 s |
| 12000 characters, the same | 12000 | 9 | 881 | 47.7 s |
| 4000 characters of 4 bytes, no space | 15997 | 5 | 35 | 16.6 s |
| 12000 characters of 3 bytes, with spaces | 28000 | 8 | 60 | 30.6 s |
| 12000 characters of 4 bytes, no space | 47997 | 13 | 103 | 53.7 s |
| 12000 characters, ASCII, as 26 single lines | 12000 | 26 | 26 | 10.5 s |

Checked: the exact text can be put together again from what arrived and from the places of the cuts, for a client with multiline and for one without. `split` of the probe makes the cuts. Before that, it makes each kind of line end a newline, and takes away newlines at the start and the end, zero bytes and broken characters. A newline at a cut between two messages, and empty lines right after it, are not sent: the end of the message stands for them. `split` says for each cut what was there. It counts bytes, cuts at a space or else between two characters, and marks a line that goes on with `draft/multiline-concat`. It does not know characters that are made of more than one code point, such as some emoji. A client without multiline can see such a one in two parts.

**The ping waits behind the text.** Ergo reads one command after the other, so the ping of the client is answered only when all lines before it are done. With 40 lines at once and 3 seconds for the answer to a ping, irc-go ended a good connection after 6 seconds, while all 40 lines still arrived. Checked. A program that sends them again would send them two times. Wait for the answer to one batch before the next one, and give a ping more time than one batch needs: the largest is 4096 bytes in 100 lines, about 6 seconds.

**A send says nothing about the delivery.** With `labeled-response` and `echo-message`, ergo answers each message with the message itself and its id, or with the error. Checked. That is the sign to wait for.

## 5. A dead connection

| What | Result |
|---|---|
| Ergo stops or is killed: the client sees it in some milliseconds. | Checked, on one computer |
| The network is gone and no side hears of it: irc-go sees it only by its ping. With `Timeout` 2 s and `KeepAlive` 4 s it took 6 s. | Checked |
| With the defaults, 1 and 4 minutes, it takes 5 minutes at most. | Source |
| A send into the dead connection gives no error, and the text is lost. | Checked |
| A new connection has the same nick and is a **second session** of the account. The old one stays until ergo ends it. | Checked with 12 s. The default is 150 s (source) |
| A message of the owner in this time is in the history, and new ones reach the new session. The owner sees no error. | Checked |

## irc-go

I saw the first two while I wrote the probe. They have no proof of their own.

- `GetLabeledResponse` has no limit of its own. Without `Loop`, it waits for ever when the connection ends. The probe hung on this. Use `SendWithLabel` with an own limit.
- An answer with a label does not reach the normal handlers. After a `NICK` with a label, `CurrentNick` was still the old one.
- The race detector saw nothing in it, in all proofs.

## Added with the bridge

Found on 2026-12-30 with ergo 2.19.3. These have no proof in the probe. Where it says **checked**, `make live` runs the bridge on it.

- `PERSISTENCE SET ON` turns always-on on, and the last word of the answer to `PERSISTENCE GET` is the setting that counts. Checked.
- The last line that NickServ answers to `GET dm-history` ends with `persistent` or `ephemeral`. So a client can see if the history of direct messages is on disk. Checked for both.
- A tag of a client, with a plus, comes back in the answer to a message, and is in the history, for one line and for a multiline message. With SQLite it is still there after a `kill -9` of ergo. Checked. So a program can mark a message with a random word and look for it later.
- `MONITOR` says at once when the owner is back. Checked.

## Channels

Found on 2026-12-30 with ergo 2.19.3, when the bridge learned to join channels. These have no proof in the probe. **Checked** means that `make live` runs the built bridge on it, in the parts "a channel" and "a channel says no". **Source** and **not tested** are as above.

| What | Result |
|---|---|
| A message in a channel has the tag `account` of the sender, or none for a client with no login, as a direct message has. | Checked |
| A client sends `account=` or a false sender before `PRIVMSG #channel`: the others get the real account or none. | Checked, for a client with another account |
| With `nick-reservation.enabled: false`, another account and a guest can have the nick of an owner who is away, and write in the channel with it. The tag is theirs, or missing. | Checked |
| The answer to `JOIN` with a label has the line `JOIN` of the bot itself, with the time of the server. A join that fails gives one line with a number: 474 for a ban, 473 for a channel with `+i`. | Checked |
| A client with `draft/chathistory` gets no old messages of the channel after `JOIN`, and none at a new login of an always-on account. | Source: this capability turns the replay off. Checked only this far: a message from before the join, and one from the time when the bridge was away, were no questions |
| An always-on account stays in its channels when its last client leaves. At the next login the server sends a `JOIN` line of the bot for each one, before the bridge asks for anything. | Checked |
| After `KICK` the always-on bot is out, and a later `JOIN` brings it back. | Checked |
| A message to a channel with a label and `echo-message` comes back with an id, as a direct message does. A client tag on it comes back too. | Checked |
| A client that is not in a channel does not see an invisible member in `NAMES`. The bot is invisible by default. | Checked |

**What the bridge does with it.** It takes a message of a channel only when it is in that channel by its own count, when the time of the message is not before the time of its `JOIN` line, and when the account is an owner whose nick is the account. So a replay of a server that does send one, with or without a batch, is no question. It leaves a channel that the configuration does not have, because the server would keep it there.

**Not tested for channels:** the history of a channel as a way to find missed questions (the bridge does not use it), `CHATHISTORY` for an answer whose echo was lost in a channel with no history, a channel with a key, a full channel, a channel that forwards to another one, registered channels with `ChanServ`, a server operator who moves the bot (`SAJOIN`, `SAPART`), and the default speed limit of ergo with a long answer in a channel.

## What the plan must change

1. **The bridge connects by itself.** Not with `Loop`, which hides a failed login. It stops at a failed login or a missing capability, and tries again only when the network fails.
2. **Its place in the history is a time with an overlap, and the ids that it knows.** Never an id alone.
3. **It answers to the name of the account, and takes a question only when the nick is the same.** So an owner needs the default nick settings. This is a condition in the setup guide, next to `strict` reservation.
4. **The setup needs SQLite.** With the history in memory, a restart or 256 messages of strangers lose questions, and nobody hears of it. If memory is allowed, the bridge must say so when the time in line 003 changes.
5. **The bot gets `+R` and always-on.** On a server where strangers can make accounts, `+R` is not enough.
6. **An owner who wants answers while away needs always-on too.** Else the bridge must keep the answer and try again after a 401.
7. **An answer counts as sent only after the answer of ergo to its label.** After a lost connection, the bridge must look in the history for its own message before it sends again. Ergo keeps it there, also with the history in memory.
8. **Limits are in bytes**, and there are two for a batch. The plan said that the bridge must send at the speed limit: it need not, but it must wait for each batch, and its ping must be patient.
9. **`draft/multiline` is needed for reading too.** Without it, a long question arrives as many messages, and only the first has an id.

## Not tested

- A real sleep of a Mac, and a real network that goes away, have no proof here: the dead connection is made in the program. In real use since 2026-12-30, the bridge made a new connection after a network loss and after a sleep of the computer. A message that was written during a sleep was not seen there yet.
- Real clients of people, and what they show of a multiline message.
- MySQL and PostgreSQL, a loss of power, a full disk, and the end of the history after 1 week.
- Ergo on Linux, releases other than 2.19.1 and 2.19.3, and other servers.
- The table of times is from 2.19.3. A proof checks only that the text is complete, and that ergo slows down single lines.
- Rooms, files, bots with more than one owner, and an owner with operator rights. An operator of the server can do more than a stranger, and the person who runs it can write as any account.
