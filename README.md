# orca-bridges

bridges between chat networks and an [orca](https://github.com/stablyai/orca) bot, in go. you write in your chat app, the bot in orca gets the message, and its answer comes back to the chat.

| folder | network | state |
|---|---|---|
| [kallisti/](kallisti/README.md) | kallisti: one channel, with roles for its users | works |
| [deltachat/](deltachat/README.md) | delta chat: one person, in an encrypted private chat | works, new |
| | matrix | planned |
| | xmpp | planned |

each bridge is a program and a go module of its own, with its own setup guide, configuration and service. a bridge does not need the other one.

**next:** the two bridges share a part of their code as copies, such as the orca client and the filter for secrets. this part moves to a shared core, before the next bridge.

## development

go into the folder of a bridge and run:

```
make check
```

ci runs the same targets for both folders, see `.github/workflows/`. github does not run the workflows inside `kallisti/` and `deltachat/`: they are from the time when each bridge had its own repository.

## license

this is free and unencumbered software, released into the public domain under the [unlicense](LICENSE).
