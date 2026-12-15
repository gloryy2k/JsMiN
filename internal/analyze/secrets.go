package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"

	"jsmin/internal/model"
)

type secretPattern struct {
	kind     string
	re       *regexp.Regexp // the value is group 1 when the pattern has one, else the whole match
	public   bool           // ships to clients by design (Google API keys, publishable keys, DSNs)
	interest float64        // 0 = default (0.8 secret, 0.2 public)
}

// prefixSecrets: secrets with a known shape, shared by JS and Android (data, not code). Kind names
// are part of the identity: never rename one. jsluice already finds AWS, Google and ghp_ in JS;
// a value it found is not added twice.
var prefixSecrets = []secretPattern{
	{kind: "awsaccesskey", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: "gcpkey", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), public: true},
	{kind: "stripesecret", re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{16,}\b`)},
	{kind: "stripetest", re: regexp.MustCompile(`\b(?:sk|rk)_test_[0-9A-Za-z]{16,}\b`), interest: 0.5},
	{kind: "stripepublishable", re: regexp.MustCompile(`\bpk_(?:live|test)_[0-9A-Za-z]{16,}\b`), public: true},
	{kind: "githubtoken", re: regexp.MustCompile(`\b(?:gh[pousr]_[0-9A-Za-z]{36}|github_pat_[0-9A-Za-z_]{60,})\b`)},
	{kind: "gitlabtoken", re: regexp.MustCompile(`\bglpat-[0-9A-Za-z_\-]{20,}\b`)},
	{kind: "npmtoken", re: regexp.MustCompile(`\bnpm_[0-9A-Za-z]{36}\b`)},
	{kind: "slacktoken", re: regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,}\b`)},
	{kind: "slackwebhook", re: regexp.MustCompile(`https://hooks\.slack\.com/services/T[0-9A-Z]+/B[0-9A-Z]+/[0-9A-Za-z]{16,}`)},
	{kind: "sentrydsn", re: regexp.MustCompile(`https://[0-9a-f]{32}@[0-9a-z.\-]+/[0-9]+`), public: true},
	{kind: "mapboxsecret", re: regexp.MustCompile(`\bsk\.eyJ[0-9A-Za-z_\-]{20,}\.[0-9A-Za-z_\-]{20,}`)},
	{kind: "mapboxpublic", re: regexp.MustCompile(`\bpk\.eyJ[0-9A-Za-z_\-]{20,}\.[0-9A-Za-z_\-]{20,}`), public: true},
	{kind: "sendgridkey", re: regexp.MustCompile(`\bSG\.[0-9A-Za-z_\-]{22}\.[0-9A-Za-z_\-]{43}\b`)},
	{kind: "mailgunkey", re: regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`)},
	{kind: "googleoauthsecret", re: regexp.MustCompile(`\bGOCSPX-[0-9A-Za-z_\-]{28}\b`)},
	{kind: "openaikey", re: regexp.MustCompile(`\bsk-(?:proj-[0-9A-Za-z_\-]{40,}|[0-9A-Za-z]{20}T3BlbkFJ[0-9A-Za-z]{20})`)},
	{kind: "anthropickey", re: regexp.MustCompile(`\bsk-ant-(?:api|admin)[0-9]{2}-[0-9A-Za-z_\-]{80,}`)},
	{kind: "telegrambot", re: regexp.MustCompile(`\b[0-9]{8,10}:AA[0-9A-Za-z_\-]{33}\b`)},
	{kind: "shopifytoken", re: regexp.MustCompile(`\bshp(?:at|ca|pa|ss)_[0-9a-fA-F]{32}\b`)},
	{kind: "azurestoragekey", re: regexp.MustCompile(`AccountKey=([0-9A-Za-z+/]{86}==)`)},
	{kind: "privatekey", re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |PGP |ENCRYPTED )?PRIVATE KEY(?: BLOCK)?-----`)},
}

// patternSecrets: every prefixSecrets match not already in have (values found by another rule).
func patternSecrets(hash string, body []byte, source, extractor string, have map[string]bool) []model.Finding {
	var fs []model.Finding
	for _, sp := range prefixSecrets {
		for _, m := range sp.re.FindAllSubmatchIndex(body, 50) {
			s, e := m[0], m[1]
			if len(m) > 2 && m[2] >= 0 {
				s, e = m[2], m[3]
			}
			val := string(body[s:e])
			if have[val] {
				continue
			}
			have[val] = true
			conf, intr := 0.8, 0.8
			if sp.public {
				conf, intr = 0.5, 0.2
			}
			if sp.interest > 0 {
				intr = sp.interest
			}
			sum := sha256.Sum256([]byte(val))
			fs = append(fs, model.Finding{
				Kind: model.Secret, Identity: sp.kind + ":" + hex.EncodeToString(sum[:])[:12],
				Attrs:    map[string]any{"prefix": val[:min(6, len(val))], "is_public_by_design": sp.public},
				Evidence: []model.Evidence{model.NewEvidence(hash, body, s, e-s, extractor)},
				Sources:  []string{source}, Confidence: conf, Interest: intr,
			})
		}
	}
	return fs
}
