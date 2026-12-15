package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Reads and writes the dashboard (jsmin ui) needs beyond the CLI's.

// Import is one row of the imports table with what it brought in.
type Import struct {
	ID       int64           `json:"id"`
	Source   string          `json:"source"` // record | har | burp-xml | dir | apk | mask | fetch | reanalyze
	Path     string          `json:"path"`   // file, role (record/fetch) or analyzer version (reanalyze)
	At       int64           `json:"at"`
	NewFiles int             `json:"new_files"`
	Changed  int             `json:"changed"`
	Info     json.RawMessage `json:"info,omitempty"` // coverage, warnings, partial of that run
}

// Imports lists every import, newest first.
func (s *Store) Imports() ([]Import, error) {
	files, err := s.countBy(`SELECT f, COUNT(*) FROM (SELECT MIN(import_id) f FROM sightings GROUP BY asset) GROUP BY f`)
	if err != nil {
		return nil, err
	}
	changed, err := s.countBy(`SELECT h.import_id, COUNT(*) FROM attr_history h WHERE EXISTS (SELECT 1 FROM attr_history p
		WHERE p.kind=h.kind AND p.identity=h.identity AND p.import_id < h.import_id) GROUP BY h.import_id`)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id, source, path, at, info FROM imports ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Import{}
	for rows.Next() {
		var im Import
		var info string
		if err := rows.Scan(&im.ID, &im.Source, &im.Path, &im.At, &info); err != nil {
			return nil, err
		}
		if json.Valid([]byte(info)) {
			im.Info = json.RawMessage(info)
		}
		im.NewFiles, im.Changed = files[im.ID], changed[im.ID]
		out = append(out, im)
	}
	return out, rows.Err()
}

func (s *Store) countBy(q string) (map[int64]int, error) {
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]int{}
	for rows.Next() {
		var k int64
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		m[k] = n
	}
	return m, rows.Err()
}

// SetImportInfo keeps the run report of an import (coverage, warnings, partial) as JSON.
func (s *Store) SetImportInfo(id int64, info any) error {
	b, err := json.Marshal(info)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE imports SET info=? WHERE id=?`, string(b), id)
	return err
}

// AttrsAt is one recorded version of an entity's attrs.
type AttrsAt struct {
	Import int64          `json:"import"`
	Attrs  map[string]any `json:"attrs"`
}

// AttrHistory lists the attrs an entity had, oldest first.
func (s *Store) AttrHistory(kind, identity string) ([]AttrsAt, error) {
	rows, err := s.db.Query(`SELECT attrs, import_id FROM attr_history WHERE kind=? AND identity=? ORDER BY import_id`, kind, identity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AttrsAt{}
	for rows.Next() {
		var a AttrsAt
		var raw string
		if err := rows.Scan(&raw, &a.Import); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(raw), &a.Attrs)
		out = append(out, a)
	}
	return out, rows.Err()
}

// RoleStat counts what one role brought in.
type RoleStat struct {
	Role     string `json:"role"`
	Scripts  int    `json:"scripts"`
	Requests int    `json:"requests"`
	Pages    int    `json:"pages"`
	LastSeen int64  `json:"last_seen"`
}

// RoleStats lists every role with its distinct scripts, requests and pages.
func (s *Store) RoleStats() ([]RoleStat, error) {
	rows, err := s.db.Query(`SELECT g.role, a.kind, COUNT(DISTINCT g.asset), MAX(g.seen_at) FROM sightings g
		JOIN assets a ON a.hash=g.asset GROUP BY g.role, a.kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[string]*RoleStat{}
	for rows.Next() {
		var role, kind string
		var n int
		var last int64
		if err := rows.Scan(&role, &kind, &n, &last); err != nil {
			return nil, err
		}
		r := by[role]
		if r == nil {
			r = &RoleStat{Role: role}
			by[role] = r
		}
		r.LastSeen = max(r.LastSeen, last)
		switch kind {
		case "js":
			r.Scripts += n
		case "request":
			r.Requests += n
		case "html":
			r.Pages += n
		}
	}
	out := []RoleStat{}
	for _, r := range by {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b RoleStat) int { return strings.Compare(a.Role, b.Role) })
	return out, rows.Err()
}

// SetScope replaces the in-scope hosts. Bodies already stored stay; hosts added only gain
// bodies from the next import (out-of-scope bodies were never kept).
func (s *Store) SetScope(hosts []string) error {
	clean, err := cleanScope(hosts)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(clean)
	if _, err := s.db.Exec(`UPDATE meta SET v=? WHERE k='scope'`, string(b)); err != nil {
		return err
	}
	s.Scope = clean
	return nil
}

// WithScope is a read-only copy of the store that resolves entities under another scope
// (to preview a scope change). It shares the database: never write through it.
func (s *Store) WithScope(hosts []string) (*Store, error) {
	clean, err := cleanScope(hosts)
	if err != nil {
		return nil, err
	}
	c := *s
	c.Scope = clean
	return &c, nil
}

// Delete removes a project for good: its ledger, stored bodies, Chrome profiles and analyses.
// The folder is first renamed aside, which Windows refuses while any file in it is open (another
// jsmin, the MCP server, a recording Chrome): then nothing is touched and the error says so.
func Delete(name string) error {
	dir, err := projectDir(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "jsmin.db")); err != nil {
		return fmt.Errorf("project %q not found", name)
	}
	aside := filepath.Join(filepath.Dir(dir), fmt.Sprintf(".deleted-%s-%d", name, time.Now().UnixNano()))
	if err := os.Rename(dir, aside); err != nil {
		return fmt.Errorf("project %q is in use (another jsmin, the MCP server or a recording Chrome has it open); close it and try again: %w", name, err)
	}
	if err := os.RemoveAll(aside); err != nil {
		return fmt.Errorf("project %q is gone from the list, but some files remain in %s: %w", name, aside, err)
	}
	return nil
}

// LastNewImportBefore is LastNewImport counting only imports begun before a unix time: while a
// recording runs its sightings are stored at once but analysed only at the end, so its own import
// must not yet be "the last that brought something new".
func (s *Store) LastNewImportBefore(at int64) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(f) FROM (SELECT MIN(import_id) f FROM sightings GROUP BY asset)
		WHERE f IN (SELECT id FROM imports WHERE at < ?)`, at).Scan(&id)
	return id.Int64, err
}
