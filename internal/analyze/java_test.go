package analyze

import (
	"strings"
	"testing"

	"jsmin/internal/model"
)

func TestJavaRetrofitAndLiterals(t *testing.T) {
	src := []byte(`package com.acme.app.api;
public interface Api {
    @POST("api/v2/admin/users/{id}/role")
    Call<Void> setRole(@Path("id") String id, @Field("role") String role, @Query("audit") boolean a);

    @GET("/api/v2/orders")
    Call<List<Order>> orders(@Query("page") int page);

    @HTTP(method = "DELETE", path = "api/v2/cards/{cardId}", hasBody = true)
    Call<Void> del(@Path("cardId") String c);

    @GET
    Call<Void> dynamic(@Url String u);
}
class Cfg { static final String BASE = "https://staging-api.acme.com/mobile/v1/"; String ns = "http://schemas.android.com/apk/res/android";
  String k = "AKIAIOSFODNN7EXAMPLE"; }`)
	fs, _ := strongAsset("java", "h", src)
	role := find(fs, model.Endpoint, "/api/v2/admin/users/{}/role")
	if role == nil || role.Attrs["methods"].([]string)[0] != "POST" || role.Confidence < 0.8 {
		t.Fatalf("retrofit POST: %+v / %v", role, ids(fs))
	}
	if ps := role.Attrs["params"].([]string); strings.Join(ps, ",") != "audit,role" {
		t.Errorf("params %v", ps)
	}
	if find(fs, model.Param, "/api/v2/admin/users/{}/role ⟶ role") == nil || find(fs, model.Param, "/api/v2/orders ⟶ page") == nil {
		t.Error("params missing")
	}
	if d := find(fs, model.Endpoint, "/api/v2/cards/{}"); d == nil || d.Attrs["methods"].([]string)[0] != "DELETE" {
		t.Errorf("@HTTP: %v", ids(fs))
	}
	if find(fs, model.Endpoint, "https://staging-api.acme.com/mobile/v1") == nil || find(fs, model.Host, "staging-api.acme.com") == nil {
		t.Errorf("base URL literal: %v", ids(fs))
	}
	for _, f := range fs {
		if strings.Contains(f.Identity, "schemas.android.com") {
			t.Error("XML namespace taken as a host")
		}
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: bad evidence", f.Identity)
			}
		}
	}
	n := 0
	for _, f := range fs {
		if f.Kind == model.Secret {
			n++
		}
	}
	if n != 1 {
		t.Errorf("secrets: %d", n)
	}
}

func TestMaskHosts(t *testing.T) {
	body := []byte(`{"apk":{"sha256":"x"},"endpoints":["api.acme.com","Auth.Acme.com"],"framework":{"kind":"java"}}`)
	fs, _ := strongAsset("maskscan", "h", body)
	if find(fs, model.Host, "api.acme.com") == nil || find(fs, model.Host, "auth.acme.com") == nil {
		t.Fatalf("%v", ids(fs))
	}
}
