package main

// jsmin ui: the dashboard (CLAUDE.md §10, 2026-12-15). A loopback-only HTTP server: it only
// RECEIVES requests from the person's browser and never sends any (invariant #1 stays with
// scope + fetch). No token: Host must be 127.0.0.1/localhost on our port (DNS rebinding), every
// write is JSON or a marked upload with our Origin (other pages cannot post), and the page runs
// under a strict CSP and builds the DOM with textContent (target data never becomes markup).

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"jsmin/internal/ingest"
	"jsmin/internal/model"
	"jsmin/internal/store"
)

//go:embed ui
var uiFiles embed.FS

const uiCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

const uiMaxUpload = 2 << 30 // a Burp history can be large; it goes to disk, not memory

// uiJob is a long write (record, fetch, import) running in the background: one per project.
type uiJob struct {
	ID       int64  `json:"id"`
	Project  string `json:"project"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Started  int64  `json:"started"`
	Ended    int64  `json:"ended,omitempty"`
	Running  bool   `json:"running"`
	CanStop  bool   `json:"can_stop"`
	Stopping bool   `json:"stopping,omitempty"`
	Done     int    `json:"done"`
	Total    int    `json:"total"`
	Progress string `json:"progress"`
	Result   any    `json:"result,omitempty"`
	Error    string `json:"error,omitempty"`
	stop     chan struct{}
}

type uiServer struct {
	addr   string // 127.0.0.1:port
	port   string
	mu     sync.Mutex
	jobs   map[string]*uiJob // project -> running or last finished job
	nextID int64
	mux    *http.ServeMux
}

func newUIServer(port string) *uiServer {
	u := &uiServer{addr: "127.0.0.1:" + port, port: port, jobs: map[string]*uiJob{}, mux: http.NewServeMux()}
	static, _ := fs.Sub(uiFiles, "ui")
	if d := os.Getenv("JSMIN_UI_DIR"); d != "" { // development: edit the page without rebuilding
		static = os.DirFS(d)
	}
	u.mux.Handle("GET /", http.FileServerFS(static))
	u.mux.HandleFunc("GET /api/projects", u.api(u.projects))
	u.mux.HandleFunc("POST /api/projects", u.api(u.createProject))
	u.mux.HandleFunc("GET /api/doctor", u.api(func(*http.Request) (any, error) { return map[string]any{"checks": doctor("", "")}, nil }))
	u.mux.HandleFunc("GET /api/jobs", u.api(u.listJobs))
	u.mux.HandleFunc("POST /api/jobs/stop", u.api(u.stopJob))
	u.mux.HandleFunc("GET /api/p/{name}/data", u.api(u.data))
	u.mux.HandleFunc("GET /api/p/{name}/entity", u.api(u.entity))
	u.mux.HandleFunc("GET /api/p/{name}/slice", u.api(u.slice))
	u.mux.HandleFunc("GET /api/p/{name}/search", u.api(u.search))
	u.mux.HandleFunc("GET /api/p/{name}/analysis", u.api(u.analysisList))
	u.mux.HandleFunc("GET /api/p/{name}/analysis/{file}", u.api(u.analysisFile))
	u.mux.HandleFunc("GET /api/p/{name}/fetchplan", u.api(u.fetchPlan))
	u.mux.HandleFunc("POST /api/p/{name}/triage", u.api(u.triage))
	u.mux.HandleFunc("POST /api/p/{name}/scope", u.api(u.scope))
	u.mux.HandleFunc("POST /api/p/{name}/export", u.api(u.export))
	u.mux.HandleFunc("POST /api/p/{name}/record", u.api(u.record))
	u.mux.HandleFunc("POST /api/p/{name}/fetch", u.api(u.fetch))
	u.mux.HandleFunc("GET /api/p/{name}/vulnsplan", u.api(u.vulnsPlan))
	u.mux.HandleFunc("POST /api/p/{name}/vulns", u.api(u.vulns))
	u.mux.HandleFunc("POST /api/p/{name}/import", u.api(u.importFile))
	u.mux.HandleFunc("POST /api/p/{name}/upload", u.api(u.upload))
	u.mux.HandleFunc("POST /api/p/{name}/delete", u.api(u.deleteProject))
	return u
}

// ServeHTTP is the one gate every request passes.
func (u *uiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", uiCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-store")
	if r.Host != u.addr && r.Host != "localhost:"+u.port {
		http.Error(w, "jsmin ui answers only on "+u.addr, http.StatusMisdirectedRequest)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if o := r.Header.Get("Origin"); o != "http://"+r.Host {
			http.Error(w, "writes must come from the jsmin page itself", http.StatusForbidden)
			return
		}
		ct := r.Header.Get("Content-Type")
		upload := strings.HasSuffix(r.URL.Path, "/upload") && r.Header.Get("X-Jsmin-Upload") == "1"
		if !upload && !strings.HasPrefix(ct, "application/json") {
			http.Error(w, "writes must be JSON", http.StatusUnsupportedMediaType)
			return
		}
	}
	u.mux.ServeHTTP(w, r)
}

type uiError struct {
	code int
	msg  string
}

func (e uiError) Error() string { return e.msg }

func badRequest(format string, a ...any) error {
	return uiError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

// api wraps a handler: JSON out, errors as {"error": ...}.
func (u *uiServer) api(fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fn(r)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err != nil {
			code := http.StatusInternalServerError
			var ue uiError
			if errors.As(err, &ue) {
				code = ue.code
			}
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(data)
	}
}

func readJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		return badRequest("bad JSON body: %v", err)
	}
	return nil
}

// --- jobs ---

func (u *uiServer) busy(project string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.jobs[project]
	return j != nil && j.Running
}

// start runs fn in the background unless the project already has a job running.
func (u *uiServer) start(project, kind, title string, canStop bool, fn func(j *uiJob, stop <-chan struct{}) (any, error)) (*uiJob, error) {
	u.mu.Lock()
	if j := u.jobs[project]; j != nil && j.Running {
		u.mu.Unlock()
		return nil, uiError{http.StatusConflict, fmt.Sprintf("%s is still running on %s: wait for it or stop it", j.Title, project)}
	}
	u.nextID++
	j := &uiJob{ID: u.nextID, Project: project, Kind: kind, Title: title, Started: time.Now().Unix(), Running: true,
		CanStop: canStop, stop: make(chan struct{})}
	u.jobs[project] = j
	started := *j // the reply: the goroutine below may change j before it is encoded
	u.mu.Unlock()
	go func() {
		res, err := fn(j, j.stop)
		u.mu.Lock()
		defer u.mu.Unlock()
		j.Running, j.Ended, j.Result = false, time.Now().Unix(), res
		if err != nil {
			j.Error = err.Error()
		}
	}()
	return &started, nil
}

func (u *uiServer) progress(j *uiJob, done, total int, text string) {
	u.mu.Lock()
	j.Done, j.Total, j.Progress = done, total, text
	u.mu.Unlock()
}

func (u *uiServer) listJobs(*http.Request) (any, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := []uiJob{}
	for _, j := range u.jobs {
		out = append(out, *j)
	}
	slices.SortFunc(out, func(a, b uiJob) int { return int(b.ID - a.ID) })
	return map[string]any{"jobs": out}, nil
}

func (u *uiServer) stopJob(r *http.Request) (any, error) {
	var in struct{ Project string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.jobs[in.Project]
	if j == nil || !j.Running {
		return nil, badRequest("nothing is running on %s", in.Project)
	}
	if !j.CanStop {
		return nil, badRequest("%s cannot be stopped; it ends on its own", j.Title)
	}
	if !j.Stopping {
		j.Stopping = true
		close(j.stop)
	}
	return *j, nil
}

// --- reads ---

// open gives a project and its entities. While a job writes to the project the analyzer is
// not run here: it would fold the job's new assets into a reanalysis import of its own.
func (u *uiServer) open(r *http.Request) (*store.Store, []store.Entity, error) {
	name := r.PathValue("name")
	st, err := store.Open(name)
	if err != nil {
		return nil, nil, uiError{http.StatusNotFound, err.Error()}
	}
	var es []store.Entity
	if u.busy(name) {
		es, err = st.Entities()
	} else {
		es, err = refresh(st)
	}
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	return st, es, nil
}

type uiProject struct {
	Name       string        `json:"name"`
	Scope      []string      `json:"scope"`
	Entities   int           `json:"entities"`
	New        int           `json:"new"`
	Roles      []string      `json:"roles"`
	LastImport *store.Import `json:"last_import,omitempty"`
	Error      string        `json:"error,omitempty"`
}

func (u *uiServer) projects(*http.Request) (any, error) {
	v, err := listProjects()
	if err != nil {
		return nil, err
	}
	out := []uiProject{}
	for _, name := range v.(map[string]any)["projects"].([]string) {
		p := uiProject{Name: name, Roles: []string{}}
		func() {
			st, err := store.Open(name)
			if err != nil {
				p.Error = err.Error()
				return
			}
			defer st.Close()
			p.Scope = st.Scope
			es, err := st.Entities() // listing only: reanalysis waits until the project is opened
			if err != nil {
				p.Error = err.Error()
				return
			}
			last, _ := st.LastNewImport()
			for _, e := range es {
				if visible(e) {
					p.Entities++
					if last > 0 && e.FirstImport >= last {
						p.New++
					}
				}
			}
			if rs, err := st.RoleStats(); err == nil {
				for _, r := range rs {
					p.Roles = append(p.Roles, r.Role)
				}
			}
			if ims, err := st.Imports(); err == nil && len(ims) > 0 {
				p.LastImport = &ims[0]
			}
		}()
		out = append(out, p)
	}
	return map[string]any{"projects": out, "home": filepath.Join(store.Home(), "projects")}, nil
}

func (u *uiServer) createProject(r *http.Request) (any, error) {
	var in struct {
		Name  string
		Scope []string
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	st, err := store.Init(strings.TrimSpace(in.Name), in.Scope)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	defer st.Close()
	return map[string]any{"project": st.Name, "scope": st.Scope}, nil
}

// uiEntity is an entity without its evidence list (the detail call has it), plus the first
// evidence so tables can show a secret's value or a route's guard.
type uiEntity struct {
	store.Entity
	Evidence      []model.Evidence `json:"evidence,omitempty"`
	EvidenceCount int              `json:"evidence_count"`
	First         *uiEvidence      `json:"first_evidence,omitempty"`
	Hidden        bool             `json:"hidden"`
}

type uiEvidence struct {
	model.Evidence
	URL       string `json:"url"`
	AssetKind string `json:"asset_kind"`
}

func assetIndex(st *store.Store) (map[string]store.BodyAsset, error) {
	as, err := st.Assets()
	if err != nil {
		return nil, err
	}
	m := make(map[string]store.BodyAsset, len(as))
	for _, a := range as {
		m[a.Hash] = a
	}
	return m, nil
}

func withAsset(idx map[string]store.BodyAsset, e model.Evidence) uiEvidence {
	a := idx[e.Asset]
	return uiEvidence{Evidence: e, URL: a.URL, AssetKind: a.Kind}
}

func (u *uiServer) data(r *http.Request) (any, error) {
	st, es, err := u.open(r)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	idx, err := assetIndex(st)
	if err != nil {
		return nil, err
	}
	rows := make([]uiEntity, len(es))
	for i, e := range es {
		rows[i] = uiEntity{Entity: e, EvidenceCount: len(e.Evidence), Hidden: e.Hidden()}
		if len(e.Evidence) > 0 {
			f := withAsset(idx, e.Evidence[0])
			rows[i].First = &f
		}
		rows[i].Entity.Evidence = nil
	}
	lastNew, err := st.LastNewImport()
	if err != nil {
		return nil, err
	}
	ims, err := st.Imports()
	if err != nil {
		return nil, err
	}
	roles, err := st.RoleStats()
	if err != nil {
		return nil, err
	}
	newBy := map[int64]int{}
	for _, e := range es {
		if visible(e) {
			newBy[e.FirstImport]++
		}
	}
	type uiImport struct {
		store.Import
		NewEntities int `json:"new_entities"`
	}
	imports := make([]uiImport, len(ims))
	for i, im := range ims {
		imports[i] = uiImport{im, newBy[im.ID]}
	}
	u.mu.Lock()
	var job *uiJob
	if j := u.jobs[st.Name]; j != nil {
		c := *j
		job = &c
	}
	u.mu.Unlock()
	if job != nil && job.Running && job.Kind != "delete" {
		if lastNew, err = st.LastNewImportBefore(job.Started); err != nil {
			return nil, err
		}
	}
	return map[string]any{"project": st.Name, "scope": st.Scope, "analyzer": model.AnalyzerVersion,
		"last_new_import": lastNew, "imports": imports, "roles": roles, "entities": rows, "job": job,
		"stale_days": 30, "now": time.Now().Unix()}, nil
}

func (u *uiServer) entity(r *http.Request) (any, error) {
	st, es, err := u.open(r)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	kind, id := r.URL.Query().Get("kind"), r.URL.Query().Get("identity")
	i := slices.IndexFunc(es, func(e store.Entity) bool { return string(e.Kind) == kind && e.Identity == id })
	if i < 0 {
		return nil, uiError{http.StatusNotFound, fmt.Sprintf("no %s %q (it may have merged into another after a scope or analyzer change)", kind, id)}
	}
	e := es[i]
	idx, err := assetIndex(st)
	if err != nil {
		return nil, err
	}
	const maxEv = 50
	ev := make([]uiEvidence, 0, min(maxEv, len(e.Evidence)))
	for _, x := range e.Evidence[:min(maxEv, len(e.Evidence))] {
		ev = append(ev, withAsset(idx, x))
	}
	var params []uiEntity
	if e.Kind == model.Endpoint {
		for _, p := range es {
			if p.Kind == model.Param && strings.HasPrefix(p.Identity, e.Identity+" ⟶ ") {
				params = append(params, uiEntity{Entity: p, EvidenceCount: len(p.Evidence), Hidden: p.Hidden()})
				params[len(params)-1].Entity.Evidence = nil
			}
		}
	}
	hist, err := st.AttrHistory(kind, id)
	if err != nil {
		return nil, err
	}
	base := uiEntity{Entity: e, EvidenceCount: len(e.Evidence), Hidden: e.Hidden()}
	base.Entity.Evidence = nil
	return map[string]any{"entity": base, "evidence": ev, "params": params, "history": hist}, nil
}

func queryArgs(r *http.Request, ints ...string) map[string]any {
	a := map[string]any{}
	for k, v := range r.URL.Query() {
		a[k] = v[0]
	}
	for _, k := range ints {
		if n, err := strconv.Atoi(r.URL.Query().Get(k)); err == nil {
			a[k] = float64(n)
		} else {
			delete(a, k)
		}
	}
	return a
}

func (u *uiServer) slice(r *http.Request) (any, error) {
	st, err := store.Open(r.PathValue("name"))
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	v, err := toolSlice(st, queryArgs(r, "offset", "length"))
	if err != nil {
		return nil, badRequest("%v", err)
	}
	return v, nil
}

func (u *uiServer) search(r *http.Request) (any, error) {
	st, err := store.Open(r.PathValue("name"))
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	a := queryArgs(r, "offset", "limit", "context")
	v, err := toolSearch(st, a)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	return v, nil
}

func analysisDir(project string) string {
	return filepath.Join(store.Home(), "projects", project, "analysis")
}

var reAnalysisFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}\.md$`)

func (u *uiServer) analysisList(r *http.Request) (any, error) {
	name := r.PathValue("name")
	if err := projectExists(name); err != nil { // validates the name before it touches a path
		return nil, err
	}
	dir := analysisDir(name)
	ds, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	type file struct {
		Name     string `json:"name"`
		Size     int64  `json:"size"`
		Modified int64  `json:"modified"`
	}
	files, other := []file{}, []string{}
	for _, d := range ds {
		info, err := d.Info()
		if err != nil || d.IsDir() {
			continue
		}
		if reAnalysisFile.MatchString(d.Name()) {
			files = append(files, file{d.Name(), info.Size(), info.ModTime().Unix()})
		} else {
			other = append(other, d.Name())
		}
	}
	slices.SortFunc(files, func(a, b file) int { return int(b.Modified - a.Modified) })
	return map[string]any{"dir": dir, "files": files, "other": other}, nil
}

func (u *uiServer) analysisFile(r *http.Request) (any, error) {
	name, file := r.PathValue("name"), r.PathValue("file")
	if err := projectExists(name); err != nil {
		return nil, err
	}
	if !reAnalysisFile.MatchString(file) {
		return nil, badRequest("not an analysis file name")
	}
	b, err := os.ReadFile(filepath.Join(analysisDir(name), file))
	if err != nil {
		return nil, uiError{http.StatusNotFound, "no such analysis file"}
	}
	const max = 4 << 20
	return map[string]any{"name": file, "text": string(b[:min(len(b), max)]), "truncated": len(b) > max}, nil
}

func (u *uiServer) fetchPlan(r *http.Request) (any, error) {
	name := r.PathValue("name")
	if u.busy(name) {
		return nil, uiError{http.StatusConflict, "a job is running on this project"}
	}
	st, err := store.Open(name)
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	return fetchCmd(st, "fetch", "", true, 0, 200, nil, nil, io.Discard, true)
}

// projectExists checks the name (it becomes a path) and that the project is there.
func projectExists(name string) error {
	st, err := store.Open(name)
	if err != nil {
		return uiError{http.StatusNotFound, err.Error()}
	}
	return st.Close()
}

// --- writes ---

func (u *uiServer) triage(r *http.Request) (any, error) {
	var in struct {
		Items []struct {
			Kind, Identity string
		}
		Status string
		Note   *string
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"ignored", "seen", "new"}, in.Status) {
		return nil, badRequest("status must be ignored, seen or new")
	}
	if len(in.Items) == 0 || (in.Note != nil && len(in.Items) != 1) {
		return nil, badRequest("give one or more items, and a note only for one")
	}
	st, err := store.Open(r.PathValue("name"))
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	es, err := st.Entities()
	if err != nil {
		return nil, err
	}
	for _, it := range in.Items {
		i := slices.IndexFunc(es, func(e store.Entity) bool { return string(e.Kind) == it.Kind && e.Identity == it.Identity })
		if i < 0 {
			return nil, badRequest("no %s %q", it.Kind, it.Identity)
		}
		note := es[i].Note // status alone keeps the note
		if in.Note != nil {
			note = *in.Note
		}
		if err := st.SetTriage(it.Kind, it.Identity, in.Status, note); err != nil {
			return nil, err
		}
	}
	return map[string]any{"updated": len(in.Items)}, nil
}

// scope previews or applies a new scope. Preview: entities that leave scope and identities that
// change (a relative path joins another origin), so the person sees the cost first.
func (u *uiServer) scope(r *http.Request) (any, error) {
	var in struct {
		Hosts []string
		Apply bool
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	if in.Apply && u.busy(name) {
		return nil, uiError{http.StatusConflict, "a job is running on this project: change the scope after it ends"}
	}
	st, err := store.Open(name)
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	next, err := st.WithScope(in.Hosts)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	before, err := st.Entities()
	if err != nil {
		return nil, err
	}
	after, err := next.Entities()
	if err != nil {
		return nil, err
	}
	keys := map[string]store.Entity{}
	for _, e := range after {
		keys[e.Key()] = e
	}
	leave, renamed := 0, 0
	for _, e := range before {
		a, ok := keys[e.Key()]
		switch {
		case !ok:
			renamed++
		case e.InScope && !a.InScope:
			leave++
		}
	}
	res := map[string]any{"scope": next.Scope, "leave_scope": leave, "new_identity": renamed, "applied": false}
	if in.Apply {
		if err := st.SetScope(in.Hosts); err != nil {
			return nil, badRequest("%v", err)
		}
		res["applied"] = true
	}
	return res, nil
}

func (u *uiServer) export(r *http.Request) (any, error) {
	var in struct {
		Format     string // openapi | wordlist | params | report
		Which      string // all | role | new | selected
		High, Low  string
		Base       string
		Identities []string
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	st, es, err := u.open(r)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	if in.Format == "report" {
		p := filepath.Join(store.Home(), "projects", st.Name, "report.html")
		if err := writeReport(st, es, p); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		return map[string]any{"filename": st.Name + "-report.html", "content": string(b), "count": len(es), "path": p}, nil
	}
	sel := es
	switch in.Which {
	case "all", "":
	case "role":
		if in.High == "" || in.Low == "" {
			return nil, badRequest("pick the higher and the lower role")
		}
		sel = filter(es, func(e store.Entity) bool { return roleOnly(e, in.High, in.Low) })
	case "new":
		last, err := st.LastNewImport()
		if err != nil {
			return nil, err
		}
		sel = filter(es, func(e store.Entity) bool { return last > 0 && e.FirstImport >= last })
	case "selected":
		want := map[string]bool{}
		for _, id := range in.Identities {
			want[id] = true
		}
		// A param belongs with its endpoint: export keeps the endpoint's params.
		sel = filter(es, func(e store.Entity) bool {
			ep, _, _ := strings.Cut(e.Identity, " ⟶ ")
			return want[e.Identity] || (e.Kind == model.Param && want[ep])
		})
	default:
		return nil, badRequest("which must be all, role, new or selected")
	}
	sel = filter(sel, func(e store.Entity) bool { return e.InScope && !e.Hidden() })
	o := ledgerOpts{format: in.Format, base: in.Base, json: true}
	var doc []byte
	var n int
	ext := ".txt"
	switch in.Format {
	case "openapi":
		doc, n, err = openAPI(st, sel, es, o)
		ext = "-openapi.json"
	case "wordlist", "params":
		doc, n = wordlist(sel, in.Format)
		ext = "-" + in.Format + ".txt"
	default:
		return nil, badRequest("format must be openapi, wordlist, params or report")
	}
	if err != nil {
		return nil, badRequest("%v", err)
	}
	return map[string]any{"filename": st.Name + ext, "content": string(doc), "count": n}, nil
}

func (u *uiServer) record(r *http.Request) (any, error) {
	var in struct{ Role, Proxy, Chrome string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	st, err := store.Open(name)
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	if _, err := st.ProfileDir(in.Role); err != nil {
		st.Close()
		return nil, badRequest("%v", err)
	}
	st.Close()
	return u.start(name, "record", "Recording as "+in.Role, true, func(j *uiJob, stop <-chan struct{}) (any, error) {
		st, err := store.Open(name)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		u.progress(j, 0, 0, "Opening Chrome")
		return recordSession(st, in.Role, in.Proxy, in.Chrome, stop, func(n, inScope int) {
			u.progress(j, n, 0, fmt.Sprintf("%d items kept, %d in scope", n, inScope))
		}, io.Discard, true)
	})
}

func (u *uiServer) fetch(r *http.Request) (any, error) {
	var in struct {
		Proxy   string
		DelayMS int
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	if err := projectExists(name); err != nil {
		return nil, err
	}
	delay := 500 * time.Millisecond
	if in.DelayMS > 0 {
		delay = time.Duration(in.DelayMS) * time.Millisecond
	}
	return u.start(name, "fetch", "Downloading static files", true, func(j *uiJob, stop <-chan struct{}) (any, error) {
		st, err := store.Open(name)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		return fetchCmd(st, "fetch", in.Proxy, false, delay, 200, stop, func(done, planned int) {
			u.progress(j, done, planned, fmt.Sprintf("%d of %d files", done, planned))
		}, io.Discard, true)
	})
}

func (u *uiServer) vulnsPlan(r *http.Request) (any, error) {
	name := r.PathValue("name")
	if u.busy(name) {
		return nil, uiError{http.StatusConflict, "a job is running on this project"}
	}
	st, err := store.Open(name)
	if err != nil {
		return nil, uiError{http.StatusNotFound, err.Error()}
	}
	defer st.Close()
	return vulnsCmd(st, true, r.URL.Query().Get("refresh") == "1", nil, nil, io.Discard, true)
}

// vulns asks OSV about the project's lib versions (§2 #1: package name + version only).
func (u *uiServer) vulns(r *http.Request) (any, error) {
	var in struct{ Refresh bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	if err := projectExists(name); err != nil {
		return nil, err
	}
	return u.start(name, "vulns", "Checking advisories", true, func(j *uiJob, stop <-chan struct{}) (any, error) {
		st, err := store.Open(name)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		return vulnsCmd(st, false, in.Refresh, stop, func(done, total int) {
			u.progress(j, done, total, fmt.Sprintf("%d of %d versions", done, total))
		}, io.Discard, true)
	})
}

// importFile imports a file or folder already on this machine.
func (u *uiServer) importFile(r *http.Request) (any, error) {
	var in struct{ Path, Role, Sector string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Path = strings.Trim(strings.TrimSpace(in.Path), `"`)
	if _, err := os.Stat(in.Path); err != nil {
		return nil, badRequest("cannot read %s: %v", in.Path, err)
	}
	return u.startImport(r.PathValue("name"), in.Path, in.Role, in.Sector, filepath.Base(in.Path), "")
}

var reUploadExt = regexp.MustCompile(`(?i)\.(har|xml|json|apk)$`)

// upload stores a dropped file in a temporary folder, imports it, then deletes it.
func (u *uiServer) upload(r *http.Request) (any, error) {
	name, file := r.PathValue("name"), filepath.Base(r.URL.Query().Get("file"))
	ext := reUploadExt.FindString(file)
	if ext == "" {
		return nil, badRequest("drop a .har, a Burp .xml, an .apk or a mask scan .json (folders: type the path)")
	}
	if err := projectExists(name); err != nil {
		return nil, err
	}
	if u.busy(name) {
		return nil, uiError{http.StatusConflict, "a job is running on this project"}
	}
	dir, err := os.MkdirTemp("", "jsmin-upload-")
	if err != nil {
		return nil, err
	}
	// The import's session is the file's hash, so the temporary name does not matter.
	p := filepath.Join(dir, "upload"+strings.ToLower(ext))
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err == nil {
		var n int64
		n, err = io.Copy(f, io.LimitReader(r.Body, uiMaxUpload+1))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && n > uiMaxUpload {
			err = badRequest("file over %d GB: import it by path instead", uiMaxUpload>>30)
		}
	}
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	q := r.URL.Query()
	j, err := u.startImport(name, p, q.Get("role"), q.Get("sector"), file, dir)
	if err != nil {
		os.RemoveAll(dir)
	}
	return j, err
}

func (u *uiServer) startImport(name, path, role, sector, label, cleanup string) (*uiJob, error) {
	if role == "" {
		role = "anon"
	}
	if sector == "" {
		sector = "web"
	}
	if !store.ValidName(role) {
		return nil, badRequest("role must be letters, digits, dot, dash or underscore")
	}
	if err := projectExists(name); err != nil {
		return nil, err
	}
	return u.start(name, "import", "Importing "+label, false, func(j *uiJob, _ <-chan struct{}) (any, error) {
		if cleanup != "" {
			defer os.RemoveAll(cleanup)
		}
		st, err := store.Open(name)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		u.progress(j, 0, 0, "Reading "+label)
		res, err := importPath(st, path, role, sector, ingest.Options{Timeout: 20 * time.Minute})
		if err == nil && cleanup != "" && res.ImportID > 0 { // an upload: the stored path is a temporary copy, keep the real name
			st.SetImportInfo(res.ImportID, struct {
				importReport
				Upload string `json:"upload"`
			}{res, label})
		}
		if err == nil && len(res.Partial) > 0 {
			err = fmt.Errorf("partial: %s", strings.Join(res.Partial[:min(3, len(res.Partial))], "; "))
		}
		return res, err
	})
}

// deleteProject removes a project for good. The person types its name to confirm; a running job
// blocks it, and while it runs no job can start (a placeholder holds the project).
func (u *uiServer) deleteProject(r *http.Request) (any, error) {
	var in struct{ Confirm string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	if in.Confirm != name {
		return nil, badRequest("type the project name exactly to delete it")
	}
	if err := projectExists(name); err != nil {
		return nil, err
	}
	u.mu.Lock()
	if j := u.jobs[name]; j != nil && j.Running {
		u.mu.Unlock()
		return nil, uiError{http.StatusConflict, fmt.Sprintf("%s is still running on %s: stop it first", j.Title, name)}
	}
	u.jobs[name] = &uiJob{Project: name, Kind: "delete", Title: "Deleting " + name, Running: true}
	u.mu.Unlock()
	err := store.Delete(name)
	u.mu.Lock()
	delete(u.jobs, name)
	u.mu.Unlock()
	if err != nil {
		return nil, uiError{http.StatusConflict, err.Error()}
	}
	return map[string]any{"deleted": name}, nil
}

// --- run ---

// runUI serves the dashboard until the process is stopped. With open, it opens the browser.
func runUI(port string, open bool, stdout io.Writer) error {
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil { // the default port is taken (another jsmin ui?): let the system pick one
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return err
		}
	}
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	u := newUIServer(p)
	url := "http://" + u.addr + "/"
	fmt.Fprintf(stdout, "jsmin dashboard: %s\nOnly this computer can open it. Close this window or press Ctrl+C to stop.\n", url)
	if open {
		openBrowser(url)
	}
	srv := &http.Server{Handler: u, ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(ln)
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		exec.Command("open", url).Start()
	default:
		exec.Command("xdg-open", url).Start()
	}
}
