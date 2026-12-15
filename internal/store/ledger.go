package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Ledger (CLAUDE.md §5). Time for "new"/"changed" is the jsmin import counter, not the
// capture clock: each import (or analyzer-upgrade reanalysis) gets the next id.

// BeginImport opens a new import and returns its id.
func (s *Store) BeginImport(source, path string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO imports(source,path,at) VALUES(?,?,?)`, source, path, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// LastImport is the newest import id (0 when nothing was imported).
func (s *Store) LastImport() (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(id) FROM imports`).Scan(&id)
	return id.Int64, err
}

// LastNewImport is the newest import that brought in an asset never seen before: the
// "last" of `new`. A reanalyze, a re-import of the same files or an empty record brings
// nothing new, so it must not hide what the import before it found.
func (s *Store) LastNewImport() (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(f) FROM (SELECT MIN(import_id) f FROM sightings GROUP BY asset)`).Scan(&id)
	return id.Int64, err
}

// ImportSince gives the first import made at or after a unix time (a date filter).
func (s *Store) ImportSince(unix int64) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRow(`SELECT MIN(id) FROM imports WHERE at >= ?`, unix).Scan(&id)
	if !id.Valid {
		return 1 << 62, err // nothing since then
	}
	return id.Int64, err
}

type historyRow struct {
	attrs string
	imp   int64
}

func (s *Store) history() (map[string][2]*historyRow, error) {
	rows, err := s.db.Query(`SELECT kind, identity, attrs, import_id FROM attr_history ORDER BY import_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h := map[string][2]*historyRow{} // key -> {latest, previous}
	for rows.Next() {
		var k, id string
		r := &historyRow{}
		if err := rows.Scan(&k, &id, &r.attrs, &r.imp); err != nil {
			return nil, err
		}
		key := k + "\x00" + id
		h[key] = [2]*historyRow{r, h[key][0]}
	}
	return h, rows.Err()
}

// annotate adds triage status and attrs history to entities keyed by Finding.Key().
func (s *Store) annotate(byKey map[string]*Entity) error {
	rows, err := s.db.Query(`SELECT kind, identity, status, note, import_id FROM triage`)
	if err != nil {
		return err
	}
	type tri struct {
		status, note string
		imp          int64
	}
	triage := map[string]tri{}
	for rows.Next() {
		var k, id string
		var t tri
		if err := rows.Scan(&k, &id, &t.status, &t.note, &t.imp); err != nil {
			rows.Close()
			return err
		}
		triage[k+"\x00"+id] = t
	}
	rows.Close()
	h, err := s.history()
	if err != nil {
		return err
	}
	for key, e := range byKey {
		e.Status = "new"
		if t, ok := triage[key]; ok {
			e.Status, e.Note = t.status, t.note
			if t.status == "ignored" {
				e.ignoredAt = t.imp
			}
		}
		if r := h[key]; r[0] != nil && r[1] != nil {
			e.ChangedAt = r[0].imp
			json.Unmarshal([]byte(r[1].attrs), &e.PrevAttrs)
		}
	}
	return nil
}

// Hidden: ignored, and its attrs have not changed since it was ignored; or only a weak
// candidate (§10 "thừa còn hơn thiếu": kept, shown with --all).
func (e Entity) Hidden() bool {
	return (e.Status == "ignored" && e.ChangedAt <= e.ignoredAt) || e.Weak()
}

// Weak: every source of the entity is a weak candidate rule.
func (e Entity) Weak() bool {
	for _, s := range e.Sources {
		if s != "weak" {
			return false
		}
	}
	return len(e.Sources) > 0
}

// RecordAttrs appends attrs that differ from each entity's last recorded attrs.
// Only attrs take part, never observations (§5).
func (s *Store) RecordAttrs(es []Entity, importID int64) (changed int, err error) {
	h, err := s.history()
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, e := range es {
		b, _ := json.Marshal(e.Attrs) // map keys are sorted, sets are sorted: canonical
		last := h[e.Key()][0]
		if last != nil && last.attrs == string(b) {
			continue
		}
		if last != nil {
			changed++
		}
		if _, err := tx.Exec(`INSERT INTO attr_history(kind,identity,attrs,import_id) VALUES(?,?,?,?)`,
			string(e.Kind), e.Identity, string(b), importID); err != nil {
			return 0, err
		}
	}
	return changed, tx.Commit()
}

// SetTriage marks an entity new | seen | ignored, remembered by (kind, identity) so a
// chunk that changes hash keeps it.
func (s *Store) SetTriage(kind, identity, status, note string) error {
	imp, err := s.LastImport()
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO triage(kind,identity,status,note,import_id,updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(kind,identity) DO UPDATE SET status=excluded.status, note=excluded.note,
		import_id=excluded.import_id, updated_at=excluded.updated_at`, kind, identity, status, note, imp, time.Now().Unix())
	return err
}
