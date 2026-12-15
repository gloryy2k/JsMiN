package scope

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// P6 gate: out-of-scope host, redirect out of scope, a method other than GET/HEAD, or a
// non-static path is refused before anything reaches the network.
func TestBlockedBeforeNetwork(t *testing.T) {
	var inHits, outHits atomic.Int32
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outHits.Add(1) }))
	defer out.Close()
	outURL := strings.Replace(out.URL, "127.0.0.1", "localhost", 1) // a different host
	in := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inHits.Add(1)
		switch r.URL.Path {
		case "/away.js":
			http.Redirect(w, r, outURL+"/x.js", http.StatusFound)
		case "/hop.js":
			http.Redirect(w, r, "/ok.js", http.StatusFound)
		default:
			w.Write([]byte("var ok=1"))
		}
	}))
	defer in.Close()

	c, err := Client([]string{"127.0.0.1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	blocked := func(method, u string) {
		t.Helper()
		before := inHits.Load() + outHits.Load()
		req, _ := http.NewRequest(method, u, nil)
		resp, err := c.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s %s: want blocked, got %v", method, u, err)
		}
		if method != "GET" || !strings.HasSuffix(u, "/away.js") { // away.js's first hop is legit
			if inHits.Load()+outHits.Load() != before {
				t.Errorf("%s %s reached a server", method, u)
			}
		}
	}
	blocked("GET", outURL+"/x.js")          // host not in scope
	blocked("POST", in.URL+"/ok.js")        // method
	blocked("PUT", in.URL+"/ok.js")         // method
	blocked("GET", in.URL+"/api/users")     // not static
	blocked("GET", in.URL+"/config.json")   // json that is not a manifest
	blocked("GET", "ftp://127.0.0.1/ok.js") // scheme
	blocked("GET", "http://u:p@127.0.0.1/ok.js")
	blocked("GET", in.URL+"/away.js") // redirect out of scope
	if outHits.Load() != 0 {
		t.Fatalf("the out-of-scope server was reached %d times", outHits.Load())
	}

	// In scope, static, redirect within scope: allowed.
	for _, u := range []string{in.URL + "/ok.js", in.URL + "/hop.js", in.URL + "/static/app.js.map", in.URL + "/asset-manifest.json"} {
		resp, err := c.Get(u)
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("%s: %v", u, err)
		} else {
			resp.Body.Close()
		}
	}
}

func TestMatchHost(t *testing.T) {
	s := []string{"app.x.com", "*.y.com"}
	for h, want := range map[string]bool{"app.x.com": true, "APP.X.COM:443": true, "x.com": false, "a.y.com": true,
		"y.com": false, "evily.com": false, "[::1]:80": false, "": false} {
		if MatchHost(s, h) != want {
			t.Errorf("MatchHost(%q) != %v", h, want)
		}
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// §2 #1: the lookup client reaches POST OSVQuery and nothing else, target hosts included.
func TestLookupOnlyOSV(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := LookupClient()
	for _, r := range [][2]string{{"POST", srv.URL + "/v1/query"}, {"GET", OSVQuery}, {"POST", OSVQuery + "?x=1"},
		{"POST", "https://api.osv.dev/v1/vulns/GHSA-x"}, {"POST", "http://api.osv.dev/v1/query"}, {"POST", "https://u:p@api.osv.dev/v1/query"}} {
		req, _ := http.NewRequest(r[0], r[1], strings.NewReader("{}"))
		if resp, err := c.Do(req); !errors.Is(err, ErrBlocked) {
			if resp != nil {
				resp.Body.Close()
			}
			t.Errorf("%s %s: want blocked, got %v", r[0], r[1], err)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("a blocked lookup reached a server")
	}
	// The allowed request goes through the guard to the transport (faked: no network in tests).
	sent := 0
	g := guard{LookupAllowed, rtFunc(func(r *http.Request) (*http.Response, error) { sent++; return nil, errors.New("faked") })}
	req, _ := http.NewRequest("POST", OSVQuery, strings.NewReader("{}"))
	g.RoundTrip(req)
	if sent != 1 {
		t.Error("POST OSVQuery must pass the guard")
	}
}
