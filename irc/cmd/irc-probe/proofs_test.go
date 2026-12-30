package main

import "testing"

func TestTagged(t *testing.T) {
	for _, one := range []struct {
		line, account string
		ok            bool
	}{
		{"@account=alice :a!b@c PRIVMSG bot :x", "alice", true},
		{"@time=x :a!b@c PRIVMSG bot :account=alice", "", true},
		{"@account= :a!b@c PRIVMSG bot :x", "", false},
		{"@account :a!b@c PRIVMSG bot :x", "", false},
		{"@account=mallory :a!b@c PRIVMSG bot :x", "alice", false},
		{":a!b@c PRIVMSG bot :account=alice", "alice", false},
	} {
		if err := tagged(one.line, one.account); (err == nil) != one.ok {
			t.Errorf("%q: %v", one.line, err)
		}
	}
}
