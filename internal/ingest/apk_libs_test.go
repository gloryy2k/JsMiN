package ingest

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// Library version files of an APK become one listing; other files do not.
func TestAPKLibVersions(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range map[string]string{
		"META-INF/androidx.core_core.version":                   "1.9.0\n",
		"META-INF/com.google.android.material_material.version": "1.6.1",
		"META-INF/MANIFEST.MF":                                  "Manifest-Version: 1.0",
		"play-services-basement.properties":                     "version=18.1.0\nclient=play-services-basement\nfirebase-annotations_client=firebase-annotations\n",
		"res/raw/x.properties":                                  "version=9",
		"classes.dex":                                           "dex",
	} {
		w, _ := z.Create(name)
		w.Write([]byte(body))
	}
	z.Close()
	es, err := apkAssets("base.apk", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	var meta []Entry
	for _, e := range es {
		if e.Kind == "apkmeta" {
			meta = append(meta, e)
		}
	}
	want := "META-INF/androidx.core_core.version 1.9.0\nMETA-INF/com.google.android.material_material.version 1.6.1\n" +
		"play-services-basement.properties version=18.1.0 client=play-services-basement firebase-annotations_client=firebase-annotations\n"
	if len(meta) != 1 || string(meta[0].Body) != want || !strings.HasPrefix(meta[0].URL, "apk://base.apk/") {
		t.Fatalf("listing:\n%v", meta)
	}
}
