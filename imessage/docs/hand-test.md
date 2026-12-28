# The test by hand on a real Mac

[facts.md](facts.md) says what is open. This test answers it. **It has not been done yet.** The steps take about 2 hours, and the waiting about 3 more. Write the result of each step into the table at the end.

Nothing here touches Orca. The probe answers only one person, with texts such as "imessage-probe answer 1". It has no command and starts nothing for the owner.

There are two setups. **Do B first.** Do A only when B fails.

| | Where the account of the bot is | What it means |
|---|---|---|
| **B** | in Messages of a second macOS user | your own Messages stays as it is |
| **A** | in Messages of the user that you work in | your own account must leave Messages on this Mac for the test. The program can read all messages that this user has in Messages, also old ones |

You need: a Mac with macOS 15 or newer and an administrator, your iPhone, a second person or a second Apple Account as the stranger, and Go.

## 1. An Apple Account for the bot

1. Make a new mailbox for the bot, such as `bot@example.org`. You must be able to read it.
2. Go to [account.apple.com](https://account.apple.com) and create an Apple Account with this address. Apple can ask for a phone number for the check. It is only for the check: do not add it to Messages.
3. Turn on two-factor authentication if Apple asks for it, and keep the password in your password manager.

**You must see:** you can sign in at account.apple.com with the new account. **Write down** whether Apple wanted a phone number.

## 2. A home for it

**Setup B.** In System Settings, Users & Groups, add a **standard** user, for example `imessagebot`. Log in as this user with fast user switching, so that your own user stays logged in. When the Mac asks for an Apple Account at the first login, choose to set it up later.

**Setup A.** In your own user, first write down what is there now, for the end: is "Enable Messages in iCloud" on, and is Messages in the login items? Look in Messages too: is there already a chat with **yourself**, with any of your own addresses or numbers? The test can land in this chat, and at the end you must not delete it. Then open Messages, Settings, iMessage, and sign out.

Then, in both setups, in the user of the bot:

1. Open Messages and sign in with the account of the bot.
2. In Messages, Settings, iMessage: "Enable Messages in iCloud" is **off**. Under "You can be reached at" there is **only** the address of the bot.
3. In System Settings, General, Login Items, add Messages. After a new start, it must run again.
4. On the iPhone, write "hi" to the address of the bot. In Settings, Apps, Messages, Send & Receive, see from which address you start new conversations. This is **your address** in all steps. An address of iCloud is better than a phone number.

**You must see:** a blue bubble on the iPhone, and "hi" in Messages on the Mac.

## 3. A certificate and the program

In your own user:

1. Open Keychain Access. In its menu, Certificate Assistant, Create a Certificate. Name: `imessage-probe`. Identity Type: Self-Signed Root. Certificate Type: Code Signing.
2. In the folder `imessage/` of this repository:

```sh
make sign IDENTITY="imessage-probe"
mkdir -p /Users/Shared/imessage-probe
cp ../dist/imessage-probe /Users/Shared/imessage-probe/new
```

**You must see:** the last line of `make sign` has `identifier "com.github.cortexobscura.imessage-probe" and certificate`. If it has `cdhash`, the signature is not stable: stop here.

3. In the user of the bot, in Terminal:

```sh
mkdir -m 700 -p ~/imessage-probe
cp /Users/Shared/imessage-probe/new ~/imessage-probe/new && mv ~/imessage-probe/new ~/imessage-probe/imessage-probe
cd ~/imessage-probe
```

All commands from here on are for this folder and for the user of the bot.

## 4. The permissions of the terminal

```sh
./imessage-probe check
```

**You must see:** `full disk access is missing`, and a question of macOS if Terminal can control Messages. Allow that. If Terminal had full disk access before, the first line does not come, and that is right. **Write down** if Terminal is on or off now in Full Disk Access. Then turn it on in System Settings, Privacy & Security, Full Disk Access, and open Terminal again. macOS can want an administrator for that. It can count for the Terminal of all users of the Mac.

```sh
cd ~/imessage-probe && ./imessage-probe check
```

**You must see:** the database can be read and has the known columns, Messages can be controlled, and one iMessage account is on. In **setup B**, the services have only `iMessage`. In setup A, your own old messages are in this database too, so `SMS` and `RCS` can be there and say nothing. **Write down** each other service and account in the list. If it says that a column is missing, stop here: this is a result.

## 5. The pairing

Use your address and the one of the bot:

```sh
./imessage-probe pair -dir ~/imessage-probe/bot -owner owner@example.org -bot bot@example.org
```

1. First send a wrong code, such as `AAAAAAAA`. **You must see:** `this is not the code`, and no answer on the iPhone.
2. Send the right code. **You must see:** the question at the computer, with your address and the one of the bot.
3. Type `yes`. **You must see:** `paired.`

If it says that a message does not count, write the reason down. `it was not sent to the address of the bot` means that Messages has another address for the bot than the one you gave.

## 6. The bot in the background

```sh
./imessage-probe install -dir ~/imessage-probe/bot
tail -f ~/Library/Logs/imessage-probe/imessage-probe.log
```

1. **You must see:** `full disk access is missing`. Ctrl-c ends the look at the log, not the bot. In System Settings, Privacy & Security, Full Disk Access, add `~/imessage-probe/imessage-probe` with the plus button. Turn Terminal **off** there for the test, also if it was on before: only `pair` and `check` needed it.
2. Start the bot again:

```sh
./imessage-probe uninstall && ./imessage-probe install -dir ~/imessage-probe/bot
```

3. macOS asks if a program can control Messages. **Write down the name in this question.** Allow it. **You must see:** `the bot listens` in the log. If macOS asks nothing and the log says that the automation permission is missing, stop here: this is a result.
4. Write "hello" on the iPhone. **You must see:** `imessage-probe answer 1` one time, in blue, and `arrived`, `osascript is done`, `the own row is there` and `delivered` in the log.

## 7. A stranger and an SMS

1. The second person writes to the address of the bot. **You must see:** `refused` with `it is not from the paired address` in the log, and no answer.
2. On the iPhone, turn iMessage off in the settings of Messages. Write to the address of the bot as a text message. **You must see:** nothing at all in the log, or `refused` with `its service is not iMessage`. **Never an answer.** The message can also land in the mailbox of the bot. **With nothing in the log, this step does not test the rule for SMS**: no SMS came to the gate. That is likely, because the bot has only an email address. Then only the tests with invented databases prove the rule. Write down which of the two it was.
3. Turn iMessage on again. Write "back". **You must see:** one answer. If the log refuses it, look at Send & Receive: your address must be the paired one.
4. React to an answer with a heart, and edit one of your messages. **You must see:** no answer to either.

The bot also refuses a text that looks like one of its own, with `its text is an answer of the bot` in the log. So do not write "iMessage", "straight" or "answer 12" alone: no answer to them is right, and no lost message.

## 8. The four states

For each state, first say in the terminal of the bot's user what comes. Then send 20 messages, "1" to "20", one about each 5 seconds. **You must see:** 20 answers on the iPhone, each number one time. Give it 10 minutes after the last one before you go on.

| State | Say this first | Then |
|---|---|---|
| unlocked | `./imessage-probe mark -dir bot unlocked 20` | The screen is on, the user of the bot in front. Send 20. |
| locked | `caffeinate -i -t 7200 & ./imessage-probe mark -dir bot locked 20` | Lock the screen (ctrl-cmd-Q). Wait **one hour**. Send 20. Look at the iPhone **before** you unlock. |
| after sleep | `./imessage-probe mark -dir bot after-sleep 20` | Choose Sleep in the Apple menu. Wait 10 minutes. Send 5. Wake the Mac and log in. Send 15. |
| background | `caffeinate -i -t 7200 & ./imessage-probe mark -dir bot background 20` | Go to another macOS user with fast user switching. Wait **one hour**. Send 20. Look at the iPhone **before** you go back. |

`caffeinate -i` keeps the Mac from going to sleep by itself for two hours. So a pass for "locked" and "background" is only for a Mac that is **kept awake**. A Mac that sleeps is the state "after sleep".

After each state, and once more at the end, say `./imessage-probe mark -dir bot pause`, so that other messages do not count. Then:

```sh
./imessage-probe report -dir bot
```

**You must see:** `ok` for each state. `LATE` means that all came, but a message or a delivery took more than a minute. Only "after sleep" may have it, and only for the 5 messages that you sent in the sleep. In each other state, `LATE` is **not** a pass: the state itself can have held the messages back.

## 9. A new start of the Mac

```sh
./imessage-probe mark -dir bot after-reboot 20
```

Restart the Mac. In setup B, log in as the user of the bot, wait until Messages is open, and then switch to your own user. Send 20.

**You must see:** 20 answers, and no question of macOS. On macOS 27, the log can say for about a minute that it cannot read the database. At the end, say `./imessage-probe mark -dir bot pause` again.

## 10. A kill

Look for the number of the process with `launchctl print gui/$(id -u)/com.github.cortexobscura.imessage-probe | grep pid`. Write 3 messages, and right after the second one end the process with `kill -9` and this number.

**You must see:** launchd starts it again in 30 seconds. No number comes two times on the iPhone. One answer can be missing, and then the report has it as lost.

## 11. A new build

1. In your own user, make **another** program with the same certificate:

```sh
make sign IDENTITY="imessage-probe" BUILD=2
cp ../dist/imessage-probe /Users/Shared/imessage-probe/new
```

2. In the user of the bot:

```sh
cd ~/imessage-probe
./imessage-probe mark -dir bot after-rebuild 20
./imessage-probe uninstall
cp /Users/Shared/imessage-probe/new new && mv new imessage-probe
./imessage-probe install -dir ~/imessage-probe/bot
```

3. Send 20. **You must see:** `build=2` in the log, `the bot listens`, 20 answers, and **no** question of macOS.
4. To see that the certificate did this, do the same with `make probe BUILD=3`, which has no certificate. Say `pause` before it. **You must see:** the log says that a permission is missing. If it still works, write that down: then the certificate is not needed. For step 12, put the program with `BUILD=2` back.

## 12. Contact Key Verification

Only if you want to: turn it on for your account and for the one of the bot, and write 3 more messages. **Write down** if it was on before, and if the numbers of `is_kt_verified` in the report change.

## The end: undo everything

In the user of the bot:

```sh
~/imessage-probe/imessage-probe report -dir ~/imessage-probe/bot   # keep this for the result
~/imessage-probe/imessage-probe uninstall
rm -r ~/imessage-probe ~/Library/Logs/imessage-probe
```

1. System Settings, Privacy & Security: take `imessage-probe` out of Full Disk Access with the minus button. Set Terminal there to what you wrote down in step 4. In Automation, turn Messages off for `imessage-probe` and Terminal.
2. Remove the test from Messages. In setup B, delete the chat with your address. **In setup A, this chat can have your own old messages in it.** Delete the whole chat only if you wrote down in step 2 that there was no chat with yourself, and if its first message is from this test. If not, delete only the single messages of the test. When you are not sure, delete nothing. Then sign the bot out in Messages, Settings, iMessage. Take Messages out of the login items, but in setup A only if it was not there before.
3. **Setup B:** log this user out. In your own user, delete it in Users & Groups, with its home folder.
   **Setup A:** sign in to Messages with your own account again, and turn "Enable Messages in iCloud" on again if it was on. Look that the messages of the test are gone here too. A chat with yourself that was there before must **still** be there. If something of the test is left, the same rule as in point 2 counts.
4. In your own user: `rm -r /Users/Shared/imessage-probe`, and `rm dist/imessage-probe` in the repository. Delete the certificate `imessage-probe` **and its key** in Keychain Access.
5. On the iPhone, delete the chat with the bot. If you turned Contact Key Verification on in step 12, and it was off before, turn it off again.
6. If you do not need the account any more, delete it at [privacy.apple.com](https://privacy.apple.com), and then the mailbox.

To do the test again, start with a new folder for `-dir`. A paired folder cannot be paired again.

## The result

Setup: ____  macOS: ____  Mac: ____  Date: ____

| Step | Right? | What you saw |
|---|---|---|
| 1 the account. was a phone number needed? | | |
| 2 "hi" in blue | | |
| 3 the signature names the certificate | | |
| 4 check: services and accounts | | |
| 5 a wrong code, the right code | | |
| 6 the permissions of the program. which name did macOS show? | | |
| 7 a stranger, an SMS, a reaction, an edit | | |
| 8 unlocked | | |
| 8 locked for an hour | | |
| 8 after sleep | | |
| 8 user in the background | | |
| 9 a new start | | |
| 10 a kill | | |
| 11 a new build, with and without the certificate | | |
| 12 Contact Key Verification | | |

Add the report below. It has no text and no address in it.

**What it decides:** B is good when all states are `ok` in setup B, where "after sleep" may be `LATE`. `LATE` in another state counts as a fail. If only "background" fails there, setup A or a separate Mac are left. If "locked" or "after sleep" fail in both setups, we stop here and look at another way.
