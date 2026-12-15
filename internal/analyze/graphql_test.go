package analyze

import (
	"slices"
	"testing"

	"jsmin/internal/model"
)

func TestGraphQLOps(t *testing.T) {
	src := []byte(`const Q=gql` + "`" + `
  query GetUser($id: ID!, $full: Boolean) @cached {
    viewer: user(id: $id) { name ... on Admin { secret } }
    settings { theme }
    ...RootFields
  }` + "`" + `;
const M="mutation DeleteUser($id:ID!){deleteUser(id:$id){ok}}";
const N="mutation\nUpdateRole($r: Role!) {\n  setRole(role: $r) { id }\n}";
const D={kind:"Document",definitions:[{kind:"OperationDefinition",operation:"subscription",name:{kind:"Name",value:"OnChat"}}]};
const prose="Run mutation testing (see docs) before release", anon="query { me { id } }";`)
	fs, _ := strongAsset("js", "h", src)
	want := map[string][2][]string{
		"query GetUser":       {{"full", "id"}, {"settings", "user"}},
		"mutation DeleteUser": {{"id"}, {"deleteUser"}},
		"mutation UpdateRole": {{"r"}, {"setRole"}},
		"subscription OnChat": {{}, {}},
	}
	got := map[string]model.Finding{}
	for _, f := range fs {
		if f.Kind == model.GraphQLOp {
			got[f.Identity] = f
			if !f.Evidence[0].Valid(src) {
				t.Errorf("%s: invalid evidence", f.Identity)
			}
		}
	}
	if len(got) != len(want) {
		t.Errorf("ops: %v", ids(fs))
	}
	for id, w := range want {
		f, ok := got[id]
		if !ok {
			t.Errorf("missing %s", id)
			continue
		}
		if v := f.Attrs["variables"].([]string); !slices.Equal(v, w[0]) && len(v)+len(w[0]) > 0 {
			t.Errorf("%s variables %v want %v", id, v, w[0])
		}
		if r := f.Attrs["root_fields"].([]string); !slices.Equal(r, w[1]) && len(r)+len(w[1]) > 0 {
			t.Errorf("%s root fields %v want %v", id, r, w[1])
		}
	}
	if got["mutation DeleteUser"].Interest <= got["query GetUser"].Interest {
		t.Error("a mutation that deletes ranks above a read")
	}
	if g, w := got["mutation UpdateRole"].Interest, interest("/UpdateRole/setRole", []string{"POST"}); g != w {
		t.Errorf("a mutation scores like a write: %.2f want %.2f", g, w)
	}

	req := []byte("POST https://app.x.com/graphql HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" +
		`{"operationName":"AddCard","variables":{"n":"1"},"query":"mutation AddCard($n: String!) {\n  addCard(number: $n) { id }\n}"}`)
	rs, _ := strongAsset("request", "r", req)
	f := find(rs, model.GraphQLOp, "mutation AddCard")
	if f == nil || f.Sources[0] != "observed" || f.Confidence < 0.9 || !f.Evidence[0].Valid(req) {
		t.Fatalf("observed op: %v", ids(rs))
	}
	if r := f.Attrs["root_fields"].([]string); len(r) != 1 || r[0] != "addCard" {
		t.Errorf("observed root fields %v", r)
	}
}
