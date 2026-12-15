package record

import (
	"bytes"
	"github.com/ysmood/gson"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// P4 gate: on the sample app, scripts stored == in-scope scriptParsed, and every kind of
// script (inline, eval, Function, import(), workers, iframe, service worker) is caught.
func TestRecordCapturesEveryScript(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Chrome")
	}
	if _, ok := launcher.LookPath(); !ok {
		t.Skip("Chrome not installed")
	}
	url, stop, err := startFixture()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	var mu sync.Mutex
	var items []Item
	// JSMIN_TEST_PROXY=127.0.0.1:8080 runs the same check through Burp.
	r, err := Start(Options{ProfileDir: t.TempDir(), Headless: true, Proxy: os.Getenv("JSMIN_TEST_PROXY")},
		func(host string) bool { return strings.HasPrefix(host, "127.0.0.1") }, // the OOPIF on localhost is out of scope
		func(it Item) { mu.Lock(); items = append(items, it); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	// In real use the person types the URL into an open tab; the test stands in for them.
	tab, err := proto.TargetCreateTarget{URL: "about:blank"}.Call(r.b)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	p, err := r.b.PageFromTarget(tab.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (proto.PageNavigate{URL: url}).Call(p); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	st := r.Close()
	t.Logf("%+v", st)

	if st.ScriptsInScope == 0 || st.ScriptsStored != st.ScriptsInScope {
		t.Errorf("stored %d of %d in-scope scripts", st.ScriptsStored, st.ScriptsInScope)
	}
	var inJS, outJS [][]byte
	var reqs, docs []string
	for _, it := range items {
		switch {
		case it.Kind == "js" && it.InScope:
			inJS = append(inJS, it.Body)
		case it.Kind == "js":
			outJS = append(outJS, it.Body)
		case it.Kind == "request" && strings.Contains(it.URL, "/api/"):
			reqs = append(reqs, it.Method+" "+it.URL[strings.Index(it.URL, "/api/"):])
			if it.Method == "POST" && !bytes.HasSuffix(it.Body, []byte("\r\n\r\n{\"a\":1}")) {
				t.Errorf("POST body not stored raw:\n%s", it.Body)
			}
			if !bytes.Contains(it.Body, []byte("auth_token=x")) || (it.Method == "POST" && !bytes.Contains(it.Body, []byte("Authorization: Bearer t"))) {
				t.Errorf("Cookie/Authorization not stored raw:\n%s", it.Body)
			}
		case it.Kind == "html":
			docs = append(docs, it.URL)
		}
	}
	has := func(set [][]byte, m string) bool {
		for _, b := range set {
			if bytes.Contains(b, []byte(m)) {
				return true
			}
		}
		return false
	}
	for _, m := range markers {
		if m == "MARK_OOPIF" {
			if has(inJS, m) || !has(outJS, m) {
				t.Errorf("out-of-scope OOPIF script must be seen but not marked in scope")
			}
			continue
		}
		if !has(inJS, m) {
			t.Errorf("missing %s", m)
		}
	}
	if strings.Join(reqs, ",") != "GET /api/users/42,POST /api/orders" && strings.Join(reqs, ",") != "POST /api/orders,GET /api/users/42" {
		t.Errorf("observed requests: %v", reqs)
	}
	if !slices.Equal(st.AuthSignals, []string{"cookie auth_token", "header Authorization"}) { // Cookie rides only on ExtraInfo; XSRF-TOKEN is not a login
		t.Errorf("auth signals %v", st.AuthSignals)
	}
	t.Logf("docs %v", docs)
	if len(docs) != 2 {
		t.Error("want the page and its same-site iframe documents")
	}
}

func TestAuthSignals(t *testing.T) {
	h := proto.NetworkHeaders{
		"authorization": gson.New("Bearer x"),
		"Cookie":        gson.New("ASP.NET_SessionId=a; .ASPXAUTH=b; __RequestVerificationToken=c; XSRF-TOKEN=d; token=e; _ga=f; refresh_token=g"),
	}
	got := authSignals(h)
	slices.Sort(got)
	want := []string{"cookie .ASPXAUTH", "cookie refresh_token", "cookie token", "header Authorization"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if len(authSignals(proto.NetworkHeaders{"Cookie": gson.New("ASP.NET_SessionId=a; _ga=b")})) != 0 {
		t.Error("an anonymous session cookie is not a login")
	}
}

// ExtraInfo (the wire headers) may come before or after its request; out-of-scope requests
// neither wait nor keep it.
func TestExtraJoinEitherOrder(t *testing.T) {
	r := &Recorder{reqIn: map[proto.NetworkRequestID]bool{}, extraBuf: map[proto.NetworkRequestID]proto.NetworkHeaders{},
		waiting: map[proto.NetworkRequestID]chan proto.NetworkHeaders{}}
	wire := proto.NetworkHeaders{"Cookie": gson.New("sid=1")}
	r.onExtra("1", wire) // before
	if h, ch := r.onRequest("1", true); ch != nil || h["Cookie"].Str() != "sid=1" {
		t.Errorf("early extra: %v %v", h, ch)
	}
	h, ch := r.onRequest("2", true) // after
	r.onExtra("2", wire)
	if h != nil || ch == nil || (<-ch)["Cookie"].Str() != "sid=1" {
		t.Error("late extra must reach the waiting request")
	}
	if _, ch := r.onRequest("3", false); ch != nil {
		t.Error("out of scope: no wait")
	}
	r.onExtra("3", wire)
	if len(r.extraBuf)+len(r.waiting) != 0 {
		t.Errorf("leftovers %v %v", r.extraBuf, r.waiting)
	}
	m := mergeHeaders(proto.NetworkHeaders{"authorization": gson.New("Bearer a")},
		proto.NetworkHeaders{"Authorization": gson.New("Bearer b"), "Cookie": gson.New("sid=1"), ":authority": gson.New("x")})
	if len(m) != 2 || m["authorization"].Str() != "Bearer a" || m["Cookie"].Str() != "sid=1" {
		t.Errorf("merge %v", m)
	}
}
