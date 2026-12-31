package lab

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadConfig(t *testing.T) {
	if c, err := ReadConfig("../../lab/config.json"); err != nil || len(c.Servers) != 2 {
		t.Error(c, err)
	}
	good := `{"ca":"a","password":"b","servers":[{"url":"https://one.test","login":"%s"},{"url":"https://two.test","login":"%s"}]}`
	for name, text := range map[string]string{
		"a real server": strings.Replace(good, "two.test", "example.org", 1),
		"no tls":        strings.Replace(good, "https://two", "http://two", 1),
		"no name":       strings.Replace(good, "%s", "x", 1),
		"one server":    `{"ca":"a","password":"b","servers":[]}`,
		"another field": strings.Replace(good, `"ca"`, `"token":"x","ca"`, 1),
		"good":          good,
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadConfig(path); (err == nil) != (name == "good") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWayOut(t *testing.T) {
	const head = "Iface\tDestination\tGateway\n"
	for _, one := range []struct {
		table  string
		column int
		want   bool
	}{
		{head + "eth0\t004D1FAC\t00000000\n", 1, false},
		{head + "eth0\t00000000\t014D1FAC\n", 1, true},
		{"fe800000000000000000000000000000 40 0 eth0\n", 0, false},
		{"00000000000000000000000000000000 00 0 lo\n", 0, false},
		{"00000000000000000000000000000000 00 0 eth0\n", 0, true},
	} {
		if got := wayOut(one.table, one.column); got != one.want {
			t.Errorf("%q: %v", one.table, got)
		}
	}
}

func TestSignIn(t *testing.T) {
	ended := ""
	steal := false
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/apps", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"client_id":"id","client_secret":"app-secret"}`))
	})
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("in"); err != nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_, _ = w.Write([]byte(`<form method="get" action="/search"><input name="q"></form><form method="POST" action="/oauth/authorize"><input type="hidden" name="csrf" value="1"><button>yes</button></form>`))
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
		action := "/login"
		if steal {
			action = "https://bad.test/login"
		}
		_, _ = w.Write([]byte(`<form method="post" action="` + action + `"><input name="username"><input type="password" name="password"></form><form method="post" action="/other"></form>`))
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("username") != "bot" || r.FormValue("password") != "pass" {
			w.WriteHeader(403)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "in", Value: "1", Secure: true, Path: "/"})
		http.Redirect(w, r, "/oauth/authorize", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("csrf") == "1" {
			http.Redirect(w, r, back+"?code=c", http.StatusSeeOther)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		var got map[string]string
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got["code"] != "c" || got["client_secret"] != "app-secret" {
			w.WriteHeader(400)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"tok","scope":"read"}`)
	})
	mux.HandleFunc("POST /oauth/revoke", func(_ http.ResponseWriter, r *http.Request) { ended = r.FormValue("token") })
	s := httptest.NewTLSServer(mux)
	defer s.Close()

	at := Server{URL: s.URL}
	g, err := signIn(t.Context(), s.Client(), at, "bot", "pass", "read")
	if err != nil || g.token != "tok" {
		t.Fatal(g, err)
	}
	if err = g.Revoke(t.Context()); err != nil || ended != "tok" {
		t.Error(ended, err)
	}
	if _, err = signIn(t.Context(), s.Client(), at, "bot", "wrong", "read"); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Error(err)
	}
	steal = true
	if _, err = signIn(t.Context(), s.Client(), at, "bot", "pass", "read"); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Error(err)
	}
}

func TestTold(t *testing.T) {
	l := &Lab{secrets: []string{"pass", "tok"}}
	if !l.Told("a tok in it") || l.Told("nothing") {
		t.Error("the secrets are not found")
	}
}
