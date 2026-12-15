package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"jsmin/internal/record"
	"jsmin/internal/store"
)

type recordReport struct {
	importReport
	Stats    record.Stats `json:"coverage"`
	Profile  string       `json:"profile"`
	Warnings []string     `json:"warnings,omitempty"`
}

// roleWarning: a role named as logged out ("anon") whose requests carried login markers
// mislabels the session, and role-diff against it is then meaningless (§10, B1).
func roleWarning(role string, signals []string) string {
	if len(signals) == 0 || !slices.Contains([]string{"anon", "anonymous", "guest", "public", "fetch"}, strings.ToLower(role)) {
		return ""
	}
	s := slices.Sorted(slices.Values(signals))
	return fmt.Sprintf("role %q but requests carried login markers (%s): if you were logged in, record again with --role <name> (the profile is per role)", role, strings.Join(s, ", "))
}

// recordSession opens Chrome for the person to drive and stores what it runs and loads,
// until the person closes Chrome or stop closes (Ctrl+C, the dashboard's Stop). progress, if
// set, sees each item stored so far (entries, scripts in scope).
func recordSession(st *store.Store, role, proxy, chrome string, stop <-chan struct{}, progress func(entries, inScope int),
	w io.Writer, asJSON bool) (recordReport, error) {
	rep := recordReport{importReport: importReport{Source: "record", Role: role, Partial: []string{}}}
	prof, err := st.ProfileDir(role)
	if err != nil {
		return rep, err
	}
	rep.Profile = prof
	if chrome != "" { // a wrong path fails before an (empty) import is opened
		if _, err := os.Stat(chrome); err != nil {
			return rep, fmt.Errorf("browser not found: %w", err)
		}
	}
	if rep.ImportID, err = st.BeginImport("record", role); err != nil {
		return rep, err
	}
	before, err := refresh(st) // an analyzer upgrade lands as its own import, not in this one
	if err != nil {
		return rep, err
	}
	rep.EntitiesBefore = len(before)
	session := "record-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	var sinkErr error
	sink := func(it record.Item) {
		if sinkErr != nil {
			return
		}
		rep.Entries++
		if it.InScope {
			rep.InScope++
		}
		sinkErr = rep.put(st, it.Kind, it.Body, it.InScope, store.Sighting{Role: role, Sector: "web", Source: "record",
			Session: session, URL: it.URL, Method: it.Method, SeenAt: time.Now().Unix(), ImportID: rep.ImportID})
		if progress != nil {
			progress(rep.Entries, rep.InScope)
		}
	}
	r, err := record.Start(record.Options{Chrome: chrome, ProfileDir: prof, Proxy: proxy, Role: role}, st.InScope, sink)
	if err != nil {
		return rep, err
	}
	if !asJSON {
		fmt.Fprintf(w, "Chrome is open (profile %s, role %s). Browse the app yourself;\nclose Chrome or press Ctrl+C here to finish.\n", prof, role)
	}
	select {
	case <-r.Done():
	case <-stop:
	}
	rep.Stats = r.Close()
	if msg := roleWarning(role, rep.Stats.AuthSignals); msg != "" {
		rep.Warnings = append(rep.Warnings, msg)
	}
	if sinkErr != nil {
		return rep, sinkErr
	}
	if err := rep.finish(st); err != nil {
		return rep, err
	}
	if err := st.SetImportInfo(rep.ImportID, rep); err != nil {
		return rep, err
	}
	if !asJSON {
		s := rep.Stats
		fmt.Fprintf(w, "scripts %d in scope, %d stored (%d parsed in all); %d documents; %d requests\n",
			s.ScriptsInScope, s.ScriptsStored, s.ScriptsParsed, s.Documents, s.Requests)
		fmt.Fprintf(w, "%d new assets, entities %d -> %d (%d new, %d changed)\n",
			rep.NewAssets, rep.EntitiesBefore, rep.EntitiesAfter, rep.NewEntities, rep.ChangedEntities)
		for _, e := range s.Errors {
			fmt.Fprintln(w, "  error:", e)
		}
		for _, m := range rep.Warnings {
			fmt.Fprintln(w, "WARNING:", m)
		}
	}
	return rep, nil
}
