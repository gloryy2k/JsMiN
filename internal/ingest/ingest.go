// Package ingest reads captured traffic offline: Burp "Save items" XML, HAR, or a folder.
// It never touches the network (CLAUDE.md invariant #1).
package ingest

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http/httputil"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
)

const MaxBody = 50 << 20

// Entry is one request/response pair.
type Entry struct {
	URL, Method string
	Status      int
	Request     []byte // request line + headers + body, raw (RawRequest)
	ContentType string
	Body        []byte // decoded response body
	Time        time.Time
	Err         string // set when the body could not be decoded; the entry is partial
	Kind        string // set by sources that know it (apk, mask); else Classify decides
}

// Options for sources that run a sidecar (APK -> jadx).
type Options struct {
	Jadx    string        // jadx jar, its folder, or jadx-gui folder; else $JSMIN_JADX, else PATH
	Timeout time.Duration // per sidecar run
}

// Load reads a .har, a Burp .xml, or a directory of files. session identifies the input so
// importing it again is a no-op.
func Load(p string, o Options) (entries []Entry, source, session string, err error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, "", "", err
	}
	if st.IsDir() {
		entries, session, err = dir(p)
		return entries, "dir", session, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, "", "", err
	}
	session = hashHex(data)
	switch strings.ToLower(filepath.Ext(p)) {
	case ".har":
		entries, err = har(data)
		return entries, "har", session, err
	case ".xml":
		entries, err = burpXML(data)
		return entries, "burp-xml", session, err
	case ".apk":
		entries, session, err = apk(p, o)
		return entries, "apk", session, err
	case ".json":
		entries, err = maskScan(data)
		return entries, "mask", session, err
	}
	return nil, "", "", fmt.Errorf("unsupported input %q: want .har, Burp .xml, .apk, mask scan .json or a folder", p)
}

// Classify says which kind of asset a response body is, or "" to keep only metadata.
// JSON is kept only for static files: API responses carry user data and no code.
func Classify(rawURL, contentType string) string {
	ct := strings.ToLower(contentType)
	p := strings.ToLower(rawURL)
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	ext := path.Ext(p)
	switch {
	case ext == ".map" || strings.Contains(ct, "sourcemap"):
		return "map"
	case strings.Contains(ct, "javascript") || strings.Contains(ct, "ecmascript") || ext == ".js" || ext == ".mjs" || ext == ".cjs":
		return "js"
	case strings.Contains(ct, "text/html") || ext == ".html" || ext == ".htm":
		return "html"
	case ext == ".json" || ext == ".webmanifest":
		return "json"
	}
	return ""
}

// RawRequest is a request as stored: an absolute-URL request line (the identity keeps its
// origin), the headers and the body exactly as captured — Cookie, Authorization and tokens
// included (CLAUDE.md §10, 2026-12-14: stored raw, shown raw).
func RawRequest(method, target string, headers [][2]string, body []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\n", method, target)
	for _, h := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", h[0], h[1])
	}
	if len(body) > 0 {
		b.WriteString("\r\n")
		b.Write(body)
	}
	return b.Bytes()
}

// cutBody keeps a request body within MaxBody; over it the entry is partial, never cut in silence.
func cutBody(e *Entry, body []byte) []byte {
	if len(body) > MaxBody {
		e.Err = fmt.Sprintf("request body over %d MB: cut", MaxBody>>20)
		return body[:MaxBody]
	}
	return body
}

// --- HAR ---

func har(data []byte) ([]Entry, error) {
	var doc struct {
		Log struct {
			Entries []struct {
				Started string `json:"startedDateTime"`
				Request struct {
					Method   string `json:"method"`
					URL      string `json:"url"`
					Headers  []struct{ Name, Value string }
					PostData struct {
						Text string `json:"text"`
					} `json:"postData"`
				} `json:"request"`
				Response struct {
					Status  int `json:"status"`
					Content struct {
						MimeType string `json:"mimeType"`
						Text     string `json:"text"`
						Encoding string `json:"encoding"`
					} `json:"content"`
				} `json:"response"`
			} `json:"entries"`
		} `json:"log"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("HAR: %w", err)
	}
	var out []Entry
	for _, x := range doc.Log.Entries {
		e := Entry{URL: x.Request.URL, Method: strings.ToUpper(x.Request.Method), Status: x.Response.Status, ContentType: x.Response.Content.MimeType}
		e.Time, _ = time.Parse(time.RFC3339Nano, x.Started)
		var hs [][2]string
		for _, h := range x.Request.Headers {
			if !strings.HasPrefix(h.Name, ":") { // HTTP/2 pseudo-headers
				hs = append(hs, [2]string{h.Name, h.Value})
			}
		}
		e.Request = RawRequest(e.Method, e.URL, hs, cutBody(&e, []byte(x.Request.PostData.Text)))
		if x.Response.Content.Encoding == "base64" {
			b, err := base64.StdEncoding.DecodeString(x.Response.Content.Text)
			if err != nil {
				e.Err = "base64: " + err.Error()
			}
			e.Body = b
		} else {
			e.Body = []byte(x.Response.Content.Text)
		}
		out = append(out, e)
	}
	return out, nil
}

// --- Burp "Save items" XML ---

func burpXML(data []byte) ([]Entry, error) {
	var doc struct {
		Items []struct {
			Time     string  `xml:"time"`
			URL      string  `xml:"url"`
			Method   string  `xml:"method"`
			Status   int     `xml:"status"`
			Request  b64Text `xml:"request"`
			Response b64Text `xml:"response"`
		} `xml:"item"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("Burp XML: %w", err)
	}
	var out []Entry
	for _, it := range doc.Items {
		e := Entry{URL: it.URL, Method: strings.ToUpper(it.Method), Status: it.Status}
		e.Time, _ = time.Parse("Mon Jan 02 15:04:05 MST 2006", it.Time)
		req, err := it.Request.bytes()
		if err != nil {
			e.Err = "request: " + err.Error()
		}
		if line, hs, body := splitHead(req); line != "" {
			if f := strings.Fields(line); len(f) >= 2 {
				// Keep the absolute URL so the identity carries its origin.
				// shortcut: a chunked/gzip request body is kept as sent (rare from browsers); decode it when one shows up.
				e.Request = RawRequest(f[0], it.URL, hs, cutBody(&e, body))
			}
		}
		resp, err := it.Response.bytes()
		if err != nil {
			e.Err = "response: " + err.Error()
		}
		if len(resp) > 0 {
			ct, body, err := decodeResponse(resp)
			e.ContentType, e.Body = ct, body
			if err != nil {
				e.Err = err.Error()
			}
		}
		out = append(out, e)
	}
	return out, nil
}

type b64Text struct {
	B64  bool   `xml:"base64,attr"`
	Text string `xml:",chardata"`
}

func (t b64Text) bytes() ([]byte, error) {
	if !t.B64 {
		return []byte(t.Text), nil
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(t.Text))
}

// splitHead parses a raw HTTP message head. Done by hand: net/http rejects "HTTP/2" lines.
func splitHead(raw []byte) (first string, headers [][2]string, body []byte) {
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		head, body, _ = bytes.Cut(raw, []byte("\n\n"))
	}
	lines := strings.Split(strings.ReplaceAll(string(head), "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return "", nil, body
	}
	for _, l := range lines[1:] {
		if k, v, ok := strings.Cut(l, ":"); ok {
			headers = append(headers, [2]string{strings.TrimSpace(k), strings.TrimSpace(v)})
		}
	}
	return lines[0], headers, body
}

func header(hs [][2]string, name string) string {
	for _, h := range hs {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// decodeResponse undoes chunked transfer and gzip/deflate/br content encoding.
func decodeResponse(raw []byte) (contentType string, body []byte, err error) {
	_, hs, body := splitHead(raw)
	contentType = header(hs, "Content-Type")
	if strings.Contains(strings.ToLower(header(hs, "Transfer-Encoding")), "chunked") {
		b, e := readMax(httputil.NewChunkedReader(bufio.NewReader(bytes.NewReader(body))))
		if errors.Is(e, errTooBig) {
			return contentType, b, e
		} else if e != nil {
			return contentType, body, fmt.Errorf("chunked: %w", e)
		}
		body = b
	}
	var r io.Reader
	switch strings.ToLower(header(hs, "Content-Encoding")) {
	case "gzip", "x-gzip":
		zr, e := gzip.NewReader(bytes.NewReader(body))
		if e != nil {
			return contentType, body, fmt.Errorf("gzip: %w", e)
		}
		r = zr
	case "deflate":
		r = flate.NewReader(bytes.NewReader(body))
	case "br":
		r = brotli.NewReader(bytes.NewReader(body))
	default:
		return contentType, body, nil
	}
	b, e := readMax(r)
	if errors.Is(e, errTooBig) {
		return contentType, b, e
	} else if e != nil {
		return contentType, body, fmt.Errorf("content-encoding: %w", e)
	}
	return contentType, b, nil
}

var errTooBig = fmt.Errorf("decoded body over %d MB: cut there", MaxBody>>20)

// readMax reads at most MaxBody; a longer body is cut there and reported, never silently.
func readMax(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err == nil && len(b) > MaxBody {
		return b[:MaxBody], errTooBig
	}
	return b, err
}

func hashHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// --- folder ---

func dir(root string) ([]Entry, string, error) {
	var out []Entry
	var sig []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		u := "file:///" + filepath.ToSlash(rel)
		if Classify(u, "") == "" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxBody {
			out = append(out, Entry{URL: u, Method: "GET", Status: 200, Time: info.ModTime(),
				Err: fmt.Sprintf("file over %d MB: skipped", MaxBody>>20)})
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, Entry{URL: u, Method: "GET", Status: 200, Body: b, Time: info.ModTime()})
		sig = append(sig, rel+":"+hashHex(b))
		return nil
	})
	sort.Strings(sig)
	return out, hashHex([]byte(strings.Join(sig, "\n"))), err
}
