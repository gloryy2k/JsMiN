# jsmin

Personal, passive client-side attack-surface ledger for pentests (web + Android).
Design and rules: [CLAUDE.md](CLAUDE.md) — the single source of truth.

## Build (Windows)

Needs Go and **gcc for CGO** (jsluice uses tree-sitter): MSYS2 `ucrt64` gcc on `PATH`.

```powershell
$env:CGO_ENABLED = "1"
go build -o jsmin.exe ./cmd/jsmin
.\jsmin.exe doctor
```

The exe icon comes from `cmd/jsmin/rsrc_windows_amd64.syso`, which `go build` picks up by itself. To change it:
edit `design/icon/make_icon.py`, run `python design/icon/make_icon.py`, then in `cmd/jsmin` run
`windres -O coff -o rsrc_windows_amd64.syso jsmin.rc` (windres ships with the MSYS2 gcc).

`jsmin doctor` checks the store folder, gcc (build only), Chrome (`record`), Java and
jadx 1.5.x (`import .apk`). Exit 0 = all present, 1 = something missing (see `needed_for`).

## Use

**Dashboard:** `jsmin ui` (or double-click `jsmin.exe`) serves http://127.0.0.1:7811/ and opens it.
Everything below has a button there: overview, findings with evidence and triage, agent
analyses (`analysis/*.md`), record/import/fetch (fetch still shows the plan first), export,
scope. Only this computer can open it. `--port`, `--no-open`.

```powershell
jsmin init acme --scope app.acme.com,*.api.acme.com
jsmin record --project acme --role anon [--proxy 127.0.0.1:8080]   # you drive Chrome; close it to finish
jsmin import burp.xml|file.har|folder|base.apk|mask-scan.json --project acme --role admin
jsmin list --project acme [--kind endpoint|secret|param|route|lib|host|graphql_op] [--all]   # --all: also out-of-scope, ignored and weak (low-confidence) candidates
jsmin fetch --project acme --plan      # lists lazy chunks/.map the stored code names (webpack, Next, Vite); sends nothing
jsmin fetch --project acme --yes       # GET those (in scope, static files only)
jsmin vulns --project acme --plan|--yes   # known advisories of the libs found (npm; Android libs as Maven), from OSV — sends only package name + version to api.osv.dev
jsmin new | changed | stale --days 30 | roles --high admin --low anon --project acme
jsmin report --project acme            # static HTML
jsmin export --project acme --format openapi --out acme.json   # for atz
```

Every command takes `--json` (one object with `schema_version`). Exit codes: 0 ok,
1 results to look at, 2 error or partial.

Android: `--jadx <jadx or jadx-gui folder>` or `JSMIN_JADX`; split APKs next to
`base.apk` are picked up. MCP (read-only): `claude mcp add --scope user jsmin -- <path>\jsmin.exe mcp`.

Data lives in `%USERPROFILE%\.jsmin\projects\<project>\` (override with `JSMIN_HOME`).

## Test

```powershell
go test ./...                                   # includes the benchmark gate
$env:JSMIN_JADX = "E:\TOOL-github\jadx-gui-1.5.2-win"; go test ./cmd/jsmin -run Android
```

## Agent skills

`skills/js-analyze` (deep analysis of a project over MCP) and `skills/pentest-toolbelt` (jsmin + atz + MASK
orchestration) are the source of the Claude Code skills. Link them into `~/.claude/skills` once:

```powershell
cmd /c mklink /J "$env:USERPROFILE\.claude\skills\js-analyze" "E:\code\jsmin\skills\js-analyze"
cmd /c mklink /J "$env:USERPROFILE\.claude\skills\pentest-toolbelt" "E:\code\jsmin\skills\pentest-toolbelt"
```

For claude.ai, zip a skill folder and upload it; keep no zip in the repo.
