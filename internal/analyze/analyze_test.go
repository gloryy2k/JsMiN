package analyze

import (
	"slices"
	"strings"
	"testing"

	"jsmin/internal/model"
)

func find(fs []model.Finding, kind model.Kind, id string) *model.Finding {
	for i := range fs {
		if fs[i].Kind == kind && fs[i].Identity == id {
			return &fs[i]
		}
	}
	return nil
}

func TestJSEndpointsSecretsEvidence(t *testing.T) {
	src := []byte(`fetch("/api/users/"+id,{method:"DELETE"});
axios.post("/api/v2/admin/export",{a:1});
const u="https://staging-api.x.com/v1/items/123";
const k="AKIAIOSFODNN7EXAMPLE";
const css="/static/main.css"; const mime="text/html";`)
	fs, _ := strongAsset("js", "h", src)

	del := find(fs, model.Endpoint, "/api/users/{}")
	if del == nil {
		t.Fatalf("missing /api/users/{}: %+v", fs)
	}
	if ms := del.Attrs["methods"].([]string); len(ms) != 1 || ms[0] != "DELETE" {
		t.Errorf("methods = %v, want [DELETE] (duplicate matches must merge, no guessed GET)", ms)
	}
	post := find(fs, model.Endpoint, "/api/v2/admin/export")
	if post == nil || post.Attrs["methods"].([]string)[0] != "POST" {
		t.Errorf("axios.post must give POST from the match type: %+v", post)
	}
	if post != nil && post.Interest < 0.5 {
		t.Errorf("admin/export POST should rank high, interest=%v", post.Interest)
	}
	if find(fs, model.Endpoint, "https://staging-api.x.com/v1/items/{}") == nil {
		t.Error("absolute URL literal missing")
	}
	if h := find(fs, model.Host, "staging-api.x.com"); h == nil || h.Attrs["category"] != "staging" {
		t.Errorf("staging host: %+v", h)
	}
	if find(fs, model.Endpoint, "/static/main.css") != nil || find(fs, model.Endpoint, "/text/html") != nil {
		t.Error("static files and non-path literals must not become endpoints")
	}
	var secret *model.Finding
	for i := range fs {
		if fs[i].Kind == model.Secret {
			secret = &fs[i]
		}
	}
	if secret == nil || !strings.HasPrefix(secret.Identity, "awsaccesskey:") || strings.Contains(secret.Identity, "AKIA") {
		t.Fatalf("secret identity must be type:fingerprint, never the value: %+v", secret)
	}
	for _, f := range fs {
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s %s: evidence does not point at real bytes: %+v", f.Kind, f.Identity, e)
			}
		}
	}
}

// Minified SPA style: template literals into the app's own wrapper, method in an options object.
func TestWrapperTemplateCalls(t *testing.T) {
	src := []byte("const o={getEvidence:(s,a)=>je(`/api/findings/${s}/evidence`,{signal:a}),del:s=>je(`/api/accounts/${s}`,{method:\"DELETE\"}),x:i=>je(\"/api/masks\",{method:\"POST\",body:1}),exp:(s,a,i)=>Di(`/api/findings/${s}/export?format=${a}${i?`&r=${i}`:\"\"}`),css:`color:${c}`};")
	fs, _ := strongAsset("js", "h", src)
	for id, method := range map[string]string{
		"/api/findings/{}/evidence": "", "/api/accounts/{}": "DELETE", "/api/masks": "POST", "/api/findings/{}/export": "",
	} {
		f := find(fs, model.Endpoint, id)
		if f == nil {
			t.Errorf("missing %s; got %v", id, ids(fs))
			continue
		}
		ms := f.Attrs["methods"].([]string)
		if (method == "" && len(ms) != 0) || (method != "" && (len(ms) != 1 || ms[0] != method)) {
			t.Errorf("%s methods=%v want %q", id, ms, method)
		}
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: invalid evidence %+v", id, e)
			}
		}
	}
}

func ids(fs []model.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, string(f.Kind)+" "+f.Identity)
	}
	return out
}

func TestObservedRequest(t *testing.T) {
	head := []byte("POST https://app.x.com/api/orders/42?debug=1 HTTP/1.1\r\nAuthorization: [redacted]\r\ncontent-type: Application/JSON; charset=utf-8\r\n")
	fs, _ := strongAsset("request", "r", head)
	e := find(fs, model.Endpoint, "https://app.x.com/api/orders/{}")
	if e == nil || e.Attrs["methods"].([]string)[0] != "POST" || e.Confidence < 0.9 {
		t.Fatalf("%+v", fs)
	}
	if ct := e.Attrs["content_types"].([]string); len(ct) != 1 || ct[0] != "application/json" {
		t.Errorf("content_types from header: %v", ct)
	}
	if find(fs, model.Param, "https://app.x.com/api/orders/{} ⟶ debug") == nil {
		t.Error("query param from observed request missing")
	}
	if !e.Evidence[0].Valid(head) {
		t.Error("observed evidence invalid")
	}
}

// Body field names (not values) become params: the mass-assignment surface.
func TestObservedBodyFields(t *testing.T) {
	for _, c := range []struct{ req, field string }{
		{"PUT https://app.x.com/rest/wallet/balance HTTP/1.1\r\nContent-Type: application/json\r\nCookie: sid=1\r\n\r\n{\"balance\":10,\"role\":{\"x\":1}}", "balance"},
		{"POST https://app.x.com/login HTTP/1.1\r\nContent-Type: application/x-www-form-urlencoded\r\n\r\nemail=a%40x.com&password=p", "password"},
	} {
		req := []byte(c.req)
		fs, _ := strongAsset("request", "r", req)
		ep := fs[0]
		pm := find(fs, model.Param, ep.Identity+" ⟶ "+c.field)
		if pm == nil || !slices.Equal(pm.Attrs["location"].([]string), []string{"body"}) {
			t.Fatalf("body param %q missing: %v", c.field, ids(fs))
		}
		if !slices.Contains(ep.Attrs["params"].([]string), c.field) {
			t.Errorf("endpoint params %v", ep.Attrs["params"])
		}
		if ev := pm.Evidence[0]; !ev.Valid(req) || !strings.Contains(ev.Snippet, c.field) {
			t.Errorf("evidence must point at the field name: %+v", ev)
		}
	}
	if fs, _ := strongAsset("request", "r", []byte("PUT https://app.x.com/rest/wallet/balance HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{\"balance\":10,\"role\":{\"x\":1}}")); find(fs, model.Param, "https://app.x.com/rest/wallet/balance ⟶ x") != nil {
		t.Error("nested keys are named under their parent, never bare")
	}
}

// Nested JSON, arrays of objects, percent-encoded form names (jQuery's a[b]) and multipart parts:
// every field name is found, named per §10, with evidence on the bytes as sent.
func TestObservedBodyFieldsNested(t *testing.T) {
	for _, c := range []struct {
		ct, body string
		want     []string
	}{
		{"application/json", `{"user":{"name":"a","role":{"id":1}},"items":[{"sku":"x","qty":2},{"sku":"y","note":null}],"tags":["a"],"e\"q":1,"a":{"b":{"c":{"d":{"e":1}}}}}`,
			[]string{"a", "a.b", "a.b.c", "a.b.c.d", "items", "items[].note", "items[].qty", "items[].sku", "tags", "user", "user.name", "user.role", "user.role.id"}},
		{"application/json", `[{"id":1,"grid":[[{"x":1}]]}]`, []string{"[].grid", "[].grid[].x", "[].id"}},
		{"application/x-www-form-urlencoded", "model%5BHoTen%5D=a&model%5BNgaySinh%5D=&ids%5B%5D=1&ids%5B%5D=2&plain=1&&x+y=2", []string{"ids[]", "model[HoTen]", "model[NgaySinh]", "plain", "x y"}},
		{"multipart/form-data", "--b\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nhi\r\n--b\r\ncontent-disposition: form-data; name=\"file\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\nPNG\r\n--b--\r\n", []string{"file", "title"}},
	} {
		req := []byte("POST https://app.x.com/api/save HTTP/1.1\r\nContent-Type: " + c.ct + "; boundary=b\r\n\r\n" + c.body)
		fs, _ := strongAsset("request", "r", req)
		var got []string
		for _, f := range fs {
			if f.Kind == model.Param {
				got = append(got, strings.TrimPrefix(f.Identity, "https://app.x.com/api/save ⟶ "))
				if !f.Evidence[0].Valid(req) {
					t.Errorf("%s: invalid evidence", f.Identity)
				}
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got  %v\n want %v", c.ct, got, c.want)
		}
	}
	if fs, _ := strongAsset("request", "r", []byte("POST https://app.x.com/a HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{\"a\":")); len(fs) == 0 || len(fs[0].Attrs["params"].([]string)) != 0 {
		t.Error("malformed JSON: endpoint kept, no fields")
	}
}

// jQuery data that jsluice cannot read (a variable, JSON.stringify): keys come from the nearest
// declaration in the same function, never from another function's variable of the same name.
func TestJQueryDataVariable(t *testing.T) {
	src := []byte(`function a(l){var tmp={pLanguage:l,pTheme:1};$.ajax({type:'POST',url:'/SV/CapNhat',data:JSON.stringify(tmp),contentType:'application/json'})}
function b(){var param={pId:1};$.ajax({url:"/SV/ChiTiet",type:'POST',dataType:'html',data:param})}
function c(){var q={term:1};$.get("/SV/Tim",q)}
function d(){$.ajax({url:"/SV/Xoa",type:"POST",data:JSON.stringify({ids:[1]})})}
var tmp={leak:1};function e(){$.ajax({url:"/SV/Khac",type:"POST",data:tmp})}
function f(){$.ajax({url:"/SV/Lit",type:"POST",data:{x:1}})}
function g(){var send={Guid:1,IDDot:2};$.confirm({buttons:{ok:{action:function(e){$.ajax({url:"/SV/Gui",type:"POST",data:send})}}}})}
function h(){var send={wrong:1};$.confirm({action:function(send){$.ajax({url:"/SV/Param",type:"POST",data:send})}})}
function k(){var send={wrong:1};$.confirm({action:function(){$.ajax({url:"/SV/Hoist",type:"POST",data:send});var send=x()}})}`)
	fs, _ := strongAsset("js", "h", src)
	for ep, want := range map[string][]string{
		"/SV/CapNhat": {"pLanguage", "pTheme"}, "/SV/ChiTiet": {"pId"}, "/SV/Tim": {"term"},
		"/SV/Xoa": {"ids"}, "/SV/Khac": {}, "/SV/Lit": {"x"},
		"/SV/Gui": {"Guid", "IDDot"}, "/SV/Param": {}, "/SV/Hoist": {},
	} {
		e := find(fs, model.Endpoint, ep)
		if e == nil {
			t.Errorf("missing %s; got %v", ep, ids(fs))
			continue
		}
		if got := e.Attrs["params"].([]string); !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("%s params %v, want %v", ep, got, want)
		}
	}
	if p := find(fs, model.Param, "/SV/CapNhat ⟶ pLanguage"); p == nil || p.Attrs["location"].([]string)[0] != "body" {
		t.Error("data key is a body param")
	}
	if p := find(fs, model.Param, "/SV/Tim ⟶ term"); p == nil || p.Attrs["location"].([]string)[0] != "query" {
		t.Error("$.get data key is a query param")
	}
}

func TestInlineAndSourcemap(t *testing.T) {
	_, ds := strongAsset("html", "h", []byte(`<script src="/a.js"></script><script>fetch("/api/x")</script><script> </script>`))
	if len(ds) != 1 || string(ds[0].Body) != `fetch("/api/x")` || ds[0].Transform != "inline" {
		t.Fatalf("inline: %+v", ds)
	}
	_, ds = strongAsset("map", "m", []byte(`{"sources":["src/api.ts","node_modules/lodash/x.js"],"sourcesContent":["fetch('/api/y')","lib()"]}`))
	if len(ds) != 1 || ds[0].Transform != "sourcemap" {
		t.Fatalf("sourcemap: %+v", ds)
	}
}

func TestConstConcat(t *testing.T) {
	src := []byte("const og=\"identity/\",sg={LOGIN:\"api/auth/login\",POSTS:\"api/v2/posts/\"};" +
		"function f(t){fetch(og+sg.LOGIN,{method:\"POST\"});g(og+sg.POSTS+t)}" +
		"class S{hostServer=L.hostServer;host=this.hostServer+`/api/Users`;" +
		"find(e){return this.http.get(this.host+`/${e}`)}all(){return this.http.get(this.host)}" +
		"login(){return this.http.post(`${this.host}/login`,{})}}" +
		"function h(e){let og=1;return e+\"/x\"}") // og redeclared: must no longer fold
	fs, _ := strongAsset("js", "h", src)
	for _, id := range []string{"/api/Users", "/api/Users/{}", "/api/Users/login"} {
		if find(fs, model.Endpoint, "?"+id) == nil {
			t.Errorf("missing ?%s; got %v", id, ids(fs))
		}
	}
	if find(fs, model.Endpoint, "/identity/api/auth/login") != nil {
		t.Error("og is declared twice: folding it would guess across scopes")
	}
	for _, f := range fs {
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: invalid evidence", f.Identity)
			}
		}
	}
	// Unique names fold.
	fs, _ = strongAsset("js", "h", []byte("const og=\"identity/\",sg={LOGIN:\"api/auth/login\"};fetch(og+sg.LOGIN,{method:\"POST\"})"))
	if f := find(fs, model.Endpoint, "/identity/api/auth/login"); f == nil {
		t.Errorf("crAPI-style constants not folded: %v", ids(fs))
	}
}

// Angular service (Juice wallet): the bare field is the URL, the call names the verb.
func TestMethodViaBareField(t *testing.T) {
	src := []byte("class W{hostServer=L.hostServer;host=this.hostServer+`/rest/wallet/balance`;" +
		"get(){return this.http.get(this.host).pipe(x)}put(t){return this.http.put(this.host,t)}" +
		"peek(){return cache.has(this.host)}}") // not a verb: adds nothing
	fs, _ := strongAsset("js", "h", src)
	e := find(fs, model.Endpoint, "?/rest/wallet/balance")
	if e == nil {
		t.Fatalf("missing endpoint: %v", ids(fs))
	}
	if got := strings.Join(e.Attrs["methods"].([]string), ","); got != "GET,PUT" {
		t.Errorf("methods %q, want GET,PUT", got)
	}
	for _, ev := range e.Evidence {
		if !ev.Valid(src) {
			t.Errorf("invalid evidence %+v", ev)
		}
	}
}

// The URL sits in a local variable; only the call carries the method.
func TestMethodViaLocalVariable(t *testing.T) {
	src := []byte(`const og="identity/",sg={LOGIN:"api/auth/login"};` +
		`async function a(){const e=og+sg.LOGIN;return fetch(e,{method:"POST"})}` +
		`function b(){const e="/api/v2/orders/"+id;return this.http.delete(e)}` +
		`function c(){let e="/api/v2/profile";if(x){return api.put(e,body)}}` +
		`function d(){const e="/api/v2/cache";return store.get(k)}` + // k undeclared: nothing
		`function f(e){return axios.post(e,{})}`) // parameter, no declaration: nothing
	fs, _ := strongAsset("js", "h", src)
	want := map[string]string{"/identity/api/auth/login": "POST", "/api/v2/orders/{}": "DELETE", "/api/v2/profile": "PUT"}
	for id, m := range want {
		f := find(fs, model.Endpoint, id)
		if f == nil {
			t.Errorf("missing %s; got %v", id, ids(fs))
			continue
		}
		if ms := f.Attrs["methods"].([]string); len(ms) != 1 || ms[0] != m {
			t.Errorf("%s methods=%v want %s", id, ms, m)
		}
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: invalid evidence", id)
			}
		}
	}
	if f := find(fs, model.Endpoint, "/api/v2/cache"); f != nil && len(f.Attrs["methods"].([]string)) > 0 {
		t.Errorf("cache got a method from an unrelated call: %v", f.Attrs["methods"])
	}
}

func TestFoldReplace(t *testing.T) {
	src := []byte(`const og="identity/",sg={GET_VIDEO:"api/v2/user/videos/<videoId>",VIN:"api/v/<vin>/s/<vin>"};` +
		`function a(n){const e=og+sg.GET_VIDEO.replace("<videoId>",n);return fetch(e,{method:"GET"})}` +
		`function b(n){return fetch(og+sg.VIN.replaceAll("<vin>",n))}` +
		`function c(n){return fetch(og+sg.GET_VIDEO.replace(/<videoId>/,n))}` + // regex: not folded
		`function d(n){const e=og+sg.GET_VIDEO.replace(/<videoId>/,n)+"/comments";return fetch(e,{method:"PUT"})}`)
	fs, _ := strongAsset("js", "h", src)
	for _, id := range []string{"/identity/api/v2/user/videos/{}", "/identity/api/v/{}/s/{}"} {
		if find(fs, model.Endpoint, id) == nil {
			t.Errorf("missing %s; got %v", id, ids(fs))
		}
	}
	for _, id := range []string{"/identity/{}", "/identity", "/identity/comments", "/identity/{}/comments"} {
		if find(fs, model.Endpoint, id) != nil {
			t.Errorf("replace call collapsed to %s", id)
		}
	}
}

func TestLocalReplaceCall(t *testing.T) {
	src := []byte(`const lg="community/",sg={POST:"api/v2/posts/<postId>",C:"api/v2/posts/<postId>/comment"};` +
		`function*a(r){const e=lg+sg.POST;yield fetch(e.replace("<postId>",r),{method:"GET"})}` +
		`function*b(r){const e=lg+sg.C;yield fetch(e.replace("<postId>",r),{method:"POST"})}` +
		`function o(){const u="/outer/api/x";return function c(r){return fetch(u.replace("x",r),{method:"PUT"})}}` +
		`function p(){let u=1}`) // u declared twice; the one in c's outer function is not trusted
	fs, _ := strongAsset("js", "h", src)
	for id, m := range map[string]string{"/community/api/v2/posts/{}": "GET", "/community/api/v2/posts/{}/comment": "POST"} {
		f := find(fs, model.Endpoint, id)
		if f == nil {
			t.Errorf("missing %s; got %v", id, ids(fs))
			continue
		}
		if ms := f.Attrs["methods"].([]string); len(ms) != 1 || ms[0] != m {
			t.Errorf("%s methods=%v want %s", id, ms, m)
		}
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: invalid evidence", id)
			}
		}
	}
	if f := find(fs, model.Endpoint, "/outer/api/{}"); f != nil {
		t.Errorf("folded a local from an outer function")
	}
}

func TestBaseAndNoise(t *testing.T) {
	src := []byte(`class U{hostServer=L$.hostServer;host=this.hostServer+` + "`/rest/products`" + `;` +
		`whoAmI(e){let t=e?` + "`?fields=${e}`:``" + `;return this.http.get(this.hostServer+` + "`/rest/user/whoami`" + `+t)}` +
		`get(t){return this.http.get(` + "`${this.host}/${t}/reviews`" + `)}}` +
		`up=new Us({url:L$.hostServer+` + "`/file-upload`" + `});` +
		`u.replace(` + "`/v3/`,`/ws/v3/`" + `);x.createUri(` + "`https`" + `);` +
		`o=t.protocol+"//"+t.host`)
	fs, _ := strongAsset("js", "h", src)
	got := map[string]bool{}
	for _, f := range fs {
		if f.Kind == model.Endpoint {
			got[f.Identity] = true
		}
	}
	for _, id := range []string{"?/rest/user/whoami", "?/rest/products/{}/reviews", "?/file-upload"} {
		if !got[id] {
			t.Errorf("missing %s; got %v", id, ids(fs))
		}
	}
	for _, id := range []string{"?/rest/user/whoami{}", "?/{}/reviews", "?/rest/products", "?/v3", "?/ws/v3", "?/https", "/v3", "/https", "?/{}"} {
		if got[id] {
			t.Errorf("noise %s; got %v", id, ids(fs))
		}
	}
}

func TestFoldKeepsJsluiceParams(t *testing.T) {
	src := []byte("class P{hostServer=L$.hostServer;search(t){return this.http.get(`${this.hostServer}/rest/products/search?q=${t}`)}}")
	fs, _ := strongAsset("js", "h", src)
	f := find(fs, model.Endpoint, "?/rest/products/search")
	if f == nil {
		t.Fatalf("missing; got %v", ids(fs))
	}
	if ps := f.Attrs["params"].([]string); len(ps) != 1 || ps[0] != "q" {
		t.Errorf("params=%v want [q]", ps)
	}
}

// A literal credential in a URL query becomes a secret (so it is masked); a dynamic value,
// a short one or an ordinary param does not.
func TestURLCredential(t *testing.T) {
	src := []byte(`fetch("https://app.x.com/api/v1/data?apikey=k3yV4lue9Q&page=12345678");
fetch("/api/v1/me?token="+t);
fetch("/api/v1/list?auth=on");`)
	fs, _ := strongAsset("js", "h", src)
	var got []string
	for _, f := range fs {
		if f.Kind == model.Secret {
			got = append(got, f.Identity)
			if ev := f.Evidence[0]; ev.Snippet != "k3yV4lue9Q" || string(src[ev.Offset:ev.Offset+ev.Length]) != ev.Snippet {
				t.Errorf("evidence %+v", ev)
			}
		}
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "url_credential:") {
		t.Fatalf("secrets %v", got)
	}
}

// A concatenated URL passed straight to this.http.get/post keeps its method (not just the
// local-variable form). Juice Shop: this.http.get(hostServer+"/rest/user/change-password?…").
func TestMethodViaConcatCall(t *testing.T) {
	src := []byte(`function a(e){return this.http.get(env.apiUrl+"/rest/user/change-password?current="+e.current+"&new="+e.new)}` +
		`function b(o){return this.http.post(env.apiUrl+"/api/Things",o)}`)
	fs, _ := strongAsset("js", "h", src)
	for _, w := range []struct{ id, method string }{
		{"?/rest/user/change-password", "GET"},
		{"?/api/Things", "POST"},
	} {
		e := find(fs, model.Endpoint, w.id)
		if e == nil {
			t.Fatalf("missing %s: %+v", w.id, fs)
		}
		if ms, _ := model.Strings(e.Attrs["methods"]); len(ms) != 1 || ms[0] != w.method {
			t.Errorf("%s methods = %v, want [%s]", w.id, e.Attrs["methods"], w.method)
		}
	}
}
