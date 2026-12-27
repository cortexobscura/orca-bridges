# The test by hand with Sable v2

The proofs in [facts.md](facts.md) have no real client. This test has one. It takes about half an hour. **It was done on 2026-12-27, and all steps were right**, see [the result](#the-result). Do it again after an update of Sable, of the homeserver or of the library that touches one of these paths.

Nothing here touches Orca, and no service is installed. The bot only repeats what you write.

## Before you start

- **A homeserver** that you may use for tests. Tuwunel 2.1.1 or newer.
- **Three throwaway accounts** on it: `@owner:example.org`, `@bot:example.org` and `@third:example.org`. Do not use your real account: step 11 resets an identity.
- **Sable v2**, logged in as the owner. Set up the verification there when Sable asks for it, so that this session is itself **verified**. The master key that an unverified session shows proves nothing.

For a homeserver on your own computer, which nobody else can reach:

```sh
docker run --detach --name matrix-hand-test --publish 127.0.0.1:8008:8008 \
  --env TUWUNEL_SERVER_NAME=example.org --env TUWUNEL_DATABASE_PATH=/var/lib/tuwunel \
  --env TUWUNEL_ADDRESS=0.0.0.0 --env TUWUNEL_PORT=8008 \
  --env TUWUNEL_ALLOW_REGISTRATION=true --env TUWUNEL_REGISTRATION_TOKEN=throwaway \
  --env TUWUNEL_ALLOW_FEDERATION=false --env 'TUWUNEL_TRUSTED_SERVERS=[]' \
  ghcr.io/matrix-construct/tuwunel@sha256:9f6c4e472b63fb0be4c81ad346c32cd596adc9a4370e7b455a7d4c481d869c42
```

Its address is `http://127.0.0.1:8008`, and new accounts need the token `throwaway`. Whether Sable accepts an address with `http` is not known. If it does not, use a server with `https`. The probe takes `http` only for the own computer.

In the folder `matrix/` of this repository:

```sh
go build -o /tmp/matrix-probe ./cmd/matrix-probe
mkdir -m 700 ~/matrix-hand-test
(umask 077; read -rs PW; printf '%s\n' "$PW" > ~/matrix-hand-test/password)   # type the password of the bot, then enter
```

## The steps

Replace the address and the names with yours.

**1. Start the pairing.**

```sh
/tmp/matrix-probe pair -homeserver https://matrix.example.org -bot @bot:example.org -owner @owner:example.org \
  -password-file ~/matrix-hand-test/password -dir ~/matrix-hand-test/bot
```

It prints the master key of the bot. Keep it, it is **key A**. It then waits 10 minutes for the invite.

**2. Make the chat.** In Sable, start a new direct, encrypted chat with `@bot:example.org`. *Right:* the terminal says that the bot is in the room, and asks for the key.

**3. Find your key.** Write "first" in this chat. Open the source of this message in Sable. *Right:* there is a `sender_identity` with `master_key` and `verified: true`.

**4. A wrong key.** Paste the key with **one letter changed**. *Right:* it says "not paired", and the bot leaves the room.

**5. The right key.** Do step 1 again with the same folder. It prints key A again. Make a new chat, write "first", and paste the value of `master_key` with no change. *Right:* it says "paired".

**6. The answer.** Start the bot:

```sh
/tmp/matrix-probe echo -dir ~/matrix-hand-test/bot
```

Write "hello". *Right:* the terminal says "passed", and "echo: hello" is in the chat one time. The message "first" can get an answer too. If the terminal says "there is no key for it yet", Sable did not give the key to the bot: stop here, this is a result.

**7. The key of the bot.** Open the source of the answer in Sable. *Right:* its `sender_identity.master_key` is key A. Write down which shield or warning Sable shows for the bot.

**8. A device that is not verified.** Log in as the owner in a second client, for example in a private window, and do **not** verify it. Write "bad" there. *Right:* the terminal says "refused", because the owner did not sign the device or it is unknown, and there is no answer. The new device cannot read the next answer of the bot either. Then verify this device from Sable, and write "good" there. *Right:* it passes, at the latest with a second message after 30 seconds.

**9. A third person.** Invite `@third:example.org` and write "quiet?". *Right:* the terminal says that the bot is quiet, and there is no answer. Remove the third account and write "again". *Right:* only "again" gets an answer.

**10. A kill.** Run `pkill -9 -f 'matrix-probe echo'`. Write three messages in Sable. Start `echo` again as in step 6. *Right:* each of the three gets one answer.

**11. Your own key changes.** Only with a throwaway owner: reset the identity in the settings of Sable, then write "reset". *Right:* no answer. The terminal says "refused", or `echo` ends because the key of the owner has changed.

**12. The key of the bot changes.** This is what an attacker with the homeserver would do, so what Sable shows here matters most. End `echo` with ctrl-c. Do step 1 with a **new folder**:

```sh
/tmp/matrix-probe pair -homeserver https://matrix.example.org -bot @bot:example.org -owner @owner:example.org \
  -password-file ~/matrix-hand-test/password -dir ~/matrix-hand-test/bot2
```

It prints another key, **key B**. Before you go on, open the old chat in Sable. Does Sable warn that the identity of the bot has changed? Then make a new chat, pair with your key as in step 5, and start `echo -dir ~/matrix-hand-test/bot2`. Write "hello". Does Sable warn now? Is the `master_key` in the source of the new answer key B? **If Sable shows no warning at all, write that down.** The owner must then compare the key of the bot again after each new setup, and the bridge must say so.

## The end

```sh
rm -r ~/matrix-hand-test /tmp/matrix-probe
docker rm --force --volumes matrix-hand-test   # only with the server on your own computer
```

On another homeserver, first log out the devices of the bot, or delete the three accounts.

## The result

Version of Sable: v2, the exact one was not written down. Version of the homeserver: Tuwunel 2.1.1. Date: 2026-12-27.

The tester said that all steps were right, and that Sable warned about the new key of the bot. More was not written down, so an empty field means "not known".

| Step | Right? | What was seen |
|---|---|---|
| 2 the bot joins | yes | |
| 3 `verified: true` in the source | yes | |
| 4 a wrong key | yes | |
| 5 the right key | yes | |
| 6 the answer | yes | |
| 7 key A in the answer, shield | yes | which shield: |
| 8 an unverified device, then verified | yes | |
| 9 a third person | yes | |
| 10 three messages after a kill | yes | |
| 11 the owner's key changes | yes | |
| 12 the bot's key changes: the warning | yes | Sable warned. At which moment, and with which words: |
