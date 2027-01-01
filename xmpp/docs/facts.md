# XMPP facts for a bot that answers one to one chats

Date: 2027-01-01. This is step 1 of a bridge between XMPP and an Orca bot: find out what a real server does, before a bridge is built on it. The bridge is in the same folder, see its [README](../README.md).

**Tested with ejabberd and Prosody, made for Monal. Other servers and other clients are not tested.** Sections 1 to 8 are about ejabberd, and section 9 has what is different with Prosody. The app itself is not tested either: what Monal sends is from its source, and the probe sends the same.

The bot is a normal account. An owner writes to it from an account of the same server, and gets an answer in the same chat. There are no rooms, no files and no encryption between the two ends.

| Part | Version |
|---|---|
| Server | ejabberd 26.04 and 26.12, the container images with the digests `sha256:68482e33…152b4a8` and `sha256:b7186d22…3a170`. `make live` takes 26.04, and `SERVER=ejabberd-26.12 make live` the other one |
| The other server | Prosody 13.0 (build 111 of 2026-12-04) and 0.12 (build 236 of 2026-04-29), the container images with the digests `sha256:ee36b9fd…bd712d` and `sha256:01c1fb2d…96e4c9`. They are builds of the two stable branches, because there is no image of a release. `SERVER=prosody-13.0 make live` takes one |
| Library | [mellium.im/xmpp](https://codeberg.org/mellium/xmpp) v0.24.0 with mellium.im/sasl v0.3.2 |
| App | the source of [Monal](https://github.com/monal-im/Monal) at commit `9cc401b9`, of 2026-12-29 |
| Network | an internal one of docker, with no way out and no open port |

- **Checked** means that I saw it in a run of `make live`. All of it is a proof in `xmpp/cmd/xmpp-probe`, and fails there when it changes.
- **Unit test** means a small test in `make test`, with no server.
- **Source** means that I read it in the code or in a document, but did not run that case.
- **Not tested** means neither.
- The limits and modules of the lab are the ones of the example configuration of ejabberd. One domain keeps its data in Mnesia, as in the example, and one in SQLite. Federation is off.

**26.04 and 26.12 gave the same result for each proof but one,** and there 26.04 is better: it ends the connection of a stranger who sends an element name that Go cannot read, see 3.

## The short answers

1. **Library:** mellium, for TLS, the login and the addresses. The loop that reads, the archive and the gate are our own, about 850 lines.
2. **TLS:** the login works over direct TLS and STARTTLS, and the client refuses each server that it cannot check, before it sends anything of the login.
3. **Identity:** ejabberd writes the sender, and nobody can forge it. Compare the address without the resource, byte for byte.
4. **What is ignored:** each form has a mark of its own. Carbons stay off and are never opened.
5. **No loss, no double:** read the orders from the archive of the server, and take a live message only as a bell. An unclear send can be settled, with a login with the same resource and a look into the archive.
6. **Limits:** 262144 bytes for one message after escaping, and 3000 bytes in a second after the first 20000.
7. **OMEMO:** Monal turns it on for each new contact. The owner must turn it off for the bot. The bot can see such a message and say so.
8. **Contacts:** messages need no contact. To show the bot online, accept the request of an owner only.

## 1. The library

mellium v0.24.0 is from 2026-12-30 and is worked on. Its license is BSD-2-Clause, and so are the ones of the three modules of the same project that it needs. It does what is hard to do well: STARTTLS, SCRAM with channel binding, and the normal form of addresses.

Three things in it are not good enough, so `internal/chat` does them:

| What | Result |
|---|---|
| The loop of mellium ends when a stranger with an address that it cannot read asks the bot something. ejabberd allows such accounts, for example with `♥`. | Checked. So the bridge must not use `Serve` |
| A login can end as "ready" on a server that asks for no password. | Unit test: `Login` looks at the state itself |
| It has no XEP-0198. | Source: [issue 335](https://codeberg.org/mellium/xmpp/issues/335). A program can add it, see 5 |

Why not the others, in short: [gosrc.io/xmpp](https://github.com/FluuxIO/go-xmpp) had its last release in 2020 and has no SCRAM. [xmppo/go-xmpp](https://github.com/xmppo/go-xmpp) is worked on, but mellium was good enough, so I did not test it.

## 2. TLS

| What | Result |
|---|---|
| Direct TLS on 5223 and STARTTLS on 5222 | both work, with TLS 1.3. Checked |
| What is in the open before STARTTLS | the address of the bot, and nothing of the login. Checked |
| The login | SCRAM-SHA-256-PLUS with plain storage, and SCRAM-SHA-1-PLUS with `auth_password_format: scram`, whose default is SHA-1. Both are bound to the TLS connection. The password itself is never sent. Checked |
| A certificate that is not trusted, or for another name | refused, on both ports. Checked |
| A server with no TLS, and one between the two that takes the offer of STARTTLS away | refused, and no login is sent. Checked |
| A server that offers only PLAIN | refused, also inside of TLS. Unit test |
| `starttls_required: true` | ejabberd refuses a login with no TLS. Without this option, it takes one. Checked |
| A wrong password | `not-authorized`. The password is in no error. Checked |

**After `not-authorized` the bridge must stop,** and not try again. With `mod_fail2ban`, which the example has, ejabberd shuts out an address for an hour after 20 failures (source).

**The password is the whole account.** There is no token with small scopes as in the Mastodon API. So the bot needs an account of its own, and the file with the password the mode 0600.

## 3. Who wrote it

| What | Result |
|---|---|
| A stranger writes `from` of the owner, of the bot, of the server, or of another resource of their own | ejabberd ends their connection with `invalid-from`, and nothing arrives. Checked |
| No `from`, or the own one | it arrives with the real address and resource. Checked |
| Two devices of the owner | the same address, with another resource each. Checked |
| A stranger, and the same name on another domain of the server | the gate refuses both. Checked |
| The same name on another server, a domain that only starts the same, a cyrillic letter | the gate refuses them. Unit test, with made-up messages. There is no federation in the lab |
| `OWNER`, full width letters, or a letter with no width | ejabberd makes the address of the owner out of them, so nobody else can have such an account. Checked |

**The rule:** cut the resource off, and compare the rest byte for byte with the list. Do not change it in any way first. The address in the list must be on the domain of the bot, and have only `a` to `z`, numbers and `. _ - + = ~`. The library and ejabberd do not agree on the normal form of other letters. `Owner` in `internal/chat` refuses such an address at the start.

**There is no id of an account behind the address.** When the account of an owner is deleted and somebody else registers the name, they are the owner. So open registration must be off, or the list must be changed first. Source: [RFC 6120](https://www.rfc-editor.org/rfc/rfc6120) knows only the address.

**A stranger can end the session of the bot, with 26.12.** It passes on two kinds of element names that the XML reader of Go does not take, such as `<𐀀/>`. The connection of the bot then ends. 26.04 refuses them, and ends the connection of the stranger. Checked with both. So an update of the server can open this way. Nothing is lost by it, because the orders come from the archive, but a stranger on the same server can do it again and again. This helps:

- **A privacy list** ([XEP-0016](https://xmpp.org/extensions/xep-0016.html)) that allows only the owners and the bot itself. ejabberd then drops all else of a stranger before it reaches the bot: messages, requests and questions. It is not in the archive either, and the stranger gets an error. Checked, also with the element above. The list must not allow the domain of the server, or it allows each account of it. XEP-0016 is deprecated, but ejabberd has it in the module `mod_privacy`.
- A wait that gets longer between two logins.
- **No question to the archive that gives back a message of a stranger.** The element can also be in the oldest message of the archive, from before the first start, or later when the server took older ones away. A bridge that asks for the oldest message of anybody then ends at each login. So it asks for the oldest message of the bot to itself, and only for the number of all messages. Checked in the run of the bridge with 26.12, with and without a privacy list. Each page for an owner has only messages with this owner. A message of an owner that Go cannot read would still stop it.
- **All work before the bot says that it is online.** ejabberd keeps what came while the bot was away, and sends it at that moment. So one such message ends each new session at once. Before it, the archive and a send work already. Seen in the run of the bridge with 26.12, which then had no more than 5 milliseconds for each session.

The bridge changes only its own list. It knows it by its name and by its form, and leaves a default list of somebody else as it is. Checked, also on a server without `mod_privacy`.

The privacy list is a second wall. The gate must hold without it.

## 4. What must be ignored

| Form | Mark | In the archive |
|---|---|---|
| groupchat, headline, error | the type | no |
| typing, a receipt | no body | no |
| a marker that it was read | no body | yes |
| a correction | `replace`, XEP-0308 | yes |
| a retraction. Its body has words of the app, not of the owner | `retract`, XEP-0424 | yes |
| a reaction | `reactions`, XEP-0444 | yes |
| a file | `x` of `jabber:x:oob` | yes |
| a forwarded message | `forwarded`, XEP-0297 | yes |
| a carbon | `received` or `sent`, XEP-0280 | see below |
| the bot's own message | its own address as the sender | yes |

The gate gives the same result for the live form and the one of the archive. Checked for each one. A `delay` that the owner writes into a message changes nothing: the time of an order is the one of the archive.

**Carbons.** A forged one from a stranger comes with the address of the stranger, so it is a message of a stranger. One that an owner forges is refused because of its form. The gate never opens what is inside. A real one comes from the own address, and only to a session that asked for them, so the bridge must not ask. Checked. The same is true for a forged page of the archive: it counts only from the own account. Checked, and a unit test with the right id of the question.

## 5. No loss, and nothing two times

### Messages to the bot

| What | Result |
|---|---|
| 28 messages of an owner and a stranger while the bot is away, read in pages of 4, with a stop in the middle | each one of the owner is handled one time, in order. Checked with Mnesia and SQLite |
| 50 messages of two devices, while the connection of the bot is cut again and again | each is handled one time. Checked with both |
| The id of the server in a live message (`stanza-id`) | it is the id in the archive. ejabberd takes out the ones that a sender forges for the address of the bot or the server. Checked |
| **Two messages can have the same id** | the id is the clock of ejabberd in microseconds. 801 messages at the same time had 800 ids. Checked with Mnesia, where it happens often. I did not see it with SQLite |
| The order of live messages | not always the one of the ids, when more than one session writes at the same time. Seen in the lab, no proof of its own |
| A message with the hint `no-store` | it is not in the archive, and has no id. Checked. Monal writes the hint `store` |
| The same id of the sender two times | two messages. Checked. The id of the sender alone proves nothing. An app that sends a message again after a lost connection uses the same id and text, so the bridge counts that as one question for 5 minutes. Checked in the run of the bridge |
| The number of messages (`max` 0, and the `count` of the answer) | all servers of the lab tell it, and send no message with it. Checked |
| The archive of an account that is off, that leaves somebody out, or a server with none | `Archive` refuses each. Checked |

**The way that holds:** take the orders only from the archive ([XEP-0313](https://xmpp.org/extensions/xep-0313.html)). A live message only says that it is time to look. `Inbox` in `internal/chat` does it:

- It asks for one owner at a time, from a minute before its place on, and remembers what it has done in that time.
- It tells two messages apart by the id of the server, the address, and the id of the sender together.
- Each page starts again at the last id of the page before. With only `after` and the last id, the second message with that id is lost.
- The place never goes over the time that the server has now. When its clock was ahead and is right again, the place goes back to the oldest message that `Inbox` remembers, and that is at least the last 200. When this is not enough, it passes over all that is there, and the owner hears that something may be gone. Unit test, with a small server.
- An empty page is not the end. Only `complete` is.
- The place goes over no message that is not done. It must be saved in one write with the message.

**The first start must handle nothing old.** An `Inbox` with no time reads the whole archive, so each old message would be an order. So the bridge must set the place to now at its first start, by the clock of the server and not its own. The same is true for an owner who is new in the list. The place alone is not enough, because `Inbox` goes back a minute behind it: the bridge must also keep the time of this start, and pass over what is older. The time of a message in the archive is from the clock of the server.

**The clock of the server:** ejabberd has no module in its example that tells the time. So the bot sends an empty message with the hint `store` to its own address, and looks at its time in the archive. An owner sees nothing of it. What an owner wrote before has an older time, and what comes after it a newer one. Checked with Mnesia and SQLite, and also before the bot is online.

**The archive is off by default.** `mod_mam` has `default: never` when the configuration does not say `always` (source). The example says `always`. So the bridge must check it at each login, and turn it on or refuse to start. The server must also keep messages longer than the bridge can be away: ejabberd deletes none by itself, only with the command `delete_old_mam_messages` (source).

**The live message does not always come.** When another program uses the account of the bot with a higher priority, only that one gets it. Checked. So the bridge must also look into the archive from time to time, such as each minute.

### Answers of the bot

There is no receipt of the server for a message. ejabberd works on what a connection sends in order, so a ping after the message is one: when its answer comes, the message is in the archive. Checked 20 times. One time, with Mnesia and three servers at work on the same computer, the first look did not find it. So the bridge looks five times before it says that a message is not there.

| What | Result |
|---|---|
| The connection is cut at 9 places before, in and after the message | the owner gets each answer exactly one time. Checked with both |
| The server has unread bytes of the old connection, because of its limit for the speed | it still reads them after the cut, and the message arrives seconds later. **With a new login with the same resource it does not:** the old session ends. Checked both ways |
| The owner is away | all answers are in the archive of the owner. The offline store has 100, and the answer 101 comes back as an error, but is in the archive too. Checked |

**The way that holds** after an unclear send:

1. Write the id and the time of the answer into the state file before the send.
2. Log in again **with the same resource.** This ends the old session, so nothing of it can arrive later.
3. Look for the id in the archive of the bot, five times in 2 seconds.
4. Send it again only when it is not there. An error of the look is no "not there".

The look starts a minute before the time of the send. This time must come from the clock of the server, not from the one of the bot, or the two clocks must agree within a minute. The probe ran on one computer, so it did not test that.

**An error that comes back for an answer is no reason to send it again.**

### A lost connection

| What | Result |
|---|---|
| A line that is silent, as after a change of the network | nothing shows it, no error comes. Only a ping with a limit for the wait does. Checked |
| A message that went into the dead line | it is in the archive. Checked |
| `mod_ping` | ejabberd does not ping by itself in its default (source) |
| A restart of ejabberd | the archive of the sender has all that got an answer to its ping. Checked with both. In the archive of the other person, **the newest message was gone once,** in about 20 restarts that came milliseconds after it. That was with SQLite, on a busy computer |
| **ejabberd is killed** in the moment after a message | with Mnesia the newest message can be gone, although the ping had its answer. With SQLite it was there. Seen in each run, and no proof fails on it |

So use the SQL archive when you can. ejabberd itself says at its start that Mnesia is not recommended for the archive.

**XEP-0198 works, and version 1 does not need it.** ejabberd keeps a session for 300 seconds, says how many stanzas of the bot it has, and sends again what the bot did not confirm. Checked. But a resume can fail at any time, and then the archive is needed anyway. One way for all cases is better than two.

**20 logins one after the other** leave no goroutine behind. Checked.

## 6. Limits

| What | Result |
|---|---|
| One message of more than 262144 bytes | `policy-violation`, and the connection ends. It counts **after escaping:** 52408 signs `&` are too much. Checked |
| Speed | the first 20000 bytes are free, then it is 3000 bytes in a second. 40000 bytes took 9 seconds. Checked |
| A second login with the same resource | the older one ends with `conflict`. Checked |
| `kick_session`, with which an admin ends a session | the bot gets `conflict` too, so it looks like a second copy. Seen in the run of the bridge |
| Sessions of one account | 10 (source) |

Both limits are from the example, and the admin can change them. An answer of 64 KiB needs about 15 seconds at this speed. **The ping after an answer must wait as long as its bytes need,** or a slow answer looks like a lost one. Parts of about 8000 bytes keep each wait short. They arrive in order, because one connection sends them, so they need no numbers.

**Text comes back as it was written,** with line breaks, emoji, `<` and `&`. `\r\n` becomes `\n`, and signs that XML cannot have, such as zero and escape, become `�`. Checked.

## 7. OMEMO and Monal

All of this is from the source of Monal at the commit above. **The app part is not tested.**

- A new contact has encryption on. The setting is "Enable encryption by default for new chats", and it is on when nobody changed it (`MLXMPPManager.m`, `DataLayer.m`). Monal shows it only with the advanced settings (`GeneralSettings.swift`).
- When the owner opens the chat, Monal looks for keys of the bot. There are none, so it says **"No OMEMO keys found"**, with the button **"Disable Encryption"** (`ChatView.swift`). After that button, messages are plain text.
- Monal does not turn it off by itself. A message that is sent before has the body `[This message is OMEMO encrypted]`, and **the real text is not in it for the bot**. When the owner has only one device, it is in it for nobody (`MLOMEMO.m`, `encryptMessage`).
- The bot can see such a message: it has the element `encryption` of [XEP-0380](https://xmpp.org/extensions/xep-0380.html), also when there are no keys at all.

With the real server: an owner who asks for the keys of the bot gets `item-not-found`, for the old and the new form of OMEMO. The gate says `encrypted` for both forms of the message, live and from the archive, and never takes the body as an order. Checked.

**The bridge must answer one time:** the bot cannot read this, open the details of the contact, turn encryption off, and send it again. A message that only carries keys (`keys` in the gate) gets no answer.

**The bot must never publish OMEMO keys.** Then Monal would encrypt with no warning.

What this means: the text is protected by TLS on the way, and the admin of the server can read it. The archive has it in plain text.

## 8. Presence and contacts

| What | Result |
|---|---|
| Messages with no contact | they go both ways. Checked |
| Presence with no contact | nobody sees the bot online. Checked |
| A bot that never said that it is online | no live message comes, but it is in the archive. Checked |
| The request of an owner | the bot accepts it and asks for the same. The owner then sees the bot online. Checked |
| The request of a stranger | the bot does not answer, and the stranger does not see it. Checked |
| A request with no answer | it comes again at each login, so none is lost while the bot is away. Checked |

Monal accepts the request of the bot by itself when it already has the bot as a contact (source, `xmpp.m`).

A question (`iq`) of a stranger gets `service-unavailable`. ejabberd gives the same for a resource that is not there, so it does not show that the bot is online (source, [RFC 6120](https://www.rfc-editor.org/rfc/rfc6120)).

## 9. What is different with Prosody

The lab has the flat files of Prosody (`internal`), an archive that is off until the account turns it on, an expiry of 30 days, and its normal limits. All proofs ran with 13.0 and 0.12. What is not in this section was the same as with ejabberd: TLS, a wrong password, contacts and presence, carbons, the forms to ignore, OMEMO, a cut connection, and `conflict` at a second login with the same resource.

### The archive

| What | Result |
|---|---|
| `default_archive_policy = false` | the settings say `never`, until the account sets `always`. That stays, and it is only for this account. Checked |
| `mam_smart_enable = true` | the first question of a client turns the archive on, and the answer is already `always`. So a client cannot see that it was off. Only the empty archive shows it. Checked |
| A message from before the archive was on | it is not in the archive. **It does not come live either:** who asks the archive gets no stored messages when they go online. Checked with both settings |
| A message between the last look and the moment when the bot is online | it is in the archive, and never comes live. So the bridge looks one more time after it is online. Checked |
| The expiry | a job deletes old messages each day, and at the start of the server (source). A page after an id that is gone gets `item-not-found`. Checked. The bridge keeps a time and no id, so it does not meet this |
| The size | flat files hold 10000 messages for each account (`storage_archive_item_limit`). When they are full, the oldest go (source). With a limit of 100, 150 messages of a stranger pushed the one of the owner out. Checked |
| The id of a message | random, or with the time in front in 13.0 (source). So two messages do not share one. ejabberd has the clock |
| `stanza-id` | the server writes one with the address of the bot. **One that a sender forges for this address stays in the message,** in front of the real one. Checked. So never trust it. The bridge does not read it |
| The time of a message | 0.12 writes whole seconds. Checked |
| A page | 50 messages at most (source) |

**What the bridge does:** it turns the archive on for its own account, with a question that has no address, so the server can take it for no other account. It reads the setting back, and stops when it is not `always`. It writes down until when it has read all. When the archive has no message of the bot to itself, was off, or the oldest one of them is newer than that, messages can be gone, and each owner gets a word. Nothing old is asked again. A message to itself each day keeps the archive from being empty after a month with no chat, which would look the same as a loss.

### The rest

| What | Result |
|---|---|
| A forged `from` | Prosody writes the real address over it, and the connection goes on. Nobody can forge it. Checked |
| Privacy lists | none, the server says `service-unavailable`. `mod_blocklist` can only block named addresses, and not all but the owners. So only the gate of the bridge keeps strangers away. Checked |
| Element names that Go cannot read | Prosody refuses all of the list that ejabberd 26.12 passes on, and ends the connection of the stranger. Checked |
| The login | SCRAM-SHA-1-PLUS with 13.0. 0.12 has no channel binding for TLS 1.3, so it is SCRAM-SHA-1. Checked |
| Speed | 10 kB in a second, after the first 20 kB. 40000 bytes took 4 seconds. Checked |
| One message of more than 262144 bytes | 13.0 ends the connection. The library cannot read its reason, and only says that the connection ended. 0.12 took such a message. Checked |
| A new login with the same resource, with unread bytes of the old one | nothing of the old session arrives after it. What the server took before is in the archive then. Checked |
| Two programs of the bot | the same as with ejabberd. Checked |
| An owner who is away | all 101 answers came at the login of the owner. None came back as an error. Checked |
| XEP-0198 | the server keeps a session for 600 seconds. Checked |
| A restart | `system-shutdown`, and nothing was lost. Checked |
| **Prosody is killed** right after a message | nothing was lost in the archives of both. Checked, but not with a loss of power |
| An admin who ends the session with the admin shell | the reason is not `conflict` (source), so the bridge logs in again and goes on. Seen in the run of the bridge |

## What the bridge must do differently from the fediverse one

1. **One open connection, not a look each 5 seconds.** It needs a ping, a limit for the wait, and a login again with a wait that grows. A live message rings, and the archive is read at each login, at each bell, and each minute.
2. **The place is a time and a list,** not an id. The ids are not unique, see 5. **The first start sets the place to now, by the clock of the server, and handles nothing older.** So does a new owner in the list.
3. **An unclear send is settled with an id of our own** and a new login with the same resource, not with a look at the text under a post.
4. **The resource is fixed.** When the session ends with `conflict`, a second copy runs somewhere: stop, and do not log in again, or both throw each other out for ever.
5. **The owner is an address, not an id.** No lookup at the start, and nobody checks that the account is still the same person.
6. **A password, not a token.** Stop after `not-authorized`.
7. **Check the archive at each login,** turn it on for the own account when it is off, and refuse a server that keeps nothing all the same. Tell the owner when it does not go back to the last look.
8. **Nothing to escape but XML.** An answer reaches only the address in `to`. So there is no markdown, no check who got it, no delete, and no stop after a wrong answer.
9. **A limit in bytes after escaping,** and a speed. Parts come in order.
10. **New kinds to refuse:** carbons, corrections, retractions, reactions, encrypted messages. An encrypted one gets a short word, all others none.
11. **Contacts:** accept the owners, and set the privacy list at the start.

## Not tested

- Monal itself, on a phone: the word about the keys, the button, how a long answer looks, and what its push does.
- Other servers, other clients, versions other than the four, and a configuration with other limits or modules. Prosody was tested only with its flat files, not with SQL.
- Federation. It is off in the lab. One unit test shows that an address of another domain is refused.
- Rooms, files and OMEMO. Version 1 has none of them.
- A certificate that ends while the bot runs, and a real certificate authority.
- A loss of power, a full disk, and a cluster of ejabberd. The one kill is in 5.
- A bot and a server with clocks that are more than a minute apart.
- `mod_fail2ban`, and the limit of 10 sessions. Both are from the source.
- An archive with many thousand messages, and a connection that is open for days.
- Two messages with the same id, the same sender, and the same id of the sender. The bridge would take them as one.
