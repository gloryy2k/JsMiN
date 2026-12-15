// Package fetch downloads lazy chunks and sourcemaps the stored code already names
// (CLAUDE.md §6, P6). Opt-in, GET only, through scope.Client: it never invents a path or a
// parameter beyond what the code itself spells out.
package fetch

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"jsmin/internal/scope"
)

// Source is a stored in-scope body and a URL it was loaded from.
type Source struct {
	URL   string
	Body  []byte
	First int64 // import that first brought this body
}

type Candidate struct {
	URL    string `json:"url"`
	From   string `json:"from"`
	Reason string `json:"reason"` // sourcemap | literal | webpack | html
}

var (
	reMapURL  = regexp.MustCompile(`[#@]\s*sourceMappingURL=([^\s'"*]+)`)
	reLiteral = regexp.MustCompile("[\"'`]((?:https?://[^\"'`\\s]+?|(?:\\.{1,2}/|/)?[A-Za-z0-9_@~][A-Za-z0-9_\\-./@~]*?)\\.(?:m?js|map)|[A-Za-z0-9_\\-./]*manifest[A-Za-z0-9_\\-.]*\\.json)[\"'`]")
	// webpack: "static/js/"+e+"."+{742:"7db4"}[e]+".chunk.js"  and  "static/js/"+e+".7db48f2d.chunk.js";
	// Next.js names some chunks: "static/chunks/"+(({272:"polyfills"})[e]||e)+"."+({…})[e]+".js".
	reWpMap  = regexp.MustCompile(`"([\w/.\-]*)"\s*\+\s*\(?\s*(?:\(?\{([^{}]*)\}\)?\[\w+\]\s*\|\|\s*\w+\s*\)|\w+)\s*\+\s*"\."\s*\+\s*\(?\{([^{}]+)\}\)?\[\w+\]\s*\+\s*"(\.[\w.]*js)"`)
	reWpOne  = regexp.MustCompile(`"([\w/.\-]*)"\s*\+\s*(\w+)\s*\+\s*"(\.[0-9a-f]{6,}[\w.]*\.js)"`)
	reWpPair = regexp.MustCompile(`(\w+)\s*:\s*"([0-9a-zA-Z_\-]+)"`)
	reWpIDs  = regexp.MustCompile(`\b\w\.e\((\d+)\)`)
	// HTML: <script src="main.js">, <link rel="modulepreload" href="chunk-x.js">; page-relative.
	reTagSrc = regexp.MustCompile(`(?i)<(?:script\b[^>]*?\bsrc|link\b[^>]*?\bhref)\s*=\s*["']([^"'<>\s]+)["']`)
)

// Candidates lists the URLs named by stored code that are allowed by scope and not known
// since the naming body arrived (known: URL → last import that saw it). blocked counts names that pointed elsewhere (other hosts, non-static paths).
func Candidates(srcs []Source, known map[string]int64, sc []string) (out []Candidate, blocked int) {
	seen := map[string]bool{}
	var first int64
	add := func(base *url.URL, ref, from, reason string) {
		u := resolve(base, ref)
		if u == nil {
			return
		}
		s := u.String()
		if last, ok := known[s]; (ok && last >= first) || seen[s] {
			return
		}
		seen[s] = true
		if scope.Allowed(sc, http.MethodGet, u) != nil {
			blocked++
			return
		}
		out = append(out, Candidate{URL: s, From: from, Reason: reason})
	}
	for _, src := range srcs {
		first = src.First
		base, err := url.Parse(src.URL)
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") {
			continue
		}
		b := src.Body
		for _, m := range reTagSrc.FindAllSubmatch(b, -1) {
			if ref := string(m[1]); !strings.HasPrefix(ref, "//") && !strings.HasPrefix(ref, "data:") {
				if !strings.Contains(ref, "://") && !strings.HasPrefix(ref, "/") {
					ref = "./" + ref
				}
				add(base, ref, src.URL, "html")
			}
		}
		for _, m := range reMapURL.FindAllSubmatch(b, -1) {
			if !bytes.HasPrefix(m[1], []byte("data:")) {
				add(base, "./"+strings.TrimPrefix(string(m[1]), "./"), src.URL, "sourcemap")
			}
		}
		for _, m := range reLiteral.FindAllSubmatch(b, -1) {
			if bytes.Contains(m[1], []byte("/")) { // a bare "ethers.js" is a name, not a path
				add(base, string(m[1]), src.URL, "literal")
			}
		}
		// Prefix "static/…" is public-path relative: resolve maps it to / or, under Next.js, /_next/.
		for _, m := range reWpMap.FindAllSubmatch(b, -1) {
			names := map[string]string{}
			for _, p := range reWpPair.FindAllSubmatch(m[2], -1) {
				names[string(p[1])] = string(p[2])
			}
			for _, p := range reWpPair.FindAllSubmatch(m[3], -1) {
				name := string(p[1])
				if n, ok := names[name]; ok {
					name = n
				}
				add(base, string(m[1])+name+"."+string(p[2])+string(m[4]), src.URL, "webpack")
			}
		}
		if ms := reWpOne.FindAllSubmatch(b, -1); len(ms) > 0 {
			for _, id := range reWpIDs.FindAllSubmatch(b, -1) {
				for _, m := range ms {
					add(base, string(m[1])+string(id[1])+string(m[3]), src.URL, "webpack")
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL < out[j].URL })
	return out, blocked
}

// resolve: "./x.js" and "../x.js" are module-relative; "/x.js" is site-rooted; a bare
// "assets/x.js" is relative to the site root (bundlers' default public path), and under
// Next.js to /_next/.
func resolve(base *url.URL, ref string) *url.URL {
	var r *url.URL
	var err error
	switch {
	case strings.HasPrefix(ref, "http://"), strings.HasPrefix(ref, "https://"), strings.HasPrefix(ref, "/"),
		strings.HasPrefix(ref, "./"), strings.HasPrefix(ref, "../"):
		r, err = url.Parse(ref)
	case strings.Contains(base.Path, "/_next/") && strings.HasPrefix(ref, "static/"):
		r, err = url.Parse("/_next/" + ref)
	default:
		r, err = url.Parse("/" + ref)
	}
	if err != nil {
		return nil
	}
	u := base.ResolveReference(r)
	u.Fragment = ""
	return u
}

// Result of downloading one candidate.
type Result struct {
	Candidate
	Status int    `json:"status"`
	Kind   string `json:"kind,omitempty"`
	Body   []byte `json:"-"`
	Skip   string `json:"skip,omitempty"` // why it was not stored
}

const maxBody = 50 << 20

// Get downloads candidates one at a time with a pause between requests, handing each result
// to each; each returning false stops before the next request.
func Get(c *http.Client, cands []Candidate, delay time.Duration, classify func(url, ct string) string, each func(Result) bool) {
	for i, cd := range cands {
		if i > 0 {
			time.Sleep(delay)
		}
		r := Result{Candidate: cd}
		resp, err := c.Get(cd.URL)
		if err != nil {
			r.Skip = err.Error()
			if !each(r) {
				return
			}
			continue
		}
		r.Status = resp.StatusCode
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		switch {
		case err != nil:
			r.Skip = err.Error()
		case resp.StatusCode != http.StatusOK:
			r.Skip = fmt.Sprintf("HTTP %d", resp.StatusCode)
		case len(body) > maxBody:
			r.Skip = "too large"
		case looksHTML(body):
			r.Skip = "HTML instead of a script (SPA fallback)"
		default:
			r.Kind, r.Body = classify(cd.URL, resp.Header.Get("Content-Type")), body
			if r.Kind == "" {
				r.Skip, r.Body = "not a client file", nil
			}
		}
		if !each(r) {
			return
		}
	}
}

func looksHTML(b []byte) bool {
	h := bytes.ToLower(bytes.TrimSpace(b[:min(len(b), 64)]))
	return bytes.HasPrefix(h, []byte("<!doctype")) || bytes.HasPrefix(h, []byte("<html"))
}
