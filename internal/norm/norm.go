// Package norm turns URLs seen in code or traffic into endpoint identities (CLAUDE.md §4).
// Policy is CONSERVATIVE: a segment becomes {} only when it is certainly a variable,
// because a wrong merge hides an endpoint while a missed one only adds a duplicate row.
package norm

import (
	"net/url"
	"regexp"
	"strings"
)

// Placeholder jsluice writes for a dynamic part of a URL.
const expr = "EXPR"

var (
	reVersion = regexp.MustCompile(`^v\d+(\.\d+)*$`)
	reInt     = regexp.MustCompile(`^\d+$`)
	reUUID    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reULID    = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	reHex     = regexp.MustCompile(`^[0-9a-fA-F]{16,}$`)
	reDate    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reEmail   = regexp.MustCompile(`^[^@/\s]+@[^@/\s]+\.[A-Za-z]{2,}$`)
	reJWT     = regexp.MustCompile(`^eyJ[\w-]+\.[\w-]+\.[\w-]*$`)
	reB64     = regexp.MustCompile(`^[A-Za-z0-9+/_-]{24,}={0,2}$`)
	reAlnum   = regexp.MustCompile(`^[A-Za-z0-9]{12,}$`)
	reExt     = regexp.MustCompile(`^(.+)\.([A-Za-z]{1,5})$`)
	reTmpl    = regexp.MustCompile(`\$\{[^}]*\}`)
	reDigit   = regexp.MustCompile(`\d`)
	reUpper   = regexp.MustCompile(`[A-Z]`)
	reLower   = regexp.MustCompile(`[a-z]`)
)

// Endpoint splits raw into origin and normalized path.
// origin is "scheme://host[:port]" (lowercase, default port dropped), "" for a relative
// URL, or "?" when the base is an unresolved expression. ok is false for non-HTTP URLs.
// kinds lists the type of each segment that became {} (int, uuid, expr…), in order.
func Endpoint(raw string) (origin, path string, kinds []string, ok bool) {
	s := strings.TrimSpace(raw)
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	lower := strings.ToLower(s)
	switch {
	case s == "":
		return "", "", nil, false
	case strings.HasPrefix(s, expr):
		origin, s = "?", strings.TrimPrefix(s, expr)
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"), strings.HasPrefix(s, "//"):
		scheme := "https"
		if strings.HasPrefix(lower, "http://") {
			scheme = "http"
		}
		rest := s[strings.Index(s, "//")+2:]
		host := rest
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			host, s = rest[:i], rest[i:]
		} else {
			s = "/"
		}
		host = strings.ToLower(host)
		host = strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[scheme])
		if host == "" || strings.Contains(host, strings.ToLower(expr)) || strings.ContainsAny(host, " ${}") {
			origin = "?"
		} else {
			origin = scheme + "://" + host
		}
	case strings.Contains(lower, ":") && !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, ":"):
		// mailto:, data:, javascript:, blob:, tel:, chrome-extension:… — and "host:port" fragments.
		return "", "", nil, false
	}
	if dec, err := url.PathUnescape(s); err == nil {
		s = dec
	}
	var segs []string
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." {
			continue
		}
		out, kind := Segment(seg)
		if kind != "" {
			kinds = append(kinds, kind)
		}
		segs = append(segs, out)
	}
	return origin, "/" + strings.Join(segs, "/"), kinds, true
}

// Segment normalizes one path segment; kind is non-empty when it became a placeholder.
func Segment(s string) (string, string) {
	switch {
	case s == expr, reTmpl.MatchString(s) && reTmpl.ReplaceAllString(s, "") == "":
		return "{}", "expr"
	case strings.HasPrefix(s, ":") && len(s) > 1, strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"),
		strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}"), strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") && len(s) > 2:
		return "{}", "param"
	case strings.Contains(s, expr) || reTmpl.MatchString(s):
		return reTmpl.ReplaceAllString(strings.ReplaceAll(s, expr, "{}"), "{}"), "expr"
	case reVersion.MatchString(s):
		return s, ""
	}
	if k := variable(s); k != "" {
		return "{}", k
	}
	if m := reExt.FindStringSubmatch(s); m != nil {
		if k := variable(m[1]); k != "" {
			return "{}." + m[2], k
		}
	}
	return s, ""
}

// variable reports which kind of certain variable s is, or "".
func variable(s string) string {
	switch {
	case reInt.MatchString(s):
		return "int"
	case reUUID.MatchString(s):
		return "uuid"
	case reULID.MatchString(s):
		return "ulid"
	case reHex.MatchString(s):
		return "hash"
	case reDate.MatchString(s):
		return "date"
	case reEmail.MatchString(s):
		return "email"
	case reJWT.MatchString(s):
		return "jwt"
	case reAlnum.MatchString(s) && len(reDigit.FindAllString(s, -1)) >= 2:
		return "token"
	// Mixed case + digit rules out hyphenated slugs such as "iphone-15-pro-max-256gb".
	case reB64.MatchString(s) && reDigit.MatchString(s) && reUpper.MatchString(s) && reLower.MatchString(s):
		return "base64"
	}
	return ""
}
