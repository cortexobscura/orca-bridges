package main

import (
	"fmt"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// the domains of the server, see lab/ejabberd.yml.
const (
	first = "chat.test"
	sql   = "sql.test"
	bare  = "bare.test"
	other = "other.test"
	open  = "open.test"
	small = "small.test" // only with prosody
)

var proofs = []proof{
	{name: "tls: the login, in both ways", run: logins},
	{name: "tls: another certificate, and another name", run: certificates},
	{name: "tls: a server with no tls, and one that hides it", run: noTLS},
	{name: "tls: the server takes no login without it", run: serverNeedsTLS},
	{name: "tls: a wrong password", run: wrongPassword},
	{name: "sender: nobody can forge it", run: forged},
	{name: "sender: two devices, a stranger, the same name elsewhere", run: senders},
	{name: "sender: capitals and unusual letters", run: letters},
	{name: "sender: what a stranger can do to the session", run: hostile},
	{name: "sender: a privacy list keeps strangers out", run: privacy, server: "ejabberd"},
	{name: "sender: the lists of somebody else stay", run: guard, server: "ejabberd"},
	{name: "ignore: all that is no order", run: ignored},
	{name: "ignore: carbons, forged and real", run: carbons},
	{name: "missed: while the bot is away, chat.test", run: away(first)},
	{name: "missed: while the bot is away, sql.test", run: away(sql)},
	{name: "missed: each one time while they come in, chat.test", run: busy(first)},
	{name: "missed: each one time while they come in, sql.test", run: busy(sql)},
	{name: "missed: the id of the server", run: ids},
	{name: "missed: two messages with one id", run: twins, server: "ejabberd"},
	{name: "missed: a server with no archive, and one that is off", run: noArchive},
	{name: "missed: the clock of the server, chat.test", run: clock(first)},
	{name: "missed: the clock of the server, sql.test", run: clock(sql)},
	{name: "missed: an archive that is off", run: archiveOff, server: "prosody"},
	{name: "missed: a place older than the archive", run: expired, server: "prosody"},
	{name: "missed: an archive that is full", run: full, server: "prosody"},
	{name: "missed: a bot that is not online", run: notOnline},
	{name: "send: a ping shows that it arrived", run: pinged},
	{name: "send: the connection breaks, chat.test", run: broken(first)},
	{name: "send: the connection breaks, sql.test", run: broken(sql)},
	{name: "send: the server still reads when the bot is back", run: slow},
	{name: "send: to an owner who is away", run: ownerAway},
	{name: "send: the text comes back as it was", run: texts},
	{name: "resume: xep-0198", run: resume},
	{name: "resume: a message that nobody confirmed comes again", run: unconfirmed},
	{name: "limit: the size of a stanza", run: size},
	{name: "limit: the speed", run: speed},
	{name: "second: the same resource", run: sameResource},
	{name: "second: another program of the bot", run: otherProgram},
	{name: "dead: a line that is silent", run: silent},
	{name: "omemo: what monal sends to an account with no keys", run: omemo},
	{name: "contacts: a request of the owner and of a stranger", run: contacts},
	{name: "end: 20 logins leave nothing behind", run: leaks, alone: true},
	{name: "end: the server restarts", run: restart, alone: true},
	{name: "end: the server is killed", run: killed, alone: true},
}

func expect(ok bool, format string, args ...any) error {
	if ok {
		return nil
	}
	return fmt.Errorf(format, args...)
}

// text is a plain message, as a person writes it.
func text(to, id, words string) string {
	return fmt.Sprintf("<message type='chat' to='%s' id='%s'><body>%s</body></message>", chat.Escape(to), id, chat.Escape(words))
}
