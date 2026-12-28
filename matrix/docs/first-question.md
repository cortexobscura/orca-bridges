# the first real question

the steps from `config.json` to the answer in your client. all names here are made up: put in your own ones. the reasons for each step are in the [README](../README.md).

**live** marks a step that changes the real account of the bot on the homeserver, or gives work to the real bot. all other steps only read, or change files on this computer.

one owner has done this one time, on 2026-12-28, with sable v2 and a real homeserver: setup, the pairing, one question and one answer worked. what was seen later with the service is in [the results of the list by hand](interop.md#results). so take a harmless question, and stop at the first thing that is not as it says here.

## before

1. **live, if this is a first login:** look at the account of the bot in a client. a first login makes a new device there, and many clients make cross-signing keys too. **setup makes a new identity for it. if the account has one already, setup replaces it**, asks for the password for that, and other clients of the bot are no longer verified. best is an account that nothing else uses.
2. look that the homeserver is tuwunel 2.1.1 or newer.
3. look that orca runs, and get the two values for the configuration. on macos the program is `/Applications/Orca.app/Contents/Resources/bin/orca`:

   ```sh
   orca bot list         # the id of the bot, without "bot:"
   orca worktree list    # the path of a workspace
   ```

4. build the program, as in [setup](../README.md#setup), and make the folder:

   ```sh
   mkdir -p ~/.config
   mkdir -m 700 ~/.config/kali-matrix
   (umask 077; cat > ~/.config/kali-matrix/config.json) <<'END'
   {
     "homeserver": "https://matrix.example.org",
     "bot": "@bot:example.org",
     "owner": "@owner:example.org",
     "bot_id": "00000000-0000-4000-8000-000000000000",
     "mailbox_workspace": "/path/to/a/workspace"
   }
   END
   ```

5. `bin/kali-matrix status`. it says that the settings for orca are there and that there is no login. its exit code is 1, which is right here.

## setup

6. **live:** `bin/kali-matrix setup`, and type the password of the bot. the account gets one new device and new cross-signing keys. write down the **master key** that it prints.
7. `bin/kali-matrix status`. the login is complete, and the homeserver takes it. "not paired" is right here. when it says that the account has more devices, look at them in a client.

## pair

steps 8 to 11 must be done within 10 minutes. the program shows until when. if the time is over, begin again with step 8 and a new chat.

8. **live:** `bin/kali-matrix pair`. from here the bot refuses each invite of anybody else, also the ones that are open already.
9. **live:** in your verified client, open a new direct, encrypted chat with `@bot:example.org`. the bot joins.
10. write `test`. open the source of this message, look that `sender_identity.verified` is `true`, and paste `sender_identity.master_key` into the terminal. **live:** the bot signs your key.
11. write the word that the terminal shows into the chat. **live:** the bot writes "paired".
12. open the source of that message. its `sender_identity.master_key` must be the key of step 6. **if it is another one, stop, and do not write to the bot.**
13. `bin/kali-matrix status`. the setup, the pairing and the room are right. its exit code is still 1, because no bridge runs.

## the question

14. **live:** `bin/kali-matrix run`, and leave the terminal open. the bridge opens a terminal in orca with the title "kali-matrix mailbox" at the first question. do not close it, and type nothing in it.
15. **live:** write `what is 2 + 2? answer with the number only, and use no tools.`
16. look at these, in this order:
    - 👀 is on your message, within some seconds.
    - the log says `message taken`, and after 6 seconds `question sent`.
    - the answer is a reply to your message, and the log says `answer` and then `sent`.
17. in a second terminal, `bin/kali-matrix status`: nothing waits, no question is open, a bridge runs, and the exit code is 0. then ctrl-c in the first one.

next: [start at login](../README.md#start-at-login), and then the list in [interop.md](interop.md).

when it does not go like this, keep the terminal with the log. it has no text, no matrix id and no key. do not send the question again before you have looked into the chat of the bot in orca: it can be there already.

## to undo it

when the service is installed, first `kali-matrix uninstall`. **live:** log the device of the bot out in a client, and leave the chat. then delete `~/.config/kali-matrix`. the new identity of the bot stays on the homeserver. the mailbox terminal in orca can be closed.
