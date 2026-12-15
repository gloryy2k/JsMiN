package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"jsmin/internal/model"
	"jsmin/internal/store"
)

// openAPI writes an OpenAPI 3 document atz imports (internal/intake): servers[0] is the
// base, path params have no example (atz asks for them), a guessed method is tagged.
// Endpoints of other origins are left out; export them with --base.
func openAPI(st *store.Store, sel, all []store.Entity, o ledgerOpts) ([]byte, int, error) {
	base := o.base
	if base == "" {
		count := map[string]int{}
		for _, e := range sel {
			if u, err := url.Parse(e.Identity); e.Kind == model.Endpoint && err == nil && u.Host != "" && st.InScope(u.Host) {
				count[u.Scheme+"://"+u.Host]++
			}
		}
		for origin, n := range count {
			if n > count[base] || (n == count[base] && origin < base) {
				base = origin
			}
		}
	}
	base = strings.TrimRight(base, "/")
	if base == "" { // atz needs servers[0]: without it every request is relative and the whole file is refused
		return nil, 0, fmt.Errorf("no in-scope origin to use as the base: pass --base https://host")
	}

	type param struct{ name, in string }
	params := map[string][]param{}
	for _, e := range all {
		if e.Kind != model.Param {
			continue
		}
		ep, name, ok := strings.Cut(e.Identity, " ⟶ ")
		if !ok {
			continue
		}
		for _, loc := range strs(e.Attrs["location"]) {
			params[ep] = append(params[ep], param{name, loc})
		}
	}

	paths, opIDs := map[string]any{}, map[string]bool{}
	skipped, n := 0, 0
	for _, e := range sel {
		if e.Kind != model.Endpoint {
			continue
		}
		if !strings.HasPrefix(e.Identity, "?") && !strings.HasPrefix(e.Identity+"/", base+"/") {
			skipped++
			continue
		}
		var pathParams []any
		parts := strings.Split(endpointPath(e.Identity), "{}")
		tmpl := parts[0]
		for i, p := range parts[1:] {
			name := fmt.Sprintf("p%d", i+1)
			tmpl += "{" + name + "}" + p
			pathParams = append(pathParams, map[string]any{"name": name, "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		methods := strs(e.Attrs["methods"])
		tags := []string{"jsmin"}
		if len(methods) == 0 {
			methods, tags = []string{"GET"}, append(tags, "method-unknown")
		}
		if o.high != "" {
			tags = append(tags, "not-seen-as-"+o.low)
		}
		if strings.HasPrefix(e.Identity, "?") {
			tags = append(tags, "origin-unknown")
		}
		item, _ := paths[tmpl].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[tmpl] = item
		}
		for _, m := range methods {
			id := fmt.Sprintf("%s_%s", strings.ToLower(m), opID(tmpl))
			if prev, ok := item[strings.ToLower(m)].(map[string]any); ok {
				id = prev["operationId"].(string) // same operation again: it replaces the old one
			} else {
				for k := 2; opIDs[id]; k++ { // /a-b and /a/b both give get_a_b; OpenAPI wants unique ids
					id = fmt.Sprintf("%s_%s_%d", strings.ToLower(m), opID(tmpl), k)
				}
				opIDs[id] = true
			}
			op := map[string]any{
				"summary":     e.Identity,
				"operationId": id,
				"tags":        tags,
				"x-jsmin": map[string]any{"confidence": e.Confidence, "interest": e.Interest, "roles": e.Roles,
					"sources": e.Sources, "first_seen": e.FirstSeen, "evidence": len(e.Evidence)},
				"responses": map[string]any{"default": map[string]any{"description": "not observed by jsmin"}},
			}
			ps := append([]any{}, pathParams...)
			body := map[string]any{}
			for _, p := range params[e.Identity] {
				switch p.in {
				case "query":
					ps = append(ps, map[string]any{"name": p.name, "in": "query", "schema": map[string]any{"type": "string"}})
				case "body":
					body[p.name] = map[string]any{"type": "string"}
				}
			}
			if len(ps) > 0 {
				op["parameters"] = ps
			}
			if len(body) > 0 && m != "GET" && m != "HEAD" {
				op["requestBody"] = map[string]any{"content": map[string]any{bodyType(e): map[string]any{
					"schema": map[string]any{"type": "object", "properties": body}}}}
			}
			item[strings.ToLower(m)] = op
			n++
		}
	}
	doc := map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{"title": "jsmin " + st.Name, "version": model.AnalyzerVersion,
			"description": fmt.Sprintf("Candidates from client code, not verified. %d endpoints of other origins left out (use --base).", skipped)},
		"paths": paths,
	}
	doc["servers"] = []any{map[string]any{"url": base}}
	b, err := json.MarshalIndent(doc, "", "  ")
	return append(b, '\n'), n, err
}

// bodyType: the media type the app was seen or coded to send; JSON when nothing says otherwise.
// atz builds bodies only for JSON and flags the others for manual review.
func bodyType(e store.Entity) string {
	have := map[string]bool{}
	for _, ct := range strs(e.Attrs["content_types"]) {
		ct, _, _ = strings.Cut(strings.ToLower(ct), ";")
		have[strings.TrimSpace(ct)] = true
	}
	for _, ct := range []string{"application/json", "application/x-www-form-urlencoded", "multipart/form-data"} {
		if have[ct] {
			return ct
		}
	}
	return "application/json"
}

func opID(path string) string {
	var b strings.Builder
	for _, r := range path {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "_") {
			b.WriteByte('_')
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}

// strs reads a string set from attrs, which is []string fresh and []any after JSON.
func strs(v any) []string {
	var out []string
	switch x := v.(type) {
	case []string:
		out = append(out, x...)
	case []any:
		for _, s := range x {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
