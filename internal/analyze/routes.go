package analyze

import (
	"strings"

	"github.com/BishopFox/jsluice"

	"jsmin/internal/model"
	"jsmin/internal/norm"
)

// routerKeys mark an object with a path as a route definition. React Router {path:"/forum",element:…},
// Angular {path:`address/edit/:id`,component:…,canActivate:[…]}, Vue {path:"/x",component:…}.
var routerKeys = map[string]string{
	"element": "react-router", "Component": "react-router",
	"loadComponent": "angular", "loadChildren": "angular", "canActivate": "angular", "canMatch": "angular",
	"pathMatch": "angular", "redirectTo": "angular",
	"component": "spa", "children": "spa", "name": "spa", "meta": "spa",
}

// routes finds route definitions on the syntax tree, so a child route gets its parents' paths
// ({path:"privacy-security",children:[{path:"data-export"}]} → /privacy-security/data-export).
// Navigation calls to them are dropped from endpoints at project level (store.dropNavigation):
// route and navigation often sit in different files.
func routes(a *jsluice.Analyzer, hash string, body []byte) []model.Finding {
	var fs []model.Finding
	a.Query("(object) @o", func(o *jsluice.Node) {
		raw, fw, ok := routeDef(o)
		if !ok || raw == "" || strings.Contains(raw, "*") {
			return // index and catch-all routes name no page
		}
		full := raw
		for p := parentRoute(o); p != nil; p = parentRoute(p) {
			if pr, _, ok := routeDef(p); ok && pr != "" {
				full = strings.TrimSuffix(pr, "/") + "/" + strings.TrimPrefix(full, "/")
			}
		}
		_, path, kinds, ok := norm.Endpoint("/" + strings.TrimPrefix(full, "/"))
		if !ok || path == "/" {
			return
		}
		evs := locate(hash, body, o.Content(), "route:definition")
		if len(evs) == 0 {
			return
		}
		fs = append(fs, model.Finding{
			Kind: model.Route, Identity: path,
			Attrs:        map[string]any{"framework": fw},
			Observations: map[string]any{"raw_samples": []string{full}, "segment_kinds": kinds},
			Evidence:     evs[:1], Sources: []string{"route"}, Confidence: 0.6, Interest: interest(path, nil),
		})
	})
	return fs
}

// routeDef reads {path:"…", <router key>…}: the literal path and the framework its keys point to.
func routeDef(o *jsluice.Node) (path, framework string, ok bool) {
	hasPath := false
	for _, p := range o.NamedChildren() {
		if p.Type() != "pair" {
			continue
		}
		k := p.ChildByFieldName("key")
		if !k.IsValid() {
			continue
		}
		key := strings.Trim(k.Content(), `"'`)
		if key == "path" {
			v := p.ChildByFieldName("value")
			switch {
			case v.Type() == "string":
				path = v.RawString()
			case v.Type() == "template_string" && !strings.Contains(v.Content(), "${"):
				path = strings.Trim(v.Content(), "`")
			default:
				return "", "", false // computed path: nothing literal to name
			}
			hasPath = true
			continue
		}
		if fw, ok := routerKeys[key]; ok && (framework == "" || framework == "spa") {
			framework = fw
		}
	}
	return path, framework, hasPath && framework != ""
}

// parentRoute: the object whose children:[…] array holds o, or nil.
func parentRoute(o *jsluice.Node) *jsluice.Node {
	arr := o.Parent()
	if !arr.IsValid() || arr.Type() != "array" {
		return nil
	}
	pair := arr.Parent()
	if !pair.IsValid() || pair.Type() != "pair" {
		return nil
	}
	if k := pair.ChildByFieldName("key"); !k.IsValid() || strings.Trim(k.Content(), `"'`) != "children" {
		return nil
	}
	if obj := pair.Parent(); obj.IsValid() && obj.Type() == "object" {
		return obj
	}
	return nil
}
