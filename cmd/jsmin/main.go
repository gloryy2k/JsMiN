// jsmin: passive client-side attack-surface ledger. See CLAUDE.md.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"jsmin/internal/analyze"
	"jsmin/internal/ingest"
	"jsmin/internal/model"
	"jsmin/internal/store"
)

const version = "0.1.0"

// Exit codes (CLAUDE.md §6): 0 ok, 1 results a person should look at, 2 error or partial.
const (
	exitOK      = 0
	exitPartial = 2
)

func isSet(fs *flag.FlagSet, name string) (set bool) {
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type envelope struct {
	SchemaVersion string `json:"schema_version"`
	Command       string `json:"command"`
	OK            bool   `json:"ok"`
	Data          any    `json:"data"`
	Error         any    `json:"error"`
}

const usage = "usage: jsmin <ui|init|import|record|fetch|vulns|list|new|changed|stale|roles|ignore|report|export|mcp|doctor|version> [flags]  (every command takes --json; no command opens the dashboard)"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		args = []string{"ui"} // double-clicking jsmin.exe opens the dashboard (§10)
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, usage)
		return exitOK
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print one JSON object")
	project := fs.String("project", "", "project name")
	scope := fs.String("scope", "", "init: in-scope hosts, comma separated (api.x.com,*.x.com)")
	role := fs.String("role", "anon", "import: role the traffic was captured as")
	sector := fs.String("sector", "web", "import: web | android")
	kind := fs.String("kind", "", "list: only this kind")
	all := fs.Bool("all", false, "list: include out-of-scope and low-signal entities")
	limit := fs.Int("limit", 50, "list: max entities (ignored with --all)")
	since := fs.String("since", "last", "new/changed: last (the latest import) or YYYY-MM-DD")
	days := fs.Int("days", 30, "stale: not seen for this many days")
	high := fs.String("high", "", "roles/export: the higher role")
	low := fs.String("low", "", "roles/export: the lower role")
	status := fs.String("status", "ignored", "ignore: ignored | seen | new")
	note := fs.String("note", "", "ignore: free text")
	format := fs.String("format", "openapi", "export: openapi | wordlist | params")
	outPath := fs.String("out", "", "report/export: output file")
	plan := fs.Bool("plan", false, "fetch/vulns: list what would be sent, send nothing")
	yes := fs.Bool("yes", false, "fetch: send the GET requests; vulns: ask OSV")
	again := fs.Bool("refresh", false, "vulns: ask again about versions already looked up")
	delay := fs.Duration("delay", 500*time.Millisecond, "fetch: pause between requests")
	fetchLimit := fs.Int("max", 200, "fetch: most files to download")
	jadxPath := fs.String("jadx", "", "import .apk: jadx or jadx-gui folder/jar (default $JSMIN_JADX, then PATH)")
	timeout := fs.Duration("timeout", 20*time.Minute, "import .apk: jadx time limit")
	proxy := fs.String("proxy", "", "record: HTTP proxy for Chrome, e.g. 127.0.0.1:8080 (Burp)")
	chrome := fs.String("chrome", "", "record: path to chrome.exe (default: installed Chrome)")
	base := fs.String("base", "", "export: origin for servers[0] (default: the most common in-scope origin)")
	port := fs.String("port", "7811", "ui: port on 127.0.0.1 (taken: any free port)")
	noOpen := fs.Bool("no-open", false, "ui: do not open the browser")
	pos, err := parseAnywhere(fs, args)
	if err != nil {
		return exitPartial
	}

	out := func(data any, code int, e error) int {
		if *asJSON {
			env := envelope{SchemaVersion: model.SchemaVersion, Command: cmd, OK: e == nil, Data: data}
			if e != nil {
				env.Error = e.Error()
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			enc.Encode(env)
		} else if e != nil {
			fmt.Fprintln(stderr, "error:", e)
		}
		return code
	}

	switch cmd {
	case "version":
		if !*asJSON {
			fmt.Fprintln(stdout, "jsmin", version, "analyzer", model.AnalyzerVersion)
		}
		return out(map[string]string{"version": version, "analyzer": model.AnalyzerVersion}, exitOK, nil)

	case "ui":
		if err := runUI(*port, !*noOpen, stdout); err != nil {
			return out(nil, exitPartial, err)
		}
		return exitOK

	case "doctor":
		cs := doctor(*chrome, *jadxPath)
		code := exitOK
		for _, c := range cs {
			if !c.OK {
				code = exitReview
			}
			if !*asJSON {
				mark := "ok     "
				if !c.OK {
					mark = "MISSING"
				}
				fmt.Fprintf(stdout, "%s %-6s %s  (for %s)\n", mark, c.Name, c.Detail, c.NeededFor)
			}
		}
		return out(map[string]any{"checks": cs}, code, nil)

	case "init":
		if len(pos) != 1 {
			return out(nil, exitPartial, errors.New("usage: jsmin init <project> --scope host1,*.host2"))
		}
		st, err := store.Init(pos[0], strings.Split(*scope, ","))
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		if !*asJSON {
			fmt.Fprintf(stdout, "project %s created, scope %v\n", st.Name, st.Scope)
		}
		return out(map[string]any{"project": st.Name, "scope": st.Scope}, exitOK, nil)

	case "import":
		if len(pos) != 1 || *project == "" {
			return out(nil, exitPartial, errors.New("usage: jsmin import <file.xml|file.har|base.apk|mask-scan.json|dir> --project p [--role anon] [--sector web] [--jadx dir]"))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		r, err := importPath(st, pos[0], *role, *sector, ingest.Options{Jadx: *jadxPath, Timeout: *timeout})
		if err != nil {
			return out(r, exitPartial, err)
		}
		if !*asJSON {
			fmt.Fprintf(stdout, "%d entries (%d in scope): %d new assets, %d new sightings, entities %d -> %d, %d findings dropped (no evidence)\n",
				r.Entries, r.InScope, r.NewAssets, r.NewSightings, r.EntitiesBefore, r.EntitiesAfter, r.FindingsDropped)
			for _, p := range r.Partial {
				fmt.Fprintln(stdout, "  partial:", p)
			}
		}
		code := exitOK
		if len(r.Partial) > 0 {
			code = exitPartial
		}
		return out(r, code, nil)

	case "list":
		if *project == "" {
			return out(nil, exitPartial, errors.New("usage: jsmin list --project p [--kind endpoint] [--all]"))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		es, err := refresh(st)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		var shown []store.Entity
		for _, e := range es {
			if (*kind != "" && string(e.Kind) != *kind) || (!*all && (!e.InScope || e.Hidden())) {
				continue
			}
			shown = append(shown, e)
			if !*all && len(shown) >= *limit {
				break
			}
		}
		if !*asJSON {
			for _, e := range shown {
				fmt.Fprintf(stdout, "%-8s %-70s %-14s conf=%.2f int=%.2f first=%s%s\n", e.Kind, e.Identity,
					brief(e.Kind, e.Attrs), e.Confidence, e.Interest, time.Unix(e.FirstSeen, 0).Format("2006-01-02"), vulnNote(e))
			}
			fmt.Fprintf(stdout, "%d shown of %d entities\n", len(shown), len(es))
		}
		return out(map[string]any{"total": len(es), "entities": shown}, exitOK, nil)

	case "record":
		if *project == "" {
			return out(nil, exitPartial, errors.New("usage: jsmin record --project p --role anon [--proxy 127.0.0.1:8080] [--chrome path]"))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		stop := make(chan struct{})
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt)
		defer signal.Stop(sig)
		go func() { <-sig; close(stop) }()
		res, err := recordSession(st, *role, *proxy, *chrome, stop, nil, stdout, *asJSON)
		if err != nil {
			return out(res, exitPartial, err)
		}
		code := exitOK
		if res.Stats.ScriptsStored < res.Stats.ScriptsInScope {
			code = exitPartial
		}
		return out(res, code, nil)

	case "fetch":
		if *project == "" {
			return out(nil, exitPartial, errors.New("usage: jsmin fetch --project p --plan | --yes [--proxy 127.0.0.1:8080] [--delay 500ms] [--max 200]"))
		}
		if !*plan && !*yes {
			return out(nil, exitPartial, errors.New("fetch sends GET requests to the target: run with --plan to list them, then --yes to send"))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		if _, err := refresh(st); err != nil {
			return out(nil, exitPartial, err)
		}
		fr := *role
		if !isSet(fs, "role") {
			fr = "fetch" // unauthenticated downloads: kept apart so role-diff stays meaningful
		}
		res, err := fetchCmd(st, fr, *proxy, *plan, *delay, *fetchLimit, nil, nil, stdout, *asJSON)
		if err != nil {
			return out(res, exitPartial, err)
		}
		code := exitOK
		if len(res.Partial) > 0 {
			code = exitPartial
		} else if len(res.Candidates) > 0 {
			code = exitReview
		}
		return out(res, code, nil)

	case "vulns":
		if *project == "" || !*plan && !*yes {
			return out(nil, exitPartial, errors.New("usage: jsmin vulns --project p --plan | --yes [--refresh]  (sends lib package names + versions to "+scopeOSV+")"))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		if _, err := refresh(st); err != nil {
			return out(nil, exitPartial, err)
		}
		res, err := vulnsCmd(st, *plan, *again, nil, nil, stdout, *asJSON)
		code := exitOK
		switch {
		case err != nil || len(res.Partial) > 0:
			code = exitPartial
		case *plan && len(res.Lookups) > 0 || res.Found > 0:
			code = exitReview
		}
		return out(res, code, err)

	case "mcp":
		// Without --project every tool takes a project argument (one server for all projects).
		if *project != "" {
			st, err := store.Open(*project)
			if err != nil {
				return out(nil, exitPartial, err)
			}
			st.Close()
		}
		if err := serveMCP(*project, os.Stdin, stdout); err != nil {
			fmt.Fprintln(stderr, "mcp:", err)
			return exitPartial
		}
		return exitOK

	case "new", "changed", "stale", "roles", "ignore", "report", "export":
		if *project == "" {
			return out(nil, exitPartial, fmt.Errorf("usage: jsmin %s --project p ...", cmd))
		}
		st, err := store.Open(*project)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		defer st.Close()
		es, err := refresh(st)
		if err != nil {
			return out(nil, exitPartial, err)
		}
		o := ledgerOpts{kind: *kind, all: *all, since: *since, days: *days, high: *high, low: *low,
			status: *status, note: *note, format: *format, out: *outPath, base: *base, pos: pos, json: *asJSON}
		data, code, err := ledger(cmd, st, es, o, stdout)
		return out(data, code, err)
	}
	return out(nil, exitPartial, fmt.Errorf("unknown command %q", cmd))
}

// parseAnywhere lets flags follow positional arguments (jsmin import x.har --project p).
func parseAnywhere(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

type importReport struct {
	Source          string   `json:"source"`
	Role            string   `json:"role,omitempty"`
	Entries         int      `json:"entries"`
	InScope         int      `json:"in_scope"`
	NewAssets       int      `json:"new_assets"`
	NewSightings    int      `json:"new_sightings"`
	FindingsKept    int      `json:"findings_kept"`
	FindingsDropped int      `json:"findings_dropped"`
	EntitiesBefore  int      `json:"entities_before"`
	EntitiesAfter   int      `json:"entities_after"`
	ImportID        int64    `json:"import_id"`
	NewEntities     int      `json:"new_entities"`
	ChangedEntities int      `json:"changed_entities"`
	Partial         []string `json:"partial"`
}

func importPath(st *store.Store, p, role, sector string, o ingest.Options) (importReport, error) {
	r := importReport{Role: role, Partial: []string{}}
	before, err := refresh(st) // an analyzer upgrade lands as its own import, not in this one
	if err != nil {
		return r, err
	}
	r.EntitiesBefore = len(before)
	entries, source, session, err := ingest.Load(p, o)
	if err != nil {
		return r, err
	}
	// Local inputs the person chose (folder, APK, mask output) are the target itself.
	local := source == "dir" || source == "apk" || source == "mask"
	if (source == "apk" || source == "mask") && sector == "web" {
		sector = "android"
	}
	r.Source, r.Entries = source, len(entries)
	if r.ImportID, err = st.BeginImport(source, p); err != nil {
		return r, err
	}
	now := time.Now().Unix()
	put := func(kind, u, method string, body []byte, inScope bool, at int64) error {
		return r.put(st, kind, body, inScope, store.Sighting{Role: role, Sector: sector, Source: source, Session: session,
			URL: u, Method: method, SeenAt: at, ImportID: r.ImportID})
	}
	for _, e := range entries {
		at := now
		if !e.Time.IsZero() {
			at = e.Time.Unix()
		}
		inScope := local
		if u, err := url.Parse(e.URL); err == nil && u.Host != "" && !local {
			inScope = st.InScope(u.Host)
		}
		if inScope {
			r.InScope++
		}
		if len(e.Body) > ingest.MaxBody && e.Err == "" {
			e.Err = fmt.Sprintf("body over %d MB: not stored", ingest.MaxBody>>20)
		}
		if e.Err != "" && len(r.Partial) < 50 {
			r.Partial = append(r.Partial, e.URL+": "+e.Err)
		}
		if len(e.Request) > 0 {
			if err := put("request", e.URL, e.Method, e.Request, inScope, at); err != nil {
				return r, err
			}
		}
		kind := e.Kind
		if kind == "" {
			kind = ingest.Classify(e.URL, e.ContentType)
		}
		if kind != "" && len(e.Body) > 0 && len(e.Body) <= ingest.MaxBody {
			if err := put(kind, e.URL, e.Method, e.Body, inScope, at); err != nil {
				return r, err
			}
		}
	}
	if err := r.finish(st); err != nil {
		return r, err
	}
	return r, st.SetImportInfo(r.ImportID, r)
}

// put stores one body (out of scope: hash and metadata only) and the sighting of it.
func (r *importReport) put(st *store.Store, kind string, body []byte, inScope bool, g store.Sighting) error {
	g.Asset = store.Hash(body)
	created, err := st.PutAsset(store.Asset{Hash: g.Asset, Size: len(body), Kind: kind, HasBody: inScope}, body)
	if err != nil {
		return err
	}
	if created {
		r.NewAssets++
	}
	added, err := st.AddSighting(g)
	if added {
		r.NewSightings++
	}
	return err
}

// finish analyzes what an import brought in and records it in the ledger.
func (r *importReport) finish(st *store.Store) error {
	if err := analyzePending(st, r); err != nil {
		return err
	}
	after, err := st.Entities()
	if err != nil {
		return err
	}
	r.EntitiesAfter = len(after)
	for _, e := range after {
		if e.FirstImport == r.ImportID {
			r.NewEntities++
		}
	}
	r.ChangedEntities, err = st.RecordAttrs(after, r.ImportID)
	return err
}

// refresh brings findings up to the current analyzer before any read: after an upgrade
// the assets are reanalyzed as their own import, so attrs changes land in the ledger.
func refresh(st *store.Store) ([]store.Entity, error) {
	pending, err := st.Pending(model.AnalyzerVersion)
	if err != nil || len(pending) == 0 {
		if err != nil {
			return nil, err
		}
		return st.Entities()
	}
	imp, err := st.BeginImport("reanalyze", model.AnalyzerVersion)
	if err != nil {
		return nil, err
	}
	var r importReport
	if err := analyzePending(st, &r); err != nil {
		return nil, err
	}
	es, err := st.Entities()
	if err != nil {
		return nil, err
	}
	if _, err = st.RecordAttrs(es, imp); err != nil {
		return nil, err
	}
	return st.Entities() // again: ChangedAt/PrevAttrs come from the history just recorded
}

// analyzePending runs the analyzer on every asset not yet analyzed by this version,
// including assets carved out on the way (inline scripts, sourcemap sources).
func analyzePending(st *store.Store, r *importReport) error {
	for round := 0; round < 5; round++ {
		pending, err := st.Pending(model.AnalyzerVersion)
		if err != nil || len(pending) == 0 {
			return err
		}
		for _, a := range pending {
			body, err := st.Blob(a.Hash)
			if err != nil {
				return err
			}
			fs, derived := analyze.Asset(a.Kind, a.Hash, body)
			for _, d := range derived {
				if _, err := st.PutAsset(store.Asset{Hash: store.Hash(d.Body), Size: len(d.Body), Kind: d.Kind,
					DerivedFrom: a.Hash, Transform: d.Transform, HasBody: true}, d.Body); err != nil {
					return err
				}
			}
			kept, dropped, err := st.SaveAnalysis(a.Hash, model.AnalyzerVersion, fs)
			if err != nil {
				return err
			}
			r.FindingsKept += kept
			r.FindingsDropped += dropped
		}
	}
	return nil
}

// brief is the one attr worth a column in text output.
// vulnNote: the advisories `jsmin vulns` found for a lib, for one text line.
func vulnNote(e store.Entity) string {
	if len(e.Vulns) == 0 {
		return ""
	}
	var ids []string
	for _, v := range e.Vulns {
		id := v.ID
		for _, a := range v.Aliases {
			if strings.HasPrefix(a, "CVE-") {
				id = a
				break
			}
		}
		ids = append(ids, id+"@"+v.Version)
	}
	return fmt.Sprintf("  vulns=%d %s", len(ids), strings.Join(ids, ","))
}

func brief(k model.Kind, attrs map[string]any) string {
	v := attrs["methods"]
	switch k {
	case model.Lib:
		v = attrs["versions"]
	case model.Route:
		v = attrs["framework"]
	case model.Host:
		v = attrs["category"]
	case model.GraphQLOp:
		v = attrs["root_fields"]
	case model.Param:
		v = attrs["location"]
	}
	if s, ok := v.(string); ok {
		return s
	}
	return strings.Join(strs(v), ",")
}
