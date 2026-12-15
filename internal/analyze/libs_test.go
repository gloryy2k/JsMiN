package analyze

import (
	"testing"

	"jsmin/internal/model"
)

func TestLibs(t *testing.T) {
	body := []byte("/*! jQuery v3.5.1 | (c) OpenJS */\n/*!\n * Vue.js v2.6.14\n */\n" +
		"/** @license React\n * react.production.min.js */ exports.version=\"18.3.1\";\n" +
		"let i=e?[`ng-version`,`22.2.3`]:x; U=`FA \"5.15.4\"`; tu={bundleType:0,version:\"18.2.0\",rendererPackageName:\"react-dom\"}; t.version=\"1.0.0\";")
	got := map[string]string{}
	for _, f := range libs("h", body) {
		if !f.Evidence[0].Valid(body) {
			t.Fatalf("bad evidence %+v", f.Evidence[0])
		}
		v, _ := f.Attrs["versions"].([]string)
		got[f.Identity] = v[0]
	}
	want := map[string]string{"jquery": "3.5.1", "vue.js": "2.6.14", "react": "18.3.1", "angular": "22.2.3", "fontawesome": "5.15.4", "react-dom": "18.2.0"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q (all %v)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("extra libs: %v", got)
	}
	// Without the React anchor a bare version="x" names nothing.
	if fs := libs("h", []byte(`t.version="6.6.1"`)); len(fs) != 0 {
		t.Errorf("anchorless version matched: %+v", fs)
	}
}

func TestMapLibs(t *testing.T) {
	body := []byte(`{"version":3,"sources":["webpack://app/./node_modules/react-dom/cjs/a.js",` +
		`"webpack://app/./node_modules/react-dom/cjs/b.js","../node_modules/.pnpm/@mui+material@5.15.0_x/node_modules/@mui/material/Button.js",` +
		`"./src/App.js"],"sourcesContent":[]}`)
	fs := mapLibs("h", body)
	got := map[string][]string{}
	for _, f := range fs {
		if f.Kind != model.Lib || !f.Evidence[0].Valid(body) {
			t.Fatalf("bad finding %+v", f)
		}
		got[f.Identity], _ = f.Attrs["versions"].([]string)
	}
	if len(got) != 2 || len(got["react-dom"]) != 0 || len(got["@mui/material"]) != 1 || got["@mui/material"][0] != "5.15.0" {
		t.Errorf("got %v", got)
	}
}
