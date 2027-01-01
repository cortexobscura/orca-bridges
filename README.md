# orca-bridges

[![ci on master: build, tests, lint, gosec and govulncheck of each folder](https://img.shields.io/github/actions/workflow/status/cortexobscura/orca-bridges/check.yml?branch=master&label=ci)][master-ci]
[![test and deploy of the web page on master](https://img.shields.io/github/actions/workflow/status/cortexobscura/orca-bridges/pages.yml?branch=master&label=web%20page)][master-pages]
[![go version in go.mod on master](https://img.shields.io/github/go-mod/go-version/cortexobscura/orca-bridges/master?label=go)](go.mod)
[![license](https://img.shields.io/github/license/cortexobscura/orca-bridges?label=license)](LICENSE)

[master-ci]: https://github.com/cortexobscura/orca-bridges/actions/workflows/check.yml?query=branch%3Amaster
[master-pages]: https://github.com/cortexobscura/orca-bridges/actions/workflows/pages.yml?query=branch%3Amaster

bridges between chat networks and an [orca](https://github.com/stablyai/orca) bot, in go. you write in your chat app, the bot in orca gets the message, and its answer comes back to the chat.

these bridges are made for one person's own setup, not for every client and server. fork the repository, and add or remove what you want: the [license](LICENSE) allows it.

| folder | network | state |
|---|---|---|
| [kallisti/](kallisti/README.md) | kallisti: one channel, with roles for its users | works |
| [deltachat/](deltachat/README.md) | delta chat: one person, in an encrypted private chat | works, new |
| [matrix/](matrix/README.md) | matrix: one person, in an encrypted room | in its test week: it runs as a service, in real use since 2026-12-28. not stable yet |
| [sshchat/](sshchat/README.md) | ssh-chat: one room of an ssh-chat-v2 server, for its owners | in real use since 2026-12-29: it runs as a service, against a server on the same computer. not stable yet |
| [irc/](irc/README.md) | irc: direct messages and channels on an ergo server, for its owners | in real use since 2026-12-30, as a service since 2026-12-31. not stable yet |
| [fediverse/](fediverse/README.md) | the fediverse: direct posts, over the mastodon api, for its owners | in real use since 2026-12-31, as a service since 2027-01-01. not stable yet |
| [xmpp/](xmpp/README.md) | xmpp: one to one chats on an ejabberd or prosody server, for its owners | built, not in real use |

there is no imessage bridge here, because orca is getting its own imessage support.

[peer/](peer/README.md) is another kind of bridge: the bots of two people do small jobs for each other, in one encrypted group. **it is new.** two people can pair their bots over delta chat and order two kinds of jobs. it works in a terminal and has no service yet.

each bridge is a program of its own, with its own setup guide, configuration and service. a bridge does not need the other one.

the repository is one go module. only the matrix part, the ssh client of the ssh-chat part, the irc part, the fediverse part and the xmpp part have dependencies, everything else uses the standard library alone. [core/](core) has the code that the bridges share: the orca client, the work with launchd and systemd, the log file of a service, the state file and its lock, the filter for secrets, the strict reader of json files, the reader of a file with a secret, the client for the core of delta chat with its pin and its contract, the look at the mailbox terminal and the chat of the bot, the record of the questions that were sent, and the forms of the texts to and from the bot.

**next:** the matrix bridge. it is in its test week: a week of real use, and the list in [matrix/docs/interop.md](matrix/docs/interop.md). the gates, the delivery, the pairing and the instructions stay in each bridge, because they depend on its network and its users.

**the record of a sent question** moved from kallisti and delta chat to `core/mailbox/question.go`: what orca knows about a question, the search for one that is open or late, and the limits for a late answer. the names in the state file did not change, so a new version reads the file of the one before, and the one before reads the file of a new one, with one exception: `noted` is newer. it is there only while a reply can still come after a text from the chat of the bot, for a day at most. the guide of each bridge says how to go back at such a time. these stay in the bridges: the second try of kallisti, its setting for the wait, which late question goes first when there are too many, and all texts.

**the rest of the side that talks to orca is not shared.** the queue, the send, the look for answers and the record of an outage stay in the bridges. for delta chat it is in `deltachat/internal/bridge/bot.go`. the matrix, irc, fediverse and xmpp bridges each have a copy of what they need in `internal/bridge/orca.go`, and the ssh-chat and kallisti bridges have their own in `internal/bridge/bridge.go`. a shared package was tried, with the rule that it stops when it needs more than six functions of a bridge, or a rule of one network. it stopped at the first one, the last look at the waiting messages before they go to the bot:

- delta chat reads each message again, and its core can refuse that for a moment. only refusals in a row count, so the bridge must also hear when no look was made. that is a second function for the same thing. without it, a message was lost in a test.
- with the count of refusals in the shared package, that package has a rule that only delta chat needs. in matrix, an edit and a delete come as events, with no second read.

so a fix in this part must be looked at in each bridge.

## development

```
make check
```

this runs the checks of `core/` and of each bridge. in one of these folders, it runs only the checks of that folder. it needs `gosec` and `govulncheck`, in the versions that `.github/workflows/check.yml` installs.

ci runs the same targets for each folder, see `.github/workflows/`.

the web page is in `site/`. `make site` copies it to `dist/site`, and `make site-test` tests it in a browser. the test needs node, and `CHROMIUM` with the path of chrome or chromium.

## license

this is free and unencumbered software, released into the public domain under the [unlicense](LICENSE). the libraries of the matrix part, of the ssh-chat part, of the irc part, of the fediverse part and of the xmpp part have licenses of their own, see [matrix/README.md](matrix/README.md#dependencies), [sshchat/README.md](sshchat/README.md#development), [irc/README.md](irc/README.md#dependencies), [fediverse/README.md](fediverse/README.md#dependencies) and [xmpp/README.md](xmpp/README.md#dependencies).
