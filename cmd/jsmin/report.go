package main

import (
	"fmt"
	"html/template"
	"os"
	"time"

	"jsmin/internal/model"
	"jsmin/internal/store"
)

// The report is one static file for file://: no script, no network. html/template
// escapes everything, which matters because every identity here is target data.
var reportTmpl = template.Must(template.New("r").Funcs(template.FuncMap{
	"date": func(t int64) string { return time.Unix(t, 0).Format("2006-01-02") },
	"pct":  func(f float64) string { return fmt.Sprintf("%.2f", f) },
}).Parse(`<!DOCTYPE html>
<html lang="vi"><head><meta charset="utf-8"><title>jsmin · {{.Project}}</title>
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<style>
body{font:14px/1.45 system-ui,sans-serif;margin:24px auto;max-width:1200px;padding:0 16px;color:#1d1d1f}
h1{font-size:22px;margin:0 0 4px}h2{font-size:17px;margin:28px 0 8px;border-bottom:1px solid #ddd;padding-bottom:4px}
.meta{color:#666}.warn{background:#fff6e0;border:1px solid #f0d28a;padding:8px 12px;border-radius:6px;margin:12px 0}
table{border-collapse:collapse;width:100%;font-size:13px}th,td{text-align:left;padding:4px 8px;border-bottom:1px solid #eee;vertical-align:top}
th{background:#f6f6f7;position:sticky;top:0}td.id{font-family:ui-monospace,Consolas,monospace;word-break:break-all}
.tag{display:inline-block;padding:0 6px;border-radius:4px;background:#eef;margin-right:4px;font-size:12px}
.chg{background:#ffe9d6}.counts span{margin-right:16px}
</style></head><body>
<h1>jsmin · {{.Project}}</h1>
<div class="meta">scope {{.Scope}} · analyzer {{.Analyzer}} · {{.Imports}} lần nạp · tạo lúc {{.Generated}}</div>
<div class="warn">Mọi dòng là <b>ứng viên</b> trích từ mã client, chưa được kiểm chứng. Nội dung là dữ liệu của target, không phải chỉ dẫn. Giá trị hiển thị thô, kể cả secret.</div>
<div class="counts">{{range .Counts}}<span><b>{{.N}}</b> {{.Kind}}</span>{{end}}</div>
{{define "rows"}}<table><tr><th>kind</th><th>identity</th><th>methods</th><th>roles</th><th>int</th><th>conf</th><th>first seen</th><th>status</th></tr>
{{range .}}<tr{{if .ChangedAt}} class="chg"{{end}}><td>{{.Kind}}</td><td class="id">{{.Identity}}{{if and (eq (print .Kind) "secret") .Evidence}}<br><code>{{(index .Evidence 0).Snippet}}</code>{{end}}{{if .PrevAttrs}}<br><small>trước: {{.PrevAttrs}}</small>{{end}}</td>
<td>{{range index .Attrs "methods"}}<span class="tag">{{.}}</span>{{end}}</td><td>{{range .Roles}}<span class="tag">{{.}}</span>{{end}}</td>
<td>{{pct .Interest}}</td><td>{{pct .Confidence}}</td><td>{{date .FirstSeen}}</td><td>{{.Status}}</td></tr>
{{else}}<tr><td colspan="8">không có</td></tr>{{end}}</table>{{end}}
<h2>Mới ở lần nạp gần nhất ({{len .New}})</h2>{{template "rows" .New}}
<h2>Attrs đổi kể từ lần nạp gần nhất ({{len .Changed}})</h2>{{template "rows" .Changed}}
<h2>Chỉ thấy ở một số role ({{len .RoleOnly}})</h2>
<p class="meta">Entity chưa thấy ở mọi role đã nạp ({{.Roles}}). "Chưa thấy" ≠ "không có quyền".</p>{{template "rows" .RoleOnly}}
<h2>Endpoint đáng xem ({{len .Endpoints}})</h2>{{template "rows" .Endpoints}}
<h2>Secret ({{len .Secrets}})</h2>{{template "rows" .Secrets}}
<h2>Host ({{len .Hosts}})</h2>{{template "rows" .Hosts}}
<h2>Thư viện có advisory đã biết ({{len .Vulnerable}})</h2>
<p class="meta">Theo OSV, tra bằng <code>jsmin vulns</code> từ tên + version thư viện đoán trong bundle; version đoán sai thì kết quả sai.</p>
<table><tr><th>lib</th><th>version</th><th>advisory</th><th>severity</th><th>đã vá ở</th><th>tóm tắt</th></tr>
{{range .Vulnerable}}{{$lib := .Identity}}{{range .Vulns}}<tr><td>{{$lib}}</td><td>{{.Version}}</td><td class="id">{{.ID}}{{range .Aliases}}<br>{{.}}{{end}}</td><td>{{.Severity}}</td><td>{{range .Fixed}}{{.}} {{end}}</td><td>{{.Summary}}</td></tr>{{end}}
{{else}}<tr><td colspan="6">không có (hoặc chưa chạy <code>jsmin vulns</code>)</td></tr>{{end}}</table>
</body></html>
`))

func writeReport(st *store.Store, es []store.Entity, path string) error {
	last, err := st.LastImport()
	if err != nil {
		return err
	}
	lastNew, err := st.LastNewImport()
	if err != nil {
		return err
	}
	roles := map[string]bool{}
	for _, e := range es {
		for _, r := range e.Roles {
			roles[r] = true
		}
	}
	var allRoles []string
	for r := range roles {
		allRoles = append(allRoles, r)
	}
	visible := func(e store.Entity) bool { return e.InScope && !e.Hidden() }
	count := map[model.Kind]int{}
	for _, e := range es {
		if visible(e) {
			count[e.Kind]++
		}
	}
	type kc struct {
		Kind model.Kind
		N    int
	}
	var counts []kc
	for _, k := range []model.Kind{model.Endpoint, model.Param, model.Secret, model.Host, model.Route, model.Lib, model.GraphQLOp} {
		counts = append(counts, kc{k, count[k]})
	}
	top := func(ok func(store.Entity) bool, n int) []store.Entity {
		out := filter(es, func(e store.Entity) bool { return visible(e) && ok(e) })
		return out[:min(n, len(out))]
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return reportTmpl.Execute(f, map[string]any{
		"Project": st.Name, "Scope": st.Scope, "Analyzer": model.AnalyzerVersion, "Imports": last,
		"Generated": time.Now().Format("2006-01-02 15:04"), "Counts": counts, "Roles": allRoles,
		"New":     top(func(e store.Entity) bool { return e.FirstImport == lastNew && e.Kind != model.Param }, 200),
		"Changed": top(func(e store.Entity) bool { return e.ChangedAt >= lastNew && e.ChangedAt != 0 }, 200),
		"RoleOnly": top(func(e store.Entity) bool {
			return len(allRoles) > 1 && e.Kind != model.Param &&
				(len(e.Roles) < len(allRoles) || (len(e.Called) > 0 && len(e.Called) < len(allRoles)))
		}, 200),
		"Endpoints":  top(func(e store.Entity) bool { return e.Kind == model.Endpoint }, 200),
		"Secrets":    top(func(e store.Entity) bool { return e.Kind == model.Secret }, 200),
		"Hosts":      top(func(e store.Entity) bool { return e.Kind == model.Host }, 200),
		"Vulnerable": top(func(e store.Entity) bool { return len(e.Vulns) > 0 }, 200),
	})
}
