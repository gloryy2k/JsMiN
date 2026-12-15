// Package analyze turns one asset's bytes into findings (CLAUDE.md §6). It is a pure
// function of the bytes: no network, no project state, so results cache per asset hash.
package analyze

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/BishopFox/jsluice"

	"jsmin/internal/model"
	"jsmin/internal/norm"
)

// Derived is a new asset carved out of another (an inline script, a sourcemap source).
type Derived struct {
	Kind, Transform string
	Body            []byte
}

const maxEvidencePerMatch = 3

// Asset analyzes one asset of the given kind (js | json | html | map | request | java | xml | maskscan | apkmeta).
func Asset(kind, hash string, body []byte) ([]model.Finding, []Derived) {
	var fs []model.Finding
	var ds []Derived
	switch kind {
	case "js", "json":
		fs = js(hash, body)
	case "html":
		ds = inlineScripts(body)
		fs = append(htmlAttrs(hash, body), patternSecrets(hash, body, "pattern", "pattern:secret", map[string]bool{})...)
	case "map":
		fs, ds = mapLibs(hash, body), sourcemap(body)
	case "request":
		fs = observed(hash, body)
	case "java", "xml":
		fs = javaLike(hash, body)
	case "maskscan":
		fs = maskHosts(hash, body)
	case "apkmeta":
		fs = apkLibs(hash, body)
	}
	return dedupe(fs), ds
}

func dedupe(fs []model.Finding) []model.Finding {
	byKey := map[string]int{}
	var out []model.Finding
	for _, f := range fs {
		if i, ok := byKey[f.Key()]; ok {
			out[i] = model.Merge(out[i], f)
			continue
		}
		byKey[f.Key()] = len(out)
		out = append(out, f)
	}
	return out
}

var reScript = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

func inlineScripts(html []byte) []Derived {
	var out []Derived
	for _, m := range reScript.FindAllSubmatch(html, -1) {
		if bytes.Contains(bytes.ToLower(m[1]), []byte("src=")) || len(bytes.TrimSpace(m[2])) == 0 {
			continue
		}
		out = append(out, Derived{Kind: "js", Transform: "inline", Body: m[2]})
	}
	return out
}

func sourcemap(data []byte) []Derived {
	var m struct {
		Sources        []string  `json:"sources"`
		SourcesContent []*string `json:"sourcesContent"`
	}
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	var out []Derived
	for i, c := range m.SourcesContent {
		// Library code is noise for attack surface.
		if c == nil || *c == "" || (i < len(m.Sources) && strings.Contains(m.Sources[i], "node_modules/")) {
			continue
		}
		out = append(out, Derived{Kind: "js", Transform: "sourcemap", Body: []byte(*c)})
	}
	return out
}

var staticExt = map[string]bool{".js": true, ".mjs": true, ".css": true, ".map": true, ".png": true, ".jpg": true,
	".jpeg": true, ".gif": true, ".svg": true, ".ico": true, ".webp": true, ".avif": true, ".woff": true,
	".woff2": true, ".ttf": true, ".eot": true, ".otf": true, ".mp4": true, ".webm": true, ".mp3": true}

// wrapperMatchers catch what modern SPAs do and jsluice's defaults miss: URLs written as
// template literals, passed to the app's own API wrapper (req(`/api/x/${id}`, {method:"DELETE"})).
// jsluice only walks call/assignment/string nodes, so match on the call: f(`/api/${x}`, {method}).
var wrapperMatchers = []jsluice.URLMatcher{
	{Type: "call_expression", Fn: func(call *jsluice.Node) *jsluice.URL {
		args := call.ChildByFieldName("arguments")
		if !args.IsValid() || args.NamedChildCount() == 0 {
			return nil
		}
		if fn := call.ChildByFieldName("function"); fn.IsValid() && fn.Type() == "member_expression" {
			if p := fn.ChildByFieldName("property"); p.IsValid() && stringMethods[p.Content()] {
				return nil // s.replace(`/v3/`,`/ws/v3/`): string surgery, not a request
			}
		}
		first := args.NamedChild(0)
		var u, typ string
		switch first.Type() {
		case "template_string":
			u, typ = templateText(first.Content()), "templateString"
		case "string":
			u, typ = first.RawString(), "wrapperCall"
		default:
			return nil
		}
		method := ""
		if opts := first.NextNamedSibling(); opts.IsValid() && opts.Type() == "object" {
			method = strings.ToUpper(opts.AsObject().GetStringI("method", ""))
		}
		// A plain string without a method is already covered by jsluice's defaults.
		if !looksLikePath(u) || (typ == "wrapperCall" && method == "") {
			return nil
		}
		return &jsluice.URL{URL: u, Method: method, Type: typ, Source: call.Content()}
	}},
}

var stringMethods = map[string]bool{"replace": true, "replaceAll": true, "split": true, "startsWith": true,
	"endsWith": true, "includes": true, "indexOf": true, "match": true, "concat": true}

func looksLikePath(u string) bool {
	l := strings.ToLower(u)
	return strings.HasPrefix(u, "/") || strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") ||
		(strings.HasPrefix(u, "EXPR/") && len(u) > len("EXPR/"))
}

// templateText turns `a/${x}/b` into a/EXPR/b, skipping nested braces and templates.
func templateText(content string) string {
	s := strings.TrimSuffix(strings.TrimPrefix(content, "`"), "`")
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch {
		case depth == 0 && s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			b.WriteString("EXPR")
			depth, i = 1, i+1
		case depth > 0 && s[i] == '{':
			depth++
		case depth > 0 && s[i] == '}':
			depth--
		case depth == 0:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func js(hash string, body []byte) []model.Finding {
	a := jsluice.NewAnalyzer(body)
	for _, m := range wrapperMatchers {
		a.AddURLMatcher(m)
	}
	var fs []model.Finding
	folded := constConcat(a)
	dataKeys := jqueryData(a)
	for _, u := range append(a.GetURLs(), folded...) {
		if u.Type != "constConcat" && strings.HasPrefix(u.URL, jsluice.ExpressionPlaceholder) && foldedSource(folded, u) {
			continue // `${this.host}/${t}/reviews`: constConcat resolved the base, jsluice's copy is a stub
		}
		literal := u.Type == "stringLiteral"
		raw := strings.TrimSpace(u.URL)
		if strings.ContainsAny(raw, " \t\r\n\\") { // prose or escaped text, not a URL
			continue
		}
		// A bare literal is only an endpoint when it looks like one; call sites may be relative.
		if literal && !strings.HasPrefix(raw, "/") && !strings.HasPrefix(strings.ToLower(raw), "http") {
			continue
		}
		origin, p, kinds, ok := norm.Endpoint(raw)
		if !ok || staticExt[strings.ToLower(path.Ext(p))] || (p == "/" && (literal || origin == "?")) {
			continue
		}
		needle := u.Source
		if needle == "" || !bytes.Contains(body, []byte(needle)) {
			needle = u.URL
		}
		evs := locate(hash, body, needle, "jsluice:"+u.Type)
		if len(evs) == 0 {
			continue
		}
		method := strings.ToUpper(u.Method)
		if method == "" {
			method = methodFromType(u.Type)
		}
		id := origin + p
		conf := 0.7
		if literal {
			conf = 0.4
		}
		if keys := dataKeys[u.Source]; len(keys) > 0 && len(u.QueryParams)+len(u.BodyParams) == 0 {
			if method == "GET" {
				u.QueryParams = keys
			} else {
				u.BodyParams = keys
			}
		}
		params := model.Union(u.QueryParams, u.BodyParams)
		f := model.Finding{
			Kind: model.Endpoint, Identity: id,
			Attrs:        map[string]any{"methods": set(method), "params": params, "content_types": set(u.ContentType)},
			Observations: map[string]any{"raw_samples": []string{raw}, "segment_kinds": kinds, "match_types": []string{u.Type}},
			Evidence:     evs, Sources: []string{"jsluice"}, Confidence: conf, Interest: interest(p, set(method)),
		}
		fs = append(fs, f)
		fs = append(fs, paramFindings(id, u.QueryParams, "query", evs, conf)...)
		fs = append(fs, paramFindings(id, u.BodyParams, "body", evs, conf)...)
		if h := hostFinding(origin, evs, conf); h != nil {
			fs = append(fs, *h)
		}
		fs = append(fs, urlSecrets(hash, body, raw)...)
	}
	have := map[string]bool{} // secret values found, so the pattern table does not add them again
	for _, s := range a.GetSecrets() {
		val := secretValue(s.Data)
		if len(val) < 8 {
			continue
		}
		evs := locate(hash, body, val, "jsluice:secret")
		if len(evs) == 0 {
			continue
		}
		kind := strings.ToLower(s.Kind)
		// Google API keys (Maps, Firebase) ship to every browser by design; misconfiguration is the issue.
		public := strings.Contains(kind, "gcp") || strings.Contains(kind, "google") || strings.Contains(kind, "firebase")
		conf, intr := 0.8, 0.8
		if public {
			conf, intr = 0.5, 0.2
		}
		have[val] = true
		sum := sha256.Sum256([]byte(val))
		fs = append(fs, model.Finding{
			Kind: model.Secret, Identity: kind + ":" + hex.EncodeToString(sum[:])[:12],
			Attrs:        map[string]any{"prefix": val[:min(6, len(val))], "is_public_by_design": public},
			Observations: map[string]any{"severity": string(s.Severity)},
			Evidence:     evs, Sources: []string{"jsluice"}, Confidence: conf, Interest: intr,
		})
	}
	fs = append(fs, patternSecrets(hash, body, "pattern", "pattern:secret", have)...)
	fs = append(fs, graphqlOps(hash, body, "graphql", 0.6)...)
	fs = append(append(fs, routes(a, hash, body)...), libs(hash, body)...)
	return withWeak(fs, append(weakStrings(a, hash, body), weakSecrets(hash, body)...))
}

var reCredParam = regexp.MustCompile(`(?i)token|secret|api[-_]?key|access[-_]?key|passw|pwd|auth|signature`)

// urlSecrets: a literal credential in a URL query (`?apikey=AKIA…`) that jsluice does not
// know as a secret. As a secret it gets an identity and is masked wherever it is shown.
func urlSecrets(hash string, body []byte, raw string) []model.Finding {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var fs []model.Finding
	for k, vs := range u.Query() {
		for _, v := range vs {
			if !reCredParam.MatchString(k) || len(v) < 8 || strings.Contains(v, jsluice.ExpressionPlaceholder) {
				continue
			}
			evs := locate(hash, body, v, "query")
			if len(evs) == 0 {
				continue
			}
			sum := sha256.Sum256([]byte(v))
			fs = append(fs, model.Finding{
				Kind: model.Secret, Identity: "url_credential:" + hex.EncodeToString(sum[:])[:12],
				Attrs:        map[string]any{"prefix": v[:6], "is_public_by_design": false},
				Observations: map[string]any{"param": k},
				Evidence:     evs, Sources: []string{"jsluice"}, Confidence: 0.6, Interest: 0.8,
			})
		}
	}
	return fs
}

// foldedSource: constConcat folded this same source to another endpoint, so jsluice's copy
// (base collapsed to EXPR) is a stub. Same endpoint → keep it: it may carry query params.
func foldedSource(folded []*jsluice.URL, u *jsluice.URL) bool {
	o, p, _, _ := norm.Endpoint(strings.TrimSpace(u.URL))
	stub := false
	for _, f := range folded {
		if u.Source == "" || f.Source == "" || !strings.Contains(u.Source, f.Source) {
			continue
		}
		if fo, fp, _, _ := norm.Endpoint(f.URL); fo+fp == o+p {
			return false
		}
		stub = true
	}
	return stub
}

// jqueryData: the keys of `data` in a jQuery call when it is not an object literal (jsluice
// reads only those): `data: tmp` or `data: JSON.stringify(tmp)` with `var tmp = {…}` declared
// earlier in the same function, or `JSON.stringify({…})`. Keyed by the call's source, which is
// the Source jsluice gives the URL. Top-level keys only, like jsluice.
func jqueryData(a *jsluice.Analyzer) map[string][]string {
	out := map[string][]string{}
	a.Query("(call_expression) @c", func(n *jsluice.Node) {
		fn, args := n.ChildByFieldName("function"), n.ChildByFieldName("arguments")
		if !fn.IsValid() || !args.IsValid() || !jqueryCalls[fn.Content()] {
			return
		}
		var data *jsluice.Node
		for i := 0; i < args.NamedChildCount() && data == nil; i++ {
			if arg := args.NamedChild(i); arg.Type() == "object" {
				if d := arg.AsObject().GetNode("data"); d.IsValid() {
					data = d
				}
			}
		}
		if data == nil && !strings.HasSuffix(fn.Content(), ".ajax") && args.NamedChildCount() > 1 {
			data = args.NamedChild(1) // $.post(url, data)
		}
		if data == nil {
			return
		}
		if data.Type() == "call_expression" && data.ChildByFieldName("function").Content() == "JSON.stringify" {
			if as := data.ChildByFieldName("arguments"); as.IsValid() && as.NamedChildCount() > 0 {
				data = as.NamedChild(0)
			}
		}
		if data.Type() == "identifier" {
			if v := closureValue(data); v != nil {
				data = v
			}
		}
		if data.Type() == "object" {
			if keys := data.AsObject().GetKeys(); len(keys) > 0 {
				out[n.Content()] = keys
			}
		}
	})
	return out
}

var jqueryCalls = map[string]bool{"$.get": true, "$.post": true, "$.ajax": true, "jQuery.get": true, "jQuery.post": true, "jQuery.ajax": true}

// observed reads a recorded request ("METHOD URL HTTP/1.1", headers, body): the app really called it.
func observed(hash string, req []byte) []model.Finding {
	head, body, _ := bytes.Cut(req, []byte("\r\n\r\n"))
	line, _, _ := bytes.Cut(head, []byte("\r\n"))
	f := strings.Fields(string(line))
	if len(f) < 2 {
		return nil
	}
	origin, p, kinds, ok := norm.Endpoint(f[1])
	if !ok || staticExt[strings.ToLower(path.Ext(p))] {
		return nil
	}
	var params []string
	if u, err := url.Parse(f[1]); err == nil {
		for k := range u.Query() {
			params = append(params, k)
		}
	}
	params = model.Union(params, nil)
	ct := ""
	for _, h := range strings.Split(string(head), "\r\n")[1:] {
		if k, v, ok := strings.Cut(h, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "content-type") {
			ct, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(v)), ";")
			ct = strings.TrimSpace(ct)
		}
	}
	evs := []model.Evidence{model.NewEvidence(hash, req, 0, len(line), "observed")}
	id := origin + p
	names, nameEvs := bodyFields(hash, req, len(head)+4, body, ct)
	fs := []model.Finding{{
		Kind: model.Endpoint, Identity: id,
		Attrs:        map[string]any{"methods": set(strings.ToUpper(f[0])), "params": model.Union(params, names), "content_types": set(ct)},
		Observations: map[string]any{"raw_samples": []string{f[1]}, "segment_kinds": kinds},
		Evidence:     evs, Sources: []string{"observed"}, Confidence: 0.9, Interest: interest(p, set(strings.ToUpper(f[0]))),
	}}
	fs = append(fs, paramFindings(id, params, "query", evs, 0.9)...)
	for _, n := range names {
		fs = append(fs, paramFindings(id, []string{n}, "body", nameEvs[n], 0.9)...)
	}
	if h := hostFinding(origin, evs, 0.9); h != nil {
		fs = append(fs, *h)
	}
	return append(fs, graphqlOps(hash, req, "observed", 0.9)...) // the operation the app really sent
}

// bodyFields: the field names of a JSON, form or multipart body, each with evidence on the name
// in the stored request (at is the body's offset in req). Values are not read. Naming (§10):
// nested JSON keys "a.b", arrays of objects "a[].b", at most maxFieldDepth deep; form names are
// the decoded originals ("a[b]") so they can be sent back as they are.
func bodyFields(hash string, req []byte, at int, body []byte, ct string) ([]string, map[string][]model.Evidence) {
	type span struct{ off, n int }
	found := map[string]span{}
	add := func(name string, off, n int) {
		if _, ok := found[name]; name != "" && !ok {
			found[name] = span{off, n}
		}
	}
	trimmed := bytes.TrimSpace(body)
	switch {
	case len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '['):
		if !jsonKeys(body, add) {
			return nil, nil
		}
	case ct == "application/x-www-form-urlencoded":
		off := 0
		for _, part := range bytes.Split(body, []byte("&")) {
			raw, _, _ := bytes.Cut(part, []byte("="))
			if name, err := url.QueryUnescape(string(raw)); err == nil {
				add(name, off, len(raw)) // evidence on the key as sent (a%5Bb%5D), name decoded
			}
			off += len(part) + 1
		}
	case ct == "multipart/form-data":
		for _, m := range reMultipartName.FindAllSubmatchIndex(body, -1) {
			add(string(body[m[2]:m[3]]), m[2], m[3]-m[2])
		}
	default:
		return nil, nil
	}
	evs := map[string][]model.Evidence{}
	var names []string
	for n, sp := range found {
		evs[n] = []model.Evidence{model.NewEvidence(hash, req, at+sp.off, sp.n, "observed")}
		names = append(names, n)
	}
	return model.Union(names, nil), evs
}

const maxFieldDepth = 4

var reMultipartName = regexp.MustCompile(`(?i)content-disposition:[ \t]*form-data;[^\r\n]*?\bname="([^"\r\n]+)"`)

// jsonKeys walks a JSON body token by token and reports every object key with its byte span
// (the quoted key). Malformed JSON → false.
func jsonKeys(body []byte, add func(name string, off, n int)) bool {
	type frame struct {
		obj, wantKey bool
		prefix, key  string // prefix of this container's keys; key = last key read (obj)
	}
	var stack []*frame
	dec := json.NewDecoder(bytes.NewReader(body))
	for {
		t, err := dec.Token()
		if err == io.EOF {
			return len(stack) == 0
		}
		if err != nil {
			return false
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch v := t.(type) {
		case json.Delim:
			switch v {
			case '{', '[':
				prefix := ""
				if top != nil && top.obj {
					prefix = top.key
				} else if top != nil {
					prefix = top.prefix + "[]"
				}
				if top != nil && !top.obj && v == '[' {
					prefix = top.prefix // [[...]]: nested arrays add nothing to the name
				}
				stack = append(stack, &frame{obj: v == '{', wantKey: true, prefix: prefix})
			default:
				stack = stack[:len(stack)-1]
				if len(stack) > 0 {
					stack[len(stack)-1].wantKey = true
				}
			}
		case string:
			if top == nil || !top.obj || !top.wantKey {
				if top != nil && top.obj {
					top.wantKey = true
				}
				continue
			}
			name := v
			if top.prefix != "" {
				name = top.prefix + "." + v
			}
			top.key, top.wantKey = name, false
			if strings.Count(name, ".") >= maxFieldDepth {
				continue
			}
			end := int(dec.InputOffset())
			start := bytes.LastIndexByte(body[:end-1], '"')
			var k string
			if start >= 0 && json.Unmarshal(body[start:end], &k) == nil && k == v {
				add(name, start, end-start)
			}
		default:
			if top != nil && top.obj {
				top.wantKey = true
			}
		}
	}
}

func paramFindings(endpoint string, names []string, location string, evs []model.Evidence, conf float64) []model.Finding {
	var out []model.Finding
	for _, n := range names {
		if n == "" {
			continue
		}
		out = append(out, model.Finding{
			Kind: model.Param, Identity: endpoint + " ⟶ " + n,
			Attrs:    map[string]any{"location": []string{location}},
			Evidence: evs, Sources: []string{evs[0].Extractor}, Confidence: conf, Interest: paramInterest(n),
		})
	}
	return out
}

var (
	reInternalHost = regexp.MustCompile(`(^|[.-])(internal|intranet|corp|local|localhost|lan|admin)([.-]|$)|^(10|127)\.|^192\.168\.|^172\.(1[6-9]|2\d|3[01])\.`)
	reStagingHost  = regexp.MustCompile(`(^|[.-])(staging|stage|stg|dev|develop|uat|qa|test|sandbox|preprod|pre-prod|beta)\d*([.-]|$)`)
	reBucketHost   = regexp.MustCompile(`\.s3[.-]|s3\.amazonaws\.com$|storage\.googleapis\.com$|\.blob\.core\.windows\.net$|\.digitaloceanspaces\.com$`)
)

func hostFinding(origin string, evs []model.Evidence, conf float64) *model.Finding {
	_, host, ok := strings.Cut(origin, "://")
	if !ok || host == "" {
		return nil
	}
	cat, intr := "other", 0.1
	switch {
	case reBucketHost.MatchString(host):
		cat, intr = "cloud_bucket", 0.6
	case reInternalHost.MatchString(host):
		cat, intr = "internal", 0.6
	case reStagingHost.MatchString(host):
		cat, intr = "staging", 0.6
	}
	return &model.Finding{
		Kind: model.Host, Identity: host,
		Attrs:    map[string]any{"category": cat},
		Evidence: evs, Sources: []string{strings.SplitN(evs[0].Extractor, ":", 2)[0]}, Confidence: conf, Interest: intr,
	}
}

// locate turns a matched string into evidence: each place it occurs, up to a cap.
func locate(hash string, body []byte, needle, extractor string) []model.Evidence {
	if needle == "" {
		return nil
	}
	var out []model.Evidence
	n := []byte(needle)
	for off := 0; len(out) < maxEvidencePerMatch; {
		i := bytes.Index(body[off:], n)
		if i < 0 {
			break
		}
		out = append(out, model.NewEvidence(hash, body, off+i, len(n), extractor))
		off += i + len(n)
	}
	return out
}

func methodFromType(t string) string {
	t = strings.ToLower(t)
	for _, m := range []string{"get", "post", "put", "patch", "delete", "head"} {
		if strings.HasSuffix(t, "."+m) {
			return strings.ToUpper(m)
		}
	}
	return ""
}

func secretValue(d any) string {
	switch v := d.(type) {
	case string:
		return v
	case map[string]string:
		m := map[string]any{}
		for k, x := range v {
			m[k] = x
		}
		return secretValue(m)
	case map[string]any:
		for _, k := range []string{"key", "token", "value", "secret"} {
			if s, ok := v[k].(string); ok && s != "" {
				return s
			}
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := v[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func set(s string) []string {
	if s == "" {
		return []string{}
	}
	return []string{s}
}

var hot = []string{"admin", "internal", "export", "import", "upload", "download", "debug", "graphql", "config",
	"token", "backup", "secret", "private", "manage", "staff", "role", "permission", "password", "reset",
	"invite", "impersonat", "sudo", "delete", "billing", "payment", "transfer", "withdraw", "report"}

func interest(p string, methods []string) float64 {
	v := 0.1
	lp := strings.ToLower(p)
	for _, k := range hot {
		if strings.Contains(lp, k) {
			v += 0.15
		}
	}
	for _, m := range methods {
		if m == "POST" || m == "PUT" || m == "PATCH" || m == "DELETE" {
			v += 0.2
			break
		}
	}
	return min(v, 1)
}

var hotParams = []string{"redirect", "url", "callback", "next", "return", "file", "path", "role", "admin", "debug", "user", "id", "token"}

func paramInterest(name string) float64 {
	v := 0.1
	ln := strings.ToLower(name)
	for _, k := range hotParams {
		if strings.Contains(ln, k) {
			v += 0.2
			break
		}
	}
	return v
}
