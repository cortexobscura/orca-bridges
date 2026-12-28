package deltachat

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// contract.json lists all that the client uses of the interface of core. The
// test with the real binary compares it with the output of --openrpc, and
// TestContractFitsClient compares it with the client.
//
//go:embed contract.json
var contractJSON []byte

type contract struct {
	Methods map[string]struct {
		Params []string `json:"params"` // "name type", in the order of the call
		Result string   `json:"result"`
	} `json:"methods"`
	Read   map[string]map[string]string `json:"read"`   // the fields that we read of a type
	Sent   map[string]map[string]string `json:"sent"`   // the fields that we send
	Events map[string]map[string]string `json:"events"` // the fields that we read, by kind
	Enums  map[string][]string          `json:"enums"`  // the values that we compare with
}

func readContract(t *testing.T) contract {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(contractJSON))
	d.DisallowUnknownFields()
	var c contract
	if err := d.Decode(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// schema is the part of a json schema that core uses for our types.
type schema struct {
	Ref        string            `json:"$ref"`
	Type       any               `json:"type"` // a name, or a list of names
	Format     string            `json:"format"`
	Items      json.RawMessage   `json:"items"` // a schema, or a list of them
	Enum       []string          `json:"enum"`
	OneOf      []schema          `json:"oneOf"`
	AnyOf      []schema          `json:"anyOf"`
	Required   []string          `json:"required"`
	Properties map[string]schema `json:"properties"`
}

type openrpc struct {
	Methods []struct {
		Name           string `json:"name"`
		ParamStructure string `json:"paramStructure"`
		Params         []struct {
			Name     string `json:"name"`
			Required bool   `json:"required"`
			Schema   schema `json:"schema"`
		} `json:"params"`
		Result struct {
			Schema schema `json:"schema"`
		} `json:"result"`
	} `json:"methods"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

// name writes a schema as the contract does. A "?" is a value that can be null.
func (s schema) name() string {
	if s.Ref != "" {
		return s.Ref[strings.LastIndex(s.Ref, "/")+1:]
	}
	if len(s.AnyOf) == 2 && s.AnyOf[1].name() == "null" {
		return s.AnyOf[0].name() + "?"
	}
	switch t := s.Type.(type) {
	case string:
		if t == "array" {
			var item schema
			if json.Unmarshal(s.Items, &item) == nil {
				return "[]" + item.name()
			}
		}
		if t == "integer" && s.Format != "" {
			return s.Format
		}
		return t
	case []any:
		if len(t) == 2 && t[1] == "null" {
			s.Type = t[0]
			return s.name() + "?"
		}
	}
	return "an unknown schema"
}

// variants returns the objects or enums that a type can be.
func (s schema) variants() []schema {
	if len(s.OneOf) > 0 {
		return s.OneOf
	}
	return []schema{s}
}

// differences compares the contract with core. It names only what we use: all
// else may change.
func (c contract) differences(core openrpc) []string {
	var found []string
	add := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }

	// fields compares the fields of one object. A field that we read must always
	// be there, unless the contract says that it can be null.
	fields := func(where string, want map[string]string, s schema, read bool) {
		for _, name := range slices.Sorted(maps.Keys(want)) {
			got, ok := s.Properties[name]
			switch {
			case !ok:
				add("%s.%s is gone", where, name)
			case got.name() != want[name]:
				add("%s.%s is %s and not %s", where, name, got.name(), want[name])
			case read && !strings.HasSuffix(want[name], "?") && !slices.Contains(s.Required, name):
				add("%s.%s can be missing", where, name)
			}
		}
		for _, name := range s.Required {
			if _, ok := want[name]; !read && !ok {
				add("%s needs the new field %s", where, name)
			}
		}
	}
	types := func(all map[string]map[string]string, read bool) {
		for _, name := range slices.Sorted(maps.Keys(all)) {
			s, ok := core.Components.Schemas[name]
			if !ok {
				add("the type %s is gone", name)
				continue
			}
			for _, v := range s.variants() {
				fields(name, all[name], v, read)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(c.Methods)) {
		want := c.Methods[name]
		found := false
		for _, m := range core.Methods {
			if m.Name != name {
				continue
			}
			found = true
			var params []string
			for _, p := range m.Params {
				params = append(params, p.Name+" "+p.Schema.name())
			}
			if !slices.Equal(params, want.Params) {
				add("%s has the parameters %q and not %q", name, params, want.Params)
			}
			if got := m.Result.Schema.name(); got != want.Result {
				add("%s returns %s and not %s", name, got, want.Result)
			}
			if m.ParamStructure == "by-name" {
				add("%s takes no parameters by position", name)
			}
		}
		if !found {
			add("the method %s is gone", name)
		}
	}
	types(c.Read, true)
	types(c.Sent, false)

	events := map[string]schema{}
	for _, v := range core.Components.Schemas["EventType"].variants() {
		for _, kind := range v.Properties["kind"].Enum {
			events[kind] = v
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(c.Events)) {
		if s, ok := events[kind]; ok {
			fields(kind, c.Events[kind], s, true)
		} else {
			add("the event %s is gone", kind)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Enums)) {
		var values []string
		for _, v := range core.Components.Schemas[name].variants() {
			values = append(values, v.Enum...)
		}
		for _, value := range c.Enums[name] {
			if !slices.Contains(values, value) {
				add("%s has no value %s", name, value)
			}
		}
	}
	return found
}

// sample makes a value of a type of the contract, as core would send it.
func (c contract) sample(name string) any {
	object := func(fields map[string]string) map[string]any {
		v := map[string]any{}
		for field, t := range fields {
			v[field] = c.sample(t)
		}
		return v
	}
	name = strings.TrimSuffix(name, "?")
	if item, ok := strings.CutPrefix(name, "[]"); ok {
		return []any{c.sample(item)}
	}
	if fields, ok := c.Read[name]; ok {
		return object(fields)
	}
	if values, ok := c.Enums[name]; ok {
		return values[0]
	}
	switch name {
	case "null":
		return nil
	case "boolean":
		return true
	case "uint32", "int64":
		return 7
	case "EventType":
		e := object(c.Events[IncomingReaction])
		e["kind"] = IncomingReaction
		return e
	}
	// Any text. This one has two fingerprints, for the one call that reads them.
	return "x:\n" + strings.Repeat("AAAA ", 10) + "\n\ny:\n" + strings.Repeat("BBBB ", 10)
}

// takes tells if core would take the value for a parameter or field.
func (c contract) takes(name string, v any) bool {
	if short, ok := strings.CutSuffix(name, "?"); ok {
		return v == nil || c.takes(short, v)
	}
	switch v := v.(type) {
	case string:
		return name == "string"
	case bool:
		return name == "boolean"
	case float64:
		return name == "uint32"
	case []any:
		item, ok := strings.CutPrefix(name, "[]")
		return ok && !slices.ContainsFunc(v, func(v any) bool { return !c.takes(item, v) })
	case map[string]any:
		// The test sends all fields that the client knows.
		fields, ok := c.Sent[name]
		ok = ok && len(fields) == len(v)
		for field, value := range v {
			ok = ok && c.takes(fields[field], value)
		}
		return ok
	}
	return false
}

// calls has one call for each method of the client that talks to core.
var calls = map[string]func(context.Context, *Client) error{
	"AccountIDs":      func(x context.Context, c *Client) error { _, err := c.AccountIDs(x); return err },
	"AddAccount":      func(x context.Context, c *Client) error { _, err := c.AddAccount(x); return err },
	"IsConfigured":    func(x context.Context, c *Client) error { _, err := c.IsConfigured(x, 1); return err },
	"Config":          func(x context.Context, c *Client) error { _, err := c.Config(x, 1, "displayname"); return err },
	"UnsetConfig":     func(x context.Context, c *Client) error { return c.UnsetConfig(x, 1, "selfavatar") },
	"SetConfig":       func(x context.Context, c *Client) error { return c.SetConfig(x, 1, "bot", "1") },
	"AddTransport":    func(x context.Context, c *Client) error { return c.AddTransport(x, 1, "x") },
	"StartIO":         func(x context.Context, c *Client) error { return c.StartIO(x, 1) },
	"Connectivity":    func(x context.Context, c *Client) error { _, err := c.Connectivity(x, 1); return err },
	"MaybeNetwork":    func(x context.Context, c *Client) error { return c.MaybeNetwork(x) },
	"MessageIDs":      func(x context.Context, c *Client) error { _, err := c.MessageIDs(x, 1, 2); return err },
	"Message":         func(x context.Context, c *Client) error { _, err := c.Message(x, 1, 2); return err },
	"Expiry":          func(x context.Context, c *Client) error { _, err := c.Expiry(x, 1, 2); return err },
	"Notice":          func(x context.Context, c *Client) error { return c.Notice(x, 1, 2) },
	"Send":            func(x context.Context, c *Client) error { _, err := c.Send(x, 1, 2, "x", 3); return err },
	"Resend":          func(x context.Context, c *Client) error { return c.Resend(x, 1, 2) },
	"Delete":          func(x context.Context, c *Client) error { return c.Delete(x, 1, 2) },
	"React":           func(x context.Context, c *Client) error { return c.React(x, 1, 2, "x") },
	"Chat":            func(x context.Context, c *Client) error { _, err := c.Chat(x, 1, 2); return err },
	"Accept":          func(x context.Context, c *Client) error { return c.Accept(x, 1, 2) },
	"CreateGroup":     func(x context.Context, c *Client) error { _, err := c.CreateGroup(x, 1, "x"); return err },
	"Members":         func(x context.Context, c *Client) error { _, err := c.Members(x, 1, 2); return err },
	"PastMembers":     func(x context.Context, c *Client) error { _, err := c.PastMembers(x, 1, 2); return err },
	"AddMember":       func(x context.Context, c *Client) error { return c.AddMember(x, 1, 2, 3) },
	"RemoveMember":    func(x context.Context, c *Client) error { return c.RemoveMember(x, 1, 2, 3) },
	"IsBot":           func(x context.Context, c *Client) error { _, err := c.IsBot(x, 1, 2); return err },
	"InviteLink":      func(x context.Context, c *Client) error { _, err := c.InviteLink(x, 1); return err },
	"WithdrawInvites": func(x context.Context, c *Client) error { return c.WithdrawInvites(x, 1) },
	"GroupLink":       func(x context.Context, c *Client) error { _, err := c.GroupLink(x, 1, 2); return err },
	"WithdrawGroup":   func(x context.Context, c *Client) error { return c.WithdrawGroup(x, 1, 2) },
	"Join":            func(x context.Context, c *Client) error { _, err := c.Join(x, 1, "x"); return err },
	"Fingerprints":    func(x context.Context, c *Client) error { _, err := c.Fingerprints(x, 1, 2); return err },
	"Events": func(x context.Context, c *Client) error {
		events, err := c.Events(x, 7)
		if err == nil && len(events) != 1 {
			err = fmt.Errorf("got %d events", len(events))
		}
		return err
	},
}

// startContract runs a fake core that gives these answers, by method, and
// writes each request to the file "requests" in dir.
func startContract(t *testing.T, answers map[string]any) (c *Client, dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(answers)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "answers"), raw, 0o600)
	}
	if err == nil {
		c, err = start(exec.Command(os.Args[0], "fake-core", "follows the contract"), dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Kill)
	return c, dir
}

// TestContractFitsClient is red when the client uses something that is not in
// the contract, and when the contract has something that the client does not use.
func TestContractFitsClient(t *testing.T) {
	want := readContract(t)

	// A new method of the client needs an entry in calls.
	var methods []string
	for m := range reflect.TypeFor[*Client]().Methods() {
		if !slices.Contains([]string{"Done", "Kill", "Stop"}, m.Name) {
			methods = append(methods, m.Name)
		}
	}
	if listed := slices.Sorted(maps.Keys(calls)); !slices.Equal(methods, listed) {
		t.Errorf("the client has the methods %q, and the test calls %q", methods, listed)
	}

	answers := map[string]any{}
	for name, m := range want.Methods {
		answers[name] = want.sample(m.Result)
	}
	c, dir := startContract(t, answers)
	for name, call := range calls {
		if err := call(t.Context(), c); err != nil {
			t.Errorf("%s does not take the answer of the contract: %v", name, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		var r request
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		used[r.Method] = true
		m, ok := want.Methods[r.Method]
		if !ok || len(m.Params) != len(r.Params) {
			t.Errorf("%s with %d parameters is not in the contract", r.Method, len(r.Params))
			continue
		}
		for i, p := range m.Params {
			if _, kind, _ := strings.Cut(p, " "); !want.takes(kind, r.Params[i]) {
				t.Errorf("%s: the client sends %v for %q", r.Method, r.Params[i], p)
			}
		}
	}
	for name := range want.Methods {
		if !used[name] {
			t.Errorf("the client never calls %s", name)
		}
	}

	// The Go types have the same fields as the contract.
	for name, v := range map[string]any{"Message": Message{}, "MessageQuote": Quote{}, "MessageInfo": messageInfo{}, "Contact": contactInfo{}} {
		if got := goFields(v); !maps.Equal(got, goTypes(want.Read[name])) {
			t.Errorf("%s: the client has %v, the contract has %v", name, got, want.Read[name])
		}
	}
	inEvents := map[string]string{"kind": "string"}
	for kind, fields := range want.Events {
		maps.Copy(inEvents, goTypes(fields))
		if got := slices.Sorted(slices.Values(eventFields[kind])); !slices.Equal(got, slices.Sorted(maps.Keys(fields))) {
			t.Errorf("%s: the client needs %q", kind, got)
		}
	}
	if got := goFields(Event{}); len(eventFields) != len(want.Events) || !maps.Equal(got, inEvents) {
		t.Errorf("the client has the event fields %v, the contract has %v", got, inEvents)
	}
	if !slices.Equal(want.Enums["DownloadState"], []string{DownloadDone}) || !slices.Equal(want.Enums["Viewtype"], []string{ViewCall}) ||
		!slices.Equal(want.Enums["SystemMessageType"], []string{MemberAdded}) || len(want.Enums) != 3 {
		t.Errorf("the contract has the enum values %v", want.Enums)
	}

	// Each field that core must send is one that the client misses.
	for _, name := range slices.Sorted(maps.Keys(want.Read["Message"])) {
		if strings.HasSuffix(want.Read["Message"][name], "?") {
			continue
		}
		message := want.sample("Message").(map[string]any)
		delete(message, name)
		c, _ := startContract(t, map[string]any{"get_message": message})
		if _, err := c.Message(t.Context(), 1, 2); err == nil {
			t.Errorf("the client took a message with no %s", name)
		}
	}
}

// goFields returns the json names of a struct, with the kinds of their types.
func goFields(v any) map[string]string {
	fields := map[string]string{}
	for f := range reflect.TypeOf(v).Fields() {
		fields[f.Tag.Get("json")] = f.Type.Kind().String()
	}
	return fields
}

// goTypes turns types of the contract into the kinds that Go has for them.
func goTypes(fields map[string]string) map[string]string {
	kinds := map[string]string{"uint32": "uint32", "int64": "int64", "int64?": "int64", "string": "string", "boolean": "bool",
		"MessageQuote?": "ptr", "uint32?": "uint32", "SystemMessageType": "string", "DownloadState": "string", "Viewtype": "string"}
	out := map[string]string{}
	for name, t := range fields {
		out[name] = kinds[t]
	}
	return out
}
