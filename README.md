# orca-bridges

bridges between chat networks and an [orca](https://github.com/stablyai/orca) bot, in go. you write in your chat app, the bot in orca gets the message, and its answer comes back to the chat.

| folder | network | state |
|---|---|---|
| [kallisti/](kallisti/README.md) | kallisti: one channel, with roles for its users | works |
| [deltachat/](deltachat/README.md) | delta chat: one person, in an encrypted private chat | works, new |
| [matrix/](matrix/README.md) | matrix: one person, in an encrypted room | started: setup and pairing work, no messages to the bot yet |
| | xmpp | planned |

each bridge is a program of its own, with its own setup guide, configuration and service. a bridge does not need the other one.

the repository is one go module. only the matrix part has dependencies, everything else uses the standard library alone. [core/](core) has the code that the bridges share: the orca client, the work with launchd and systemd, the log file of a service, the state file and its lock, the filter for secrets, the strict reader of json files, the look at the mailbox terminal and the chat of the bot, the record of the questions that were sent, and the forms of the texts to and from the bot.

**next:** the matrix bridge. setup, pairing and status are there, and the full loop comes next. the gates, the delivery, the pairing and the instructions stay in each bridge, because they depend on its network and its users.

**the record of a sent question** moved from kallisti and delta chat to `core/mailbox/question.go`: what orca knows about a question, the search for one that is open or late, and the limits for a late answer. the names in the state file did not change, so a new version reads the file of the one before, and the one before reads the file of a new one. these stay in the bridges: the second try of kallisti, its setting for the wait, which late question goes first when there are too many, and all texts.

## development

```
make check
```

this runs the checks of `core/` and of each bridge. in one of these folders, it runs only the checks of that folder. it needs `gosec` and `govulncheck`, in the versions that `.github/workflows/check.yml` installs.

ci runs the same targets for each folder, see `.github/workflows/`.

the web page is in `site/`. `make site` copies it to `dist/site`, and `make site-test` tests it in a browser. the test needs node, and `CHROMIUM` with the path of chrome or chromium.

## license

this is free and unencumbered software, released into the public domain under the [unlicense](LICENSE). the libraries of the matrix part have licenses of their own, see [matrix/README.md](matrix/README.md#dependencies).
