package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"jsmin/internal/model"
	"jsmin/internal/norm"
)

// Decompiled Java/Kotlin (jadx) and Android XML: no AST, deliberately plain patterns.
var (
	// Retrofit: @GET("api/users/{id}") — the method is declared, so confidence is high.
	reRetrofit = regexp.MustCompile(`@(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\(\s*(?:value\s*=\s*)?"([^"]*)"\s*\)`)
	reHTTP     = regexp.MustCompile(`@HTTP\([^)]*?method\s*=\s*"(\w+)"[^)]*?path\s*=\s*"([^"]*)"`)
	reRetroArg = regexp.MustCompile(`@(Query|Field|Part)\(\s*(?:value\s*=\s*)?"([^"]+)"`)
	reURLLit   = regexp.MustCompile(`"(https?://[^"\s<>\\]{4,})"|>(https?://[^<\s]{4,})<`)
	// Not the app's attack surface: XML namespaces, specs, store links.
	reNoiseHost = regexp.MustCompile(`(^|\.)(schemas\.android\.com|w3\.org|apache\.org|xml\.org|ns\.adobe\.com|play\.google\.com|android\.com|example\.com|jetbrains\.com|kotlinlang\.org|github\.com|developer\.android\.com)$`)
)

type secretPattern struct {
	kind   string
	re     *regexp.Regexp
	public bool // ships to clients by design (Google API keys)
}

var javaSecrets = []secretPattern{
	{"awsaccesskey", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`), false},
	{"gcpkey", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), true},
	{"stripesecret", regexp.MustCompile(`\bsk_live_[0-9A-Za-z]{16,}\b`), false},
	{"githubtoken", regexp.MustCompile(`\bgh[pousr]_[0-9A-Za-z]{36}\b`), false},
	{"slacktoken", regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,}\b`), false},
}

func javaLike(hash string, body []byte) []model.Finding {
	var fs []model.Finding
	add := func(method, raw, extractor string, start, end int, conf float64, params map[string][]string) {
		if raw == "" {
			return // @GET("") with @Url: the URL is a runtime value
		}
		if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "/") {
			raw = "/" + raw // Retrofit paths are relative to the base URL
		}
		origin, p, kinds, ok := norm.Endpoint(raw)
		if !ok {
			return
		}
		if h := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://"); reNoiseHost.MatchString(h) {
			return
		}
		evs := []model.Evidence{model.NewEvidence(hash, body, start, end-start, extractor)}
		if staticExt[strings.ToLower(path.Ext(p))] || (p == "/" && method == "") {
			// A base URL is not an endpoint, but its host is part of the surface.
			if h := hostFinding(origin, evs, conf); h != nil {
				fs = append(fs, *h)
			}
			return
		}
		id := origin + p
		methods := set(method)
		fs = append(fs, model.Finding{
			Kind: model.Endpoint, Identity: id,
			Attrs:        map[string]any{"methods": methods, "params": model.Union(params["query"], params["body"]), "content_types": []string{}},
			Observations: map[string]any{"raw_samples": []string{raw}, "segment_kinds": kinds},
			Evidence:     evs, Sources: []string{"jadx"}, Confidence: conf, Interest: interest(p, methods),
		})
		fs = append(fs, paramFindings(id, params["query"], "query", evs, conf)...)
		fs = append(fs, paramFindings(id, params["body"], "body", evs, conf)...)
		if h := hostFinding(origin, evs, conf); h != nil {
			fs = append(fs, *h)
		}
	}
	// The parameters of a Retrofit method sit between its annotation and the next ';'.
	argsAfter := func(end int) map[string][]string {
		tail := body[end:min(len(body), end+2000)]
		if i := strings.IndexByte(string(tail), ';'); i >= 0 {
			tail = tail[:i]
		}
		ps := map[string][]string{}
		for _, m := range reRetroArg.FindAllSubmatch(tail, -1) {
			loc := "body"
			if string(m[1]) == "Query" {
				loc = "query"
			}
			ps[loc] = model.Union(ps[loc], []string{string(m[2])})
		}
		return ps
	}
	for _, m := range reRetrofit.FindAllSubmatchIndex(body, -1) {
		add(string(body[m[2]:m[3]]), string(body[m[4]:m[5]]), "jadx:retrofit", m[0], m[1], 0.8, argsAfter(m[1]))
	}
	for _, m := range reHTTP.FindAllSubmatchIndex(body, -1) {
		add(strings.ToUpper(string(body[m[2]:m[3]])), string(body[m[4]:m[5]]), "jadx:retrofit", m[0], m[1], 0.8, argsAfter(m[1]))
	}
	for _, m := range reURLLit.FindAllSubmatchIndex(body, -1) {
		s, e := m[2], m[3]
		if s < 0 {
			s, e = m[4], m[5]
		}
		add("", string(body[s:e]), "jadx:literal", s, e, 0.4, nil)
	}
	for _, sp := range javaSecrets {
		for _, m := range sp.re.FindAllIndex(body, maxEvidencePerMatch) {
			val := string(body[m[0]:m[1]])
			conf, intr := 0.8, 0.8
			if sp.public {
				conf, intr = 0.5, 0.2
			}
			sum := sha256.Sum256([]byte(val))
			fs = append(fs, model.Finding{
				Kind: model.Secret, Identity: sp.kind + ":" + hex.EncodeToString(sum[:])[:12],
				Attrs:    map[string]any{"prefix": val[:min(6, len(val))], "is_public_by_design": sp.public},
				Evidence: []model.Evidence{model.NewEvidence(hash, body, m[0], m[1]-m[0], "jadx:secret")},
				Sources:  []string{"jadx"}, Confidence: conf, Interest: intr,
			})
		}
	}
	return fs
}

// maskHosts: the hosts `mask scan` found, each pointed at where it sits in MASK's JSON.
func maskHosts(hash string, body []byte) []model.Finding {
	var d struct {
		Endpoints []string `json:"endpoints"`
	}
	if json.Unmarshal(body, &d) != nil {
		return nil
	}
	var fs []model.Finding
	for _, h := range d.Endpoints {
		evs := locate(hash, body, `"`+h+`"`, "mask:scan") // the bytes as MASK wrote them
		if strings.TrimSpace(h) == "" || len(evs) == 0 {
			continue
		}
		if f := hostFinding("https://"+strings.ToLower(strings.TrimSpace(h)), evs, 0.7); f != nil {
			fs = append(fs, *f)
		}
	}
	return fs
}
