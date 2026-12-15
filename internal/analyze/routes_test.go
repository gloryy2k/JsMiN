package analyze

import (
	"testing"

	"jsmin/internal/model"
)

func TestRoutes(t *testing.T) {
	src := []byte("const r=[{path:\"/admin/users\",element:x},{path:`address/edit/:addressId`,component:A,canActivate:[g]}," +
		"{path:\"**\",redirectTo:\"\"},{path:\"\",component:H},{path:'/x\",element:y}];var c={path:\"/tmp\"};")
	fs, _ := strongAsset("js", "h", src)
	a := find(fs, model.Route, "/admin/users")
	if a == nil || a.Attrs["framework"] != "react-router" || a.Interest < 0.2 {
		t.Fatalf("react route: %v", ids(fs))
	}
	if e := find(fs, model.Route, "/address/edit/{}"); e == nil || e.Attrs["framework"] != "angular" { // canActivate
		t.Errorf("angular route: %v", ids(fs))
	}
	n := 0
	for _, f := range fs {
		if f.Kind == model.Route {
			n++
			if !f.Evidence[0].Valid(src) {
				t.Errorf("%s bad evidence", f.Identity)
			}
		}
	}
	if n != 2 { // no catch-all, no index, no unpaired quotes, no bare {path:} without router key
		t.Errorf("routes %d: %v", n, ids(fs))
	}
}

func TestNestedRoutes(t *testing.T) {
	src := []byte("const r=[{path:`privacy-security`,component:dg,children:[{path:`privacy-policy`,component:_f}," +
		"{path:`data-export`,component:gf}]},{path:`chatbot`,component:ib,children:[{path:``,component:ab}," +
		"{path:`conversation/:id`,component:rb,children:[{path:\"edit\",element:E}]}]},{path:\"\",component:L,children:[{path:\"/top\",element:T}]}];")
	fs, _ := strongAsset("js", "h", src)
	var got []string
	for _, f := range fs {
		if f.Kind == model.Route {
			got = append(got, f.Identity)
			if !f.Evidence[0].Valid(src) {
				t.Errorf("%s bad evidence", f.Identity)
			}
		}
	}
	want := map[string]bool{"/privacy-security": true, "/privacy-security/privacy-policy": true, "/privacy-security/data-export": true,
		"/chatbot": true, "/chatbot/conversation/{}": true, "/chatbot/conversation/{}/edit": true, "/top": true}
	if len(got) != len(want) {
		t.Errorf("got %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("unexpected %s (all %v)", g, got)
		}
	}
}
