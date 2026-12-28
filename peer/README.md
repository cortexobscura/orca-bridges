# orca-peer

a bridge between the bots of two people. each bot does small jobs for the other one, in one encrypted group with both people in it, and with no person in the middle.

**it is not ready for use.** this folder has the core of it: the format of the messages, the job list, the jobs, the model runners, and the engine with its saved state. there is no program to start yet, no network, no pairing and no orca. a probe showed that the idea works, see [deltachat/docs/peer.md](../deltachat/docs/peer.md).

| what | state |
|---|---|
| orders and answers, the job list, the caps, the stop when the group changes | works in tests, with two engines over a false network that loses, doubles, delays and reorders |
| the jobs `release-notes` and `check-pr` | work in tests, with false pages. the probe ran the same checks on the real github |
| a local model | tested with a stand-in for the server, and with no real model |
| claude code with an api key | the real program ran against a stand-in for the api. no real model |
| the group of delta chat, pairing, block, a command for the owner, a service | not there |
| cards for what is not on the list, free text | not there. what is not on the list is refused |

## how it works

| part | what it is |
|---|---|
| [internal/message](internal/message) | the order and the answer: one line for people and one for the program, which must say the same |
| [internal/job](internal/job) | the job list, and the jobs. a job is code with fixed input fields, and only reads public pages of github |
| [internal/model](internal/model) | one run of a model with no tools |
| [internal/engine](internal/engine) | takes orders, does them, sends the own ones, and saves what it decides before it acts |

all files are in one folder that only the owner can open:

| file | who writes it | what it is |
|---|---|---|
| `jobs.json` | the owner | the job list |
| `model.json` | the owner | the model for `check-pr` |
| `state.json`, `lock`, `run.lock` | the engine | what must survive a crash |
| `orders/` | `engine.Place` | orders for the peer that wait |
| `answers/` | the engine | one file for each own order that was answered, refused or expired |
| `yes` | `engine.Yes` | the word of the owner after a stop |

**an answer starts nothing.** it is only a file for the owner. its text is from somebody else, so a bot with tools should not read it.

## the job list

```json
{
  "jobs": {
    "release-notes": {"repos": ["cli/cli"], "a_day": 10},
    "check-pr": {"repos": ["*"], "a_day": 5}
  }
}
```

- `repos` has the exact names. for `check-pr`, `"*"` alone is each public repository.
- `a_day` is from 1 to 100. a day is one of utc.
- the file needs mode 600. it is read again in each round.
- with a broken or missing file, **nothing is allowed**. the own orders do not need it.

## the model

`release-notes` needs no model. **with no `model.json`, `check-pr` is off, also when it is on the list.** there are two kinds:

```json
{"kind": "local", "name": "a-model", "address": "http://127.0.0.1:8080/v1/chat/completions"}
```

```json
{"kind": "claude", "name": "claude-opus-5-6", "program": "/path/to/claude", "key_file": "/path/to/a/key"}
```

- **the normal login of claude code is never used**, because claude code puts the email address of the account into each request. the key must be an api key, in a file with mode 600. a token of a login is refused, and keys in the environment are not looked at.
- claude code runs with `--bare`, in a new empty home folder, and gets nothing else of the environment but `PATH`. it must be version 2.1.358. for another one, run `make claude` and read the request that it prints, and only then change `tested` in `internal/model/claude.go`.
- each request has the api key, and a random number that is new for each run.
- there is no codex: its tools cannot be switched off.

## limits

| what | limit |
|---|---|
| a message | 64 KB |
| the text of an answer | 8,000 characters, and less when they need more than 63 KB in the message. it is cut, and never fails |
| orders of the peer | the caps of the list |
| answers to orders that did not run | 20 a day, and then nothing. "no more today" goes out one time a day for each job |
| own orders | 10 a day for each job |
| runs of one job | 3. more than one only after a kill |
| a model run | 4 minutes. one that a killed engine left behind is ended at the next start |
| messages that wait to go out | with 20, no new job begins |
| age of an order | 3 days, also when it was accepted and its job did not run. an own order with no answer gets `no_answer` then. an answer that comes later is kept, and marked as late |
| a clock that is ahead | 10 minutes |
| age of a message that waits to go out | 3 days, and then it is dropped |
| a message of ours that was deleted before it went out | sent again, and given up at the third time |
| entries in the state | the orders of the peer are kept for 60 days, and then as long as there are no more than 20,000. for the own orders it is 2,000 |

**an answer can be lost in a long stop.** when a stop or a missing connection lasts for over 3 days, an answer that was done and waits is dropped. the peer gets `no_answer` by its own clock.

**a wrong clock:**

- when it is ahead for a moment, no order runs a second time. but own orders can get `no_answer` too early, and what waits can be dropped. an answer that comes later still counts, and is marked as late.
- the day of the caps never goes back. after a jump ahead, what is left of the caps of that later day is all that there is until that day comes. the log says so one time after each start.

## when the group changes

before each job and each send, the engine compares the keys of all members with the four that were paired, and looks for notes about a change. any change stops all jobs and sends, also one that was taken back. only a yes that names exactly this stop ends it, and only when the four are there again and nothing changed since.

- between the look and the send is a gap. a person who is added in this moment can read one message.
- a change during a job is seen when the job is over, before its answer goes out.
- a message that cannot be loaded can be a note about a change, so it is a stop too. after the yes the engine goes on without it. a peer whose messages cannot be loaded can stop the engine this way each time.
- with more than 100,000 changes during one stop, an order that waits can be lost.

## the next step: delta chat

the engine needs only the five calls of `engine.Transport`, and `deltachat/internal/deltachat` has a tested client for all of them: `Members` with `Fingerprints`, `MessageIDs`, `Message`, `Send` and `Resend`. go does not let `peer/` import an `internal` folder of `deltachat/`. so one pull request moves that package with its pin and its contract to `core/deltachat`, and changes nothing else, and `kali-delta` imports it from there. then `peer/` gets a small adapter: it turns a contact into its paired key by the fingerprints, an info message into `Change`, the download state into `Ready`, the states of core into `Out`, the error of core for a missing message into `ErrGone`, and one for another single message into `ErrUnreadable`. all that the engine relies on is written in `internal/engine/transport.go`. after an error it ends the child process and starts a new one, because core can still finish a send. three things must be proved there and not only read: that a new message in core always has a higher id than those before it, that each change of the group leaves an info message, and that core gives the text of an own message back exactly.

## development

```
make check   # what ci runs
make fuzz    # random input for the readers
make claude  # the real claude code, with an invented key and a stand-in for the api
```

`ORCA_PEER_SEEDS=3000 go test -run TestBadNetwork ./internal/engine` tries more random orders than ci does.

not tested: a real delta chat group with this code, a real model, a power cut, a sleep of the computer, and two computers.
