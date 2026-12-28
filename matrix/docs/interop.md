# interop: the list for a real client

The owner does this by hand with Sable v2, the real homeserver and the real bot: before the first real use, and again after an update of Sable, of the homeserver or of mautrix-go that touches one of these paths. It takes about 40 minutes. The proofs in [facts.md](facts.md) play the owner with the same library as the bot, so only this list shows what a real client does.

Before you start:

- The [setup](../README.md#setup) is complete, and the bridge is installed as [the service](../README.md#start-at-login).
- Sable is logged in as you, and this session is itself verified.
- You have a second client for step 9, such as a private window of a browser.
- `kali-matrix` must be found in your terminal. If it is not, run `export PATH="$HOME/.local/bin:$PATH"` there first.
- Take harmless questions.

Write down the date, the version of Sable and of the homeserver, and the commit of this repository.

| | do this | this must be seen |
| --- | --- | --- |
| 1 | `kali-matrix stop`, then `kali-matrix pair`. Open a **new** direct, encrypted chat with the bot, and write `test`. Open the source of this message, look that `sender_identity.verified` is `true`, and paste `sender_identity.master_key` into the terminal. Write the word that the terminal shows into the chat | The bot joins by itself. The program says "paired", and the bot writes one message that starts with `[bridge]` |
| 2 | Open the source of that message. Compare its `sender_identity.master_key` with the master key of the bot in the terminal, whole. Look at how Sable shows the bot | The two keys are the same. If not, stop here. Sable can show the bot as not verified, which is right. Write down the shield or the warning, the name, and how a message with `[bridge]` looks beside a normal one |
| 3 | `kali-matrix start`, then `kali-matrix status`. Write "hello" | `status` says that the bridge was started by the service, and that the service is on. 👀 comes on the message, then one answer that is a reply to it |
| 4 | Ask for a text of about 400 lines with 60 letters each | It comes in 2 parts or more, in the right order, and only the first part is a reply. No part says that something was cut |
| 5 | Reply to an older answer of the bot with "say this word back: apple" | One answer about your own text. The bot does not know which message you replied to, and that is right |
| 6 | React with 👍 to an answer. Then ask the bot to answer with one emoji only | Your reaction starts nothing. The emoji of the bot comes as a text and not as a reaction |
| 7 | Ask something long. While the bot works, write a message and **edit** it at once | After the answer, one word of the bridge says that a message was changed or deleted. The bot gets neither the old nor the new text |
| 8 | The same as step 7, but **delete** the message at once | The same word, and the bot does not get the message |
| 9 | Log in to your account with the second client, and do not verify it. Write "bad" there. Then verify it from Sable, and write "good" there | "bad" gets no 👀, and one word tells you to verify the device. "good" gets an answer, at the latest with a second message after 30 seconds. That device can read this answer, and Sable too |
| 10 | Ask something long. While the bot works, `kali-matrix restart` | The answer comes one time. The bot has the question one time, look in its chat in Orca |
| 11 | Ask something long. While the bot works, `kali-matrix stop`. Write one more message, wait until the bot is done in Orca, then `kali-matrix start` | The first answer comes one time, and so do 👀 and an answer for the other message. The first answer and this 👀 can come in any order |
| 12 | Log out of the computer and in again, wait a minute, and write | The bot answers, and you started nothing |

Log the second client out at the end.

A step that fails is an issue in the repository, with the lines of the log from that time. The log has no text, no Matrix ID, no room and no key. **Put no source of a message into an issue:** it has your Matrix ID, the room and your key.

After the list, the bridge runs for a week. Write down each message that got no 👀 or no answer, and each answer that came two times.

## results

Date: 2026-12-28. Sable: v2. Homeserver: . Commit: a0b0891.

On macOS, with the service and a real bot.

| step | right? | what was seen |
| --- | --- | --- |
| 1 | | Not done again on this version |
| 2 | | Not done again on this version |
| 3 | yes | The owner says that it worked, and the log agrees |
| 4 | yes | The owner says that it worked, and the log agrees |
| 5 | yes | The owner says that it worked, and the log agrees |
| 6 | yes | The owner says that it worked |
| 7 | yes | The owner says that it worked. The log shows that the changed message did not reach the bot |
| 8 | yes | The owner says that it worked. The log shows that the deleted message did not reach the bot |
| 9 | | Not done yet |
| 10 | yes | The owner says that it worked, and the log agrees |
| 11 | yes | The owner says that it worked, and the log agrees |
| 12 | | Not done yet |
| a week | | Runs until 2027-01-04 |
