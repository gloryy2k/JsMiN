package analyze

import (
	"regexp"
	"strings"

	"jsmin/internal/model"
)

// GraphQL operations (kind graphql_op): an app behind one /graphql endpoint shows its surface only
// as operation names. Identity "<type> <Name>" (mutation DeleteUser); attrs: variables and root
// fields, so a new field or argument shows as changed. Found in any text the bytes hold: a JS
// string (escaped \n kept), a JSON body the app sent, or an Apollo AST compiled into the bundle.
// Anonymous operations have no name to track and are skipped.
// shortcut: a persisted query (hash + operationName, no text) and a GET ?query= (URL-encoded)
// are not read; add them when an app that uses them shows up.

var (
	reGQLHead = regexp.MustCompile(`\b(query|mutation|subscription)(?:\s|\\[nrt])+([A-Za-z_][A-Za-z0-9_]*)(?:\s|\\[nrt])*[({@]`)
	reGQLAST  = regexp.MustCompile(`"?operation"?\s*:\s*"(query|mutation|subscription)"\s*,\s*"?name"?\s*:\s*\{\s*"?kind"?\s*:\s*"Name"\s*,\s*"?value"?\s*:\s*"([A-Za-z_][A-Za-z0-9_]*)"`)
	reGQLVar  = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)\s*:`)
	gqlClean  = strings.NewReplacer(`\n`, " ", `\r`, " ", `\t`, " ", `\"`, `"`)
)

const maxGQLWindow = 8 << 10

func graphqlOps(hash string, body []byte, source string, conf float64) []model.Finding {
	var fs []model.Finding
	add := func(typ, name string, start, end int, vars, fields []string) {
		methods := []string{}
		if typ == "mutation" {
			methods = []string{"POST"} // a write: scored like one
		}
		fs = append(fs, model.Finding{
			Kind: model.GraphQLOp, Identity: typ + " " + name,
			Attrs:    map[string]any{"variables": model.Union(vars, nil), "root_fields": model.Union(fields, nil)},
			Evidence: []model.Evidence{model.NewEvidence(hash, body, start, end-start, source+":graphql")},
			Sources:  []string{source}, Confidence: conf,
			Interest: interest("/"+name+"/"+strings.Join(fields, "/"), methods),
		})
	}
	for _, m := range reGQLHead.FindAllSubmatchIndex(body, -1) {
		win := gqlClean.Replace(string(body[m[1]-1 : min(len(body), m[1]-1+maxGQLWindow)]))
		vars, fields, ok := gqlShape(win)
		if !ok {
			continue // "mutation testing (see …)": prose, not an operation
		}
		add(string(body[m[2]:m[3]]), string(body[m[4]:m[5]]), m[0], m[5], vars, fields)
	}
	for _, m := range reGQLAST.FindAllSubmatchIndex(body, -1) {
		add(string(body[m[2]:m[3]]), string(body[m[4]:m[5]]), m[0], m[1], nil, nil)
	}
	return fs
}

// gqlShape reads what follows an operation's name: "(…$v: T…) @dir {selection}". ok only when it
// is shaped like one; fields are the root selection's field names (aliases resolved).
func gqlShape(s string) (vars, fields []string, ok bool) {
	i := 0
	skipSpace := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == ',' || s[i] == '\n' || s[i] == '\r' || s[i] == '\t') {
			i++
		}
	}
	if s[0] == '(' {
		end := strings.IndexByte(s, ')')
		if end < 0 {
			return nil, nil, false
		}
		for _, v := range reGQLVar.FindAllStringSubmatch(s[:end], -1) {
			vars = append(vars, v[1])
		}
		i = end + 1
	}
	skipSpace()
	for i < len(s) && s[i] == '@' { // directives
		for i < len(s) && s[i] != '{' && s[i] != '(' {
			i++
		}
		if i < len(s) && s[i] == '(' {
			if e := strings.IndexByte(s[i:], ')'); e >= 0 {
				i += e + 1
			}
		}
		skipSpace()
	}
	if i >= len(s) || s[i] != '{' {
		return nil, nil, false
	}
	depth, paren := 0, 0
	ident := func() string {
		j := i
		for i < len(s) && (s[i] == '_' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= '0' && s[i] <= '9') {
			i++
		}
		return s[j:i]
	}
	for i < len(s) {
		c := s[i]
		switch {
		case c == '"':
			if e := strings.IndexByte(s[i+1:], '"'); e >= 0 {
				i += e + 2
				continue
			}
			return vars, fields, true
		case c == '(':
			paren++
		case c == ')':
			paren--
		case paren > 0:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return vars, fields, len(fields) > 0
			}
		case depth == 1 && c == '.' && strings.HasPrefix(s[i:], "..."):
			i += 3
			skipSpace()
			if ident() == "on" { // inline fragment: its selection is one level down, skip the type
				skipSpace()
				ident()
			}
			continue
		case depth == 1 && (c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'):
			name := ident()
			skipSpace()
			if i < len(s) && s[i] == ':' { // alias: the field is the next name
				i++
				skipSpace()
				name = ident()
			}
			if name != "" && len(fields) < 50 {
				fields = append(fields, name)
			}
			continue
		}
		i++
	}
	return vars, fields, len(fields) > 0 // window ended inside the selection
}
