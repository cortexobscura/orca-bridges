# Fediverse facts for a bot that answers direct posts

Date: 2026-12-31. This is step 1 of a bridge between the fediverse and an Orca bot: find out what a real server does, before a bridge is built on it. The bridge came after it, see the [README](../README.md).

The bot is a normal account, and the program uses the Mastodon client API. An owner writes a direct post to the bot, from the same server or from another one, and gets a direct post back.

| Part | Version |
|---|---|
| Server | GoToSocial 0.22.6, two of them, the container image with the digest `sha256:6bf55df3…55aea` |
| Federation | between the two, with HTTPS, a test certificate that both check, and signed requests. No check is turned off |
| Network | an internal one of docker, with no way out and no open port |

- **Checked** means that I saw it in a run of `make live`. All of it is a proof in `fediverse/cmd/fedi-probe`, and fails there when it changes.
- **Source** means that I read it in the code of GoToSocial 0.22.6, but did not run that case.
- **Not tested** means neither.
- "The plan" is the plan of the bridge, which is not in this repository.
- The settings are the defaults of GoToSocial. The lab only changes what it needs to run: the address of the other server is let in, although it is a private one, the probe is a trusted proxy, and the two servers have no rate limit for each other.

All proofs also ran against a second Mastodon-compatible server, alone and in federation with GoToSocial. Servers differ in many details. Where a rule below is stricter than GoToSocial needs, it is made to hold for both. The config of the probe has the results that can differ, so it can run against other servers too.

## The short answers

1. **Identity:** look up the full address of each owner at the start, and compare the id of the account later. The display name and the user name say nothing.
2. **Direct only:** the visibility arrives right, also from another server.
3. **Missed posts:** nothing is lost when the program reads down from the newest notification to its place, and follows the link to the next page also from an empty one. `min_id` alone is not safe on all servers. A notification that someone cleared is lost.
4. **Recipients:** an answer must be escaped, or nearly each form of a name in it reaches that person. An escaped one reaches the owner only.
5. **Threads:** a reply goes to the people that its text names. It does not go to the others in the thread.
6. **Visibility:** without one, GoToSocial makes the answer to a direct post **unlisted, so everyone can read it**.
7. **Double posts:** `Idempotency-Key` is ignored. The program can find its answer under the post of the owner.
8. **Long answers:** 5000 characters, all counted alike. Parts can arrive in another order, so they need numbers.
9. **Text:** the html becomes the text that was written, with line breaks, links and code.
10. **Token:** four small scopes are enough.
11. **Federation:** all of this holds in both directions between two servers.

## 1. Identity

| What | Result |
|---|---|
| `acct` is the bare user name for an account of the same server, and `name@domain` for another one. With the domain of the own server added, it is the full address. | Checked |
| An account with the same user name on the other server, and strangers who take `owner` or the full address of the owner as their display name: none passes the gate. | Checked, from both servers |
| The `id` stays the same when the display name changes, and is the one that a search for the full address gives. | Checked |
| `account_domain` in `/api/v2/instance` is the domain of the addresses. `domain` is the host name, which can be another one. | Checked with other domains by hand, not in `make live` |

**Compare the id, not the address in the notification.** A server can know an account only from its posts, and then give the host name of its server in place of the domain of its address, until something looks the address up. This matters when the two are not the same. So at the start, search for `@name@domain` with `resolve=true`, take only the exact address, and keep the id. A wrong name then stops the bridge at its start, and not at the first post.

## 2. Direct only

Posts of the owner that are public, unlisted, for followers and direct all make a notification `mention`. `status.visibility` is `public`, `unlisted`, `private` or `direct`, also when the post came from the other server. The gate takes only `direct`. Checked.

## 3. Missed posts

| What | Result |
|---|---|
| 14 posts of two owners while the program is stopped, read in pages of 4, with a stop in the middle: each is handled one time. | Checked |
| 24 posts at the same time, while the program reads: each is handled one time. | Checked |
| `min_id` gives the oldest page after the place. | Checked for GoToSocial. **Do not trust it on other servers:** one that gives the newest page makes the program lose all before it |
| Posts of another server arrive in another order than they were written, such as 3, 1, 5, 9. | Checked |
| After `POST /notifications/clear`, no post is found by a program that reads notifications. The post itself is still there for one who knows its id. | Checked |
| `POST /notifications/:id/dismiss` is error 404. | Checked |
| `X-RateLimit-Limit` is 300, for 5 minutes and one address. One request more is error 429, with no `Retry-After`. | Checked. That it is for 5 minutes is from the source |

**A sure way for one time each.** Keep a place. Read from the newest notification down with `since_id` and `max_id`, then handle them from the oldest one on. `After` of `internal/masto` does this.

**An empty page is not always the last one.** GoToSocial leaves out hidden notifications, such as the ones of deleted posts, after it made the page. The page is then short or empty, but its `Link` header still names the next one (source, and a run of the probe failed on it). So a reader must follow `rel="next"`, also from an empty page. Otherwise a stranger who writes and deletes many posts can hide the one of the owner. In the proof, a stranger writes and deletes 6 posts after the one of the owner, and the program reads pages of 3: the post of the owner is found. Checked. A server that gives an empty page and no link gives a program no sign of this, so test a new server for it.

**The ids are not in a strict order.** GoToSocial makes the part after the millisecond by chance, and writes a notification some time after it has its id (source). So one can appear below another one that was already read. `Inbox` of `internal/masto` keeps its place one minute behind, and remembers what is done after it. The place goes over no notification that is not done. I never saw this happen in the lab. A test with a small server that does it is part of `make test`.

**Polling each 5 seconds** is 60 requests in 5 minutes of the 300. The limit is for the address, so other programs behind the same address use it too.

**So nobody may clear the notifications of the bot,** also not a person who signs in as the bot. The bridge must never do it.

## 4. Recipients

A direct post goes to each account that its text names. These forms in an answer made a mention in GoToSocial, and the named account did get the post. Checked:

| Form | `text/plain` | `text/markdown` |
|---|---|---|
| `@name`, `@name@server`, in capital letters | mention | mention |
| in brackets, in quotes, after a slash, in bold | mention | mention |
| in a quote, in a list, as the text of a link | mention | mention |
| `` `@name` `` | no | no |
| in a block of code, or in code after a space | **mention** | no |
| `https://server/@name` | no | no |
| `"https://server/@name"`, in quotes | **mention** | **mention** |
| `<https://server/@name>` | **mention** | no |
| `\@name` | **mention** | no |
| `&#64;name`, `＠name`, a sign with no width after the `@`, or an address such as `me@server` | no | no |

Other servers have other rules for this, so no list of forms is safe. The answer must have no bare `@` at all, but the one of the owner.

**The way that holds:** send the answer as `text/markdown`, put a backslash in front of each sign that markdown uses, and of each `@`, and write `@` in a link as `%40`. `text.Markdown` does this. All 22 forms were sent this way, to an owner on each server and with the name of an account on each server: the response names the owner only, and the other account gets nothing. Checked. The reader sees the text as it was written. For a server that takes plain text, `text.Quiet` puts a sign with no width after the `@`. That holds too, but the sign stays in the text when someone copies it.

**The response shows who gets the post:** `visibility` and `mentions`. In each case above, the accounts in `mentions` were the ones that got it. `Check` compares both.

**A delete works** for an owner on the same server and on the other one: their copy went away too. Checked. It cannot take back what was read, and a server does not have to obey.

**An unknown name** is only text for GoToSocial. Other servers can refuse the whole post, or ask another server for the name. With an escaped name the post is taken. Checked.

## 5. A reply in a thread

The owner names the bot and a third account. The answer names only the owner: the third account gets nothing, also when it is on the server of the bot. Checked.

**A reply with no name in it reaches nobody** in GoToSocial, not even the owner. Checked. So the name of the owner must be in each part of an answer.

## 6. Visibility

| What is sent | GoToSocial |
|---|---|
| no visibility | `unlisted`, the default of the account |
| no visibility, as a reply to a direct post | **`unlisted`** |
| `Direct ` or `DIRECT` | error 422 |
| `direct`, and no name in the text | it takes the post, and nobody gets it |

Checked. So the bridge must always send `direct`, and check the response.

## 7. Double posts

| What | Result |
|---|---|
| Two posts with the same `Idempotency-Key` are two posts. | Checked |
| The connection ends when the request is sent, or some milliseconds later. Often the post is there, and sometimes it is not. | Checked |
| `GET /statuses/:id/context` of the post of the owner shows the direct answers of the bot. | Checked |

**The way that holds:** after a lost connection, look under the post of the owner for an answer of the bot with the same text, for 2 seconds. Send it again only when it is not there. In 10 breaks on each server, the owner got each answer one time. Checked.

- An error of this look is not a "no". With a token that ended, or a post that is gone, the bridge must not send again.
- A server that needs longer than 2 seconds for a post can still make a double one. Not tested.

## 8. Long answers

| What | Result |
|---|---|
| `configuration.statuses.max_characters` of `/api/v2/instance` is 5000. | Checked |
| `configuration.statuses.supported_mime_types` there has `text/plain` and `text/markdown`. | Checked, by the bridge at its start |
| Each unicode character counts as 1. A mention and a link count in full, and so do the backslashes. | Checked with ASCII, `é`, an emoji and a link, for the limit and one more |
| One more is error 400, and nothing is posted. | Checked |
| A text of about 10500 characters is 3 parts. All its lines, empty lines, spaces at the start of a line, html and markdown signs come back from what the owner got. | Checked, on both servers |
| Three parts that were sent one after the other arrive at the other server in another order, such as 1, 3, 2. | Checked |

- **Put a number in each part,** such as `(2/3)`. A part that arrives before the one above it can also lose its place in the thread. The time of the posts is no help, because it can be the same.
- Spaces and line breaks at a cut are not sent. The end of the post stands for them.
- The probe counts the text after it is escaped, so a text with many signs makes more parts.

## 9. Text

`text.Plain` makes text out of the html. For a post with two lines, an empty line, `<`, `&`, a link, code in a line and a block of code, the result was exactly what the owner wrote, from both servers. Checked.

- Servers write a mention in different ways, and some take away its `class`. So the mention of the bot is a link with the name of the bot that goes to its server. It is left out in each place, not only at the start.
- A line break can be `<br>` or a plain line break in the html. Both are kept.
- The mention of another account becomes `@name@server`, also when the html shows only `@name`.
- A link whose text is another address shows both.

## 10. Token

| Without this scope | What fails |
|---|---|
| `read:accounts` | the own account, and the search for the owner |
| `read:notifications` | the mentions |
| `read:statuses` | the look for an answer that is already there |
| `write:statuses` | a post, and its delete |

Checked: with these four all works, and without one of them its calls are error 403.

**A revoked token** gives error 401 in all these calls. Checked. Other servers can answer 403 or 404, so the bridge should ask for its own account when one of these comes, and stop when that fails too.

The token goes through a file that only its owner can read. No error has it, and the probe looks for all its secrets in its own output before it prints it.

## 11. Federation

All proofs above with an owner on the other server went through real federation. The first post between two servers can be late: the receiver must first get the key of the sender, and refuses posts until it has it. The sender then tries again later. So the probe lets all accounts write one time before it starts.

## What the plan must change

1. Not `min_id`, but down from the newest one to the place, with the `Link` header (3).
2. The list of the owners becomes ids at the start (1).
3. Each part of an answer names the owner (5), has a number (8) and is escaped as markdown (4).
4. Nobody may clear the notifications of the bot (3).
5. After a lost connection, the look under the post of the owner can also fail. That must not count as "not there" (7).

## Not tested

- GoToSocial 0.23, and other servers such as Mastodon.
- A server that is away for a long time while posts wait at the other one, a restart of a server, and a loss of power.
- An edit of a post by the owner, a poll, a file, and a content warning in an incoming post.
- Accounts that are locked, blocked, muted or moved, and an address that a new person gets after a delete.
- Streaming.
- How apps show a thread with escaped text, and what they put into a reply by themselves.
- A real network, and polling over hours. The rate limit was only counted.
