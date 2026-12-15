package analyze

import (
	"regexp"
	"strings"

	"github.com/BishopFox/jsluice"
)

// constConcat folds URLs built from constants and class fields, which jsluice cannot follow:
//
//	og="identity/", sg={LOGIN:"api/auth/login"}; fetch(og+sg.LOGIN, ...)        (React/CRA)
//	host=this.hostServer+`/api/Users`; this.http.get(this.host+`/${id}`)        (Angular service)
//
// Minifiers reuse short names across scopes, so a top-level name is folded only when the
// file declares it exactly once; this.x is folded only from a field of the enclosing class.
func constConcat(a *jsluice.Analyzer) []*jsluice.URL {
	r := &resolver{decls: map[string]int{}, strs: map[string]string{}, objs: map[string]map[string]string{}, classes: map[string]map[string]*jsluice.Node{}}
	a.Query("(variable_declarator) @d", func(n *jsluice.Node) {
		name := n.ChildByFieldName("name")
		if !name.IsValid() || name.Type() != "identifier" {
			return
		}
		id := name.Content()
		r.decls[id]++
		switch v := n.ChildByFieldName("value"); {
		case !v.IsValid():
		case v.Type() == "string":
			r.strs[id] = v.RawString()
		case v.Type() == "object":
			r.objs[id] = v.AsObject().AsMap()
		}
	})

	var out []*jsluice.URL
	// emit folds n; method/src are set when the URL reached a call through a local variable.
	emit := func(n *jsluice.Node, method string, src *jsluice.Node) {
		u, ok := r.fold(n)
		ok = ok || (method != "" && u != "") // via a variable, a plain literal counts too: the method is new
		// An unknown base glued to a resolved fragment ("EXPRapi/x") is a guess, not a path.
		if !ok || (strings.HasPrefix(u, jsluice.ExpressionPlaceholder) && !strings.HasPrefix(u, jsluice.ExpressionPlaceholder+"/")) {
			return
		}
		if !strings.HasPrefix(u, jsluice.ExpressionPlaceholder) && reUnrooted.MatchString(strings.SplitN(u, "?", 2)[0]) {
			u = "/" + u // relative to the app root, where SPAs are served
		}
		if src == nil {
			src = n
		}
		if looksLikePath(u) && reLiteralSeg.MatchString(strings.ReplaceAll(u, jsluice.ExpressionPlaceholder, "{}")) {
			out = append(out, &jsluice.URL{URL: u, Method: method, Type: "constConcat", Source: src.Content()})
		}
	}
	a.Query("[(binary_expression) (template_string)] @b", func(n *jsluice.Node) {
		if p := n.Parent(); p.IsValid() && (p.Type() == "binary_expression" || p.Type() == "template_substitution") {
			return // fold only the outermost expression
		}
		if n.Type() == "template_string" && !strings.Contains(n.Content(), "${this.") {
			return // plain templates are handled by the call matcher
		}
		if p := n.Parent(); p.IsValid() && p.NamedChildCount() == 2 && reBaseName.MatchString(p.NamedChild(0).Content()) {
			return // host=this.hostServer+`/rest/admin`: a base; its call sites carry the endpoints
		}
		emit(n, methodFromCall(n), nil) // this.http.get(hostServer+`/rest/user/change-password?…`)
	})
	// this.http.get(this.host): a bare field passed as the URL; the verb names the method.
	a.Query("(call_expression) @c", func(n *jsluice.Node) {
		if args := n.ChildByFieldName("arguments"); args.IsValid() && args.NamedChildCount() > 0 {
			if f := args.NamedChild(0); f.Type() == "member_expression" && strings.HasPrefix(f.Content(), "this.") {
				emit(f, methodFromCall(f), nil)
			}
		}
	})
	// const e=og+sg.LOGIN; fetch(e,{method:"POST"}) / this.http.post(e,body): the URL sits in a
	// local variable, so only the call knows the method. Fold the nearest declaration in scope.
	a.Query("(call_expression) @c", func(n *jsluice.Node) {
		args := n.ChildByFieldName("arguments")
		if !args.IsValid() || args.NamedChildCount() == 0 {
			return
		}
		id := args.NamedChild(0)
		if !isLocalURL(id) {
			return
		}
		method := ""
		if opts := id.NextNamedSibling(); opts.IsValid() && opts.Type() == "object" {
			method = strings.ToUpper(opts.AsObject().GetStringI("method", ""))
		}
		if fn := n.ChildByFieldName("function"); method == "" && fn.IsValid() && fn.Type() == "member_expression" {
			if p := fn.ChildByFieldName("property"); p.IsValid() {
				method = httpVerbs[p.Content()]
			}
		}
		if method == "" {
			return
		}
		if id.Type() == "identifier" {
			if v := localValue(id, false); v != nil {
				emit(v, method, n)
			}
		} else {
			emit(id, method, n) // fold resolves the receiver through localValue
		}
	})
	return out
}

// methodFromCall: n is the URL (first) argument of x.get(n,…)/x.post(n,…) → the HTTP verb,
// else "". Lets a concatenated URL (handled by the binary query, not isLocalURL) keep its method.
func methodFromCall(n *jsluice.Node) string {
	if n.PrevNamedSibling().IsValid() {
		return "" // not the first argument
	}
	args := n.Parent()
	if !args.IsValid() || args.Type() != "arguments" {
		return ""
	}
	fn := args.Parent().ChildByFieldName("function")
	if !fn.IsValid() || fn.Type() != "member_expression" {
		return ""
	}
	if p := fn.ChildByFieldName("property"); p.IsValid() {
		return httpVerbs[p.Content()]
	}
	return ""
}

func isFunc(n *jsluice.Node) bool {
	switch n.Type() {
	case "function_declaration", "function_expression", "function", "arrow_function", "method_definition",
		"generator_function", "generator_function_declaration":
		return true
	}
	return false
}

func inFunc(n *jsluice.Node) bool {
	for i := 0; n.IsValid() && i < 128; n, i = n.Parent(), i+1 {
		if isFunc(n) {
			return true
		}
	}
	return false
}

// isLocalURL: e, or e.replace("<id>",r) / e.replaceAll(…), as the URL argument of a call.
func isLocalURL(n *jsluice.Node) bool {
	if n.Type() == "identifier" {
		return true
	}
	if n.Type() != "call_expression" {
		return false
	}
	fn := n.ChildByFieldName("function")
	if !fn.IsValid() || fn.Type() != "member_expression" {
		return false
	}
	obj, p := fn.ChildByFieldName("object"), fn.ChildByFieldName("property")
	return obj.IsValid() && obj.Type() == "identifier" && p.IsValid() && (p.Content() == "replace" || p.Content() == "replaceAll")
}

var httpVerbs = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE"}

// localValue finds the value of the nearest declaration of id that comes before it: earlier
// declarators of the same statement, earlier statements of the block, then enclosing blocks;
// with ownFunc it stops at the function that holds id (never scans a whole bundle's top level).
func localValue(id *jsluice.Node, ownFunc bool) *jsluice.Node {
	return lookup(id, id.Content(), ownFunc)
}

// closureValue is localValue that may also read an enclosing function's variable, as a
// callback does (`var send={…}; $.confirm({action:function(){$.ajax({data:send})}})`), but
// only through functions that do not declare the name themselves: a minifier's reused `e`
// in the inner function must not pick up the outer one.
func closureValue(id *jsluice.Node) *jsluice.Node {
	name, at := id.Content(), id
	for hop := 0; hop < 8; hop++ {
		if v := lookup(at, name, true); v != nil {
			return v
		}
		f := at
		for f.IsValid() && !isFunc(f) {
			f = f.Parent()
		}
		if !f.IsValid() || declares(f, name) {
			return nil
		}
		at = f.Parent() // lookup from f itself would stop at once: f is a function
	}
	return nil
}

// declares: name is a parameter of f or declared anywhere inside it (var is hoisted).
// shortcut: destructured parameters ({e}) are not read; walks at most 4096 nodes, then says yes.
func declares(f *jsluice.Node, name string) bool {
	budget := 4096
	var walk func(n *jsluice.Node) bool
	walk = func(n *jsluice.Node) bool {
		if budget--; budget < 0 {
			return true
		}
		switch n.Type() {
		case "formal_parameters":
			for i := 0; i < n.NamedChildCount(); i++ {
				p := n.NamedChild(i)
				if p.Type() == "assignment_pattern" {
					p = p.ChildByFieldName("left")
				}
				if p.Content() == name {
					return true
				}
			}
		case "variable_declarator", "function_declaration", "class_declaration":
			if nm := n.ChildByFieldName("name"); nm.IsValid() && nm.Content() == name {
				return true
			}
		}
		if n.Type() == "arrow_function" {
			if p := n.ChildByFieldName("parameter"); p.IsValid() && p.Content() == name {
				return true
			}
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			if walk(n.NamedChild(i)) {
				return true
			}
		}
		return false
	}
	return walk(f)
}

func lookup(id *jsluice.Node, name string, ownFunc bool) *jsluice.Node {
	match := func(d *jsluice.Node) *jsluice.Node {
		if d.Type() != "variable_declarator" {
			return nil
		}
		if n := d.ChildByFieldName("name"); n.IsValid() && n.Content() == name {
			if v := d.ChildByFieldName("value"); v.IsValid() {
				return v
			}
		}
		return nil
	}
	// shortcut: looks at most 512 nodes back, so a lookup at a bundle's top level is not a
	// scan of thousands of statements per call (quadratic); a declaration further away is
	// missed (method unknown, not wrong). Upgrade: one scope index per file if that bites.
	budget := 512
	for cur, i := id, 0; cur.IsValid() && i < 64; cur, i = cur.Parent(), i+1 {
		if ownFunc && isFunc(cur) {
			return nil
		}
		for sib := cur.PrevNamedSibling(); sib.IsValid(); sib = sib.PrevNamedSibling() {
			if budget--; budget < 0 {
				return nil
			}
			if v := match(sib); v != nil {
				return v
			}
			if t := sib.Type(); t == "lexical_declaration" || t == "variable_declaration" {
				for j := sib.NamedChildCount() - 1; j >= 0 && budget > 0; j, budget = j-1, budget-1 { // the last declarator wins: const e=a,e2=b
					if v := match(sib.NamedChild(j)); v != nil {
						return v
					}
				}
			}
		}
	}
	return nil
}

// A path with at least one real word segment: "/{}" alone is not an endpoint.
var (
	reUnrooted   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*/[A-Za-z0-9_.-]+(/[A-Za-z0-9_.{}-]*)*$`)
	reLiteralSeg = regexp.MustCompile(`/[A-Za-z][A-Za-z0-9_.-]*`)
)

// Names that hold the API origin in environment objects (L$.hostServer, env.apiUrl).
var reBaseName = regexp.MustCompile(`(?i)^(host(server|url)?|base_?ur[li]|api_?(ur[li]|base|host|root)|server_?url|backend_?url)$`)

type resolver struct {
	decls   map[string]int
	strs    map[string]string
	objs    map[string]map[string]string
	classes map[string]map[string]*jsluice.Node // class body source -> field -> value node
}

// fold renders an expression as a URL with unknown parts as EXPR; ok when something was
// actually resolved from a constant or field, so plain literals stay jsluice's job.
func (r *resolver) fold(n *jsluice.Node) (string, bool) {
	var b strings.Builder
	resolved := 0
	bad := false // a known string transformed in a way we cannot replay: the shape is unknown
	var walk func(x *jsluice.Node, depth int)
	put := func(s string, ok bool) {
		if ok {
			resolved++
			b.WriteString(s)
		} else {
			b.WriteString(jsluice.ExpressionPlaceholder)
		}
	}
	walk = func(x *jsluice.Node, depth int) {
		switch {
		case !x.IsValid() || depth > 8:
			put("", false)
		case x.Type() == "binary_expression":
			if op := x.ChildByFieldName("operator"); !op.IsValid() || op.Content() != "+" {
				put("", false)
				return
			}
			walk(x.ChildByFieldName("left"), depth+1)
			walk(x.ChildByFieldName("right"), depth+1)
		case x.Type() == "string":
			b.WriteString(x.RawString())
		case x.Type() == "template_string":
			var subs []*jsluice.Node
			for _, c := range x.NamedChildren() {
				if c.Type() == "template_substitution" {
					subs = append(subs, c)
				}
			}
			// Literal text is not a named node: take it from the source, substitutions from the tree.
			parts := strings.Split(templateText(x.Content()), jsluice.ExpressionPlaceholder)
			for i, p := range parts {
				b.WriteString(p)
				if i < len(parts)-1 {
					if i < len(subs) && subs[i].NamedChildCount() == 1 {
						walk(subs[i].NamedChild(0), depth+1)
					} else {
						put("", false)
					}
				}
			}
		case x.Type() == "identifier":
			if s, ok := r.strs[x.Content()]; ok && r.decls[x.Content()] == 1 {
				put(s, true)
			} else if v := localValue(x, true); v != nil && !isFunc(v) && inFunc(x) {
				// only the use's own function is trusted: a local of an outer function may be
				// shadowed by a later declaration we cannot see (hoisting, reused minified names)
				walk(v, depth+1) // const e=lg+sg.X; … e.replace("<id>",r)
			} else {
				put("", false)
			}
		case x.Type() == "member_expression":
			obj, prop := x.ChildByFieldName("object"), x.ChildByFieldName("property")
			if obj.IsValid() && obj.Type() == "this" && prop.IsValid() {
				if v := r.field(x, prop.Content()); v != nil {
					resolved++
					walk(v, depth+1)
				} else {
					put("", false)
				}
				return
			}
			s, ok := "", false
			if obj.IsValid() && prop.IsValid() && r.decls[obj.Content()] == 1 {
				s, ok = r.objs[obj.Content()][prop.Content()]
			}
			if !ok && prop.IsValid() && reBaseName.MatchString(prop.Content()) && !strings.HasSuffix(obj.Content(), "location") {
				resolved++ // L$.hostServer: an unknown origin, but certainly the API base
			}
			put(s, ok)
		case x.Type() == "ternary_expression":
			// e?`?fields=${…}`:``: an optional query string, not a path segment.
			c, _ := r.fold(x.ChildByFieldName("consequence"))
			alt, _ := r.fold(x.ChildByFieldName("alternative"))
			if (c == "" || strings.HasPrefix(c, "?")) && (alt == "" || strings.HasPrefix(alt, "?")) {
				return
			}
			put("", false)
		case x.Type() == "call_expression":
			// sg.GET_VIDEO.replace("<videoId>",n): fold the receiver, swap the pattern for the value.
			fn, args := x.ChildByFieldName("function"), x.ChildByFieldName("arguments")
			var prop, pat *jsluice.Node
			if fn.IsValid() && fn.Type() == "member_expression" {
				prop = fn.ChildByFieldName("property")
			}
			if args.IsValid() && args.NamedChildCount() == 2 {
				pat = args.NamedChild(0)
			}
			if prop == nil || !prop.IsValid() || (prop.Content() != "replace" && prop.Content() != "replaceAll") {
				put("", false)
				return
			}
			if pat == nil || pat.Type() != "string" || pat.RawString() == "" {
				bad = true // regex pattern: "identity/"+EXPR would read as one id segment
				return
			}
			start := b.Len()
			walk(fn.ChildByFieldName("object"), depth+1)
			with := jsluice.ExpressionPlaceholder
			if v := args.NamedChild(1); v.Type() == "string" {
				with = v.RawString()
			}
			n := 1
			if prop.Content() == "replaceAll" {
				n = -1
			}
			cur := b.String()
			b.Reset()
			b.WriteString(cur[:start] + strings.Replace(cur[start:], pat.RawString(), with, n))
		default:
			put("", false)
		}
	}
	walk(n, 0)
	if bad {
		return "", false
	}
	return b.String(), resolved > 0
}

// field finds `name = value` among the fields of the class enclosing n.
func (r *resolver) field(n *jsluice.Node, name string) *jsluice.Node {
	body := n.Parent()
	for i := 0; body.IsValid() && body.Type() != "class_body" && i < 64; i++ {
		body = body.Parent()
	}
	if !body.IsValid() || body.Type() != "class_body" {
		return nil
	}
	key := body.Content()
	fields, ok := r.classes[key]
	if !ok {
		fields = map[string]*jsluice.Node{}
		for _, c := range body.NamedChildren() {
			// The grammar names it public_field_definition; children are name, value.
			if !strings.HasSuffix(c.Type(), "field_definition") || c.NamedChildCount() != 2 {
				continue
			}
			p, v := c.NamedChild(0), c.NamedChild(1)
			if p.Type() == "property_identifier" {
				fields[p.Content()] = v
			}
		}
		r.classes[key] = fields
	}
	return fields[name]
}
