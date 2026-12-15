// Package scope is the only way jsmin reaches the network (CLAUDE.md invariant #1–2).
// Every request, and every redirect hop, is checked by Allowed in the transport, before
// any connection is made. Only GET/HEAD of static client files on in-scope hosts pass.
// The one other address is OSVQuery (LookupClient), for `jsmin vulns`.
package scope

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// MatchHost: exact host, or "*.x.com" for any subdomain of x.com. Port is ignored.
func MatchHost(scope []string, host string) bool {
	host = strings.ToLower((&url.URL{Host: host}).Hostname())
	for _, p := range scope {
		if p == host || (strings.HasPrefix(p, "*.") && strings.HasSuffix(host, p[1:])) {
			return true
		}
	}
	return false
}

var ErrBlocked = errors.New("blocked by scope")

// Allowed says whether jsmin may send this request. It never looks at the network.
func Allowed(scope []string, method string, u *url.URL) error {
	block := func(why string) error { return fmt.Errorf("%w: %s %s: %s", ErrBlocked, method, u.Redacted(), why) }
	switch {
	case method != http.MethodGet && method != http.MethodHead:
		return block("only GET/HEAD")
	case u.Scheme != "http" && u.Scheme != "https":
		return block("only http(s)")
	case u.User != nil:
		return block("no credentials in URLs")
	case !MatchHost(scope, u.Host):
		return block("host not in scope")
	case !Static(u.Path):
		return block("not a static client file (.js, .mjs, .map, *manifest*.json)")
	}
	return nil
}

// Static: the files `fetch` exists for. Never an API path.
func Static(p string) bool {
	p = strings.ToLower(p)
	switch path.Ext(p) {
	case ".js", ".mjs", ".map":
		return true
	case ".json":
		return strings.Contains(path.Base(p), "manifest")
	}
	return false
}

// OSVQuery is the one address outside a project's scope jsmin may reach (CLAUDE.md §2 #1):
// `jsmin vulns` POSTs a package name and version there, nothing about the target.
const OSVQuery = "https://api.osv.dev/v1/query"

// LookupAllowed: only POST to exactly OSVQuery (no other path, no query string, no redirect elsewhere).
func LookupAllowed(method string, u *url.URL) error {
	if method != http.MethodPost || u.User != nil || u.String() != OSVQuery {
		return fmt.Errorf("%w: %s %s: only POST %s", ErrBlocked, method, u.Redacted(), OSVQuery)
	}
	return nil
}

// LookupClient asks OSV and nothing else. No proxy (it is not traffic of the target), no cookies.
func LookupClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return &http.Client{
		Transport: guard{LookupAllowed, t},
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return LookupAllowed(req.Method, req.URL)
		},
	}
}

type guard struct {
	check func(method string, u *url.URL) error
	next  http.RoundTripper
}

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := g.check(r.Method, r.URL); err != nil {
		return nil, err
	}
	return g.next.RoundTrip(r)
}

// Client is the one HTTP client of jsmin. proxy (e.g. 127.0.0.1:8080, Burp) is optional.
// No cookie jar and no auth: fetch sees what anyone could download.
func Client(scope []string, proxy string) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // never the environment's proxy implicitly
	if proxy != "" {
		pu, err := url.Parse("http://" + strings.TrimPrefix(proxy, "http://"))
		if err != nil {
			return nil, err
		}
		t.Proxy = http.ProxyURL(pu)
	}
	return &http.Client{
		Transport: guard{func(m string, u *url.URL) error { return Allowed(scope, m, u) }, t},
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return Allowed(scope, req.Method, req.URL) // the transport checks again
		},
	}, nil
}
