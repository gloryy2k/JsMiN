package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"jsmin/internal/model"
	"jsmin/internal/store"
)

const exitReview = 1 // results a person should look at

type ledgerOpts struct {
	kind, since, high, low, status, note, format, out, base string
	days                                                    int
	all, json                                               bool
	pos                                                     []string
}

// ledger runs the read-side commands of CLAUDE.md §5 plus report/export.
func ledger(cmd string, st *store.Store, es []store.Entity, o ledgerOpts, w io.Writer) (any, int, error) {
	keep := func(e store.Entity) bool {
		return (o.kind == "" || string(e.Kind) == o.kind) && (o.all || (e.InScope && !e.Hidden()))
	}
	switch cmd {
	case "new":
		t, byImport, err := sinceOf(st, o.since)
		if err != nil {
			return nil, exitPartial, err
		}
		return show(w, o, filter(es, func(e store.Entity) bool {
			if byImport {
				return keep(e) && e.FirstImport >= t
			}
			return keep(e) && e.FirstSeen >= t
		}), "new since "+o.since)

	case "changed":
		t, byImport, err := sinceOf(st, o.since)
		if err != nil {
			return nil, exitPartial, err
		}
		if !byImport {
			if t, err = st.ImportSince(t); err != nil {
				return nil, exitPartial, err
			}
		}
		// An ignored entity whose attrs changed is no longer hidden, so it surfaces here.
		return show(w, o, filter(es, func(e store.Entity) bool { return keep(e) && e.ChangedAt != 0 && e.ChangedAt >= t }),
			"attrs changed since "+o.since)

	case "stale":
		cut := time.Now().Add(-time.Duration(o.days) * 24 * time.Hour).Unix()
		return show(w, o, filter(es, func(e store.Entity) bool { return keep(e) && e.LastSeen < cut }),
			fmt.Sprintf("not seen for %d days (not seen ≠ removed)", o.days))

	case "roles":
		if o.high == "" || o.low == "" {
			return nil, exitPartial, errors.New("usage: jsmin roles --project p --high admin --low anon")
		}
		return show(w, o, filter(es, func(e store.Entity) bool { return keep(e) && roleOnly(e, o.high, o.low) }),
			"seen as "+o.high+", not yet seen as "+o.low)

	case "ignore":
		if len(o.pos) != 1 || o.kind == "" {
			return nil, exitPartial, errors.New(`usage: jsmin ignore "<identity>" --kind endpoint --project p [--status ignored|seen|new] [--note ...]`)
		}
		if !slices.Contains([]string{"ignored", "seen", "new"}, o.status) {
			return nil, exitPartial, fmt.Errorf("status must be ignored, seen or new")
		}
		if !slices.ContainsFunc(es, func(e store.Entity) bool { return string(e.Kind) == o.kind && e.Identity == o.pos[0] }) {
			return nil, exitPartial, fmt.Errorf("no %s entity %q (copy the identity from jsmin list)", o.kind, o.pos[0])
		}
		if err := st.SetTriage(o.kind, o.pos[0], o.status, o.note); err != nil {
			return nil, exitPartial, err
		}
		if !o.json {
			fmt.Fprintf(w, "%s %s -> %s\n", o.kind, o.pos[0], o.status)
		}
		return map[string]string{"kind": o.kind, "identity": o.pos[0], "status": o.status}, exitOK, nil

	case "export":
		sel := filter(es, func(e store.Entity) bool {
			return keep(e) && (o.high == "" || roleOnly(e, o.high, o.low))
		})
		var doc []byte
		var n int
		var err error
		switch o.format {
		case "openapi":
			doc, n, err = openAPI(st, sel, es, o)
		case "wordlist", "params":
			doc, n = wordlist(sel, o.format)
		default:
			err = fmt.Errorf("format must be openapi, wordlist or params")
		}
		if err != nil {
			return nil, exitPartial, err
		}
		if o.out == "" {
			if o.json {
				return map[string]any{"format": o.format, "count": n, "document": string(doc)}, exitOK, nil
			}
			w.Write(doc)
			return nil, exitOK, nil
		}
		if err := os.WriteFile(o.out, doc, 0o600); err != nil {
			return nil, exitPartial, err
		}
		if !o.json {
			fmt.Fprintf(w, "%d entries -> %s\n", n, o.out)
		}
		return map[string]any{"format": o.format, "count": n, "path": o.out}, exitOK, nil

	case "report":
		p := o.out
		if p == "" {
			p = filepath.Join(store.Home(), "projects", st.Name, "report.html")
		}
		if err := writeReport(st, es, p); err != nil {
			return nil, exitPartial, err
		}
		abs, _ := filepath.Abs(p)
		if !o.json {
			fmt.Fprintln(w, "report:", abs)
		}
		return map[string]string{"path": abs}, exitOK, nil
	}
	return nil, exitPartial, fmt.Errorf("unknown command %q", cmd)
}

// sinceOf parses --since: "last" is the latest import that brought something in, a date is a unix time.
func sinceOf(st *store.Store, since string) (t int64, byImport bool, err error) {
	if since == "" || since == "last" {
		t, err = st.LastNewImport()
		return t, true, err
	}
	d, err := time.ParseInLocation("2006-01-02", since, time.Local)
	if err != nil {
		return 0, false, fmt.Errorf("--since wants last or YYYY-MM-DD")
	}
	return d.Unix(), false, nil
}

// roleOnly: seen as high, never (yet) as low — in a loaded asset, or in an observed request
// (§5: two signals; code every role loads can still be called only by the high one).
// Absence is "not seen", not "not allowed".
func roleOnly(e store.Entity, high, low string) bool {
	return (slices.Contains(e.Roles, high) && !slices.Contains(e.Roles, low)) ||
		(slices.Contains(e.Called, high) && !slices.Contains(e.Called, low))
}

func filter(es []store.Entity, ok func(store.Entity) bool) []store.Entity {
	out := []store.Entity{}
	for _, e := range es {
		if ok(e) {
			out = append(out, e)
		}
	}
	return out
}

func show(w io.Writer, o ledgerOpts, es []store.Entity, title string) (any, int, error) {
	if !o.json {
		fmt.Fprintf(w, "# %d %s\n", len(es), title)
		for _, e := range es {
			line := fmt.Sprintf("%-8s %-70s %-14s roles=%v int=%.2f", e.Kind, e.Identity, brief(e.Kind, e.Attrs), e.Roles, e.Interest)
			if len(e.Called) > 0 {
				line += fmt.Sprintf(" called=%v", e.Called)
			}
			line += vulnNote(e)
			if e.PrevAttrs != nil && e.ChangedAt != 0 {
				line += fmt.Sprintf("  was %v", e.PrevAttrs)
			}
			fmt.Fprintln(w, line)
		}
	}
	code := exitOK
	if len(es) > 0 {
		code = exitReview
	}
	return map[string]any{"count": len(es), "entities": es}, code, nil
}

func wordlist(es []store.Entity, format string) ([]byte, int) {
	seen := map[string]bool{}
	for _, e := range es {
		switch {
		case format == "wordlist" && e.Kind == model.Endpoint:
			seen[endpointPath(e.Identity)] = true
		case format == "params" && e.Kind == model.Param:
			if _, name, ok := strings.Cut(e.Identity, " ⟶ "); ok {
				seen[name] = true
			}
		}
	}
	lines := make([]string, 0, len(seen))
	for l := range seen {
		lines = append(lines, l)
	}
	slices.Sort(lines)
	if len(lines) == 0 {
		return nil, 0
	}
	return []byte(strings.Join(lines, "\n") + "\n"), len(lines)
}

// endpointPath drops the origin from an endpoint identity ("?/x", "https://h/x" -> "/x").
func endpointPath(id string) string {
	if strings.HasPrefix(id, "?") {
		return id[1:]
	}
	if u, err := url.Parse(id); err == nil && u.Host != "" {
		return u.Path
	}
	return id
}
