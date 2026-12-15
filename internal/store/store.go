// Package store keeps one project: immutable sha256 blobs + a SQLite ledger (CLAUDE.md §4–5).
// Findings are derived from assets and cached per analyzer version; entities are computed
// on read, so an analyzer upgrade never shifts first_seen.
package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	_ "modernc.org/sqlite"

	"jsmin/internal/model"
	"jsmin/internal/scope"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS assets(hash TEXT PRIMARY KEY, size INTEGER NOT NULL, kind TEXT NOT NULL,
  derived_from TEXT NOT NULL DEFAULT '', transform TEXT NOT NULL DEFAULT 'raw', has_body INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sightings(asset TEXT NOT NULL, role TEXT NOT NULL, sector TEXT NOT NULL,
  source TEXT NOT NULL, session TEXT NOT NULL, url TEXT NOT NULL, method TEXT NOT NULL, seen_at INTEGER NOT NULL,
  UNIQUE(asset, role, source, session, url, method));
CREATE INDEX IF NOT EXISTS sightings_asset ON sightings(asset);
CREATE TABLE IF NOT EXISTS analyses(asset TEXT NOT NULL, analyzer TEXT NOT NULL, PRIMARY KEY(asset, analyzer));
CREATE TABLE IF NOT EXISTS imports(id INTEGER PRIMARY KEY AUTOINCREMENT, source TEXT NOT NULL, path TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS triage(kind TEXT NOT NULL, identity TEXT NOT NULL, status TEXT NOT NULL, note TEXT NOT NULL,
  import_id INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(kind, identity));
CREATE TABLE IF NOT EXISTS attr_history(kind TEXT NOT NULL, identity TEXT NOT NULL, attrs TEXT NOT NULL, import_id INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS attr_history_key ON attr_history(kind, identity, import_id);
CREATE TABLE IF NOT EXISTS findings(asset TEXT NOT NULL, analyzer TEXT NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS findings_asset ON findings(asset, analyzer);
CREATE TABLE IF NOT EXISTS fetched(url TEXT PRIMARY KEY, outcome TEXT NOT NULL, at INTEGER NOT NULL);
`

var reName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type Store struct {
	db    *sql.DB
	dir   string
	Name  string
	Scope []string
}

type Asset struct {
	Hash        string
	Size        int
	Kind        string // js | html | json | map | request | other
	DerivedFrom string
	Transform   string // raw | inline | sourcemap
	HasBody     bool
}

type Sighting struct {
	Asset, Role, Sector, Source, Session, URL, Method string
	SeenAt                                            int64
	ImportID                                          int64 // which jsmin import first brought it in
}

// Home is where projects live: %USERPROFILE%\.jsmin, or $JSMIN_HOME (tests).
func Home() string {
	if h := os.Getenv("JSMIN_HOME"); h != "" {
		return h
	}
	d, _ := os.UserHomeDir()
	return filepath.Join(d, ".jsmin")
}

func projectDir(name string) (string, error) {
	if !reName.MatchString(name) {
		return "", fmt.Errorf("project name must match %s", reName)
	}
	return filepath.Join(Home(), "projects", name), nil
}

// Init creates a project with its in-scope hosts ("api.x.com", "*.x.com").
func Init(name string, scope []string) (*Store, error) {
	dir, err := projectDir(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "jsmin.db")); err == nil {
		return nil, fmt.Errorf("project %q already exists", name)
	}
	clean, err := cleanScope(scope)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return nil, err
	}
	s, err := open(dir, name)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(clean)
	if _, err := s.db.Exec(`INSERT INTO meta(k,v) VALUES('scope',?),('schema_version',?)`, string(b), model.SchemaVersion); err != nil {
		s.Close()
		return nil, err
	}
	s.Scope = clean
	return s, nil
}

// ValidName says whether a project or role name is allowed (it becomes a folder name).
func ValidName(s string) bool { return reName.MatchString(s) }

// cleanScope keeps the hostname of each entry: "https://app.x.com/" and "127.0.0.1:3000" would
// never match a host.
func cleanScope(scope []string) ([]string, error) {
	var clean []string
	for _, h := range scope {
		h = strings.ToLower(strings.TrimSpace(h))
		if u, err := url.Parse(h); err == nil && u.Host != "" {
			h = u.Host
		}
		h = (&url.URL{Host: h}).Hostname()
		if h != "" && !slices.Contains(clean, h) {
			clean = append(clean, h)
		}
	}
	if len(clean) == 0 {
		return nil, errors.New("scope needs at least one host")
	}
	return clean, nil
}

// Open opens an existing project.
func Open(name string) (*Store, error) {
	dir, err := projectDir(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "jsmin.db")); err != nil {
		return nil, fmt.Errorf("project %q not found (run: jsmin init %s --scope <hosts>)", name, name)
	}
	s, err := open(dir, name)
	if err != nil {
		return nil, err
	}
	var raw string
	if err := s.db.QueryRow(`SELECT v FROM meta WHERE k='scope'`).Scan(&raw); err != nil {
		s.Close()
		return nil, err
	}
	return s, json.Unmarshal([]byte(raw), &s.Scope)
}

func open(dir, name string) (*Store, error) {
	db, err := sql.Open("sqlite", filepath.Join(dir, "jsmin.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// P1 databases predate the import counter; the error just means the column exists.
	db.Exec(`ALTER TABLE sightings ADD COLUMN import_id INTEGER NOT NULL DEFAULT 0`)
	db.Exec(`ALTER TABLE imports ADD COLUMN info TEXT NOT NULL DEFAULT ''`)
	return &Store{db: db, dir: dir, Name: name}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ProfileDir is the Chrome profile of one role: the person logs in once and it stays.
func (s *Store) ProfileDir(role string) (string, error) {
	if !reName.MatchString(role) {
		return "", fmt.Errorf("role must match %s", reName)
	}
	return filepath.Join(s.dir, "profiles", role), nil
}

// Hash is the content address used everywhere.
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *Store) blobPath(hash string) string { return filepath.Join(s.dir, "blobs", hash[:2], hash) }

// PutAsset records an asset; with a body it also writes the blob. created is false when the
// hash was already known (same content under a new name is not new).
func (s *Store) PutAsset(a Asset, body []byte) (created bool, err error) {
	if a.HasBody {
		p := s.blobPath(a.Hash)
		if _, err := os.Stat(p); err != nil {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return false, err
			}
			tmp := p + ".tmp"
			if err := os.WriteFile(tmp, body, 0o600); err != nil {
				return false, err
			}
			if err := os.Rename(tmp, p); err != nil {
				return false, err
			}
		}
	}
	if a.Transform == "" {
		a.Transform = "raw"
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO assets(hash,size,kind,derived_from,transform,has_body) VALUES(?,?,?,?,?,?)`,
		a.Hash, a.Size, a.Kind, a.DerivedFrom, a.Transform, a.HasBody)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 && a.HasBody { // known before only as out-of-scope metadata
		_, err = s.db.Exec(`UPDATE assets SET has_body=1 WHERE hash=?`, a.Hash)
	}
	return n == 1, err
}

func (s *Store) Blob(hash string) ([]byte, error) { return os.ReadFile(s.blobPath(hash)) }

// AddSighting is idempotent: re-importing the same file adds nothing.
func (s *Store) AddSighting(g Sighting) (bool, error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO sightings(asset,role,sector,source,session,url,method,seen_at,import_id) VALUES(?,?,?,?,?,?,?,?,?)`,
		g.Asset, g.Role, g.Sector, g.Source, g.Session, g.URL, g.Method, g.SeenAt, g.ImportID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Pending lists assets with a body that this analyzer version has not processed yet.
func (s *Store) Pending(analyzer string) ([]Asset, error) {
	rows, err := s.db.Query(`SELECT hash,size,kind,derived_from,transform FROM assets
		WHERE has_body=1 AND hash NOT IN (SELECT asset FROM analyses WHERE analyzer=?) ORDER BY hash`, analyzer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Asset
	for rows.Next() {
		a := Asset{HasBody: true}
		if err := rows.Scan(&a.Hash, &a.Size, &a.Kind, &a.DerivedFrom, &a.Transform); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// BodyAsset is a stored body and one URL it (or the asset it was split from) was seen at.
type BodyAsset struct {
	Asset
	URL string
}

// Assets lists every asset with a stored body, for read-only search.
func (s *Store) Assets() ([]BodyAsset, error) {
	rows, err := s.db.Query(`SELECT a.hash,a.size,a.kind,a.derived_from,a.transform,
		COALESCE((SELECT MIN(url) FROM sightings g WHERE g.asset=a.hash OR (a.derived_from<>'' AND g.asset=a.derived_from)),'')
		FROM assets a WHERE a.has_body=1 ORDER BY a.hash`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BodyAsset
	for rows.Next() {
		a := BodyAsset{Asset: Asset{HasBody: true}}
		if err := rows.Scan(&a.Hash, &a.Size, &a.Kind, &a.DerivedFrom, &a.Transform, &a.URL); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveAnalysis replaces an asset's findings for one analyzer version. Evidence that does not
// point at real bytes is dropped, and a finding left without evidence is dropped (invariant #3).
func (s *Store) SaveAnalysis(asset, analyzer string, fs []model.Finding) (kept, dropped int, err error) {
	blobs := map[string][]byte{}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM findings WHERE asset=? AND analyzer=?`, asset, analyzer); err != nil {
		return 0, 0, err
	}
	for _, f := range fs {
		var ok []model.Evidence
		for _, e := range f.Evidence {
			b, seen := blobs[e.Asset]
			if !seen {
				b, _ = s.Blob(e.Asset)
				blobs[e.Asset] = b
			}
			if e.Valid(b) {
				ok = append(ok, e)
			}
		}
		if len(ok) == 0 {
			dropped++
			continue
		}
		f.Evidence = ok
		data, err := json.Marshal(f)
		if err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO findings(asset,analyzer,data) VALUES(?,?,?)`, asset, analyzer, string(data)); err != nil {
			return 0, 0, err
		}
		kept++
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO analyses(asset,analyzer) VALUES(?,?)`, asset, analyzer); err != nil {
		return 0, 0, err
	}
	return kept, dropped, tx.Commit()
}

// InScope matches a host (port ignored) against the project scope: exact, or "*.x.com" for
// any subdomain of x.com.
func (s *Store) InScope(host string) bool { return scope.MatchHost(s.Scope, host) }

// Entity is a finding merged across every asset and source in the project.
type Entity struct {
	model.Finding
	FirstSeen   int64          `json:"first_seen"`
	FirstImport int64          `json:"first_import"` // id of the jsmin import that first brought it in
	Status      string         `json:"status"`       // new | seen | ignored
	Note        string         `json:"note,omitempty"`
	ChangedAt   int64          `json:"changed_at"` // import id of the last attrs change, 0 = never
	PrevAttrs   map[string]any `json:"prev_attrs,omitempty"`
	ignoredAt   int64
	LastSeen    int64    `json:"last_seen"`
	Roles       []string `json:"roles"`
	Called      []string `json:"called_by,omitempty"` // roles whose requests to it were observed
	Sectors     []string `json:"sectors"`
	InScope     bool     `json:"in_scope"`
	// lib only, from `jsmin vulns` (OSV); display only, never in attrs or rank
	Vulns          []Vuln   `json:"vulns,omitempty"`
	VulnsUnchecked []string `json:"vulns_unchecked,omitempty"` // versions not looked up yet
}

type rootInfo struct {
	origins        []string
	first, last    int64
	firstImport    int64
	roles, sectors []string
}

// Entities merges the current analyzer's findings into project-wide entities.
// A relative endpoint ("/api/x") takes the origin of each in-scope URL its asset was
// loaded from; with none it becomes "?/api/x".
func (s *Store) Entities() ([]Entity, error) {
	parents := map[string]string{}
	prow, err := s.db.Query(`SELECT hash, derived_from FROM assets WHERE derived_from != ''`)
	if err != nil {
		return nil, err
	}
	for prow.Next() {
		var h, p string
		if err := prow.Scan(&h, &p); err != nil {
			prow.Close()
			return nil, err
		}
		parents[h] = p
	}
	prow.Close()

	roots := map[string]*rootInfo{}
	srow, err := s.db.Query(`SELECT asset, role, sector, url, seen_at, import_id FROM sightings`)
	if err != nil {
		return nil, err
	}
	for srow.Next() {
		var a, role, sector, u string
		var at, imp int64
		if err := srow.Scan(&a, &role, &sector, &u, &at, &imp); err != nil {
			srow.Close()
			return nil, err
		}
		r := roots[a]
		if r == nil {
			r = &rootInfo{first: at, last: at, firstImport: imp}
			roots[a] = r
		}
		r.firstImport = min(r.firstImport, imp)
		r.first, r.last = min(r.first, at), max(r.last, at)
		r.roles = model.Union(r.roles, []string{role})
		r.sectors = model.Union(r.sectors, []string{sector})
		if pu, err := url.Parse(u); err == nil && (pu.Scheme == "http" || pu.Scheme == "https") && s.InScope(pu.Host) {
			r.origins = model.Union(r.origins, []string{pu.Scheme + "://" + strings.ToLower(pu.Host)})
		}
	}
	srow.Close()
	rootOf := func(h string) *rootInfo {
		for i := 0; i < 16 && parents[h] != ""; i++ {
			h = parents[h]
		}
		if r := roots[h]; r != nil {
			return r
		}
		return &rootInfo{}
	}

	frow, err := s.db.Query(`SELECT asset, data FROM findings WHERE analyzer=?`, model.AnalyzerVersion)
	if err != nil {
		return nil, err
	}
	defer frow.Close()
	byKey := map[string]*Entity{}
	relPath := map[string]string{} // endpoint key -> its path when some asset named it relative
	for frow.Next() {
		var asset, data string
		if err := frow.Scan(&asset, &data); err != nil {
			return nil, err
		}
		var f model.Finding
		if err := json.Unmarshal([]byte(data), &f); err != nil {
			return nil, err
		}
		r := rootOf(asset)
		for _, id := range resolve(f, r.origins) {
			g := f
			g.Identity = id
			if f.Kind == model.Endpoint && strings.HasPrefix(f.Identity, "/") {
				relPath[g.Key()] = f.Identity
			}
			e := byKey[g.Key()]
			if e == nil {
				e = &Entity{Finding: g, FirstSeen: r.first, LastSeen: r.last, FirstImport: r.firstImport}
				byKey[g.Key()] = e
			} else {
				e.Finding = model.Merge(e.Finding, g)
				if r.first != 0 && (e.FirstSeen == 0 || r.first < e.FirstSeen) {
					e.FirstSeen = r.first
				}
				e.LastSeen = max(e.LastSeen, r.last)
				if r.firstImport != 0 && (e.FirstImport == 0 || r.firstImport < e.FirstImport) {
					e.FirstImport = r.firstImport
				}
			}
			e.Roles = model.Union(e.Roles, r.roles)
			e.Sectors = model.Union(e.Sectors, r.sectors)
			if (f.Kind == model.Endpoint || f.Kind == model.GraphQLOp) && slices.Contains(f.Sources, "observed") {
				e.Called = model.Union(e.Called, r.roles)
			}
		}
	}
	if err := frow.Err(); err != nil {
		return nil, err
	}

	dropNavigation(byKey, relPath)
	dropWeakFragments(byKey, relPath)
	if err := s.annotate(byKey); err != nil {
		return nil, err
	}
	s.mergeUnknownOrigin(byKey)
	out := make([]Entity, 0, len(byKey))
	for _, e := range byKey {
		e.InScope = s.entityInScope(e.Finding)
		// Independent sources agreeing raise confidence; a weak candidate is not one.
		strong := len(e.Sources)
		if slices.Contains(e.Sources, "weak") {
			strong--
		}
		e.Confidence = min(1, e.Confidence+0.1*float64(max(0, strong-1)))
		if !e.InScope {
			e.Interest *= 0.3
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Interest != b.Interest {
			return a.Interest > b.Interest
		}
		if a.Confidence != b.Confidence {
			return a.Confidence > b.Confidence
		}
		return a.Key() < b.Key()
	})
	attachVulns(out)
	return out, nil
}

// resolve gives the project-level identities of a finding from one asset.
func resolve(f model.Finding, origins []string) []string {
	if (f.Kind != model.Endpoint && f.Kind != model.Param) || !strings.HasPrefix(f.Identity, "/") {
		return []string{f.Identity}
	}
	if len(origins) == 0 {
		return []string{"?" + f.Identity}
	}
	out := make([]string, len(origins))
	for i, o := range origins {
		out[i] = o + f.Identity
	}
	return out
}

func (s *Store) entityInScope(f model.Finding) bool {
	switch f.Kind {
	case model.Host:
		return s.InScope(f.Identity)
	case model.Endpoint, model.Param:
		if strings.HasPrefix(f.Identity, "?") {
			return true // unknown base: keep visible
		}
		if u, err := url.Parse(strings.SplitN(f.Identity, " ", 2)[0]); err == nil && u.Host != "" {
			return s.InScope(u.Host)
		}
	}
	return true
}

// Source is a stored body, one URL it was seen at, and the import that first brought it.
type Source struct {
	URL, Hash, Kind string
	First           int64
}

// Sources lists in-scope bodies of the given kinds with their http(s) URLs, and for every URL
// already known in the project the last import that saw it. `fetch` asks again for a known URL
// only when a body naming it arrived in a later import (the page changed: same name, maybe new
// content); a URL that never gave a body (404, SPA fallback) is never asked again.
func (s *Store) Sources(kinds ...string) (srcs []Source, known map[string]int64, err error) {
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	rows, err := s.db.Query(`SELECT g.url, a.hash, a.kind, a.has_body, MAX(g.import_id),
  (SELECT MIN(f.import_id) FROM sightings f WHERE f.asset=a.hash)
  FROM sightings g JOIN assets a ON a.hash=g.asset GROUP BY g.url, a.hash`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	known = map[string]int64{}
	for rows.Next() {
		var src Source
		var body bool
		var last int64
		if err := rows.Scan(&src.URL, &src.Hash, &src.Kind, &body, &last, &src.First); err != nil {
			return nil, nil, err
		}
		known[src.URL] = max(known[src.URL], last)
		if body && want[src.Kind] && (strings.HasPrefix(src.URL, "http://") || strings.HasPrefix(src.URL, "https://")) {
			srcs = append(srcs, src)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	tried, err := s.db.Query(`SELECT url FROM fetched`)
	if err != nil {
		return nil, nil, err
	}
	defer tried.Close()
	for tried.Next() {
		var u string
		tried.Scan(&u)
		if _, ok := known[u]; !ok {
			known[u] = math.MaxInt64 // a 404 or SPA fallback is not asked for again
		}
	}
	return srcs, known, tried.Err()
}

// MarkFetched remembers that fetch asked for a URL, whatever came back.
func (s *Store) MarkFetched(url, outcome string, at int64) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO fetched(url,outcome,at) VALUES(?,?,?)`, url, outcome, at)
	return err
}

// mergeUnknownOrigin folds "?/p" into "<origin>/p" when exactly one in-scope origin has that
// path: the code's call (base not resolved) and the observed request are one endpoint. Runs on
// the merged project (code and request sit in different assets) after triage, so the "?"
// copy's status/note carry over. Ambiguous paths (several origins) keep their "?" copy.
func (s *Store) mergeUnknownOrigin(byKey map[string]*Entity) {
	byPath := map[string][]*Entity{}
	for _, e := range byKey {
		if e.Kind != model.Endpoint || strings.HasPrefix(e.Identity, "?") || e.Weak() {
			continue // a weak candidate never takes a strong one's identity
		}
		if u, err := url.Parse(e.Identity); err == nil && u.Host != "" && s.InScope(u.Host) {
			p := strings.TrimPrefix(e.Identity, u.Scheme+"://"+u.Host)
			byPath[p] = append(byPath[p], e)
		}
	}
	into := map[string]string{} // "?/p" -> "<origin>/p"
	for k, e := range byKey {
		if e.Kind != model.Endpoint || !strings.HasPrefix(e.Identity, "?") {
			continue
		}
		ts := byPath[e.Identity[1:]]
		if len(ts) != 1 {
			continue
		}
		absorb(ts[0], e)
		into[e.Identity] = ts[0].Identity
		delete(byKey, k)
	}
	for k, e := range byKey {
		ep, name, ok := strings.Cut(e.Identity, " ⟶ ")
		if e.Kind != model.Param || !ok || into[ep] == "" {
			continue
		}
		delete(byKey, k)
		e.Identity = into[ep] + " ⟶ " + name
		if t := byKey[e.Key()]; t != nil {
			absorb(t, e)
		} else {
			byKey[e.Key()] = e
		}
	}
}

// absorb merges entity b into a: findings, time, roles, and b's triage when a has none.
func absorb(a, b *Entity) {
	a.Finding = model.Merge(a.Finding, b.Finding)
	if b.FirstSeen != 0 && (a.FirstSeen == 0 || b.FirstSeen < a.FirstSeen) {
		a.FirstSeen = b.FirstSeen
	}
	if b.FirstImport != 0 && (a.FirstImport == 0 || b.FirstImport < a.FirstImport) {
		a.FirstImport = b.FirstImport
	}
	a.LastSeen = max(a.LastSeen, b.LastSeen)
	a.Roles = model.Union(a.Roles, b.Roles)
	a.Called = model.Union(a.Called, b.Called)
	a.Sectors = model.Union(a.Sectors, b.Sectors)
	if a.Status == "new" && b.Status != "new" {
		a.Status, a.Note, a.ignoredAt = b.Status, b.Note, b.ignoredAt
	}
	if b.ChangedAt > a.ChangedAt {
		a.ChangedAt, a.PrevAttrs = b.ChangedAt, b.PrevAttrs
	}
}

// dropNavigation demotes "endpoints" that are the app moving between its own pages to weak
// candidates (hidden by default, §10): named only as a relative path, never with a method, and
// equal to a client route defined anywhere in the project (navigate("/dashboard"), routerLink
// "/address/edit/"+id). Route and navigation often sit in different files, so this runs on the
// merged project, not per asset.
func dropNavigation(byKey map[string]*Entity, relPath map[string]string) {
	routes := map[string]bool{}
	for _, e := range byKey {
		if e.Kind == model.Route {
			routes[e.Identity] = true
		}
	}
	if len(routes) == 0 {
		return
	}
	nav := map[string]bool{}
	for k, p := range relPath {
		e := byKey[k]
		if ms, _ := model.Strings(e.Attrs["methods"]); len(ms) > 0 || !(routes[p] || routes[p+"/{}"]) {
			continue
		}
		nav[e.Identity] = true
		weaken(e, "a relative path equal to a client route: likely navigation, not a request")
	}
	for _, e := range byKey {
		if ep, _, ok := strings.Cut(e.Identity, " ⟶ "); e.Kind == model.Param && ok && nav[ep] {
			weaken(e, "param of a likely navigation path")
		}
	}
}

// weaken turns an entity into a weak candidate: kept, hidden by default, its reason and former
// sources in observations.
func weaken(e *Entity, reason string) {
	obs := maps.Clone(e.Observations)
	if obs == nil {
		obs = map[string]any{}
	}
	obs["weak"] = []string{reason}
	obs["weak_from"] = e.Sources
	e.Observations, e.Sources = obs, []string{"weak"}
	e.Confidence, e.Interest = min(e.Confidence, 0.15), min(e.Interest, 0.05)
}

// dropWeakFragments drops a weak endpoint named as a relative path "/a/b" (2+ segments) when a
// strong endpoint's path ends with it: the constant a strong rule already folded into a full URL
// ("api/auth/login" of "?/identity/api/auth/login"), often declared in another file than the call.
func dropWeakFragments(byKey map[string]*Entity, relPath map[string]string) {
	var strong []string
	for _, e := range byKey {
		if e.Kind == model.Endpoint && !e.Weak() {
			strong = append(strong, e.Identity)
		}
	}
	for k, e := range byKey {
		frag := relPath[k]
		if e.Kind != model.Endpoint || !e.Weak() || strings.Count(frag, "/") < 2 {
			continue
		}
		if slices.ContainsFunc(strong, func(p string) bool { return strings.HasSuffix(p, frag) }) {
			delete(byKey, k)
		}
	}
}
