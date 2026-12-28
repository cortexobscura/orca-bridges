package matrixtest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// proxy stands between the bot and its homeserver. It is the homeserver that
// lies, and it sees each request.
type proxy struct {
	*httptest.Server
	target string

	lock sync.Mutex
	seen []call
	lies map[string]func(obj)           // by the end of the path
	cuts map[string]func([]byte) []byte // the same, for the bytes of the answer
	nos  map[string]int                 // the same, for the code of a refusal
	// held is a part of a path, see hold.
	held string
	told chan struct{}
	off  atomic.Bool // each connection ends with no answer
}

type call struct {
	at    time.Time
	path  string
	query url.Values
	body  obj
}

func newProxy(target string) *proxy {
	p := &proxy{target: target, lies: map[string]func(obj){}, cuts: map[string]func([]byte) []byte{}, nos: map[string]int{}}
	p.Server = httptest.NewServer(p)
	return p
}

func mustURL(text string) *url.URL {
	u, err := url.Parse(text)
	if err != nil {
		panic(err)
	}
	return u
}

// lie changes each answer to a request whose path ends like this.
func (p *proxy) lie(end string, change func(obj)) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.lies[end] = change
}

// cut changes the bytes of such an answer. For no bytes, the connection ends
// with no answer, after the homeserver has done its work.
func (p *proxy) cut(end string, change func([]byte) []byte) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.cuts[end] = change
}

// refuse answers each such request with this code, and the homeserver never gets
// it. With 0 it gets them again.
func (p *proxy) refuse(end string, code int) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.nos[end] = code
}

// hold gives no answer to the next request with this part in its path, until the bot
// gives up. The homeserver has done its work then, and the channel is closed.
func (p *proxy) hold(part string) <-chan struct{} {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.held, p.told = part, make(chan struct{})
	return p.told
}

// calls returns the requests whose path has this part.
func (p *proxy) calls(part string) (list []call) {
	p.lock.Lock()
	defer p.lock.Unlock()
	for _, c := range p.seen {
		if strings.Contains(c.path, part) {
			list = append(list, c)
		}
	}
	return list
}

// query returns one value of the address of each of these requests.
func (p *proxy) query(part, name string) (list []string) {
	for _, c := range p.calls(part) {
		list = append(list, c.query.Get(name))
	}
	return list
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.off.Load() {
		panic(http.ErrAbortHandler)
	}
	in, _ := io.ReadAll(r.Body)
	c := call{at: time.Now(), path: r.URL.Path, query: r.URL.Query()}
	_ = json.Unmarshal(in, &c.body)
	var change func(obj)
	var cut func([]byte) []byte
	p.lock.Lock()
	p.seen = append(p.seen, c)
	for end, f := range p.lies {
		if strings.HasSuffix(r.URL.Path, end) {
			change = f
		}
	}
	for end, f := range p.cuts {
		if strings.HasSuffix(r.URL.Path, end) {
			cut = f
		}
	}
	no := 0
	for end, code := range p.nos {
		if strings.HasSuffix(r.URL.Path, end) {
			no = code
		}
	}
	var told chan struct{}
	if p.held != "" && strings.Contains(r.URL.Path, p.held) {
		told, p.held = p.told, ""
	}
	p.lock.Unlock()
	if no != 0 {
		fail(w, no, map[int]string{http.StatusUnauthorized: "M_UNKNOWN_TOKEN", http.StatusForbidden: "M_FORBIDDEN", http.StatusTooManyRequests: "M_LIMIT_EXCEEDED",
			http.StatusNotFound: "M_NOT_FOUND", http.StatusInternalServerError: "M_UNKNOWN"}[no])
		return
	}

	// #nosec G704 -- the target is the test server that the caller named.
	req, err := http.NewRequestWithContext(r.Context(), r.Method, p.target+r.URL.RequestURI(), bytes.NewReader(in))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- see above
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	if told != nil {
		close(told)
		<-r.Context().Done()
		return
	}
	if change != nil {
		var o obj
		if json.Unmarshal(out, &o) == nil {
			change(o)
			out, _ = json.Marshal(o)
		}
	}
	if cut != nil {
		if out = cut(out); len(out) == 0 {
			panic(http.ErrAbortHandler)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out) // #nosec G705 -- json between two test programs
}
