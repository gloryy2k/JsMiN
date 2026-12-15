package analyze

import (
	"strings"
	"testing"

	"jsmin/internal/model"
)

// Fake values are built at run time so no token-shaped literal sits in the repo.
func TestPrefixSecrets(t *testing.T) {
	r := strings.Repeat
	samples := map[string]string{
		"stripesecret":      "sk_" + "live_" + r("a1", 12),
		"stripetest":        "rk_" + "test_" + r("b2", 12),
		"stripepublishable": "pk_" + "live_" + r("c3", 12),
		"githubtoken":       "gh" + "p_" + r("d", 36),
		"gitlabtoken":       "gl" + "pat-" + r("e", 20),
		"npmtoken":          "np" + "m_" + r("f", 36),
		"slacktoken":        "xo" + "xb-" + r("1", 12),
		"slackwebhook":      "https://hooks.slack.com/services/" + "T" + r("A", 8) + "/B" + r("B", 8) + "/" + r("x", 24),
		"sentrydsn":         "https://" + r("a", 32) + "@o1.ingest.sentry.io/12",
		"mapboxsecret":      "sk" + ".eyJ" + r("u", 24) + "." + r("v", 22),
		"mapboxpublic":      "pk" + ".eyJ" + r("u", 24) + "." + r("w", 22),
		"sendgridkey":       "S" + "G." + r("g", 22) + "." + r("h", 43),
		"mailgunkey":        "ke" + "y-" + r("0", 32),
		"googleoauthsecret": "GOC" + "SPX-" + r("i", 28),
		"openaikey":         "sk" + "-proj-" + r("j", 48),
		"anthropickey":      "sk" + "-ant-api03-" + r("k", 90),
		"telegrambot":       "123456789:A" + "A" + r("l", 33),
		"shopifytoken":      "shp" + "at_" + r("a", 32),
		"azurestoragekey":   r("m", 86) + "==",
		"privatekey":        "-----BEGIN RSA " + "PRIVATE KEY-----",
		"awsaccesskey":      "AKI" + "A" + r("Q", 16),
	}
	var src strings.Builder
	i := 0
	for kind, v := range samples {
		if kind == "azurestoragekey" {
			v = "DefaultEndpointsProtocol=https;AccountName=x;AccountKey=" + v
		}
		src.WriteString("const v" + string(rune('a'+i%26)) + "=\"" + v + "\";\n")
		i++
	}
	body := []byte(src.String())
	fs, _ := strongAsset("js", "h", body)
	got, byValue := map[string]model.Finding{}, map[string]bool{}
	for _, f := range fs {
		if f.Kind == model.Secret {
			got[strings.SplitN(f.Identity, ":", 2)[0]] = f
			byValue[f.Evidence[0].Snippet] = true
			for _, e := range f.Evidence {
				if !e.Valid(body) {
					t.Errorf("%s: invalid evidence", f.Identity)
				}
			}
		}
	}
	for kind, v := range samples {
		f, ok := got[kind]
		if kind == "awsaccesskey" || kind == "githubtoken" { // jsluice finds and names these
			if !byValue[v] {
				t.Errorf("%s lost", kind)
			}
			continue
		}
		if !ok {
			t.Errorf("missing %s (%s)", kind, v[:10])
			continue
		}
		if f.Evidence[0].Snippet != v {
			t.Errorf("%s: value %q", kind, f.Evidence[0].Snippet)
		}
		public := f.Attrs["is_public_by_design"].(bool)
		if want := kind == "stripepublishable" || kind == "sentrydsn" || kind == "mapboxpublic"; public != want {
			t.Errorf("%s: public=%v", kind, public)
		}
	}
	perValue := map[string]int{}
	for _, f := range fs {
		if f.Kind == model.Secret {
			perValue[f.Evidence[0].Snippet]++
		}
	}
	for v, n := range perValue {
		if n != 1 {
			t.Errorf("one secret per value (jsluice and the table must not both add it): %s x%d", v[:8], n)
		}
	}
	html := []byte(`<div data-stripe="` + samples["stripepublishable"] + `"></div>`)
	if hs, _ := strongAsset("html", "p", html); len(hs) != 1 || hs[0].Kind != model.Secret || !hs[0].Evidence[0].Valid(html) {
		t.Errorf("secret in an HTML attribute: %v", ids(hs))
	}
	// Words that look close must not match.
	quiet := []byte(`const a="sk_live_short",b="key-notHex",c="SG.short.short",d="glpat-x";`)
	if fs, _ := strongAsset("js", "q", quiet); len(fs) != 0 {
		t.Errorf("noise: %v", ids(fs))
	}
}
