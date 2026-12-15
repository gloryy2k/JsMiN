package analyze

import (
	"regexp"
	"strings"

	"jsmin/internal/model"
)

// Lines of the "apkmeta" listing ingest builds from an APK (file name, a space, its content).
var (
	reVersionFile = regexp.MustCompile(`(?m)^META-INF/([a-z0-9][a-z0-9.-]*\.[a-z0-9.-]+)_([a-z0-9][a-z0-9_.-]*)\.version ([0-9][0-9A-Za-z.+-]*)$`)
	rePropsFile   = regexp.MustCompile(`(?m)^[\w.-]+\.properties .*$`)
	rePropVersion = regexp.MustCompile(`\bversion=([0-9][0-9A-Za-z.+-]*)`)
	rePropClient  = regexp.MustCompile(`\bclient=([a-z0-9][a-z0-9_.-]*)`)
)

// propGroups: the Maven group of a .properties client name (Google ships these two families).
var propGroups = []struct{ prefix, group string }{{"play-services-", "com.google.android.gms"}, {"firebase-", "com.google.firebase"}}

// apkLibs names Android libraries as Maven group:artifact, the name OSV knows them by.
func apkLibs(hash string, body []byte) []model.Finding {
	var fs []model.Finding
	for _, m := range reVersionFile.FindAllSubmatchIndex(body, -1) {
		name := string(body[m[2]:m[3]]) + ":" + string(body[m[4]:m[5]])
		fs = append(fs, libFinding(name, string(body[m[6]:m[7]]), hash, body, m[0], m[1], 0.8))
	}
	for _, m := range rePropsFile.FindAllIndex(body, -1) {
		line := string(body[m[0]:m[1]])
		v, c := rePropVersion.FindStringSubmatch(line), rePropClient.FindStringSubmatch(line)
		if v == nil || c == nil {
			continue
		}
		for _, g := range propGroups {
			if strings.HasPrefix(c[1], g.prefix) {
				fs = append(fs, libFinding(g.group+":"+c[1], v[1], hash, body, m[0], m[1], 0.8))
			}
		}
	}
	return fs
}
