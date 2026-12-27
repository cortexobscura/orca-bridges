# interop: the list for a real client

The owner does this by hand with the own Delta Chat app: before the first real use, and again when a core update changes one of these paths. It takes about 15 minutes. The bridge runs as the service, and `kali-delta status` says that it runs.

Write down the date, the app with its version and system, and the version that `kali-delta status` names as core while the bridge is stopped.

| | do this | this must happen |
| --- | --- | --- |
| 1 | `kali-delta stop`, then `kali-delta pair`. Open the link in the app and send the code | The program says "paired". The chat shows the name and the picture of the bot |
| 2 | `kali-delta start`. Write "hello" | 👀 comes on the message, then one answer that quotes it |
| 3 | Write two messages within three seconds | One answer to both |
| 4 | Ask for a text of about 100 lines | It comes in parts, in the right order, and no part ends in `[...]` |
| 5 | Reply to an older answer of the bot with "what did you mean by this?" | The answer is about the text that you quoted |
| 6 | Ask the bot to answer only with a reaction | The reaction is on your message |
| 7 | React with 👍 to an answer. Then ask "what was my last reaction?" | The reaction alone starts nothing. The answer names it. Do it again, but take the reaction back before you ask: the answer does not name it |
| 8 | Ask something long. While the bot works, write two messages, some seconds apart. Edit the first one and delete the second one for everyone | After the answer, one word says that a message was changed or deleted. The bot gets neither of the two |
| 9 | Send a picture with a text, and one with no text | The bot answers the text and knows that a file was left out. For the other one the bridge says that it can read text only |
| 10 | Write from a second device with the same profile | The bot answers, and both devices show it |
| 11 | Ask something long. While the bot works, `kali-delta stop`, wait a minute, `kali-delta start` | The answer comes one time |
| 12 | Log out of the computer and in again, wait a minute, and write | The bot answers, and you started nothing |
| 13 | Set disappearing messages to one minute. Write "hello", and wait three minutes after the answer. Then set it back | Both messages are gone in the app, and the app shows no read receipt for yours |

A step that fails is an issue in the repository, with the lines of the log from that time. The log has no text of a message.

## results

None yet.
