package ingest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"jsmin/internal/sidecar"
)

// JadxPin: the jadx line jsmin is tested with; another version still runs, flagged partial.
const JadxPin = "1.5."

// hermesMagic starts a Hermes bytecode bundle (RN): not JavaScript, not analyzed in v1.
var hermesMagic = []byte{0xc6, 0x1f, 0xbc, 0x03, 0xc1, 0x03, 0x19, 0x1f}

// apk reads an APK and the split APKs next to it (adb pull of `pm path`): JS/HTML bundled
// in assets go to the shared JS analyzer as they are; Java/Kotlin code comes from jadx.
func apk(p string, o Options) ([]Entry, string, error) {
	files := []string{p}
	if !strings.HasPrefix(strings.ToLower(filepath.Base(p)), "split") {
		splits, _ := filepath.Glob(filepath.Join(filepath.Dir(p), "split*.apk"))
		files = append(files, splits...)
	}
	var out []Entry
	var sig []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, "", err
		}
		sig = append(sig, hashHex(data))
		es, err := apkAssets(filepath.Base(f), data)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, es...)
	}
	sort.Strings(sig)
	out = append(out, jadx(files, o)...)
	return out, hashHex([]byte(strings.Join(sig, "\n"))), nil
}

func apkAssets(name string, data []byte) ([]Entry, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var out []Entry
	var vers []string
	for _, f := range zr.File {
		if line := libVersionFile(f); line != "" {
			vers = append(vers, line)
			continue
		}
		if !strings.HasPrefix(f.Name, "assets/") || f.UncompressedSize64 > MaxBody {
			continue
		}
		kind := Classify(f.Name, "")
		if strings.HasSuffix(f.Name, ".bundle") {
			kind = "js" // React Native: assets/index.android.bundle
		}
		if kind == "" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		e := Entry{URL: "apk://" + name + "/" + f.Name, Method: "GET", Kind: kind, Body: b, Time: f.Modified}
		if bytes.HasPrefix(b, hermesMagic) {
			e.Body, e.Kind = nil, ""
			e.Err = "Hermes bytecode bundle: not analyzed in v1"
		}
		out = append(out, e)
	}
	if len(vers) > 0 {
		// One listing per APK: the library files are tiny and often identical ("1.9.0"), and the
		// analyzer sees bytes, not file names. Each line keeps the file name next to its content.
		sort.Strings(vers)
		out = append(out, Entry{URL: "apk://" + name + "/META-INF (library versions)", Method: "GET", Kind: "apkmeta",
			Body: []byte(strings.Join(vers, "\n") + "\n")})
	}
	return out, nil
}

// libVersionFile: "path content" for the version files Gradle packs into an APK —
// META-INF/<group>_<artifact>.version (AndroidX, Material…) and <client>.properties at the root
// (Play services, Firebase). "" for any other file.
func libVersionFile(f *zip.File) string {
	isVer := strings.HasPrefix(f.Name, "META-INF/") && strings.HasSuffix(f.Name, ".version") && !strings.Contains(f.Name[9:], "/")
	isProp := !strings.Contains(f.Name, "/") && strings.HasSuffix(f.Name, ".properties")
	if !isVer && !isProp || f.UncompressedSize64 > 1024 {
		return ""
	}
	rc, err := f.Open()
	if err != nil {
		return ""
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	return f.Name + " " + strings.Join(strings.Fields(string(b)), " ")
}

// jadx decompiles the APKs and returns app sources worth reading plus manifest/resources.
// Any trouble becomes an Entry with Err (partial), never a silent empty result.
func jadx(apks []string, o Options) []Entry {
	note := func(msg string) []Entry { return []Entry{{URL: "jadx://", Err: msg}} }
	jar, err := FindJadx(o.Jadx)
	if err != nil {
		return note(err.Error() + ": Java/Kotlin code not analyzed")
	}
	var out []Entry
	if v, err := sidecar.Run(time.Minute, "", "java", "-cp", jar, "jadx.cli.JadxCLI", "--version"); err != nil {
		return note("java/jadx could not run: " + err.Error())
	} else if ver := strings.TrimSpace(v.Stdout); !strings.HasPrefix(lastLine(ver), JadxPin) {
		out = append(out, Entry{URL: "jadx://", Err: fmt.Sprintf("jadx %q is not the tested %sx line", lastLine(ver), JadxPin)})
	}
	dir, err := os.MkdirTemp("", "jsmin-jadx-")
	if err != nil {
		return note(err.Error())
	}
	defer os.RemoveAll(dir)
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 20 * time.Minute
	}
	args := append([]string{"-cp", jar, "jadx.cli.JadxCLI", "-d", dir, "--log-level", "error"}, apks...)
	res, err := sidecar.Run(timeout, "", "java", args...)
	switch {
	case err != nil:
		return note("jadx could not run: " + err.Error())
	case res.TimedOut:
		out = append(out, Entry{URL: "jadx://", Err: fmt.Sprintf("jadx timed out after %s: partial output used", timeout)})
	case res.ExitCode != 0:
		// jadx exits non-zero when some classes fail to decompile; the rest is still good.
		out = append(out, Entry{URL: "jadx://", Err: fmt.Sprintf("jadx exit %d (some code not decompiled): %s", res.ExitCode, lastLine(res.Stderr+res.Stdout))})
	}
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, dir+string(filepath.Separator)))
		kind := ""
		switch {
		case strings.HasPrefix(rel, "sources/") && strings.HasSuffix(rel, ".java") && !libraryCode(rel):
			kind = "java"
		case rel == "resources/AndroidManifest.xml", strings.HasPrefix(rel, "resources/res/values/strings"),
			strings.HasPrefix(rel, "resources/res/xml/"):
			kind = "xml"
		default:
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) > MaxBody || (kind == "java" && !reWorthReading.Match(b)) {
			return nil
		}
		n++
		out = append(out, Entry{URL: "jadx://" + rel, Method: "GET", Kind: kind, Body: b})
		return nil
	})
	if n == 0 {
		out = append(out, Entry{URL: "jadx://", Err: "jadx produced no readable app code"})
	}
	return out
}

// Only files that can yield a finding are kept; the rest of an app is thousands of files.
var reWorthReading = regexp.MustCompile(`@(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS|HTTP)\(|"https?://|AKIA[0-9A-Z]{16}|AIza|sk_live_|\.url\(|baseUrl\(`)

var libPrefixes = []string{"android/", "androidx/", "kotlin/", "kotlinx/", "java/", "javax/", "com/google/",
	"com/android/", "okhttp3/", "okio/", "retrofit2/", "io/reactivex/", "rx/", "com/squareup/", "com/facebook/",
	"org/intellij/", "org/jetbrains/", "dagger/", "com/bumptech/", "io/sentry/", "com/fasterxml/", "org/apache/",
	"org/json/", "com/airbnb/", "com/firebase/", "io/grpc/", "org/chromium/", "com/microsoft/"}

func libraryCode(rel string) bool {
	p := strings.TrimPrefix(rel, "sources/")
	for _, l := range libPrefixes {
		if strings.HasPrefix(p, l) {
			return true
		}
	}
	return false
}

// FindJadx accepts a jadx(-gui) folder, its lib folder, a jar, or a launcher, and returns
// the *-all.jar: jsmin runs `java -cp jar jadx.cli.JadxCLI` (one process, no wrapper).
func FindJadx(hint string) (string, error) {
	for _, h := range []string{hint, os.Getenv("JSMIN_JADX")} {
		if h != "" {
			return jarIn(h)
		}
	}
	for _, name := range []string{"jadx", "jadx-gui"} {
		if p, err := exec.LookPath(name); err == nil {
			return jarIn(filepath.Dir(p))
		}
	}
	return "", errors.New("jadx not found (pass --jadx <jadx or jadx-gui folder> or set JSMIN_JADX)")
}

func jarIn(h string) (string, error) {
	st, err := os.Stat(h)
	if err != nil {
		return "", fmt.Errorf("jadx: %w", err)
	}
	if !st.IsDir() {
		if strings.HasSuffix(strings.ToLower(h), ".jar") {
			return h, nil
		}
		h = filepath.Dir(h)
	}
	for _, pat := range []string{"*-all.jar", "lib/*-all.jar", "../lib/*-all.jar"} {
		if m, _ := filepath.Glob(filepath.Join(h, pat)); len(m) > 0 {
			sort.Strings(m)
			return m[len(m)-1], nil
		}
	}
	return "", fmt.Errorf("no jadx *-all.jar under %s", h)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// maskScan reads `mask scan <pkg> --json` (MASK docs/CONTRACTS.md): kept whole as one
// asset; the analyzer takes the hosts MASK found. jsmin does not redo MASK's detection.
func maskScan(data []byte) ([]Entry, error) {
	var env struct {
		Command string          `json:"command"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil || env.Command != "scan" || len(env.Data) == 0 {
		return nil, errors.New("a .json input must be the output of `mask scan <pkg> --json`")
	}
	var d struct {
		Manifest struct {
			Package string `json:"package"`
		} `json:"manifest"`
	}
	json.Unmarshal(env.Data, &d)
	return []Entry{{URL: "mask://scan/" + path.Clean("/" + d.Manifest.Package)[1:], Method: "GET", Kind: "maskscan", Body: env.Data}}, nil
}
