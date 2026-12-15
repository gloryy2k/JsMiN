package ingest

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func TestBurpXMLDecodesAndKeepsRaw(t *testing.T) {
	req := "POST /static/app.js HTTP/2\r\nHost: app.x.com\r\nCookie: sid=SECRETCOOKIE\r\nAuthorization: Bearer SECRETTOKEN\r\nX-Api-Key: SECRETKEY\r\nAccept: */*\r\n\r\n{\"role\":\"admin\"}"
	js := `fetch("/api/users/1")`
	// chunked + gzip, as a proxy records it off the wire
	z := gz(js)
	var chunked bytes.Buffer
	chunked.WriteString(strings.ToUpper(strings.TrimLeft(hexLen(len(z)), "0")) + "\r\n")
	chunked.Write(z)
	chunked.WriteString("\r\n0\r\n\r\n")
	resp := append([]byte("HTTP/2 200 OK\r\nContent-Type: application/javascript\r\nContent-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n"), chunked.Bytes()...)
	xml := `<?xml version="1.0"?><items burpVersion="2026.1"><item>
<time>Tue Dec 08 10:47:25 ICT 2026</time>
<url><![CDATA[https://app.x.com/static/app.js]]></url>
<method><![CDATA[POST]]></method><status>200</status>
<request base64="true"><![CDATA[` + base64.StdEncoding.EncodeToString([]byte(req)) + `]]></request>
<response base64="true"><![CDATA[` + base64.StdEncoding.EncodeToString(resp) + `]]></response>
</item></items>`
	p := filepath.Join(t.TempDir(), "h.xml")
	os.WriteFile(p, []byte(xml), 0o600)

	es, source, session, err := Load(p, Options{})
	if err != nil || source != "burp-xml" || session == "" || len(es) != 1 {
		t.Fatalf("load: %v %q %q %d", err, source, session, len(es))
	}
	e := es[0]
	if e.Err != "" || string(e.Body) != js {
		t.Fatalf("body not decoded: err=%q body=%q", e.Err, e.Body)
	}
	if e.Method != "POST" || !strings.Contains(e.ContentType, "javascript") || e.Time.IsZero() {
		t.Fatalf("metadata: %+v", e)
	}
	// Stored raw (§10): absolute request line, every header value, then the body.
	want := "POST https://app.x.com/static/app.js HTTP/1.1\r\nHost: app.x.com\r\nCookie: sid=SECRETCOOKIE\r\n" +
		"Authorization: Bearer SECRETTOKEN\r\nX-Api-Key: SECRETKEY\r\nAccept: */*\r\n\r\n{\"role\":\"admin\"}"
	if string(e.Request) != want {
		t.Fatalf("request\n%q\nwant\n%q", e.Request, want)
	}
}

func hexLen(n int) string {
	const digits = "0123456789abcdef"
	s := ""
	for ; n > 0; n /= 16 {
		s = string(digits[n%16]) + s
	}
	return s
}

func TestHAR(t *testing.T) {
	har := `{"log":{"entries":[{"startedDateTime":"2026-12-01T10:00:00.000Z",
	 "request":{"method":"post","url":"https://app.x.com/api/orders","headers":[{"name":":authority","value":"app.x.com"},{"name":"Cookie","value":"sid=SECRET"}]},
	 "response":{"status":201,"content":{"mimeType":"application/json","text":"eyJvayI6dHJ1ZX0=","encoding":"base64"}}}]}}`
	p := filepath.Join(t.TempDir(), "a.har")
	os.WriteFile(p, []byte(har), 0o600)
	es, source, _, err := Load(p, Options{})
	if err != nil || source != "har" || len(es) != 1 {
		t.Fatal(err, source, len(es))
	}
	e := es[0]
	if e.Method != "POST" || string(e.Body) != `{"ok":true}` || !bytes.Contains(e.Request, []byte("Cookie: sid=SECRET")) || bytes.Contains(e.Request, []byte(":authority")) {
		t.Fatalf("%+v\n%s", e, e.Request)
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct{ url, ct, want string }{
		{"https://x/a.js?v=1", "", "js"},
		{"https://x/a", "application/javascript; charset=utf-8", "js"},
		{"https://x/a.js.map", "", "map"},
		{"https://x/", "text/html", "html"},
		{"https://x/manifest.json", "", "json"},
		{"https://x/api/users", "application/json", ""}, // API data is not kept
		{"https://x/logo.png", "image/png", ""},
	} {
		if got := Classify(c.url, c.ct); got != c.want {
			t.Errorf("Classify(%q,%q)=%q want %q", c.url, c.ct, got, c.want)
		}
	}
}

func TestHARKeepsRequestBody(t *testing.T) {
	har := `{"log":{"entries":[{"startedDateTime":"2026-12-01T10:00:00.000Z",` +
		`"request":{"method":"POST","url":"https://a.x.com/api/u?access_token=t0k","headers":[{"name":"Cookie","value":"sid=1"}],` +
		`"postData":{"mimeType":"application/json","text":"{\"isAdmin\":true}"}},"response":{"status":200,"content":{"mimeType":"application/json","text":"{}"}}}]}}`
	p := filepath.Join(t.TempDir(), "h.har")
	os.WriteFile(p, []byte(har), 0o600)
	es, _, _, err := Load(p, Options{})
	if err != nil || len(es) != 1 {
		t.Fatalf("load: %v %d", err, len(es))
	}
	want := "POST https://a.x.com/api/u?access_token=t0k HTTP/1.1\r\nCookie: sid=1\r\n\r\n{\"isAdmin\":true}"
	if string(es[0].Request) != want {
		t.Fatalf("request\n%q\nwant\n%q", es[0].Request, want)
	}
}

// Over MaxBody is reported on the entry (partial), never skipped or cut in silence.
func TestTooBigIsReported(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "ok.js"), []byte("x"), 0o600)
	f, _ := os.Create(filepath.Join(d, "huge.js"))
	f.Truncate(MaxBody + 1)
	f.Close()
	es, _, _, err := Load(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	errs := map[string]string{}
	for _, e := range es {
		errs[filepath.Base(e.URL)] = e.Err
	}
	if len(es) != 2 || errs["ok.js"] != "" || !strings.Contains(errs["huge.js"], "skipped") {
		t.Errorf("entries %v", errs)
	}

	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(bytes.Repeat([]byte("a"), MaxBody+10))
	w.Close()
	_, body, err := decodeResponse(append([]byte("HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\n"), gz.Bytes()...))
	if err == nil || len(body) != MaxBody {
		t.Errorf("gzip over the cap: err=%v len=%d", err, len(body))
	}
}
