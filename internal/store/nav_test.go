package store

import (
	"sort"
	"strings"
	"testing"

	"jsmin/internal/model"
)

func TestDropNavigation(t *testing.T) {
	ent := func(k model.Kind, id string, methods ...string) *Entity {
		ms := []any{} // the shape attrs have once decoded from the DB
		for _, m := range methods {
			ms = append(ms, m)
		}
		return &Entity{Finding: model.Finding{Kind: k, Identity: id, Attrs: map[string]any{"methods": ms}}}
	}
	byKey := map[string]*Entity{}
	for _, e := range []*Entity{
		ent(model.Route, "/dashboard"), ent(model.Route, "/orders"), ent(model.Route, "/address/edit/{}"), ent(model.Route, "/shop"),
		ent(model.Endpoint, "https://a.x/dashboard"),           // navigate("/dashboard"): dropped
		ent(model.Endpoint, "https://a.x/orders", "GET"),       // also called with a method: kept
		ent(model.Endpoint, "?/address/edit"),                  // "/address/edit/"+id: dropped
		ent(model.Param, "?/address/edit ⟶ tab"),               // its param: dropped
		ent(model.Endpoint, "https://a.x/shop"),                // only ever absolute: kept
		ent(model.Endpoint, "https://a.x/api/dashboard-stats"), // not a route: kept
	} {
		byKey[e.Key()] = e
	}
	rel := map[string]string{}
	for _, id := range []string{"https://a.x/dashboard", "https://a.x/orders", "?/address/edit", "https://a.x/api/dashboard-stats"} {
		rel[model.Finding{Kind: model.Endpoint, Identity: id}.Key()] = "/" + strings.SplitN(strings.TrimPrefix(strings.TrimPrefix(id, "?"), "https://a.x"), "/", 2)[1]
	}
	dropNavigation(byKey, rel)
	var got []string
	for _, e := range byKey {
		if e.Kind != model.Route {
			got = append(got, e.Identity)
		}
	}
	sort.Strings(got)
	if strings.Join(got, " ") != "https://a.x/api/dashboard-stats https://a.x/orders https://a.x/shop" {
		t.Fatal(got)
	}
}
