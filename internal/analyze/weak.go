package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/BishopFox/jsluice"

	"jsmin/internal/model"
	"jsmin/internal/norm"
)

// Weak candidates (CLAUDE.md §10, "thừa còn hơn thiếu"): what the strong rules leave out because
// they are not sure. Each is a finding whose only source is "weak", with its reason in
// observations; the store hides an entity that has nothing but weak findings from default views.
// A weak candidate for a key a strong rule already found in the same asset is dropped: a copy.

const weakSource = "weak"

func weakFinding(kind model.Kind, id, reason string, evs []model.Evidence, attrs map[string]any) model.Finding {
	if attrs == nil {
		attrs = map[string]any{}
	}
	return model.Finding{Kind: kind, Identity: id, Attrs: attrs, Observations: map[string]any{"weak": []string{reason}},
		Evidence: evs, Sources: []string{weakSource}, Confidence: 0.15, Interest: 0.05}
}

var (
	// "api/users", "./redirect?to=x": a relative path of word segments, at least one with 3+ letters.
	reRelPath  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.~{}-]*(/[A-Za-z0-9_.~{}-]+)+/?$`)
	reWordSeg  = regexp.MustCompile(`(^|/)[A-Za-z_][A-Za-z0-9_-]{2,}`)
	reDateFmt  = regexp.MustCompile(`^[dDmMyYhHsS]+(/[dDmMyYhHsS]+)+$`)
	reWord     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{2,}$`)
	reSemver   = regexp.MustCompile(`^v?\d+\.\d+\.\d+`)
	reUpper    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{2,}$|^[A-Z][A-Za-z]*$`)
	reHostSeg  = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,6}$`)
	notTLD     = map[string]bool{"html": true, "json": true, "ts": true, "tsx": true, "jsx": true, "vue": true, "php": true, "md": true, "txt": true, "xml": true}
	mimeTop    = map[string]bool{"text": true, "application": true, "image": true, "audio": true, "video": true, "multipart": true, "font": true, "model": true, "message": true}
	reHTMLAttr = regexp.MustCompile(`(?i)\s(href|src|action|formaction|data-[a-z0-9-]*(url|href|src|endpoint|action|api)[a-z0-9-]*)\s*=\s*["']([^"'<>\s]{2,})["']`)
)

// weakPath turns a string into a weak endpoint candidate, or "" with ok=false.
func weakPath(s string) (origin, p string, kinds []string, ok bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), `\/`, "/")
	if s == "" || strings.ContainsAny(s, " \t\r\n\\<>\"'`|^") || len(s) > 400 {
		return "", "", nil, false
	}
	l := strings.ToLower(s)
	switch {
	case strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(s, "/"):
		if strings.HasPrefix(s, "//") {
			return "", "", nil, false // protocol-relative or a comment
		}
	default:
		bare, query, _ := strings.Cut(s, "?")
		bare, _, _ = strings.Cut(bare, "#")
		dotted := strings.HasPrefix(bare, "./") || strings.HasPrefix(bare, "../")
		for strings.HasPrefix(bare, "./") || strings.HasPrefix(bare, "../") {
			bare = bare[strings.Index(bare, "/")+1:]
		}
		segs := strings.Split(strings.TrimSuffix(bare, "/"), "/")
		// One segment is a word, not a path, unless written as one: "./redirect?to=".
		single := len(segs) == 1 && (dotted || strings.Contains(query, "=")) && reWord.MatchString(segs[0])
		if !single && (!reRelPath.MatchString(bare) || !reWordSeg.MatchString(bare) || reDateFmt.MatchString(bare) ||
			(len(segs) == 2 && mimeTop[strings.ToLower(segs[0])])) {
			return "", "", nil, false
		}
		last := segs[len(segs)-1]
		if reSemver.MatchString(last) || reUpper.MatchString(last) { // "abi/5.8.0", "persist/FLUSH", "Edge/"
			return "", "", nil, false
		}
		if h := segs[0]; len(segs) > 1 && reHostSeg.MatchString(h) && !notTLD[h[strings.LastIndex(h, ".")+1:]] {
			s = "https://" + strings.TrimLeft(s, "./") // "rpc.example.com/v2": a host without scheme
		} else {
			s = "/" + strings.TrimLeft(s, "./") // relative to where the app is served, like constConcat does
		}
	}
	origin, p, kinds, ok = norm.Endpoint(s)
	if !ok || staticExt[strings.ToLower(path.Ext(p))] || p == "/" || !reLiteralSeg.MatchString(p) {
		return "", "", nil, false
	}
	return origin, p, kinds, true
}

// weakStrings: every string or template in the code that looks like a path or URL.
func weakStrings(a *jsluice.Analyzer, hash string, body []byte) []model.Finding {
	var out []model.Finding
	seen := map[string]bool{}
	a.Query("[(string) (template_string)] @s", func(n *jsluice.Node) {
		if moduleSpecifier(n) {
			return
		}
		raw := n.RawString()
		if n.Type() == "template_string" {
			raw = templateText(n.Content())
		}
		origin, p, kinds, ok := weakPath(strings.ReplaceAll(raw, jsluice.ExpressionPlaceholder, "{}"))
		if !ok || seen[origin+p] {
			return
		}
		seen[origin+p] = true
		evs := locate(hash, body, n.Content(), "weak:string")
		if len(evs) == 0 {
			return
		}
		f := weakFinding(model.Endpoint, origin+p, "a string that looks like a path, not seen in a request call", evs,
			map[string]any{"methods": []string{}, "params": []string{}, "content_types": []string{}})
		f.Observations["segment_kinds"] = kinds
		out = append(out, f)
		if h := hostFinding(origin, evs, f.Confidence); h != nil {
			h.Sources, h.Observations, h.Interest = []string{weakSource}, map[string]any{"weak": []string{"host of a weak path"}}, 0.05
			out = append(out, *h)
		}
	})
	return out
}

// moduleSpecifier: import "./x/y", require("./x"), import("./x"), export … from "./x".
func moduleSpecifier(n *jsluice.Node) bool {
	p := n.Parent()
	if !p.IsValid() {
		return false
	}
	switch p.Type() {
	case "import_statement", "export_statement":
		return true
	case "arguments":
		if c := p.Parent(); c.IsValid() && c.Type() == "call_expression" {
			fn := c.ChildByFieldName("function")
			return fn.IsValid() && (fn.Type() == "import" || fn.Content() == "require" || fn.Content() == "import")
		}
	}
	return false
}

// htmlAttrs: href/src/action and data-*url attributes of a page. Form actions are endpoints the
// page posts to; jsmin otherwise reads only the page's inline scripts.
func htmlAttrs(hash string, body []byte) []model.Finding {
	var out []model.Finding
	seen := map[string]bool{}
	for _, m := range reHTMLAttr.FindAllSubmatchIndex(body, -1) {
		v := string(body[m[6]:m[7]])
		origin, p, kinds, ok := weakPath(v)
		if !ok || seen[origin+p] {
			continue
		}
		seen[origin+p] = true
		reason := "a link in the page (" + strings.ToLower(string(body[m[2]:m[3]])) + ")"
		f := weakFinding(model.Endpoint, origin+p, reason, []model.Evidence{model.NewEvidence(hash, body, m[6], m[7]-m[6], "weak:html")},
			map[string]any{"methods": []string{}, "params": []string{}, "content_types": []string{}})
		f.Observations["segment_kinds"] = kinds
		out = append(out, f)
	}
	return out
}

// Secrets the strong rules may not know: well-known prefixes, and a long literal assigned to a
// name that says secret. Group 1 (or the whole match) is the value.
var weakSecretRes = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"stripe_key", regexp.MustCompile(`\b((?:sk|rk|pk)_(?:live|test)_[0-9A-Za-z]{10,})`)},
	{"slack_webhook", regexp.MustCompile(`(https://hooks\.slack\.com/services/[A-Za-z0-9/_-]{20,})`)},
	{"sentry_dsn", regexp.MustCompile(`(https://[0-9a-f]{32}@[A-Za-z0-9.-]*sentry\.io/[0-9]+)`)},
	{"jwt", regexp.MustCompile(`\b(eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`)},
	{"private_key", regexp.MustCompile(`(-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----)`)},
	{"named_secret", regexp.MustCompile(`(?i)(?:secret|private_?key|client_?secret|api_?key|apikey|access_?token|auth_?token|passw(?:or)?d)["']?\s*[:=]\s*["']([^"'\s]{8,200})["']`)},
}

func weakSecrets(hash string, body []byte) []model.Finding {
	var out []model.Finding
	seen := map[string]bool{}
	for _, w := range weakSecretRes {
		for _, m := range w.re.FindAllSubmatchIndex(body, 50) {
			v := string(body[m[2]:m[3]])
			if seen[v] || strings.Contains(v, jsluice.ExpressionPlaceholder) || (w.kind == "named_secret" && !keyLike(v)) {
				continue
			}
			seen[v] = true
			sum := sha256.Sum256([]byte(v))
			out = append(out, weakFinding(model.Secret, w.kind+":"+hex.EncodeToString(sum[:])[:12], "matches the "+strings.ReplaceAll(w.kind, "_", " ")+" pattern",
				[]model.Evidence{model.NewEvidence(hash, body, m[2], m[3]-m[2], "weak:secret")},
				map[string]any{"prefix": v[:min(6, len(v))], "is_public_by_design": false}))
		}
	}
	return out
}

// keyLike: a value, not a label ("Password"): letters and digits, or long.
func keyLike(v string) bool {
	return len(v) >= 20 || (strings.ContainsAny(v, "0123456789") && strings.IndexFunc(v, unicode.IsLetter) >= 0)
}

// withWeak adds weak candidates whose key no strong finding of this asset has.
func withWeak(strong, weak []model.Finding) []model.Finding {
	have := map[string]bool{}
	for _, f := range strong {
		have[f.Key()] = true
		if f.Kind == model.Secret {
			have["value:"+f.Identity[strings.Index(f.Identity, ":")+1:]] = true
		}
	}
	for _, f := range weak {
		if have[f.Key()] || (f.Kind == model.Secret && have["value:"+f.Identity[strings.Index(f.Identity, ":")+1:]]) {
			continue // a strong rule has it
		}
		have[f.Key()] = true
		strong = append(strong, f)
	}
	return strong
}
