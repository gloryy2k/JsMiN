package analyze

import (
	"fmt"
	"testing"
)

func TestAPKLibs(t *testing.T) {
	body := []byte("META-INF/androidx.core_core.version 1.9.0\n" +
		"META-INF/kotlinx_coroutines_core.version 1.6.4\n" + // no dot in the group: not a Maven coordinate we can trust
		"META-INF/androidx.lifecycle_lifecycle-runtime.version task ':x' property 'version'\n" + // not a version
		"play-services-basement.properties version=18.1.0 client=play-services-basement\n" +
		"firebase-common.properties version=20.1.0 client=firebase-common\n" +
		"other.properties version=1.0 client=other\n")
	fs, _ := strongAsset("apkmeta", "h", body)
	got := map[string]string{}
	for _, f := range fs {
		if !f.Evidence[0].Valid(body) {
			t.Errorf("evidence: %v", f.Evidence[0])
		}
		got[f.Identity] = fmt.Sprint(f.Attrs["versions"])
	}
	want := map[string]string{"androidx.core:core": "[1.9.0]", "com.google.android.gms:play-services-basement": "[18.1.0]",
		"com.google.firebase:firebase-common": "[20.1.0]"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}
