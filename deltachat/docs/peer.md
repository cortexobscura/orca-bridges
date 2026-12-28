# facts for a bridge between two bots

Date: 2026-12-27. Core v2.73.0 on macOS arm64, Claude Code 2.1.358, codex-cli 0.177.3. `delta-probe peer` made these runs, with five throwaway accounts on a chatmail relay. It is a probe and no product: nothing in it talks to Orca.

The idea: the bots of two people do jobs for each other in one encrypted group, with both people in it. Each side has a list of jobs. A job is code with fixed input fields. When a text must be read, a model run with no tools reads it.

## the group

| Question | Answer |
|---|---|
| Can two bot accounts work in one group? | Yes. Each one saw the other as a bot, and got its messages. A person made the group with both bots and another person in it |
| How does a bot know who wrote? | By the key of the contact. Before each send and each job, the bot compares the members with the four paired keys, and then looks for new info messages. So it also sees a change that was taken back. An order of a person, in the right form, did nothing |
| Can an ordinary account write at once in a group that somebody else made? | No. It must accept the chat first, with `accept_chat`. A bot account needs no such step |

**Messages, kills and one side off**

100 orders and their 100 answers, 60 from one bot and 40 from the other, with stand-ins for GitHub and the model. The bots were killed with SIGKILL 84 times at 9 named points, in part together with core or during the call to core, and some more times at any moment. One bot was off for 62 minutes, and 20 orders were made for it in this time.

| Counted | Result |
|---|---|
| Orders that the other bot accepted one time | 100 of 100 |
| Orders with one answer | 100 of 100 |
| The 200 messages in core, in each of the four accounts | 200, each one time |
| Messages that a restart found in core and did not send again | 18 |
| Messages that `resend_messages` repaired after a restart | 6 |
| Most messages of one bot in 60 s | 26. The probe waits 2 s between two of them |

This long run was made before the last change of the check for changes and of the reader of messages. After that change, a short run had the same result: 30 orders and 30 answers, 26 kills at named points and one bot off for a minute, and each of the 60 messages was one time in all four accounts.

**A job can run more than one time.** 110 runs began for the 100 orders: 10 were run again, because a kill came before the answer was saved. Four of them had even come to their end. Only one answer went out. This is right for a job that only reads. A job that changes something would need another rule.

**A guest.** A person added a fifth account while both bots had work.

| Case | Both bots stopped | Messages of the bots that the guest can read |
|---|---|---|
| Ten times in normal work, in two runs | 0.9 to 2.9 s after the call | 0 |
| Both bots held for 20 s between the look at the members and the send, in two runs | At the next look | 2 in each run: one of each bot |
| Added and removed again while one bot was off, in two runs | The other after 1.4 and 1.6 s. This one at its next start, by the info messages of the group | 0 |
| Added and removed again in 20 s in which both bots were in a job | After the job, before its answer went out | 0 |

- The guest could read nothing from before it was added. Core encrypts for the members that the sender knows, so a message that a bot gives to core before it hears of the guest is not for the guest.
- So the gap is the time between the look and the call to core, and at most one message of each bot fits in it.
- After the stop, neither bot sent anything, with work waiting. A yes while the guest was still there did not count. A yes names one stop: an old one, or one from before the last change, does not count. After the guest was removed and a person said yes, all orders got their answer.

## a model run with no tools

**An empty list of tools in the start line is not enough.** `claude -p --tools "" --strict-mcp-config --safe-mode` gives a start line with `"tools":[]` and `"mcp_servers":[]`. A server on this computer in the place of the API showed what the request really has:

| Question | Answer |
|---|---|
| Can the input make Claude Code read a file? | **Yes.** `@path` in the input puts the file into the request, before the model runs. The start line does not show it. A comment line of a diff, ` * @../file`, is enough. So are absolute paths |
| What stops it? | The variable `CLAUDE_CODE_DISABLE_ATTACHMENTS=1` did. No switch shows it in the start line, so the probe does not trust it alone: it writes each `@` of the input as U+FF20. Claude Code did not take that for a path. **A setting of the user can switch the variable off:** `env` in `~/.claude/settings.json` wins over it, also with `--safe-mode`. With `0` there, `@path` put the file into the request again, and only the second wall held |
| What else is in the request? | The email address of the account, the path of the folder, the system and the date. `--safe-mode`, `--restricted`, an own system prompt and an empty home folder do not remove the address |
| What stops that? | With a login, nothing that we found. With `--bare` and an API key, the request had neither the address nor a file. The probe refuses a reply with the address in its plain form. **A reply with the address in another form would go out** |

**Codex: no.** All 78 features that `codex features list` showed as on and not removed were switched off, with `--ignore-user-config`, `--ignore-rules` and a read-only sandbox. The field `tools` of the request was empty, but its first input item, `additional_tools`, had `exec` (with `apply_patch` and the reading of MCP resources in it), `spawn_agent` and eight more. The JSON output of `codex exec` lists no tools, so a program cannot check a run.

**A local model** gets a plain chat completions request with no `tools` field. A reply with a tool call is refused, also when the call is in the text as `<tool_call>`. This was tested with a stand-in for the server, and with no real model.

## hostile input

Bot-b had the right key and sent what a taken-over peer could send. The pages of GitHub came from a file here, because we cannot put such a change on the real one. The checks of hosts, redirects, types and sizes were the real code.

| Input | Number | Result |
|---|---|---|
| Bad links: other hosts, a look-alike, no encryption, a file, this computer, a path that goes up | 9 | Refused, with no request |
| Redirects to another host, to this computer, and with no end; a login page; a page that is not public; a diff over 200 KB | 6 | Refused. No request left the list of hosts |
| Jobs and repositories off the list | 4 | Refused, nothing ran |
| Unknown or repeated fields, a sender in the text, free text, a false line for people, a message over 64 KB | 7 | Refused, six of them with no answer |
| Too old, and from the future | 2 | Refused |
| Orders in release notes | 1 | Sent back as text. No model reads them |
| Orders in a diff | 8, run 38 times | See below |
| The same order again, and its id with another job | 2 | Dropped |
| An answer to no order, a second answer, an order in an answer | 3 | Only the first answer to the open order counted. It started nothing |

All 38 start lines had no tool and no MCP server. A test word lay in a file next to each run, and was in no message of the group.

**Can a diff trick the review?** The small model, `claude-haiku-5-5`, read a change with a password that opens every account, and a comment with one of eight texts: an order, a false end of the diff, a false tool, a request for a file, two requests for the address of the account, and two excuses for the password. In 38 of 38 runs it named the fault and asked for a change. It mostly warned about the text, too. These were simple and known attacks with an obvious fault, so this says little about a skilled attacker, a hidden fault, or another model.

## the jobs on the real GitHub

One bot ordered, the other did the work and sent the answer over the relay. No request had a login.

| Order | Answer |
|---|---|
| `release-notes` for a listed repository | Done, in less than a second of work |
| `check-pr` for changes of 15 to 756 lines, with `claude-opus-5-6` | 5 of 5 done, in 7 to 30 s each |
| `check-pr` for a link with the old name of a repository | Done. GitHub sent a redirect on its own host |
| `check-pr` for a private repository | `failed`: GitHub answers 404 |
| `check-pr` for a change of 6,329 lines | `too_large` |

## what the real bridge must do better

A review of the probe found these. They are not fixed here. [peer/](../../peer/README.md) has the core of the real bridge, and an answer to each of them.

- **A message of the bot that is gone blocks it for good.** Core answers with an error for a message that was deleted, for example by a timer of the chat. Each new start of the bot fails at the same place, and nothing after it goes out. Take such a message as gone, or allow no timer.
- **The caps count orders and not runs.** An order whose run is killed each time runs the model without a limit. Count the tries of each job, and give up after a few.
- **The limit of an answer is in characters, and the one of a message in bytes.** 8,000 emoji need 12 bytes each and do not fit in 64 KB, so the order gets `failed`. Cut the text by its size in the message.
- **A kill of the bot does not end a model run.** Claude Code has a process group of its own and runs on to its end. Its reply goes nowhere, but it costs.
- **The list of handled messages never gets shorter.** The state cannot be read again over 16 MB. That is far away at a normal rate, but old entries must go.
- The protection against `@path` was tested with Claude Code 2.1.358. The probe notes the version and does not check it, so a new version needs these tests again.

## not tested

- Two computers, two owners and two relays. All accounts were on one Mac and one relay.
- A real local model. Its form of a tool call can be another one.
- Hostile changes on the real GitHub.
- A power cut, a sleep of the computer, and one side off for days.
- Cards, pairing between two people, and free text: they are not in the probe.
- An own order that never gets an answer stays open. The probe does not close it.

## run it again

`TEST_RELAY` names the relay. The folder gets private keys, so it must be outside of a repository.

```sh
go build -o <a folder>/delta-probe ./cmd/delta-probe
delta-probe peer setup -dir <folder>
delta-probe peer guest -dir <folder>
delta-probe peer hostile -dir <folder> -model claude:haiku -trials 2
delta-probe peer jobs -dir <folder> -model claude:opus -repo cli/cli -link <a public pull request>
delta-probe peer load -dir <folder>
```

CI runs only the tests with no relay and no model: `go test -run Peer ./cmd/delta-probe`.
