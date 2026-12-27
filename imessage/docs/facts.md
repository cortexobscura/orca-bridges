# iMessage facts for a bot on a Mac

Date: 2026-12-27. This is milestone 1 of [the plan](https://github.com/cortexobscura/orca-bridges/issues/13): a probe with no Orca. **No live account was used, and the probe never ran against a real database.** So all about the behaviour of Messages itself is open, see the last part.

- **Proved** means that a test of this folder shows it, or that I ran the command on macOS 26.
- **Read** means that I read it in code, in a schema or in the documentation, and did not run it.
- **Open** means neither.

Sources:

| Name here | What |
|---|---|
| schemas | [beeper/platform-imessage](https://github.com/beeper/platform-imessage/tree/main/schemas), MIT: empty schemas of the database, from macOS 11 to 27.2.1. I read 14.6.1, 15.6.1, 26.6.2 and 27.2.1. |
| dictionary | `Messages.sdef` of Messages on macOS 26 |
| Orca | [stablyai/orca](https://github.com/stablyai/orca) at the tag v1.4.324, `src/main/imessage/` and `src/shared/imessage-address.ts`, MIT. No code of it was copied. |

## The database

| Fact | Status |
|---|---|
| The probe takes the empty schemas of macOS 15.6.1, 26.6.2 and 27.2.1. It refuses the one of 14.6.1, which has no `schedule_type`. | Proved, with databases made from these schemas |
| 27.2.1 has new columns next to them. So the probe checks only the columns that it needs, and an unknown further one is no reason to stop. | Read, schemas |
| `message` has `AUTOINCREMENT`. So no row number comes again, also when the newest messages are deleted, and `sqlite_sequence` has the highest one that ever was. The probe needs this and stops without it. | Read, schemas. Proved with an invented database |
| `date_edited` and `date_retracted` have no default, so NULL and 0 both mean "no". All other columns of the gate must be exactly 0 or empty. If a normal message has NULL in one of them, the probe refuses it and names the column. | Read, schemas. What real rows have is open |
| With `-readonly`, sqlite3 sees a message that is only in the WAL file. With `immutable=1` it does not. `chat.db` and `chat.db-wal` do not change by the reading. `chat.db-shm` can change: sqlite notes its readers there, as each program that reads does. | Proved for the first two. A hash of the third one changed in a review |
| The file is known by its number and the time of its birth. The number of the device is not used, because it can change at a new start. | The last part is assumed |
| A row can be there before it has a chat. The probe holds its place open for an hour. | Read, Orca. Proved with an invented database |

## The text

`attributedBody` is an archive of `NSArchiver`. The probe knows the two forms that Foundation writes for a string and for a mutable string, and refuses everything else. It does not search for text in the bytes, so a damaged body never gives a part of a text.

**Proved** on macOS: Foundation wrote bodies with quotes, line breaks, emoji, and 1 to 70,000 characters, and the decoder read each of them. The fuzz test found no crash.

Open: whether Messages uses a third form, for example for a text with a mention or an effect. The report would then have "its text cannot be read".

## The gate

All rules of the plan are in one function, [`gate.Check`](../internal/gate/gate.go), which reads nothing and changes nothing. Each refusal has a reason with no address and no text.

| Rule | What the plan does not say |
|---|---|
| the row is stable | nothing changed for 3 seconds while the computer was awake, in two looks at least. How long a flip of `is_from_me` can take is open: the report has the slowest one. |
| `is_from_me` is 0 | NULL and each other value are refused too |
| the service is `iMessage` | also the service of the sender's address must be it |
| the paired sender, the receiver is the bot | addresses are compared in one form: small letters, no `E:` or `P:` in front. An address with a letter that is not plain is no address |
| a normal new text | 16 columns, see `Plain` in [chatdb.go](../internal/chatdb/chatdb.go). Spam, a downgrade, an automatic reply and a planned message are refused too |
| newer than the pairing | by the row number **and** by the date |
| the guid was not seen | also when the row has another number |
| not an answer of the bot | other quotes, line ends and characters that nobody sees do not matter. Also refused is each text with the name of the program in it, and each part of an answer with 8 letters or digits. See below |
| the paired chat with one other person | `style` 45, the exact guid, one chat only |

When a row that passed later says that the bot sent it, the gate has a hole. The probe then stops for good.

### The text of the bot, seen as an order

When a row of the bot looks received for more than 3 seconds, only its text can still refuse it. To compare it with the answers is **not enough**: Messages could send an accent in another form, add a variation selector, lose an emoji or cut the text. A review showed that such a copy passed, got an answer, and began a loop. How often Messages does this is open.

The probe is now safe against this because its texts are fixed: each has the name of the program in it. A test has changed copies of old answers, and none passes. Less than 8 letters that are left of an answer would still pass.

**The real bridge has no number and no name in its texts, so it still needs its own answer to this.** It must not take over the comparison alone. The slowest flip in the report says if a longer wait can help.

### What the tests prove

Each rule of `gate.Check` was broken one time, alone, and a test failed each time. The same was done for the main rules of the send, the pairing, the reader and the report. These are not covered in that way:

- The checks inside of `send.applescript`. A test only sees that each line is there and in its place before the send. If they work in Messages is open.
- `-readonly` and `query_only` cover each other. A test fails when both are gone, not when one is.
- A database that is replaced between the two questions of one `Check`. No test can hit this moment.

**What the gate cannot see** is in the plan: a stolen phone, a taken account, a SIM swap, a program that writes a false row.

## The send

| Fact | Status |
|---|---|
| The chat, the address and the text go to `osascript` as JSON through stdin. The script is always the same and has none of them in it. It reads them with Foundation. Quotes, line ends, emoji, a hyphen in front, AppleScript code and a text of 340,000 bytes arrive as they are. | Proved with the real `osascript` and the real script, but for the part that speaks to Messages |
| A value that is missing or empty ends the script before the send. | Proved in the same way |
| Arguments would not be good enough: `ps` runs as root and shows them to each user of the computer. The values are in no argument and in no environment. | Proved: `ps` had the running `osascript` in its list and none of the values |
| The script writes one line to stderr right before the send. An error with no such line means that nothing was sent. All else is not clear: a timeout, a kill, an error after the line. | Proved with the real `osascript` with no app, and with a false one. The idea is from Orca |
| The script checks the guid of the chat, the service, that the account is on and connected, and that there is exactly one other person with the paired address. | Compiled in CI, and a test finds each line. That it works in Messages is open |
| It does not start Messages. When Messages is not running, nothing is sent, and the report has that reason. | Proved with another app that was not running |
| "tried" and the highest row number are on the disk before the send. There is no second send after that, in no case. | Proved with a `kill -9` at 7 points |
| An own row that is in another chat, not over iMessage or marked as downgraded stops the probe for good. | Proved with an invented database |

The answers have a number, so the probe also finds an own row whose text Messages changed. The report counts these. A real bridge has no number in its texts, so this count tells if it can compare them.

## The permissions

| Fact | Status |
|---|---|
| A plain `go build` for an Apple chip has an ad-hoc signature, and its designated requirement is the hash of this one build. So the permission cannot hold after a new build. | The requirement is proved with `codesign --display --requirements -`. What macOS does with it: read, [TN3127](https://developer.apple.com/documentation/technotes/tn3127-inside-code-signing-requirements) |
| With a certificate, the requirement names the identifier and the certificate. `make sign` does this. | Read. **Step 11** of the hand test proves it |
| For a program in a terminal, macOS asks for the permission of the terminal. For a job of launchd, it asks for the program itself, also when `sqlite3` or `osascript` do the work. | Assumed |
| Whether macOS asks at all for a program with no app folder and no `NSAppleEventsUsageDescription`. If it does not, the program needs an app folder around it. | Open |
| macOS 27 can refuse to read the database for about a minute after the start. The probe tries again and does not take this for an empty database. | Reported |

## What Orca's connector knows

The desktop app Orca has a connector of its own, which is switched off in its releases. Most of it is for a chat of the owner with themself. For a separate account of the bot it has a short way.

**It knows this, and the plan does not:**

- A row can be written before its place in a chat. A bridge that only goes on by row number loses this message. The probe has the same rule now.
- Addresses come with `E:`, `P:`, `mailto:` or `tel:` in front, and Orca also expects phone numbers with spaces. A plain comparison of the text would refuse the owner.
- The receiver can be one of several addresses of the account. The probe takes one. The account of the bot should have only one.
- The sender must check more than the guid of the chat: the account, its service, that it is on, and the one participant. The probe does this too, and also that the account is connected. Orca also keeps the id of the account. The probe does not, because the account of the bot is the only one in the test.
- A line on stderr before the send tells "surely not sent" from "not clear".
- The values through stdin and not as arguments. The probe does this too now.
- It holds one lock for the whole macOS user. The probe has one for each folder, so two folders can answer the same person.
- It refuses rows that are dated in the future, and rows older than one hour. The plan has no such rule. The probe must count late messages, so it has none either. The bridge needs a decision: an order that is hours late can be a surprise.
- It pauses after a send with no clear result until a person looks. The probe goes on, because it wants to count.
- For later milestones: files must lie below `~/Library/Messages` before a send.

**Here the plan is stricter, and I kept the plan:**

- Orca's way for a separate account takes a new row at the first look. It does not wait until the row is stable, and does not compare the text with its own answers. If a row of the bot first shows `is_from_me` 0, Orca would take it for an order.
- Orca does not look at spam, downgrade and automatic replies.
- Orca goes on in a replaced database by the date. The probe stops, and wants a new pairing.
- Orca keeps the number of the device in the identity of the file. If this number changes at a new start of the system, the file looks like another one. Assumed.
- Orca says that Messages uses a deleted row number again. The schemas say no.

## Open: only the test by hand can tell

[hand-test.md](hand-test.md) has not been done. Open are:

- **If Messages sends and gets messages with a locked screen, after sleep, and with the user in the background.** This can stop the project.
- If an account with only an email address works, and has no way for SMS.
- If the guid of the chat in the database is the id of the chat in AppleScript, also with the prefix `any;` that macOS 26 is said to use.
- If the handle in AppleScript has the form that the script expects. A phone number with spaces would be refused.
- How often and how long `is_from_me` is wrong.
- If the permissions stay after a new build with the same certificate, and after a new start.
- If Messages changes quotes, line breaks or emoji.
- What `is_kt_verified` says. The report counts its values.
- Links, long texts, and more than one address of the owner. The probe does not test them.
- If the account stays active for a week.
