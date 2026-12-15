// Package record listens to a Chrome that a PERSON drives (CLAUDE.md §6 ①, invariant #1).
// It never navigates, clicks or sends anything to the target: it only reads what the
// browser already ran or loaded, over CDP. The capture recipe is spike P0's
// (spike/record/README.md): browser-level auto-attach, per-session setup in a fixed order,
// and one capture per TargetID.
package record

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"jsmin/internal/ingest"
)

type Options struct {
	Chrome     string // path to chrome.exe; empty = look in the usual places (never download)
	ProfileDir string // one Chrome profile per role: the person logs in once
	Proxy      string // e.g. 127.0.0.1:8080 (Burp); empty = direct
	Headless   bool   // tests only: `jsmin record` is always headed
	Role       string // names and tints the window, so the windows of two roles are told apart
}

// Item is one thing the browser ran or loaded.
type Item struct {
	Kind    string // js | html | json | map | request
	URL     string
	Method  string
	Body    []byte
	InScope bool
	Target  string // page | iframe | worker | service_worker | shared_worker
}

// Stats is the coverage shown in the report (not used by the ledger, §5).
type Stats struct {
	ScriptsParsed  int      `json:"scripts_parsed"`
	ScriptsInScope int      `json:"scripts_in_scope"`
	ScriptsStored  int      `json:"scripts_stored"`
	Documents      int      `json:"documents"`
	Requests       int      `json:"requests"`
	Errors         []string `json:"errors"`
	// AuthSignals: names (never values) of login markers on in-scope requests — the
	// Authorization header, auth-like cookies. The role label is the person's; this only lets
	// `record` warn when "anon" was in fact logged in (§10).
	AuthSignals []string `json:"auth_signals,omitempty"`
}

type Recorder struct {
	l       *launcher.Launcher
	b       *rod.Browser
	inScope func(host string) bool
	items   chan Item
	done    chan struct{} // closed when the browser is gone

	mu       sync.Mutex
	stats    Stats
	seen     map[proto.TargetTargetID]bool
	types    map[proto.TargetSessionID]string
	sessURL  map[proto.TargetSessionID]string
	resp     map[proto.NetworkRequestID]response
	reqIn    map[proto.NetworkRequestID]bool                      // requests seen (scope), for their ExtraInfo
	extraBuf map[proto.NetworkRequestID]proto.NetworkHeaders      // ExtraInfo that came before its request
	waiting  map[proto.NetworkRequestID]chan proto.NetworkHeaders // in-scope requests waiting for their ExtraInfo
	wg       sync.WaitGroup
}

type response struct {
	url, mime string
	session   proto.TargetSessionID
}

// roleColors are easy to tell apart in a title bar; a role always gets the same one.
var roleColors = []uint32{0xFFD32F2F, 0xFF1976D2, 0xFF388E3C, 0xFFF57C00, 0xFF7B1FA2, 0xFF00838F, 0xFF5D4037, 0xFFC2185B}

func roleColor(role string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(role))
	return roleColors[h.Sum32()%uint32(len(roleColors))]
}

// tint sets the profile's theme colour (Chrome's "Customize Chrome" colour) before launch.
// Only that key changes: logins and the rest of Preferences are kept.
func tint(profileDir, role string) error {
	p := filepath.Join(profileDir, "Default", "Preferences")
	prefs := map[string]any{}
	if b, err := os.ReadFile(p); err == nil {
		if err := json.Unmarshal(b, &prefs); err != nil {
			return fmt.Errorf("Preferences: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	at := prefs
	for _, k := range []string{"browser", "theme"} {
		m, _ := at[k].(map[string]any)
		if m == nil {
			m = map[string]any{}
			at[k] = m
		}
		at = m
	}
	at["user_color"] = int32(roleColor(role)) // Chrome stores the SkColor as a signed int
	b, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

// Start launches Chrome and begins listening. sink is called from one goroutine, in order.
func Start(o Options, inScope func(host string) bool, sink func(Item)) (*Recorder, error) {
	bin := o.Chrome
	if bin == "" {
		var ok bool
		if bin, ok = launcher.LookPath(); !ok {
			return nil, errors.New("Chrome not found: pass --chrome <path to chrome.exe>")
		}
	}
	l := launcher.New().Bin(bin).Headless(o.Headless).Leakless(false).UserDataDir(o.ProfileDir).
		// Site isolation on (OOPIF like a real browser), no automation banner, a normal window.
		Delete("disable-features").Delete("disable-site-isolation-trials").Delete("enable-automation").
		Delete("no-startup-window").Delete("disable-popup-blocking")
	tintErr := error(nil)
	if o.Role != "" {
		l = l.Set("window-name", "jsmin: "+o.Role)
		tintErr = tint(o.ProfileDir, o.Role)
	}
	if o.Proxy != "" {
		// <-loopback> sends localhost through the proxy too; Burp re-signs TLS for this profile.
		l = l.Proxy(o.Proxy).Set("proxy-bypass-list", "<-loopback>").Set("ignore-certificate-errors")
	}
	u, err := l.Launch()
	if err != nil {
		return nil, err
	}
	b := rod.New().ControlURL(u)
	if err := b.Connect(); err != nil {
		l.Kill()
		return nil, err
	}
	r := &Recorder{l: l, b: b, inScope: inScope, items: make(chan Item, 256), done: make(chan struct{}),
		seen: map[proto.TargetTargetID]bool{}, types: map[proto.TargetSessionID]string{},
		sessURL: map[proto.TargetSessionID]string{}, resp: map[proto.NetworkRequestID]response{},
		reqIn: map[proto.NetworkRequestID]bool{}, extraBuf: map[proto.NetworkRequestID]proto.NetworkHeaders{},
		waiting: map[proto.NetworkRequestID]chan proto.NetworkHeaders{}}
	r.stats.Errors = []string{}
	if tintErr != nil {
		r.stats.Errors = append(r.stats.Errors, "window colour: "+tintErr.Error())
	}

	sinkDone := make(chan struct{})
	go func() {
		defer close(sinkDone)
		for it := range r.items {
			sink(it)
		}
	}()
	events := b.Event()
	go func() {
		for msg := range events {
			r.handle(msg)
		}
		r.wg.Wait()
		close(r.items)
		<-sinkDone
		close(r.done)
	}()
	if err := (proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}).Call(b); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// Done is closed once the person closed the browser and every item reached the sink.
func (r *Recorder) Done() <-chan struct{} { return r.done }

// Close ends the session from our side (Ctrl+C) and waits for the sink to drain.
func (r *Recorder) Close() Stats {
	r.b.Close()
	r.l.Kill()
	<-r.done
	r.mu.Lock()
	defer r.mu.Unlock()
	slices.Sort(r.stats.AuthSignals)
	return r.stats
}

func (r *Recorder) errorf(s string) {
	r.mu.Lock()
	if len(r.stats.Errors) < 50 {
		r.stats.Errors = append(r.stats.Errors, s)
	}
	r.mu.Unlock()
}

func (r *Recorder) handle(msg *rod.Message) {
	s := msg.SessionID
	switch msg.Method {
	case "Target.attachedToTarget":
		var e proto.TargetAttachedToTarget
		if !msg.Load(&e) {
			return
		}
		r.mu.Lock()
		dup := r.seen[e.TargetInfo.TargetID]
		r.seen[e.TargetInfo.TargetID] = true
		r.types[e.SessionID] = string(e.TargetInfo.Type)
		r.sessURL[e.SessionID] = e.TargetInfo.URL
		r.mu.Unlock()
		p := r.b.PageFromSession(e.SessionID)
		if dup { // reached twice (service worker): enabling the debugger again hangs it
			go proto.RuntimeRunIfWaitingForDebugger{}.Call(p)
			return
		}
		go func() { // order matters: anything else loses scripts that run first
			proto.DebuggerEnable{}.Call(p)
			proto.NetworkEnable{}.Call(p) // fails on some worker types: not fatal
			proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}.Call(p)
			proto.RuntimeRunIfWaitingForDebugger{}.Call(p)
		}()

	case "Debugger.scriptParsed":
		var e proto.DebuggerScriptParsed
		if !msg.Load(&e) {
			return
		}
		r.mu.Lock()
		typ, where := r.types[s], scriptURL(e.URL, r.sessURL[s])
		in := r.allowed(where)
		r.stats.ScriptsParsed++
		if in {
			r.stats.ScriptsInScope++
		}
		r.mu.Unlock()
		if !strings.HasPrefix(where, "http") { // the browser's own pages (chrome://, extensions)
			return
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			res, err := proto.DebuggerGetScriptSource{ScriptID: e.ScriptID}.Call(r.b.PageFromSession(s))
			if err != nil {
				r.errorf("getScriptSource " + where + ": " + err.Error())
				return
			}
			if in {
				r.mu.Lock()
				r.stats.ScriptsStored++
				r.mu.Unlock()
			}
			r.items <- Item{Kind: "js", URL: where, Body: []byte(res.ScriptSource), InScope: in, Target: typ}
		}()

	case "Network.requestWillBeSent":
		var e proto.NetworkRequestWillBeSent
		if !msg.Load(&e) || !strings.HasPrefix(e.Request.URL, "http") {
			return
		}
		r.mu.Lock()
		if e.Type == proto.NetworkResourceTypeDocument && r.types[s] != "" {
			r.sessURL[s] = e.Request.URL // where this session's eval/blob scripts belong
		}
		r.stats.Requests++
		in := r.allowed(e.Request.URL)
		typ := r.types[s]
		extra, wait := r.onRequest(e.RequestID, in)
		r.mu.Unlock()
		var body []byte
		for _, d := range e.Request.PostDataEntries {
			body = append(body, d.Bytes...)
		}
		if len(body) == 0 {
			body = []byte(e.Request.PostData)
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			if in && e.Request.HasPostData && len(body) == 0 { // too long to ride on the event
				if res, err := (proto.NetworkGetRequestPostData{RequestID: e.RequestID}).Call(r.b.PageFromSession(s)); err == nil {
					body = []byte(res.PostData)
				}
			}
			if wait != nil {
				select {
				case extra = <-wait:
				case <-time.After(extraWait):
				case <-r.done:
				}
				r.mu.Lock()
				if r.waiting[e.RequestID] == wait {
					delete(r.waiting, e.RequestID)
				}
				r.mu.Unlock()
			}
			h := mergeHeaders(e.Request.Headers, extra)
			if in {
				r.mu.Lock()
				r.addAuth(authSignals(h))
				r.mu.Unlock()
			}
			var hs [][2]string
			for k, v := range h {
				hs = append(hs, [2]string{k, v.Str()})
			}
			sort.Slice(hs, func(i, j int) bool { return hs[i][0] < hs[j][0] })
			// shortcut: a body over MaxBody is cut without marking the session partial; add a stat if uploads that big show up.
			r.items <- Item{Kind: "request", URL: e.Request.URL, Method: e.Request.Method,
				Body: ingest.RawRequest(e.Request.Method, e.Request.URL, hs, body[:min(len(body), ingest.MaxBody)]), InScope: in, Target: typ}
		}()

	case "Network.requestWillBeSentExtraInfo": // the headers as sent, Cookie included; any order vs the request
		var e proto.NetworkRequestWillBeSentExtraInfo
		if !msg.Load(&e) {
			return
		}
		r.mu.Lock()
		r.onExtra(e.RequestID, e.Headers)
		r.mu.Unlock()

	case "Network.responseReceived":
		var e proto.NetworkResponseReceived
		if !msg.Load(&e) {
			return
		}
		// Scripts come from the debugger; keep documents, static JSON and sourcemaps.
		if k := ingest.Classify(e.Response.URL, e.Response.MIMEType); k == "html" || k == "json" || k == "map" {
			r.mu.Lock()
			r.resp[e.RequestID] = response{e.Response.URL, e.Response.MIMEType, s}
			r.mu.Unlock()
		}

	case "Network.loadingFinished":
		var e proto.NetworkLoadingFinished
		if !msg.Load(&e) {
			return
		}
		r.mu.Lock()
		rs, ok := r.resp[e.RequestID]
		delete(r.resp, e.RequestID)
		in := ok && r.allowed(rs.url)
		typ := r.types[rs.session]
		r.mu.Unlock()
		if !ok {
			return
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			kind := ingest.Classify(rs.url, rs.mime)
			if !in { // out of scope: the request head is the metadata; never read the body
				return
			}
			body, err := proto.NetworkGetResponseBody{RequestID: e.RequestID}.Call(r.b.PageFromSession(rs.session))
			if err != nil {
				r.errorf("getResponseBody " + rs.url + ": " + err.Error())
				return
			}
			b := []byte(body.Body)
			if body.Base64Encoded {
				var err error
				if b, err = base64.StdEncoding.DecodeString(body.Body); err != nil {
					r.errorf("body " + rs.url + ": " + err.Error())
					return
				}
			}
			r.mu.Lock()
			r.stats.Documents++
			r.mu.Unlock()
			r.items <- Item{Kind: kind, URL: rs.url, Method: "GET", Body: b, InScope: true, Target: typ}
		}()
	}
}

// Cookie names that mean a login; anti-CSRF ("XSRF-TOKEN", "__RequestVerificationToken") and
// anonymous session cookies ("ASP.NET_SessionId") do not match.
var reAuthCookie = regexp.MustCompile(`(?i)^(token|jwt|sid)$|auth|jwt|identity|login|remember|(access|refresh|id|session)[-_.]?token`)

// authSignals names the login markers in request headers: Authorization, and cookies whose
// name says auth (".ASPXAUTH", "token", "refresh_token"), not anti-CSRF ones. Values are not kept.
func authSignals(h proto.NetworkHeaders) []string {
	var out []string
	for k, v := range h {
		switch strings.ToLower(k) {
		case "authorization":
			out = append(out, "header Authorization")
		case "cookie":
			for _, c := range strings.Split(v.Str(), ";") {
				name, _, _ := strings.Cut(strings.TrimSpace(c), "=")
				if reAuthCookie.MatchString(name) {
					out = append(out, "cookie "+name)
				}
			}
		}
	}
	return out
}

// The request event lacks the headers the network stack adds — Cookie above all, sometimes
// Authorization; requestWillBeSentExtraInfo carries them, before or after the request (§10:
// raw, Cookie and Authorization included). An in-scope request waits for it up to extraWait.
// shortcut: on a redirect, an ExtraInfo that comes before its hop's request is dropped (that
// hop is stored without Cookie); key by hop if that shows up. r.mu held in both.
const extraWait = 2 * time.Second

func (r *Recorder) onRequest(id proto.NetworkRequestID, in bool) (proto.NetworkHeaders, chan proto.NetworkHeaders) {
	r.reqIn[id] = in
	h, early := r.extraBuf[id]
	delete(r.extraBuf, id)
	if !in || early {
		return h, nil
	}
	ch := make(chan proto.NetworkHeaders, 1)
	r.waiting[id] = ch
	return nil, ch
}

func (r *Recorder) onExtra(id proto.NetworkRequestID, h proto.NetworkHeaders) {
	if ch, ok := r.waiting[id]; ok {
		ch <- h
		delete(r.waiting, id)
	} else if _, known := r.reqIn[id]; !known {
		r.extraBuf[id] = h
	}
}

// mergeHeaders: the request's headers plus those only the wire saw; HTTP/2 pseudo-headers
// (":authority") are already in the request line.
func mergeHeaders(req, wire proto.NetworkHeaders) proto.NetworkHeaders {
	out, have := proto.NetworkHeaders{}, map[string]bool{}
	for k, v := range req {
		out[k], have[strings.ToLower(k)] = v, true
	}
	for k, v := range wire {
		if !strings.HasPrefix(k, ":") && !have[strings.ToLower(k)] {
			out[k], have[strings.ToLower(k)] = v, true
		}
	}
	return out
}

// addAuth records signal names once each; r.mu held.
func (r *Recorder) addAuth(sig []string) {
	for _, s := range sig {
		if !slices.Contains(r.stats.AuthSignals, s) {
			r.stats.AuthSignals = append(r.stats.AuthSignals, s)
		}
	}
}

// scriptURL: where a script came from. eval/Function have no URL and blob: workers carry
// their creator's origin; both are attributed to the session's document.
func scriptURL(script, session string) string {
	if strings.HasPrefix(script, "blob:") {
		return strings.TrimPrefix(script, "blob:")
	}
	if strings.HasPrefix(script, "http") {
		return script
	}
	return session
}

func (r *Recorder) allowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && r.inScope(u.Host)
}
