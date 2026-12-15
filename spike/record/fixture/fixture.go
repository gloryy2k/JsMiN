// Package fixture serves a page that loads every kind of script `record` must catch.
// Each script carries a unique MARK_* string; a capture is complete when every marker is seen.
package fixture

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Markers that a complete capture must contain.
var Markers = []string{
	"MARK_EXTERNAL", "MARK_INLINE", "MARK_EVAL", "MARK_FUNC", "MARK_CHUNK",
	"MARK_WORKER", "MARK_WORKERDEP", "MARK_BLOBWORKER", "MARK_IFRAME", "MARK_OOPIF", "MARK_SW",
}

// Start runs two servers: the main site on 127.0.0.1 and a second site on localhost,
// so the iframe from it is cross-site and runs out of process (OOPIF).
func Start() (mainURL string, stop func(), err error) {
	other, err := serve(map[string]string{
		"/oopif.html": `<!doctype html><script>var MARK_OOPIF="MARK_OOPIF";</script>`,
	})
	if err != nil {
		return "", nil, err
	}
	otherURL := strings.Replace(other.url, "127.0.0.1", "localhost", 1)
	main, err := serve(map[string]string{
		"/": `<!doctype html><html><head>
<script src="/app.js"></script>
<script>window.MARK_INLINE="MARK_INLINE";</script>
</head><body>
<iframe src="/frame.html"></iframe>
<iframe src="` + otherURL + `/oopif.html"></iframe>
<script>
eval("window.MARK_EVAL='MARK_EVAL'");
new Function("window.MARK_FUNC='MARK_FUNC'")();
import('/chunk.js');
new Worker('/worker.js');
new Worker(URL.createObjectURL(new Blob(["self.MARK_BLOBWORKER='MARK_BLOBWORKER'"], {type: 'text/javascript'})));
navigator.serviceWorker.register('/sw.js');
fetch('/api/users/42');
fetch('/api/orders', {method: 'POST', body: '{"a":1}'});
</script></body></html>`,
		"/app.js":        `var MARK_EXTERNAL="MARK_EXTERNAL";`,
		"/chunk.js":      `export const MARK_CHUNK="MARK_CHUNK";`,
		"/worker.js":     `self.MARK_WORKER="MARK_WORKER"; importScripts('/worker-dep.js');`,
		"/worker-dep.js": `self.MARK_WORKERDEP="MARK_WORKERDEP";`,
		"/frame.html":    `<!doctype html><script>var MARK_IFRAME="MARK_IFRAME";</script>`,
		"/sw.js":         `self.MARK_SW="MARK_SW";`,
		"/api/users/42":  `{"id":42}`,
		"/api/orders":    `{"ok":true}`,
	})
	if err != nil {
		other.stop()
		return "", nil, err
	}
	return main.url + "/", func() { main.stop(); other.stop() }, nil
}

// Report prints which markers were captured, keyed by the target type they came from.
// found maps marker -> target types it was seen in. Returns how many markers are missing.
func Report(name string, found map[string][]string) int {
	missing := 0
	fmt.Printf("== %s\n", name)
	for _, m := range Markers {
		if t, ok := found[m]; ok {
			fmt.Printf("  OK   %-16s %v\n", m, t)
		} else {
			fmt.Printf("  MISS %s\n", m)
			missing++
		}
	}
	fmt.Printf("  => %d/%d markers\n", len(Markers)-missing, len(Markers))
	return missing
}

type server struct {
	url  string
	stop func()
}

func serve(files map[string]string) (server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return server{}, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".js"):
			w.Header().Set("Content-Type", "text/javascript")
		case strings.HasPrefix(r.URL.Path, "/api/"):
			w.Header().Set("Content-Type", "application/json")
		default:
			w.Header().Set("Content-Type", "text/html")
		}
		fmt.Fprint(w, body)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	return server{url: "http://" + ln.Addr().String(), stop: func() { srv.Close() }}, nil
}
