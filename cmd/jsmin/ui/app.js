// jsmin dashboard. Every piece of target data reaches the page through textContent (h()), never
// as markup: the CSP forbids inline script, and nothing here builds HTML from strings.
"use strict";

const SVG = "http://www.w3.org/2000/svg";
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  if (attrs) for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k === "text") el.textContent = v;
    else if (k === "style") Object.assign(el.style, v);
    else if (k === "dataset") Object.assign(el.dataset, v);
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  for (const c of kids.flat(Infinity)) if (c != null && c !== false) el.append(c instanceof Node ? c : String(c));
  return el;
}
function icon(id, cls) {
  const s = document.createElementNS(SVG, "svg");
  s.setAttribute("class", "i" + (cls ? " " + cls : ""));
  s.setAttribute("aria-hidden", "true");
  const u = document.createElementNS(SVG, "use");
  u.setAttribute("href", "#" + id);
  s.append(u);
  return s;
}
// ---------- language ----------
// English is the source text; vi.js maps an English string to Vietnamese. Target data never goes through
// T(): it only fills the {slots} of a translated sentence, so a path or a role is shown exactly as found.
const LANG = localStorage.getItem("jsmin.lang") === "vi" ? "vi" : "en";
const DICT = LANG === "vi" && typeof VI === "object" ? VI : {};
function T(s, v) {
  const r = DICT[s] ?? s;
  return v ? r.replace(/\{(\w+)\}/g, (m, k) => k in v ? String(v[k]) : m) : r;
}
// TX is T() whose slots may hold nodes: it returns a list for h().
const TX = (s, v) => (DICT[s] ?? s).split(/\{(\w+)\}/).map((x, i) => i % 2 ? (x in v ? v[x] : "{" + x + "}") : x);
// TS translates text the server wrote (job titles, progress, errors); unknown text stays as sent.
function TS(s) {
  if (LANG !== "vi" || !s) return s;
  for (const [re, out] of (typeof VI_SERVER === "object" ? VI_SERVER : [])) {
    const m = re.exec(s);
    if (m) return out.replace(/\{(\d)\}/g, (_, i) => m[i] ?? "");
  }
  return DICT[s] ?? s;
}
// The static page: text nodes and placeholder/title/aria-label whose whole text is a key.
function translatePage() {
  if (LANG !== "vi") return;
  document.documentElement.lang = "vi";
  const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let n; (n = walk.nextNode());) {
    const k = n.nodeValue.trim();
    if (k && DICT[k] != null) n.nodeValue = n.nodeValue.replace(k, () => DICT[k]);
  }
  for (const a of ["placeholder", "title", "aria-label"])
    for (const el of $$(`[${a}]`)) { const v = el.getAttribute(a); if (DICT[v] != null) el.setAttribute(a, DICT[v]); }
}
const plural = (n, one, many) => LANG === "vi" ? `${n} ${T(one)}` : `${n} ${n === 1 ? one : (many || one.replace(/([^aeiou])y$/, "$1ie") + "s")}`;
const clamp01 = x => Math.max(0, Math.min(1, x || 0));

// ---------- api ----------
async function api(path, opts = {}) {
  const init = { method: opts.method || "GET", headers: {} };
  if (opts.body !== undefined) {
    if (opts.raw) { init.body = opts.body; Object.assign(init.headers, opts.headers); }
    else { init.body = JSON.stringify(opts.body); init.headers["Content-Type"] = "application/json"; }
  }
  const r = await fetch(path, init);
  let data = null;
  try { data = await r.json(); } catch { /* not JSON */ }
  if (!r.ok) throw new Error(TS((data && data.error) || `${r.status} ${r.statusText}`));
  return data;
}
const P = (rest) => `/api/p/${encodeURIComponent(S.project)}/${rest}`;

// ---------- state ----------
const S = {
  projects: [], project: null, view: "overview", data: null, ents: [], byKey: new Map(),
  roleNames: [], high: "", low: "", lastNew: 0, imports: new Map(),
  ep: { filter: "all", q: "", method: "any", source: "any", status: "default", layout: "tree", sort: "interest", sel: new Set(), folded: new Set() },
  kv: {}, // per-kind views: {seg, q, ignored}
  analysis: { files: [], other: [], dir: "", texts: new Map(), cards: new Map(), current: null, loaded: false },
  plan: null, job: null, seenJobs: new Map(), drawer: null, loading: false,
  search: { pattern: "", kind: "", res: null },
};
const keyOf = e => e.kind + "\u0000" + e.identity;

// ---------- small formatters ----------
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
function dayLabel(t) {
  const d = new Date(t * 1000), now = new Date();
  const days = Math.round((new Date(now.toDateString()) - new Date(d.toDateString())) / 864e5);
  if (days === 0) return T("today");
  if (days === 1) return T("yesterday");
  if (LANG === "vi") return `${d.getDate()}/${d.getMonth() + 1}${d.getFullYear() !== now.getFullYear() ? "/" + d.getFullYear() : ""}`;
  return `${d.getDate()} ${MONTHS[d.getMonth()]}${d.getFullYear() !== now.getFullYear() ? " " + d.getFullYear() : ""}`;
}
const hhmm = t => { const d = new Date(t * 1000); return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`; };
const when = t => t ? `${dayLabel(t)} ${hhmm(t)}` : "";
const baseName = s => (s || "").split(/[\\/]/).filter(Boolean).pop() || s || "";
function fileOf(url) {
  if (!url) return T("unknown file");
  try { const u = new URL(url); return baseName(u.pathname) || u.host; } catch { return baseName(url); }
}
const num = n => n.toLocaleString("en-US").replace(/,/g, " ");

function splitEndpoint(id) {
  if (id.startsWith("?")) return { origin: "?", path: id.slice(1) || "/" };
  const m = /^(https?:\/\/[^/]+)(.*)$/.exec(id);
  return m ? { origin: m[1], path: m[2] || "/" } : { origin: "", path: id };
}
function paramParts(id) {
  const i = id.indexOf(" ⟶ ");
  return i < 0 ? { ep: "", name: id } : { ep: id.slice(0, i), name: id.slice(i + 3) };
}
function pathNode(path, cls) {
  const el = h("span", { class: "path" + (cls ? " " + cls : "") });
  path.split(/(\{\})/).forEach(p => el.append(p === "{}" ? h("span", { class: "ph", text: "{}" }) : p));
  return el;
}
const arr = v => Array.isArray(v) ? v : (v == null || v === "" ? [] : [v]);
const WRITE = new Set(["POST", "PUT", "PATCH", "DELETE"]);
function methodTags(ms) {
  ms = arr(ms);
  if (!ms.length) return [h("span", { class: "meth q", title: T("No method found in code or traffic: atz will try GET"), text: "GET?" })];
  return ms.map(m => h("span", { class: "meth" + (WRITE.has(m) ? " w" : ""), text: m }));
}
function interestBar(x) {
  const b = h("span", { class: "bar5" + (x >= 0.7 ? " hot" : ""), title: T("interest {x}", { x: (x || 0).toFixed(2) }) }, h("i"));
  b.firstChild.style.width = (clamp01(x) * 100) + "%";
  return b;
}
const isWeak = e => arr(e.sources).length > 0 && arr(e.sources).every(s => s === "weak"); // kept, hidden by default (§10)
const sourceLabels = e => [...new Set(arr(e.sources).map(s => s === "observed" ? "traffic" : "code"))].sort();
const srcTags = e => sourceLabels(e).map(s => h("span", { class: "tag", text: T(s) }));

// ---------- derived ledger facts (same rules as the CLI) ----------
const isNew = e => S.lastNew > 0 && e.first_import >= S.lastNew;
const isChanged = e => !!e.changed_at && S.lastNew > 0 && e.changed_at >= S.lastNew;
const shown = e => e.in_scope && !e.hidden;
function roleOnly(e, hi = S.high, lo = S.low) {
  if (!hi || !lo || hi === lo) return false;
  const r = arr(e.roles), c = arr(e.called_by);
  return (r.includes(hi) && !r.includes(lo)) || (c.includes(hi) && !c.includes(lo));
}
const isStale = e => S.data && e.last_seen < S.data.now - S.data.stale_days * 86400;
function roleRank(r) {
  r = r.toLowerCase();
  if (["anon", "anonymous", "guest", "public", "fetch", "unauth"].includes(r)) return 0;
  if (/admin|root|super|owner|manager|staff|operator/.test(r)) return 2;
  return 1;
}
function markOf(e) {
  if (roleOnly(e)) return { cls: "high", text: "↑", tip: T("Seen as {hi}, not yet as {lo}", { hi: S.high, lo: S.low }) };
  if (isNew(e)) return { cls: "new", text: "N", tip: T("New since the last import") };
  if (isChanged(e)) return { cls: "changed", text: "Δ", tip: T("Changed since the last import") };
  return null;
}
const markNode = e => { const m = markOf(e); return m ? h("span", { class: "mark " + m.cls, title: m.tip, text: m.text }) : ""; };
function attrDiff(prev, cur) {
  const out = [];
  if (!prev) return out;
  for (const k of new Set([...Object.keys(prev), ...Object.keys(cur || {})])) {
    const a = arr(prev[k]).map(String), b = arr((cur || {})[k]).map(String);
    const add = b.filter(x => !a.includes(x)), del = a.filter(x => !b.includes(x));
    if (add.length || del.length) out.push({ key: k, add, del });
  }
  return out;
}
const ATTR_NAMES = { methods: T("methods"), params: T("parameters"), content_types: T("body types"), versions: T("versions"), location: T("location"), framework: T("framework"), category: T("category"), root_fields: T("root fields"), variables: T("variables") };
const KIND_LABEL = { endpoint: "Endpoint", param: T("Parameter"), route: T("Client route"), secret: "Secret", host: "Host", lib: T("Library"), graphql_op: T("GraphQL operation") };
const KIND_ICON = { endpoint: "i-endpoint", param: "i-param", route: "i-route", secret: "i-secret", host: "i-host", lib: "i-lib", graphql_op: "i-graphql" };
const VIEW_OF_KIND = { endpoint: "endpoints", param: "params", route: "routes", secret: "secrets", host: "hosts", lib: "libs", graphql_op: "graphql" };

function describeImport(im) {
  const info = im.info || {};
  if (info.upload) im = { ...im, path: info.upload };
  switch (im.source) {
    case "record": return { what: T("Recording in Chrome"), role: im.path };
    case "fetch": return { what: T("Fetch of static files"), role: im.path };
    case "reanalyze": return { what: T("Re-analysis, analyzer {a}", { a: im.path }), role: "" };
    case "har": return { what: T("HAR file {f}", { f: baseName(im.path) }), role: info.role || "" };
    case "burp-xml": return { what: T("Burp file {f}", { f: baseName(im.path) }), role: info.role || "" };
    case "dir": return { what: T("Folder {f}", { f: baseName(im.path) }), role: info.role || "" };
    case "apk": return { what: `APK ${baseName(im.path)}`, role: info.role || "" };
    case "mask": return { what: `mask scan ${baseName(im.path)}`, role: info.role || "" };
  }
  return { what: `${im.source} ${baseName(im.path)}`, role: info.role || "" };
}
// importPhrase reads inside a sentence: "recording as admin", "HAR file x.har as customer".
function importPhrase(im) {
  const di = describeImport(im);
  if (im.source === "record") return T("recording as {r}", { r: im.path });
  if (im.source === "fetch") return T("fetch of static files");
  if (im.source === "reanalyze") return T("re-analysis by analyzer {a}", { a: im.path });
  const what = /^[A-Z][a-z]/.test(di.what) ? di.what[0].toLowerCase() + di.what.slice(1) : di.what; // keep "HAR", "APK"
  return what + (di.role ? T(" as {r}", { r: di.role }) : "");
}
function importNotes(im) {
  const info = im.info || {}, out = [];
  const cov = info.coverage;
  if (cov && cov.scripts_in_scope !== undefined) out.push(T("{a} of {b} in-scope scripts stored, {r}", { a: cov.scripts_stored, b: cov.scripts_in_scope, r: plural(cov.requests || 0, "request") }));
  if (info.source === "fetch" && info.entries) out.push(T("{n} asked for", { n: plural(info.entries, "file") }));
  for (const w of arr(info.warnings)) out.push({ warn: w });
  const part = arr(info.partial);
  if (part.length) out.push({ partial: part });
  return out;
}

// ---------- loading ----------
async function loadProjects() {
  const d = await api("/api/projects");
  S.projects = d.projects;
  S.home = d.home;
  const sel = $("#project");
  sel.replaceChildren(...S.projects.map(p => h("option", { value: p.name, text: p.name })), h("option", { value: "+", text: T("New project…") }));
  if (S.project) sel.value = S.project;
  setCount("projects", S.projects.length);
}

async function loadData(quiet) {
  if (!S.project) return;
  if (!quiet) setStatusText(T("Reading {p}…", { p: S.project }));
  try {
    const d = await api(P("data"));
    applyData(d);
    if (!quiet || S.view !== "search") render();
    if (S.drawer && quiet) refreshDrawer();
    loadAnalysis();
    loadPlan();
  } catch (err) {
    toast(err.message, true);
    if (/not found|không tìm thấy/.test(err.message)) { S.project = null; show("projects"); }
  }
  updateStatus();
}

function applyData(d) {
  S.data = d;
  S.ents = d.entities;
  S.byKey = new Map(S.ents.map(e => [keyOf(e), e]));
  S.lastNew = d.last_new_import;
  S.imports = new Map(d.imports.map(i => [i.id, i]));
  const names = [...new Set([...d.roles.map(r => r.role), ...S.ents.flatMap(e => arr(e.roles))])];
  S.roleNames = names.sort((a, b) => roleRank(a) - roleRank(b) || a.localeCompare(b));
  const people = S.roleNames.filter(r => r !== "fetch");
  // "fetch" is a download without login, not a privilege level: it is never one side of the default pair
  if (!people.includes(S.high) || !people.includes(S.low) || S.high === S.low) {
    S.high = people[people.length - 1] || "";
    S.low = people.length >= 2 ? people[people.length - 2] : "";
  }
  if (d.job) S.job = d.job;
  $("#scopechip").hidden = false;
  $("#scopetext").textContent = d.scope.join(", ");
  $("#navfoot").replaceChildren(T("Local only, {h}", { h: location.host }), h("br"), "analyzer " + d.analyzer);
  for (const k of ["endpoint", "param", "route", "secret", "host", "lib", "graphql_op"]) {
    const vis = S.ents.filter(e => e.kind === k && (k === "host" || shown(e)));
    setCount(k, vis.length, vis.filter(e => shown(e) && isNew(e)).length);
  }
  setCount("imports", d.imports.length);
}

function setCount(k, n, nw) {
  const el = $(`.nav [data-count="${k}"]`);
  if (!el) return;
  el.replaceChildren(...(nw ? [h("b", { text: "+" + nw }), " "] : []), n === undefined ? "" : String(n));
}

async function loadAnalysis() {
  const name = S.project;
  try {
    const d = await api(P("analysis"));
    if (name !== S.project) return;
    const A = S.analysis;
    A.files = d.files; A.other = d.other; A.dir = d.dir; A.cards = new Map();
    for (const f of d.files) {
      if (!A.texts.has(name + "/" + f.name + "@" + f.modified)) {
        const t = await api(P("analysis/" + encodeURIComponent(f.name)));
        A.texts.set(name + "/" + f.name + "@" + f.modified, t.text);
      }
      for (const c of parseCards(A.texts.get(name + "/" + f.name + "@" + f.modified))) {
        c.file = f.name;
        const k = c.kind + "\u0000" + c.identity;
        if (!A.cards.has(k)) A.cards.set(k, []);
        A.cards.get(k).push(c);
      }
    }
    A.loaded = true;
    setCount("analysis", d.files.length || undefined);
    if (["analysis", "endpoints", "params", "routes", "secrets", "hosts", "libs", "graphql"].includes(S.view)) render();
    if (S.drawer) refreshDrawer();
  } catch { /* analysis is optional */ }
}
const agentCards = e => S.analysis.cards.get(keyOf(e)) || [];

async function loadPlan() {
  const tag = $("#fetchtag");
  if (S.job && S.job.running && S.job.project === S.project) return;
  try {
    const d = await api(P("fetchplan"));
    S.plan = d;
    const n = d.candidates.length;
    tag.hidden = n === 0;
    tag.textContent = T("{n} waiting", { n });
    if (S.view === "overview") render();
  } catch { tag.hidden = true; }
}

// ---------- navigation ----------
const TITLES = { overview: "Overview", endpoints: "Endpoints", params: "Parameters", routes: "Client routes", secrets: "Secrets", hosts: "Hosts", libs: "Libraries", graphql: "GraphQL operations", analysis: "Agent analysis", search: "Search code", activity: "Imports & jobs", projects: "All projects", doctor: "Tools check" };
const GLOBAL_VIEWS = new Set(["projects", "doctor"]);

function show(v, opts = {}) {
  if (!TITLES[v]) v = "overview";
  S.view = v;
  $$(".nav .item").forEach(b => b.dataset.v === v ? b.setAttribute("aria-current", "page") : b.removeAttribute("aria-current"));
  $("#crumb").textContent = T(TITLES[v]);
  const hash = `#/${encodeURIComponent(S.project || "")}/${v}`;
  if (location.hash !== hash) history.replaceState(null, "", hash);
  if (opts.filter) S.ep.filter = opts.filter;
  render();
  $("#main").scrollTop = 0;
}

async function switchProject(name, view) {
  closeDrawer();
  S.project = name;
  localStorage.setItem("jsmin.project", name);
  S.ep.sel.clear();
  S.analysis = { files: [], other: [], dir: "", texts: S.analysis.texts, cards: new Map(), current: null, loaded: false };
  S.plan = null; S.data = null; S.search.res = null;
  $("#project").value = name;
  $("#fetchtag").hidden = true;
  show(view || "overview");
  await loadData();
}

function render() {
  const main = $("#main");
  const v = S.view;
  const noProject = !S.project && !GLOBAL_VIEWS.has(v);
  $("#acts").hidden = !S.project;
  $("#scopechip").hidden = !S.project;
  let node;
  if (noProject) node = viewProjects();
  else if (!GLOBAL_VIEWS.has(v) && !S.data) node = h("div", { class: "loading", text: T("Reading the project…") });
  else node = ({ overview: viewOverview, endpoints: viewEndpoints, params: () => viewKind("param"), routes: () => viewKind("route"),
    secrets: () => viewKind("secret"), hosts: () => viewKind("host"), libs: () => viewKind("lib"), graphql: () => viewKind("graphql_op"), analysis: viewAnalysis,
    search: viewSearch, activity: viewActivity, projects: viewProjects, doctor: viewDoctor })[v]();
  main.replaceChildren(node);
}

const section = (title, lede, ...rest) => h("section", { class: "view" },
  h("div", { class: "head" }, h("div", null, h("h1", { text: title }), lede ? h("p", { class: "lede", text: lede }) : null), ...rest));

function emptyProject() {
  return h("div", { class: "panel empty" },
    h("h2", { text: T("Nothing imported yet") }),
    h("p", { text: T("Record a browsing session as a role, or import a Burp history, HAR file, folder or APK. Findings appear here.") }),
    h("div", { class: "acts2" },
      h("button", { class: "btn primary", dataset: { open: "dlg-record" } }, icon("i-record"), T("Record a session")),
      h("button", { class: "btn", dataset: { open: "dlg-import" } }, icon("i-import"), T("Import a file"))));
}

// ---------- overview ----------
function viewOverview() {
  const d = S.data, last = d.imports.find(i => i.id === S.lastNew) || d.imports[0];
  const sec = section(S.project, null);
  const lede = h("p", { class: "lede" });
  if (last) {
    const cov = (last.info || {}).coverage;
    lede.append(...TX("Last import that brought something new: {what}, {when}{cov}. New and changed below compare it with everything imported before.", {
      what: h("b", { text: importPhrase(last) }), when: when(last.at),
      cov: cov ? T(", with {s} and {r}", { s: plural(cov.scripts_stored || 0, "script"), r: plural(cov.requests || 0, "request") }) : "" }));
  }
  $(".head > div", sec).append(lede);
  if (!S.ents.length) { sec.append(emptyProject()); return sec; }

  const vis = S.ents.filter(shown);
  const nw = vis.filter(isNew), ch = vis.filter(e => isChanged(e) && !isNew(e)), only = vis.filter(e => roleOnly(e));
  const secrets = vis.filter(e => e.kind === "secret");
  const byKind = list => { const c = {}; list.forEach(e => c[e.kind] = (c[e.kind] || 0) + 1); return Object.entries(c).sort((a, b) => b[1] - a[1]).map(([k, n]) => plural(n, KIND_LABEL[k].toLowerCase())).join(", "); };
  const fig = (cls, n, title, sub, go) => h("button", { class: "fig " + cls, onclick: go }, h("b", { text: n }), h("span", { text: title }), h("small", { text: sub }));
  sec.append(h("div", { class: "figures" },
    fig("n", nw.length, T("New"), nw.length ? byKind(nw) : T("first seen in the last import"), () => show("endpoints", { filter: "new" })),
    fig("c", ch.length, T("Changed"), ch.length ? byKind(ch) : T("gained methods, parameters or versions"), () => show("endpoints", { filter: "changed" })),
    S.low ? fig("h", only.length, T("{r} only, so far", { r: capEN(S.high) }), T("not seen as {r} yet", { r: S.low }), () => show("endpoints", { filter: "role" }))
      : fig("h", "–", T("Role difference"), T("record a second role to compare"), () => openDialog("dlg-record")),
    fig("s", secrets.length, "Secrets", secrets.length ? T("{a} new, {b} public by design", { a: secrets.filter(isNew).length, b: secrets.filter(e => e.attrs.is_public_by_design).length }) : T("none found"), () => show("secrets"))));

  // start here
  const start = vis.filter(e => (e.kind === "endpoint" || e.kind === "secret") && (isNew(e) || isChanged(e) || roleOnly(e)))
    .sort((a, b) => (roleOnly(b) - roleOnly(a)) || b.interest - a.interest).slice(0, 7);
  const startList = h("ul", { id: "startlist" });
  for (const e of start) {
    const why = h("div", { class: "why" });
    if (roleOnly(e)) why.append(h("span", { class: "tag high", text: T("{r} only", { r: S.high }) }));
    if (isNew(e)) why.append(h("span", { class: "tag new", text: T("new") }));
    for (const dd of isChanged(e) ? attrDiff(e.prev_attrs, e.attrs).filter(x => x.add.length) : []) why.append(h("span", { class: "tag changed", text: T("new {a}", { a: ATTR_NAMES[dd.key] || dd.key }) }));
    why.append(h("span", { class: "tag", text: e.kind === "secret" ? "secret" : arr(e.called_by).length ? T("seen called") : T("only in code") }));
    if (agentCards(e).length) why.append(h("span", { class: "tag", title: T("An agent wrote an analysis of it"), text: T("agent analyzed") }));
    const label = e.kind === "endpoint" ? [...methodTags(e.attrs.methods), " ", pathNode(splitEndpoint(e.identity).path)] : [h("span", { class: "path", text: secretType(e) })];
    startList.append(h("li", { tabindex: "0", onclick: () => openDrawer(e), onkeydown: ev => ev.key === "Enter" && openDrawer(e) },
      markNode(e), h("div", null, h("div", { class: "path" }, label), why), interestBar(e.interest)));
  }
  const startPanel = h("div", { class: "panel start" }, h("h2", { text: T("Start here") }),
    h("p", { class: "muted lede-s", text: T("New, changed or role-only endpoints and secrets, most interesting first. Click one to see its evidence.") }),
    start.length ? startList : h("p", { class: "muted", text: T("Nothing new, changed or role-only since the last import. Every finding is in the Findings list on the left.") }));

  // next steps
  const steps = h("ul");
  const step = (ic, text, btn) => steps.append(h("li", null, h("span", { class: "ic" }, icon(ic)), h("div", null, h("p", null, text), btn)));
  const people = S.roleNames.filter(r => r !== "fetch");
  if (S.plan && S.plan.candidates.length) step("i-fetch", TX("{n} named in stored code were never downloaded. They can hold lazy-loaded endpoints.", { n: h("b", { text: plural(S.plan.candidates.length, "static file") }) }), h("button", { class: "btn small", dataset: { open: "dlg-fetch" }, text: T("Review the fetch plan") }));
  for (const im of d.imports.filter(i => arr((i.info || {}).warnings).length).slice(0, 1)) step("i-alert", TX("Recording as {r} ({w}) saw a login: {s}. Role difference against it can mislead.", { r: im.path, w: when(im.at), s: h("b", { text: arr(im.info.warnings)[0].split(":")[0] }) }), h("button", { class: "btn small", dataset: { open: "dlg-record", role: im.path }, text: T("Record {r} again", { r: im.path }) }));
  if (people.length < 2) step("i-record", [people.length ? T("Only role {r} has data. ", { r: people[0] }) : T("No role has data yet. "), T("Record a second role, logged in differently, to see what only one of them can reach.")], h("button", { class: "btn small", dataset: { open: "dlg-record" }, text: T("Record another role") }));
  const onlyEp = only.filter(e => e.kind === "endpoint");
  if (onlyEp.length) step("i-export", TX("{n} seen as {hi} and not as {lo} are ready for authorization tests in atz.", { n: h("b", { text: plural(onlyEp.length, "endpoint") }), hi: S.high, lo: S.low }), h("button", { class: "btn small", dataset: { open: "dlg-export", preset: "role" }, text: T("Export them as OpenAPI") }));
  if (S.analysis.files.length) step("i-agent", TX("An agent analysis from {f} covers {n}.", { f: h("b", { text: S.analysis.files[0].name }), n: plural(S.analysis.cards.size, "finding") }), h("button", { class: "btn small", onclick: () => show("analysis"), text: T("Read it") }));
  const unknown = vis.filter(e => e.kind === "endpoint" && !arr(e.attrs.methods).length).length;
  if (unknown && steps.childElementCount < 4) step("i-search", TX("{n} have no known method yet. Recording the parts of the app that call them settles it.", { n: h("b", { text: plural(unknown, "endpoint") }) }), h("button", { class: "btn small", onclick: () => { S.ep.method = "unknown"; show("endpoints", { filter: "all" }); }, text: T("List them") }));
  const nextPanel = h("div", { class: "panel next" }, h("h2", { text: T("Suggested next steps") }), steps.childElementCount ? steps : h("p", { class: "muted", text: T("Nothing pressing. Record more of the app, or read the findings.") }));
  sec.append(h("div", { class: "grid2" }, startPanel, nextPanel));

  // chart + kinds
  const chart = document.createElementNS(SVG, "svg");
  chart.setAttribute("class", "chart"); chart.setAttribute("viewBox", "0 0 640 160"); chart.setAttribute("role", "img"); chart.setAttribute("aria-label", T("New entities per import"));
  const ims = d.imports.slice(0, 8).reverse(), top = Math.max(1, ...ims.map(i => i.new_entities));
  const sv = (tag, at, text) => { const el = document.createElementNS(SVG, tag); for (const [k, v] of Object.entries(at)) el.setAttribute(k, v); if (text !== undefined) el.textContent = text; chart.append(el); return el; };
  sv("line", { x1: 0, y1: 118, x2: 640, y2: 118, stroke: "var(--rule)" });
  const w = 640 / Math.max(ims.length, 1);
  ims.forEach((im, k) => {
    const hgt = Math.max(1.5, im.new_entities / top * 92), x = k * w + w / 2, bw = Math.min(64, w - 16);
    const di = describeImport(im);
    const bar = sv("rect", { x: x - bw / 2, y: 118 - hgt, width: bw, height: hgt, rx: 2, fill: im.id === S.lastNew ? "var(--new)" : "var(--ink-3)" });
    const t = document.createElementNS(SVG, "title"); t.textContent = T("Import {id}: {what}, {w}, {n} new", { id: im.id, what: di.what + (di.role ? T(" as {r}", { r: di.role }) : ""), w: when(im.at), n: im.new_entities }); bar.append(t);
    sv("text", { x, y: 112 - hgt, "text-anchor": "middle", fill: "var(--ink)", "font-weight": 600, "font-size": 11.5 }, String(im.new_entities));
    sv("text", { x, y: 136, "text-anchor": "middle", fill: "var(--ink-2)", "font-size": 11.5 }, shortImport(im));
    sv("text", { x, y: 151, "text-anchor": "middle", fill: "var(--ink-3)", "font-size": 11.5 }, dayLabel(im.at));
  });
  const kinds = ["endpoint", "param", "route", "host", "secret", "lib", "graphql_op"].map(k => {
    const all = S.ents.filter(e => e.kind === k && (k === "host" || shown(e)));
    return [k, all.length, all.filter(e => shown(e) && isNew(e)).length];
  });
  const kmax = Math.max(1, ...kinds.map(k => k[1]));
  const kb = h("div", { class: "kindbars" }, kinds.map(([k, n, nwk]) => {
    const bar = h("i", null, h("u"));
    bar.style.width = (n / kmax * 100) + "%";
    bar.firstChild.style.width = n ? (nwk / n * 100) + "%" : "0";
    return h("div", { class: "kindrow", title: T("{n} {k}, {m} new", { n, k: KIND_LABEL[k].toLowerCase(), m: nwk }), onclick: () => show(VIEW_OF_KIND[k]) }, h("span", { text: KIND_LABEL[k] }), bar, h("span", { class: "num", text: n }));
  }));
  sec.append(h("div", { class: "grid2" },
    h("div", { class: "panel" }, h("h2", { text: T("New entities per import") }), chart,
      h("p", { class: "faint note-s", text: T("Re-analysis after an analyzer upgrade adds no new entities: first seen follows the code, not the analyzer.") })),
    h("div", { class: "panel" }, h("h2", { text: T("Surface by kind") }), kb,
      h("p", { class: "faint note-s" }, h("span", { class: "new-c", text: "■ " }), T("part that is new since the last import")))));

  // roles
  const rows = d.roles.slice().sort((a, b) => roleRank(a.role) - roleRank(b.role) || a.role.localeCompare(b.role)).map(r => {
    const rec = d.imports.find(i => i.source === "record" && i.path === r.role);
    const sig = rec && rec.info && rec.info.coverage ? arr(rec.info.coverage.auth_signals) : null;
    return h("tr", null, h("td", null, h("b", { text: r.role })), h("td", { class: "num", text: r.scripts }), h("td", { class: "num", text: r.requests }),
      h("td", { class: sig && sig.length ? "" : "muted", text: sig !== null ? (sig.length ? sig.join(", ") : T("none")) : r.role === "fetch" ? T("downloads carry no login") : rec ? T("not kept (recorded before jsmin noted it)") : T("imported, not recorded") }),
      h("td", { text: when(r.last_seen) }),
      h("td", { class: "num" }, r.role === "fetch" ? "" : h("button", { class: "btn small", dataset: { open: "dlg-record", role: r.role }, text: T("Record {r}", { r: r.role }) })));
  });
  sec.append(h("div", { class: "panel" }, h("h2", { text: T("Roles") }),
    h("div", { class: "tablewrap flat" }, h("table", null, h("thead", null, h("tr", null, ["Role", "Scripts", "Requests", "Login seen while recording", "Last seen", ""].map((t, i) => h("th", { class: i === 1 || i === 2 ? "num" : "", text: T(t) })))), h("tbody", null, rows)))));
  return sec;
}
const cap = s => s ? s[0].toUpperCase() + s.slice(1) : s;
const capEN = s => LANG === "vi" ? s : cap(s); // a role that opens an English sentence; Vietnamese puts it mid-sentence
function shortImport(im) {
  const di = describeImport(im);
  if (im.source === "record") return T("Record {r}", { r: im.path });
  if (im.source === "reanalyze") return T("Re-analysis {a}", { a: im.path });
  if (im.source === "fetch") return "Fetch";
  return di.what.split(" ")[0] + " " + (di.role || "");
}
const secretType = e => e.identity.split(":")[0].replace(/_/g, " "); // as the analyzer names it (awsaccesskey, url credential)

// ---------- endpoints ----------
function epVisible(e) {
  const F = S.ep;
  if (e.kind !== "endpoint" || !e.in_scope) return false;
  if (F.status === "default" && e.hidden) return false;
  if (F.status === "ignored" && e.status !== "ignored") return false;
  if (F.status === "weak" && !isWeak(e)) return false;
  if (F.filter === "new" && !isNew(e)) return false;
  if (F.filter === "changed" && !isChanged(e)) return false;
  if (F.filter === "role" && !roleOnly(e)) return false;
  if (F.filter === "stale" && !isStale(e)) return false;
  const ms = arr(e.attrs.methods);
  if (F.method === "write" && !ms.some(m => WRITE.has(m))) return false;
  if (F.method === "get" && !(ms.length && ms.every(m => m === "GET" || m === "HEAD"))) return false;
  if (F.method === "unknown" && ms.length) return false;
  if (F.source === "called" && !arr(e.sources).includes("observed")) return false;
  if (F.source === "code" && arr(e.sources).includes("observed")) return false;
  if (F.q && !e.identity.toLowerCase().includes(F.q.toLowerCase())) return false;
  return true;
}

function viewEndpoints() {
  const F = S.ep;
  const all = S.ents.filter(e => e.kind === "endpoint" && e.in_scope);
  const base = all.filter(e => F.status !== "default" || !e.hidden);
  const counts = { all: base.length, new: base.filter(isNew).length, changed: base.filter(isChanged).length, role: base.filter(e => roleOnly(e)).length, stale: base.filter(isStale).length };
  const sec = section("Endpoints", T("API paths found in client code or seen called by the app. They are candidates: jsmin never sends requests to check them."));
  if (!all.length) { sec.append(S.ents.length ? h("div", { class: "panel empty" }, h("h2", { text: T("No endpoints in scope") }), h("p", { text: T("Nothing found so far names an API path on an in-scope host. Check the scope, or record more of the app.") })) : emptyProject()); return sec; }

  const seg = h("div", { class: "seg", role: "group", "aria-label": T("Show") }, [["all", "All"], ["new", "New"], ["changed", "Changed"], ["role", "Role difference"], ["stale", "Not seen lately"]].map(([f, t]) =>
    h("button", { "aria-pressed": String(F.filter === f), title: f === "stale" ? T("Last seen more than {n} days ago (not seen is not removed)", { n: S.data.stale_days }) : null, onclick: () => { F.filter = f; render(); } }, T(t), " ", h("span", { class: "c", text: counts[f] }))));
  const roleSel = (val, set, label) => h("select", { "aria-label": label, onchange: ev => { set(ev.target.value); render(); } }, S.roleNames.map(r => h("option", { value: r, selected: r === val, text: r })));
  const search = h("input", { id: "q", value: F.q, placeholder: T("Filter by path, e.g. admin or /rest/user"), "aria-label": T("Filter by path"), autocomplete: "off" });
  search.addEventListener("input", () => { F.q = search.value; renderEpRows(); });
  const sel = (val, opts, set, label) => h("select", { class: "f", "aria-label": T(label), onchange: ev => { set(ev.target.value); render(); } }, opts.map(([v, t]) => h("option", { value: v, selected: v === val, text: T(t) })));
  const tools = h("div", { class: "tools" },
    h("label", { class: "search" }, icon("i-search"), search),
    sel(F.method, [["any", "Any method"], ["write", "Writes (POST, PUT, PATCH, DELETE)"], ["get", "GET only"], ["unknown", "Method unknown"]], v => F.method = v, "Method"),
    sel(F.source, [["any", "Code and traffic"], ["called", "Seen called"], ["code", "Only in code"]], v => F.source = v, "Source"),
    sel(F.status, [["default", "New and seen"], ["all", "Include ignored and weak"], ["ignored", "Only ignored"], ["weak", "Only weak candidates"]], v => F.status = v, "Status"),
    F.filter === "role" ? h("span", { class: "rolediff" }, ...TX("Seen as {hi} and not as {lo}", { hi: roleSel(S.high, v => S.high = v, T("Higher role")), lo: roleSel(S.low, v => S.low = v, T("Lower role")) })) : null,
    h("span", { class: "seg right", role: "group", "aria-label": T("Layout") }, [["tree", "Tree"], ["list", "List"]].map(([l, t]) => h("button", { "aria-pressed": String(F.layout === l), onclick: () => { F.layout = l; render(); }, text: T(t) }))));
  const legend = h("div", { class: "legend" },
    h("span", null, h("span", { class: "rc" }, h("span", { class: "l" })), T("role loaded code that names it")),
    h("span", null, h("span", { class: "rc" }, h("span", { class: "k" })), T("role's browser called it")),
    S.low ? h("span", null, h("span", { class: "rc only" }, h("span", { class: "l" }), h("span", { class: "k" })), T("only {hi}, not {lo} so far", { hi: S.high, lo: S.low })) : null,
    h("span", null, h("span", { class: "meth w", text: "POST" }), T("changes data")),
    h("span", null, h("span", { class: "meth q", text: "GET?" }), T("method unknown")),
    S.analysis.cards.size ? h("span", null, h("span", { class: "agentmark" }, icon("i-agent")), T("agent wrote an analysis")) : null);

  const origins = [...new Set(all.map(e => splitEndpoint(e.identity).origin).filter(o => o !== "?"))];
  const sortBtn = (k, t) => h("button", { "aria-sort": F.sort === k ? (k === "path" ? "ascending" : "descending") : null, title: T("Sort by {c}", { c: T(t).toLowerCase() }), onclick: () => { F.sort = k; render(); } }, T(t), F.sort === k ? (k === "path" ? " ▴" : " ▾") : "");
  const ckall = h("input", { type: "checkbox", id: "ckall", "aria-label": T("Select every row shown") });
  ckall.addEventListener("change", () => { const vis = S.ents.filter(epVisible); vis.forEach(e => ckall.checked ? F.sel.add(e.identity) : F.sel.delete(e.identity)); renderEpRows(); });
  const thead = h("thead", null, h("tr", null,
    h("th", { class: "ck" }, ckall), h("th"),
    h("th", null, sortBtn("path", "Path"), origins.length === 1 ? h("span", { class: "faint thin", text: T(" on {o}", { o: origins[0] }) }) : null),
    h("th", { text: T("Methods") }), h("th", { text: T("Parameters") }), h("th", { text: T("Source") }),
    S.roleNames.map(r => h("th", { class: "role", text: r })),
    h("th", null, sortBtn("interest", "Interest")), h("th", null, sortBtn("first", "First seen"))));
  const table = h("div", { class: "tablewrap" }, h("table", null, thead, h("tbody", { id: "eprows" })));
  const bulk = h("div", { class: "bulk", id: "bulk" }, h("b", { id: "bulkn" }),
    h("button", { class: "btn small", onclick: () => bulkTriage("seen") }, T("Mark seen")),
    h("button", { class: "btn small", onclick: () => bulkTriage("new") }, T("Mark new")),
    h("button", { class: "btn small", onclick: () => bulkTriage("ignored") }, T("Ignore")),
    h("button", { class: "btn small", onclick: () => openDialog("dlg-export", { preset: "selected" }) }, T("Export selected")),
    h("button", { class: "btn small right", onclick: () => { F.sel.clear(); renderEpRows(); } }, T("Clear selection")));
  sec.append(seg, tools, legend, table, h("div", { class: "tfoot" }, h("span", { id: "shown" }), h("span", { text: T("Click a row for its evidence. Tick rows to triage several at once. Press / to filter.") })), bulk);
  queueMicrotask(renderEpRows);
  return sec;
}

function epGroups(list) {
  // Group by origin, then by the first directory, or the first two when 3+ endpoints share them.
  const parts = list.map(e => { const s = splitEndpoint(e.identity); const segs = s.path.split("/").filter(Boolean); return { e, ...s, dirs: segs.slice(0, -1) }; });
  const two = new Map();
  parts.forEach(p => { if (p.dirs.length >= 2) { const k = p.origin + " /" + p.dirs[0] + "/" + p.dirs[1]; two.set(k, (two.get(k) || 0) + 1); } });
  const groups = new Map();
  for (const p of parts) {
    let g = "/";
    if (p.dirs.length >= 2 && two.get(p.origin + " /" + p.dirs[0] + "/" + p.dirs[1]) >= 3) g = "/" + p.dirs[0] + "/" + p.dirs[1];
    else if (p.dirs.length >= 1) g = "/" + p.dirs[0];
    const k = p.origin + " " + g;
    if (!groups.has(k)) groups.set(k, { origin: p.origin, g, items: [] });
    groups.get(k).items.push(p);
  }
  return [...groups.values()].sort((a, b) => (a.origin === "?") - (b.origin === "?") || a.origin.localeCompare(b.origin) || a.g.localeCompare(b.g));
}

function sortEps(list) {
  const F = S.ep;
  const by = { interest: (a, b) => b.interest - a.interest || a.identity.localeCompare(b.identity),
    path: (a, b) => splitEndpoint(a.identity).path.localeCompare(splitEndpoint(b.identity).path),
    first: (a, b) => b.first_import - a.first_import || b.first_seen - a.first_seen }[F.sort];
  return list.sort(by);
}

function renderEpRows() {
  const tb = $("#eprows");
  if (!tb) return;
  const F = S.ep;
  const list = sortEps(S.ents.filter(epVisible));
  // Origins are spelled out only when there are several real ones; "?" gets its own tag.
  const multi = new Set(S.ents.filter(e => e.kind === "endpoint" && e.in_scope).map(e => splitEndpoint(e.identity).origin).filter(o => o !== "?")).size > 1;
  const rows = [];
  const cols = 9 + S.roleNames.length;
  const row = (p, label, pad) => {
    const e = p.e;
    const ck = h("input", { type: "checkbox", "aria-label": T("Select {x}", { x: e.identity }), checked: F.sel.has(e.identity) });
    ck.addEventListener("click", ev => ev.stopPropagation());
    ck.addEventListener("change", () => { ck.checked ? F.sel.add(e.identity) : F.sel.delete(e.identity); updateBulk(); });
    const path = pathNode(label);
    path.style.paddingLeft = pad + "px";
    const params = arr(e.attrs.params);
    const roles = S.roleNames.map(r => {
      const rc = h("span", { class: "rc" + (roleOnly(e) && r === S.high ? " only" : "") });
      if (arr(e.roles).includes(r)) rc.append(h("span", { class: "l", title: T("{r} loaded code that names it", { r }) }));
      if (arr(e.called_by).includes(r)) rc.append(h("span", { class: "k", title: T("{r}'s browser called it", { r }) }));
      return h("td", { class: "role" }, rc);
    });
    const tr = h("tr", { class: "row" + (F.sel.has(e.identity) ? " sel" : "") + (e.status === "ignored" ? " ignored" : "") + (S.drawer && S.drawer.key === keyOf(e) ? " open" : ""), tabindex: "0",
      onclick: () => openDrawer(e), onkeydown: ev => { if (ev.key === "Enter") openDrawer(e); } },
      h("td", { class: "ck" }, ck), h("td", { class: "mk" }, markNode(e)),
      h("td", { class: "pathcell" }, path, e.status === "ignored" ? h("span", { class: "tag", text: T("ignored") }) : null, e.status === "seen" ? h("span", { class: "tag", title: e.note || T("Marked seen"), text: T("seen") }) : null,
        agentCards(e).length ? h("span", { class: "agentmark", title: T("An agent wrote an analysis of it") }, icon("i-agent")) : null),
      h("td", { class: "ms" }, methodTags(e.attrs.methods)),
      h("td", { class: "params", title: params.join(", ") }, params.length ? [params.slice(0, 2).join(", "), params.length > 2 ? h("span", { class: "faint", text: ` +${params.length - 2}` }) : ""] : h("span", { class: "faint", text: T("none found") })),
      h("td", { class: "srcs" }, srcTags(e)), roles,
      h("td", null, interestBar(e.interest)),
      h("td", { class: "muted nowrap", title: T("{w}, import {n}", { w: when(e.first_seen), n: e.first_import }), text: dayLabel(e.first_seen) }));
    tr.dataset.in = p.gk || "";
    return tr;
  };
  if (F.layout === "tree") {
    for (const g of epGroups(list)) {
      const gk = g.origin + " " + g.g;
      const depth = g.g === "/" ? 0 : g.g.split("/").length - 2;
      const folded = F.folded.has(gk);
      const fold = h("button", { class: "fold", "aria-label": T(folded ? "Unfold {g}" : "Fold {g}", { g: g.g }), "aria-expanded": String(!folded) }, icon(folded ? "i-right" : "i-down"));
      fold.addEventListener("click", ev => { ev.stopPropagation(); folded ? F.folded.delete(gk) : F.folded.add(gk); renderEpRows(); });
      const label = h("span", { class: "path" }, fold, (multi && g.origin !== "?" ? g.origin : "") + (g.g === "/" ? "/" : g.g + "/"));
      label.style.paddingLeft = depth * 22 + "px";
      rows.push(h("tr", { class: "branch" }, h("td", { class: "ck" }), h("td"), h("td", { colspan: cols - 2 }, label,
        g.origin === "?" ? h("span", { class: "tag", title: T("The code builds these URLs from a base jsmin could not resolve"), text: T("origin unknown") }) : null,
        h("span", { class: "sum", text: plural(g.items.length, "endpoint") }))));
      if (folded) continue;
      for (const p of g.items) {
        p.gk = gk;
        rows.push(row(p, g.g === "/" ? p.path : p.path.slice(g.g.length + 1), depth * 22 + 24));
      }
    }
  } else {
    for (const e of list) { const s = splitEndpoint(e.identity); rows.push(row({ e }, (multi && s.origin !== "?" ? s.origin : "") + (s.origin === "?" ? "?" : "") + s.path, 0)); }
  }
  if (!list.length) rows.push(h("tr", null, h("td", { colspan: cols, class: "empty-cell" }, F.filter === "stale" ? T("Every endpoint was seen in the last {n} days.", { n: S.data.stale_days }) :
    F.filter === "role" && !S.low ? T("Role difference needs two roles. Record a second role first.") : T("Nothing matches these filters. "), h("button", { class: "btn small", onclick: clearEpFilters, text: T("Clear filters") }))));
  tb.replaceChildren(...rows);
  const total = S.ents.filter(e => e.kind === "endpoint" && e.in_scope && (F.status !== "default" || !e.hidden)).length;
  $("#shown").textContent = T("Showing {a} of {b}", { a: list.length, b: total });
  updateBulk();
}
function clearEpFilters() { Object.assign(S.ep, { filter: "all", q: "", method: "any", source: "any", status: "default" }); render(); }
function updateBulk() {
  const n = S.ep.sel.size, b = $("#bulk");
  if (!b) return;
  b.classList.toggle("on", n > 0);
  $("#bulkn").textContent = T("{n} selected", { n });
  $$("#eprows tr.row").forEach(tr => { const ck = $("input", tr); tr.classList.toggle("sel", !!(ck && ck.checked)); });
}
async function bulkTriage(status) {
  const items = [...S.ep.sel].map(id => ({ kind: "endpoint", identity: id }));
  if (!items.length) return;
  try {
    await api(P("triage"), { method: "POST", body: { items, status } });
    toast(status === "ignored" ? T("{n} ignored. They come back if their methods or parameters change.", { n: plural(items.length, "endpoint") }) : ({ seen: T("{n} marked seen", { n: plural(items.length, "endpoint") }), new: T("{n} marked new", { n: plural(items.length, "endpoint") }) })[status]);
    S.ep.sel.clear();
    await loadData(true);
  } catch (err) { toast(err.message, true); }
}

// ---------- other kinds ----------
const KIND_VIEW = {
  param: { title: T("Parameters"), lede: T("Names that endpoints take, from code and from requests the app sent. Values are never read. Body names are where mass assignment hides.") },
  route: { title: T("Client routes"), lede: T("Pages the front-end router knows, including ones no menu links to. A guard is what the client checks before opening the page; the server may not check the same.") },
  secret: { title: "Secrets", lede: T("Keys, tokens and credentials found in code and URLs, shown as found. Keys meant to ship to every browser are marked public by design.") },
  host: { title: "Hosts", lede: T("Every host named in code or traffic. Staging, internal and storage hosts are often less protected than the main app.") },
  lib: { title: T("Libraries"), lede: T("Libraries recognised from build banners and source maps, and from the version files Gradle packs into an APK. Check advisories asks OSV about each version; a version guessed wrong gives wrong advisories.") },
  graphql_op: { title: T("GraphQL operations"), lede: T("Named queries and mutations from client code and from requests the app sent. Behind one /graphql endpoint these are the real attack surface: mutations change data, and the root fields name the resolvers to test for authorization.") },
};
function guardOf(e) {
  const s = e.first_evidence ? e.first_evidence.snippet : "";
  const m = /(canActivate|canMatch|canLoad|canActivateChild)\s*:\s*\[([^\]]*)\]/.exec(s);
  if (m) return h("span", { class: "tag high", title: m[0], text: m[1] + (m[2] ? ": " + m[2].trim().slice(0, 30) : "") });
  if (/requiresAuth|requireAuth|authRequired|meta\s*:\s*\{[^}]*(auth|role)/i.test(s)) return h("span", { class: "tag high", text: T("auth in meta") });
  return h("span", { class: "muted", text: T("none in code") });
}
function viewKind(kind) {
  const V = S.kv[kind] || (S.kv[kind] = { seg: "all", q: "", ignored: false });
  const meta = KIND_VIEW[kind];
  const all = S.ents.filter(e => e.kind === kind && (kind === "host" || e.in_scope));
  const base = all.filter(e => V.ignored || !e.hidden);
  const ok = e => (V.seg === "all" || (V.seg === "new" && isNew(e)) || (V.seg === "changed" && isChanged(e)) || (V.seg === "role" && roleOnly(e))) && (!V.q || e.identity.toLowerCase().includes(V.q.toLowerCase()));
  const sec = section(meta.title, meta.lede);
  if (!all.length) { sec.append(h("div", { class: "panel empty" }, h("h2", { text: T("No {k} yet", { k: meta.title.toLowerCase().replace("graphql", "GraphQL") }) }), h("p", { text: S.ents.length ? T("Nothing collected so far names one. Record more of the app or download the files its code names (Fetch).") : T("Import or record something first.") }))); return sec; }
  const counts = { all: base.length, new: base.filter(isNew).length, changed: base.filter(isChanged).length, role: base.filter(e => roleOnly(e)).length };
  const q = h("input", { value: V.q, placeholder: T("Filter"), "aria-label": T("Filter"), autocomplete: "off" });
  const tbody = h("tbody");
  const fill = () => {
    const l = base.filter(ok).sort((a, b) => b.interest - a.interest || a.identity.localeCompare(b.identity));
    tbody.replaceChildren(...l.map(e => kindRow(kind, e)), ...(l.length ? [] : [h("tr", null, h("td", { colspan: 8, class: "empty-cell", text: T("Nothing matches this filter.") }))]));
    $("#kshown", sec).textContent = T("Showing {a} of {b}", { a: l.length, b: base.length });
  };
  q.addEventListener("input", () => { V.q = q.value; fill(); });
  const segs = [["all", T("All")], ["new", T("New")], ["changed", T("Changed")]].concat(S.low ? [["role", T("{r} only", { r: capEN(S.high) })]] : []);
  sec.append(h("div", { class: "tools" },
    h("div", { class: "seg", role: "group", "aria-label": T("Show") }, segs.map(([f, t]) => h("button", { "aria-pressed": String(V.seg === f), onclick: () => { V.seg = f; render(); } }, t, " ", h("span", { class: "c", text: counts[f] })))),
    h("label", { class: "search" }, icon("i-search"), q),
    h("label", { class: "check" }, h("input", { type: "checkbox", checked: V.ignored, onchange: ev => { V.ignored = ev.target.checked; render(); } }), " " + T("Include ignored and weak")),
    kind === "lib" ? h("button", { class: "btn", onclick: () => openDialog("dlg-vulns") }, icon("i-lib"), T("Check advisories")) : null));
  const heads = { param: ["", "Name", "Sent in", "Endpoint", "Source", "Seen as", "Interest"], route: ["", "Route", "Framework", "Guard in code", "Loaded as", "First seen"],
    secret: ["", "Type", "Value", "Found in", "Seen as", ""], host: ["", "Host", "Kind", "In scope", "URLs naming it", "Seen as"], lib: ["", "Library", "Versions", "Advisories", "Recognised by", "Seen as"],
    graphql_op: ["", "Operation", "Root fields", "Variables", "Source", "Seen as"] }[kind];
  sec.append(h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, heads.map(t => h("th", { class: /URLs/.test(t) ? "num" : "", text: T(t) })))), tbody)),
    h("div", { class: "tfoot" }, h("span", { id: "kshown" }), h("span", { text: T("Click a row for its evidence and history.") })));
  queueMicrotask(fill);
  return sec;
}
// Advisories OSV knows for a lib (`jsmin vulns`): data from OSV, not from the target.
const SEV_CLASS = { CRITICAL: "secret", HIGH: "secret", MODERATE: "changed", MEDIUM: "changed" };
function vulnCell(e) {
  const vs = arr(e.vulns);
  if (vs.length) {
    const top = vs[0].severity;
    return h("span", null, h("span", { class: "tag " + (SEV_CLASS[top] || ""), text: plural(vs.length, "advisory", "advisories") }), top ? h("span", { class: "faint", text: " " + top.toLowerCase() }) : "");
  }
  if (arr(e.vulns_unchecked).length) return h("span", { class: "muted", text: T("not checked") });
  return h("span", { class: "muted", text: arr(e.attrs.versions).length ? T("none known") : "" });
}
function vulnList(e) {
  const vs = arr(e.vulns), un = arr(e.vulns_unchecked);
  const box = h("div", null, h("h2", { text: T("Known advisories") }));
  if (!vs.length) box.append(h("p", { class: "muted", text: un.length ? T("Not checked yet ({v}). Libraries → Check advisories asks OSV.", { v: un.join(", ") }) : arr(e.attrs.versions).length ? T("OSV knows none for these versions.") : T("No version recognised, so nothing to look up.") }));
  else {
    box.append(h("ul", { class: "reasons" }, vs.map(v => h("li", null,
      h("a", { href: "https://osv.dev/vulnerability/" + encodeURIComponent(v.id), target: "_blank", rel: "noopener noreferrer", text: v.id }),
      h("span", { class: "faint", text: " " + arr(v.aliases).filter(a => a.startsWith("CVE-")).join(", ") }), // other databases' ids are on osv.dev
      v.severity ? [" ", h("span", { class: "tag " + (SEV_CLASS[v.severity] || ""), text: v.severity.toLowerCase() })] : "",
      h("span", { class: "faint", text: " @" + v.version }), arr(v.fixed).length ? h("span", { class: "faint", text: " · " + T("fixed in {v}", { v: arr(v.fixed).join(", ") }) }) : "",
      v.summary ? h("div", { text: v.summary }) : ""))));
    if (un.length) box.append(h("p", { class: "muted", text: T("Not checked yet: {v}.", { v: un.join(", ") }) }));
  }
  return box;
}
function kindRow(kind, e) {
  const td = (...k) => h("td", null, ...k);
  const extra = [];
  if (e.status === "ignored") extra.push(h("span", { class: "tag", text: T("ignored") }));
  if (agentCards(e).length) extra.push(h("span", { class: "agentmark", title: T("An agent wrote an analysis of it") }, icon("i-agent")));
  let cells;
  if (kind === "param") {
    const p = paramParts(e.identity), ep = S.byKey.get("endpoint\u0000" + p.ep);
    cells = [td(h("span", { class: "path", text: p.name }), ...extra), td(arr(e.attrs.location).map(l => h("span", { class: "tag", text: l === "body" ? "body" : l }))),
      td(ep ? methodTags(ep.attrs.methods) : "", " ", pathNode(splitEndpoint(p.ep).path, "dim")), td(srcTags(e)), h("td", { class: "muted", text: arr(e.roles).join(", ") }), td(interestBar(e.interest))];
  } else if (kind === "route") {
    cells = [td(pathNode(e.identity), ...extra), td(cap(e.attrs.framework || "")), td(guardOf(e)), h("td", { class: "muted", text: arr(e.roles).join(", ") }), h("td", { class: "muted", text: dayLabel(e.first_seen) })];
  } else if (kind === "secret") {
    const v = e.first_evidence ? e.first_evidence.snippet : "";
    const copy = h("button", { class: "btn small", onclick: ev => { ev.stopPropagation(); copyText(v, T("Value copied")); } }, icon("i-copy"), T("Copy"));
    cells = [td(h("b", { text: secretType(e) }), e.attrs.is_public_by_design ? [h("br"), h("span", { class: "tag", text: T("public by design") })] : "", ...extra),
      h("td", { class: "path secretval", text: v }),
      h("td", { class: "path dim", text: e.first_evidence ? T("{f}, byte {b}", { f: fileOf(e.first_evidence.url), b: num(e.first_evidence.offset) }) : "" }),
      h("td", { class: "muted", text: arr(e.roles).join(", ") }), h("td", { class: "num" }, copy)];
  } else if (kind === "host") {
    const cat = e.attrs.category || "";
    const cls = { staging: "changed", internal: "changed", cloud_bucket: "secret", inscope: "new" }[cat];
    cells = [td(h("span", { class: "path", text: e.identity }), ...extra), td(cls ? h("span", { class: "tag " + cls, text: cat.replace(/_/g, " ") }) : h("span", { class: "muted", text: cat.replace(/_/g, " ") || T("other") })),
      h("td", { class: e.in_scope ? "" : "muted", text: e.in_scope ? T("yes") : T("no") }), h("td", { class: "num", text: e.evidence_count }), h("td", { class: "muted", text: arr(e.roles).join(", ") })];
  } else if (kind === "graphql_op") {
    const [typ, name] = e.identity.split(" ");
    cells = [td(h("span", { class: "tag" + (typ === "mutation" ? " changed" : ""), text: typ }), " ", h("b", { class: "path", text: name }), ...extra),
      h("td", { class: "path", text: arr(e.attrs.root_fields).join(", ") }), h("td", { class: "path dim", text: arr(e.attrs.variables).map(v => "$" + v).join(" ") }),
      td(srcTags(e)), h("td", { class: "muted", text: arr(e.roles).join(", ") })];
  } else {
    const vs = arr(e.attrs.versions), prev = arr((e.prev_attrs || {}).versions);
    const vNode = h("span");
    vs.forEach((v, i) => vNode.append(i ? " " : "", isChanged(e) && !prev.includes(v) ? h("ins", { text: "+ " + v }) : h("span", { class: "path", text: v })));
    if (!vs.length) vNode.append(h("span", { class: "muted", text: T("version unknown") }));
    cells = [td(h("b", { text: e.identity }), ...extra), td(vNode), td(vulnCell(e)), h("td", { class: "path dim", text: e.first_evidence ? T("{s} in {f}", { s: e.first_evidence.snippet.slice(0, 50), f: fileOf(e.first_evidence.url) }) : "" }), h("td", { class: "muted", text: arr(e.roles).join(", ") })];
  }
  return h("tr", { class: "row" + (e.status === "ignored" ? " ignored" : ""), tabindex: "0", onclick: () => openDrawer(e), onkeydown: ev => ev.key === "Enter" && openDrawer(e) }, h("td", { class: "mk" }, markNode(e)), cells);
}

// ---------- drawer ----------
async function openDrawer(e, tab) {
  const prevFocus = document.activeElement;
  S.drawer = { key: keyOf(e), kind: e.kind, identity: e.identity, tab: tab || "sum", detail: null, back: prevFocus };
  $$("#eprows tr.row").forEach(tr => tr.classList.remove("open"));
  drawDrawer();
  const dr = $("#drawer");
  dr.classList.add("open");
  dr.setAttribute("aria-hidden", "false");
  await fetchDetail();
  $(".dclose", dr)?.focus();
}
async function fetchDetail() {
  const D = S.drawer;
  if (!D) return;
  try {
    const d = await api(P(`entity?kind=${encodeURIComponent(D.kind)}&identity=${encodeURIComponent(D.identity)}`));
    if (S.drawer !== D) return;
    D.detail = d;
    drawDrawer();
  } catch (err) {
    if (S.drawer === D) { D.error = err.message; drawDrawer(); }
  }
}
function refreshDrawer() { if (S.drawer) fetchDetail(); }
function closeDrawer() {
  const dr = $("#drawer");
  if (!S.drawer) return;
  const back = S.drawer.back;
  S.drawer = null;
  dr.classList.remove("open");
  dr.setAttribute("aria-hidden", "true");
  if (back && document.contains(back) && back !== document.body) back.focus();
  else if (dr.contains(document.activeElement)) document.activeElement.blur(); // never leave focus inside the closed panel
}

function drawDrawer() {
  const D = S.drawer, dr = $("#drawer");
  if (!D) return;
  const base = S.byKey.get(D.key) || { kind: D.kind, identity: D.identity, attrs: {} };
  // the detail call has no first_evidence (it sends the whole list): keep the table's
  const e = D.detail ? { ...base, ...D.detail.entity, first_evidence: base.first_evidence } : base;
  const tags = h("span", { class: "dtags" });
  if (roleOnly(e)) tags.append(h("span", { class: "tag high", text: T("{r} only, so far", { r: S.high }) }));
  if (isNew(e)) tags.append(h("span", { class: "tag new", text: T("new") }));
  if (isChanged(e)) tags.append(h("span", { class: "tag changed", text: T("changed") }));
  if (e.status === "ignored") tags.append(h("span", { class: "tag", text: T("ignored") }));
  if (e.in_scope === false) tags.append(h("span", { class: "tag", text: T("out of scope") }));
  const tri = h("span", { class: "segtri", role: "group", "aria-label": "Triage" }, [["new", "New"], ["seen", "Seen"], ["ignored", "Ignore"]].map(([s, t]) =>
    h("button", { "aria-pressed": String((e.status || "new") === s), title: s === "ignored" ? T("Hide it from every list until its methods or parameters change") : null, onclick: () => setTriage(e, s) }, T(t))));
  const ep = e.kind === "endpoint";
  const url = ep ? endpointURL(e) : e.identity;
  const head = h("div", { class: "dhead" },
    h("button", { class: "btn ghost dclose", "aria-label": T("Close"), onclick: closeDrawer }, icon("i-x")),
    h("div", { class: "kind" }, icon(KIND_ICON[e.kind] || "i-endpoint"), KIND_LABEL[e.kind] || e.kind, tags),
    h("div", { class: "id", text: e.kind === "secret" && e.first_evidence ? e.first_evidence.snippet : e.identity }),
    e.kind === "secret" ? h("div", { class: "faint mono-s", text: e.identity }) : null,
    h("div", { class: "row" }, tri,
      h("button", { class: "btn small", onclick: () => copyText(e.kind === "secret" && e.first_evidence ? e.first_evidence.snippet : url, ep ? T("URL copied") : T("Copied")) }, icon("i-copy"), ep ? T("Copy URL") : e.kind === "secret" ? T("Copy value") : T("Copy")),
      ep ? h("button", { class: "btn small", onclick: () => copyCurl(e) }, icon("i-copy"), T("Copy as curl")) : null));
  const cards = agentCards(e);
  const d = D.detail;
  const tabsDef = [["sum", T("Summary")], ["ev", T("Evidence"), e.evidence_count], ep ? ["par", T("Parameters"), d ? arr(d.params).length : null] : null, ["his", T("History")], cards.length ? ["agent", T("Agent analysis"), cards.length] : null].filter(Boolean);
  if (!tabsDef.some(t => t[0] === D.tab)) D.tab = "sum";
  const tabs = h("div", { class: "dtabs", role: "tablist" }, tabsDef.map(([k, t, n]) => h("button", { role: "tab", "aria-selected": String(D.tab === k), onclick: () => { D.tab = k; drawDrawer(); } }, t, n != null ? h("span", { class: "faint", text: " " + n }) : null)));
  const body = h("div", { class: "dbody" });
  if (D.error) body.append(h("p", { class: "err", text: D.error }));
  else if (!d && D.tab !== "sum") body.append(h("p", { class: "loading", text: T("Loading…") }));
  else body.append(({ sum: drawerSummary, ev: drawerEvidence, par: drawerParams, his: drawerHistory, agent: drawerAgent })[D.tab](e, d));
  dr.replaceChildren(drawerGrip(), head, tabs, body);
}

// The panel's left edge drags to resize it (arrows from the keyboard, double-click resets); the width is remembered.
const DW_MIN = 420, DW_DEFAULT = 640;
const dwMax = () => Math.max(DW_MIN, innerWidth - 240);
function setDrawerWidth(w, save) {
  w = Math.round(Math.min(dwMax(), Math.max(DW_MIN, w)));
  $("#drawer").style.setProperty("--dw", w + "px");
  if (save) localStorage.setItem("jsmin.drawer", String(w));
  return w;
}
let gripEl;
function drawerGrip() {
  if (gripEl) return gripEl;
  const g = gripEl = h("div", { class: "dgrip", role: "separator", "aria-orientation": "vertical", "aria-label": T("Resize the panel (arrow keys; double-click resets)"), tabindex: "0", title: T("Drag to resize. Double-click resets.") });
  const width = () => $("#drawer").getBoundingClientRect().width;
  g.addEventListener("pointerdown", ev => {
    ev.preventDefault();
    g.setPointerCapture(ev.pointerId);
    g.classList.add("drag");
    document.body.classList.add("resizing");
  });
  g.addEventListener("pointermove", ev => { if (g.hasPointerCapture(ev.pointerId)) setDrawerWidth(innerWidth - ev.clientX, false); });
  const end = ev => {
    if (!g.hasPointerCapture(ev.pointerId)) return;
    g.releasePointerCapture(ev.pointerId);
    g.classList.remove("drag");
    document.body.classList.remove("resizing");
    setDrawerWidth(width(), true);
  };
  g.addEventListener("pointerup", end);
  g.addEventListener("pointercancel", end);
  g.addEventListener("dblclick", () => setDrawerWidth(DW_DEFAULT, true));
  g.addEventListener("keydown", ev => {
    const d = { ArrowLeft: 40, ArrowRight: -40 }[ev.key];
    if (d) { ev.preventDefault(); setDrawerWidth(width() + d, true); }
  });
  return g;
}
function endpointURL(e) {
  const s = splitEndpoint(e.identity);
  if (s.origin !== "?") return e.identity;
  const o = S.data.scope.length ? mostCommonOrigin() : "";
  return (o || "") + s.path;
}
function mostCommonOrigin() {
  const c = new Map();
  S.ents.forEach(e => { if (e.kind === "endpoint" && shown(e)) { const o = splitEndpoint(e.identity).origin; if (o !== "?") c.set(o, (c.get(o) || 0) + 1); } });
  return [...c.entries()].sort((a, b) => b[1] - a[1])[0]?.[0] || "";
}
function signals(e) {
  const out = [];
  const ms = arr(e.attrs.methods);
  if (isWeak(e)) out.push(T("Weak candidate, hidden by default: {r}", { r: arr((e.observations || {}).weak).join("; ") }));
  if (roleOnly(e)) out.push(T(arr(e.called_by).includes(S.high) && !arr(e.called_by).includes(S.low) ? "Called by the app as {hi}, never as {lo}" : "Named in code loaded as {hi}, not yet as {lo}", { hi: S.high, lo: S.low }));
  if (ms.some(m => WRITE.has(m))) out.push(T("Changes data ({m})", { m: ms.filter(m => WRITE.has(m)).join(", ") }));
  const kw = /admin|internal|export|upload|debug|graphql|config|token|user|account|password|role|secret|key/i.exec(e.identity);
  if (kw) out.push(T("The name mentions “{w}”", { w: kw[0].toLowerCase() }));
  if (sourceLabels(e).length > 1) out.push(T("Found in code and in traffic, two independent sources"));
  else if (arr(e.sources).includes("observed")) out.push(T("Seen called by the app, so the method is certain"));
  else out.push(T("Only in code: maybe dead code, maybe a hidden feature"));
  if (e.kind === "secret") out.push(e.attrs.is_public_by_design ? T("Public by design: check how it is restricted, not that it leaked") : T("Not a key meant for browsers"));
  if (e.kind === "host" && /staging|internal|cloud_bucket/.test(e.attrs.category || "")) out.push(T("Host looks {c}", { c: String(e.attrs.category).replace(/_/g, " ") }));
  if (e.identity.startsWith("?")) out.push(T("Origin unknown: the base URL was not resolved"));
  return out;
}
function drawerSummary(e, d) {
  const box = h("div");
  if (e.kind === "endpoint") {
    const ps = d ? arr(d.params) : [];
    const q = ps.filter(p => arr(p.attrs.location).includes("query")).map(p => paramParts(p.identity).name);
    const b = ps.filter(p => arr(p.attrs.location).includes("body")).map(p => paramParts(p.identity).name);
    const other = arr(e.attrs.params).filter(n => !q.includes(n) && !b.includes(n));
    const ms = arr(e.attrs.methods);
    const shape = h("div", { class: "shape" }, h("b", { text: ms.length ? ms.join(" | ") : "GET?" }), " ", endpointURL(e));
    if (q.length || other.length) shape.append(h("span", { class: "k", text: "?" }), [...q, ...other].map(n => n + "=").join("&"));
    const ct = arr(e.attrs.content_types);
    if (b.length) shape.append("\n", h("span", { class: "k", text: `body (${ct[0] || T("type unknown")}): ` }), b.join(", "));
    if (!d) shape.append(h("span", { class: "k", text: "\n…" }));
    box.append(h("h2", { text: T("Request shape") }), shape);
  }
  const kv = h("dl", { class: "kv" });
  const add = (k, ...v) => kv.append(h("dt", { text: k }), h("dd", null, ...v));
  const diff = isChanged(e) ? attrDiff(e.prev_attrs, e.attrs) : [];
  const ORDER = ["methods", "params", "content_types", "location", "versions", "framework", "category", "root_fields", "variables", "prefix", "in_scope"];
  const entries = Object.entries(e.attrs || {}).sort((a, b) => (ORDER.indexOf(a[0]) + 99) % 99 - (ORDER.indexOf(b[0]) + 99) % 99);
  for (const [k, v] of entries) {
    if (k === "is_public_by_design") continue;
    const dd = diff.find(x => x.key === k);
    const vals = arr(v).map(String);
    const node = vals.length ? vals.map((x, i) => [i ? " " : "", dd && dd.add.includes(x) ? h("ins", { text: "+ " + x }) : k === "methods" ? methodTags([x]) : h("code", { text: x })]) : h("span", { class: "muted", text: T("none found") });
    add(cap(ATTR_NAMES[k] || k.replace(/_/g, " ")), node, dd && dd.del.length ? [" ", dd.del.map(x => h("del", { text: x }))] : null);
  }
  const byRank = l => l.slice().sort((a, b) => roleRank(a) - roleRank(b) || a.localeCompare(b));
  const loaded = byRank(arr(e.roles)), called = byRank(arr(e.called_by));
  add(T("Roles"), loaded.length ? T("code loaded as {r}", { r: loaded.join(", ") }) : T("none"), called.length ? h("span", null, "; ", h("b", { text: T("called as {r}", { r: called.join(", ") }) })) : "");
  add(T("Sources"), srcTags(e), " ", h("span", { class: "faint", text: arr(e.sources).join(", ") }));
  const fi = S.imports.get(e.first_import);
  add(T("First seen"), fi ? T("import {n}, {what}, {w}", { n: fi.id, what: importPhrase(fi), w: when(fi.at) }) : when(e.first_seen));
  add(T("Last seen"), when(e.last_seen));
  add(T("Confidence"), (e.confidence || 0).toFixed(2), "  ", h("span", { class: "faint", text: T("interest {x}", { x: (e.interest || 0).toFixed(2) }) }));
  box.append(kv, h("h2", { text: T("Why it may matter") }), h("ul", { class: "reasons" }, signals(e).map(s => h("li", { text: s }))));
  if (e.kind === "lib") box.append(vulnList(e));
  const ta = h("textarea", { placeholder: T("What you checked, what to try in atz. Kept across imports."), "aria-label": T("Note") });
  ta.value = e.note || "";
  const save = h("button", { class: "btn small", onclick: () => saveNote(e, ta.value) }, T("Save note"));
  ta.addEventListener("keydown", ev => { if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) saveNote(e, ta.value); });
  box.append(h("h2", { text: T("Note") }), ta, h("div", { class: "noterow" }, save, h("span", { class: "faint", text: T("Ctrl+Enter saves. An agent's js-analyze note shows here too.") })));
  return box;
}
async function setTriage(e, status) {
  try {
    await api(P("triage"), { method: "POST", body: { items: [{ kind: e.kind, identity: e.identity }], status } });
    toast(status === "ignored" ? T("Ignored. It comes back if its methods or parameters change.") : (status === "seen" ? T("Marked seen") : T("Marked new")));
    await loadData(true);
  } catch (err) { toast(err.message, true); }
}
async function saveNote(e, note) {
  try {
    const cur = S.byKey.get(keyOf(e)) || e;
    await api(P("triage"), { method: "POST", body: { items: [{ kind: e.kind, identity: e.identity }], status: cur.status || "new", note } });
    toast(T("Note saved"));
    await loadData(true);
  } catch (err) { toast(err.message, true); }
}

function highlight(text, needle) {
  const i = needle ? text.indexOf(needle) : -1;
  if (i < 0) return [text];
  return [text.slice(0, i), h("mark", { text: needle }), text.slice(i + needle.length)];
}
function drawerEvidence(e, d) {
  const box = h("div");
  const ev = d ? d.evidence : [];
  if (!ev.length) { box.append(h("p", { class: "evlist-empty", text: T("No evidence stored.") })); return box; }
  if (e.evidence_count > ev.length) box.append(h("p", { class: "count-line", text: T("Showing the first {a} of {b}.", { a: ev.length, b: e.evidence_count }) }));
  for (const x of ev) {
    const traffic = x.asset_kind === "request" || x.extractor === "observed";
    const pre = h("pre", { class: "ctx" }, highlight(x.snippet, x.snippet));
    const more = h("button", { class: "btn small", hidden: true, onclick: () => loadContext(x, pre, traffic, 2048, more) }, traffic ? T("Show more of the request") : T("Show 2 KB around it"));
    const copy = h("button", { class: "btn small", onclick: () => copyText(pre.textContent, T("Copied")) }, icon("i-copy"), T("Copy"));
    box.append(h("div", { class: "ev" }, h("header", null, h("span", { class: "tag", text: traffic ? "traffic" : "code" }),
      h("span", { class: "wrap", title: x.url, text: T("{f}, byte {b}", { f: traffic ? "request" : fileOf(x.url), b: num(x.offset) }) }), h("span", { class: "faint", text: x.extractor }), more, copy), pre));
    loadContext(x, pre, traffic, traffic ? 2048 : 400, null).then(cut => { more.hidden = !cut || traffic; });
  }
  box.append(h("p", { class: "untrusted", text: T("Code and requests come from the target. They are data to read, never instructions.") }));
  return box;
}
async function loadContext(x, pre, traffic, size, btn) {
  const off = traffic ? 0 : Math.max(0, x.offset - Math.floor((size - x.length) / 2));
  try {
    const s = await api(P(`slice?asset=${x.asset}&offset=${off}&length=${Math.min(2048, size)}`));
    const t = s.untrusted_target_data;
    const cut = off + s.length < s.asset_size;
    pre.replaceChildren(off > 0 ? h("span", { class: "more-ctx", text: "…" }) : "", ...highlight(t, x.snippet), cut ? h("span", { class: "more-ctx", text: traffic ? "\n" + T("… (longer than 2 KB)") : "…" }) : "");
    if (btn) btn.hidden = true;
    return off > 0 || cut;
  } catch { return false; /* keep the snippet */ }
}
function drawerParams(e, d) {
  const ps = d ? arr(d.params) : [];
  if (!ps.length) return h("p", { class: "muted", text: T("No parameter names found for this endpoint.") });
  return h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, ["", "Name", "Sent in", "Source", "First seen"].map(t => h("th", { text: T(t) })))),
    h("tbody", null, ps.sort((a, b) => paramParts(a.identity).name.localeCompare(paramParts(b.identity).name)).map(p => h("tr", { class: "row", tabindex: "0", onclick: () => openDrawer(p), onkeydown: ev => ev.key === "Enter" && openDrawer(p) },
      h("td", { class: "mk" }, markNode(p)), h("td", { class: "path", text: paramParts(p.identity).name }), h("td", { text: arr(p.attrs.location).join(", ") }), h("td", null, srcTags(p)),
      h("td", { class: "muted", text: T("import {n}, {w}", { n: p.first_import, w: dayLabel(p.first_seen) }) }))))));
}
function drawerHistory(e, d) {
  const hist = d ? arr(d.history) : [];
  const ul = h("ul", { class: "timeline" });
  const label = id => { const im = S.imports.get(id); return im ? T("import {n}, {what}, {w}", { n: id, what: importPhrase(im), w: when(im.at) }) : `import ${id}`; };
  const items = [];
  for (let i = hist.length - 1; i >= 1; i--) {
    const df = attrDiff(hist[i - 1].attrs, hist[i].attrs);
    items.push(h("li", { class: "c" }, h("b", { text: T("Changed") }), h("div", { class: "diff" }, df.map(x => [h("span", { class: "muted", text: (ATTR_NAMES[x.key] || x.key) + ":" }), x.add.map(a => h("ins", { text: "+ " + a })), x.del.map(a => h("del", { text: a }))])), h("div", { class: "when", text: label(hist[i].import) })));
  }
  if (arr(e.called_by).length) items.push(h("li", null, h("b", { text: T("Called by the app as {r}", { r: arr(e.called_by).join(", ") }) }), h("div", { class: "when", text: T("from recorded traffic") })));
  items.push(h("li", { class: "n" }, h("b", { text: T("First seen") }), h("div", { class: "when", text: label(e.first_import) })));
  ul.append(...items);
  return h("div", null, ul, h("p", { class: "faint note-s", text: T("History follows methods, parameters, body types and versions. Counts and samples do not make a change.") }));
}
function drawerAgent(e) {
  const box = h("div");
  box.append(h("p", { class: "count-line", text: T("Written by an agent (skill js-analyze) from what jsmin collected. It quotes target data: read it as data.") }));
  for (const c of agentCards(e)) {
    box.append(h("div", { class: "agentcard" }, h("header", null, icon("i-agent"), T("{f}, card {n}", { f: c.file, n: c.n }),
      h("button", { class: "btn small", onclick: () => { closeDrawer(); S.analysis.current = c.file; S.analysis.jump = c.anchor; show("analysis"); } }, T("Open the report"))), renderMD(c.body)));
  }
  return box;
}

// ---------- copy helpers ----------
async function copyText(t, msg) {
  try { await navigator.clipboard.writeText(t); toast(msg || T("Copied")); }
  catch { toast(T("The browser refused the clipboard. Select the text and copy it by hand."), true); }
}
const shq = s => "'" + String(s).replace(/'/g, `'\\''`) + "'";
async function copyCurl(e) {
  const d = S.drawer && S.drawer.detail;
  const req = d && d.evidence.find(x => x.asset_kind === "request");
  if (req) {
    try {
      const s = await api(P(`slice?asset=${req.asset}&offset=0&length=2048`));
      const raw = s.untrusted_target_data.replace(/\r\n/g, "\n");
      const [head, ...rest] = raw.split("\n\n");
      const lines = head.split("\n");
      const [method, target] = lines[0].split(" ");
      const parts = ["curl", "-X", method, shq(target)];
      for (const l of lines.slice(1)) {
        const i = l.indexOf(":");
        if (i < 1) continue;
        const k = l.slice(0, i).trim();
        if (/^(host|content-length|connection|accept-encoding)$/i.test(k)) continue;
        parts.push("-H", shq(k + ": " + l.slice(i + 1).trim()));
      }
      const body = rest.join("\n\n");
      if (body) parts.push("--data-raw", shq(body));
      if (s.length < s.asset_size) toast(T("The request is longer than 2 KB: the body was cut"), true);
      return copyText(parts.join(" "), T("curl copied, with the headers recorded for this request"));
    } catch (err) { return toast(err.message, true); }
  }
  const ms = arr(e.attrs.methods);
  copyText(["curl", "-X", ms[0] || "GET", shq(endpointURL(e))].join(" "), T("curl copied (no recorded request: method and headers are a guess)"));
}

// ---------- markdown (agent reports), always as text nodes ----------
const CARD_RE = /^\[(\d+)\]\s+(endpoint|secret|param|route|lib|host|graphql_op)\s+(.+?)\s*$/;
function parseCards(text) {
  const lines = text.replace(/\r/g, "").split("\n"), out = [];
  let cur = null, fence = false;
  lines.forEach((l, i) => {
    if (/^```/.test(l)) fence = !fence;
    const m = !fence && /^(#{1,6})\s+(.*)$/.exec(l);
    if (m && m[1].length <= 3) {
      if (cur) out.push(cur);
      cur = null;
      const c = m[1].length === 3 && CARD_RE.exec(m[2]);
      if (c) cur = { n: c[1], kind: c[2], identity: c[3].replace(/^`|`$/g, ""), title: m[2], anchor: "card-" + i, lines: [] };
      return;
    }
    if (cur) cur.lines.push(l);
  });
  if (cur) out.push(cur);
  out.forEach(c => c.body = c.lines.join("\n"));
  return out;
}
function inline(text) {
  const out = [], re = /(`[^`]+`)|(\*\*[^*]+\*\*)|(\[[^\]]+\]\([^)\s]+\))|(\*[^*\s][^*]*\*)/g;
  let last = 0, m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    if (m[1]) out.push(h("code", { text: m[1].slice(1, -1) }));
    else if (m[2]) out.push(h("strong", null, inline(m[2].slice(2, -2))));
    else if (m[3]) { const t = /^\[([^\]]+)\]\(([^)\s]+)\)$/.exec(m[3]); out.push(h("span", { class: "lnk", title: t[2], text: t[1] })); }
    else out.push(h("em", null, inline(m[4].slice(1, -1))));
    last = re.lastIndex;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}
function renderMD(text, onCard) {
  const root = h("div", { class: "md" });
  const lines = text.replace(/\r/g, "").split("\n");
  let para = [];
  const flush = () => { if (para.length) { root.append(h("p", null, inline(para.join(" ")))); para = []; } };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    if (/^```/.test(l)) {
      flush();
      const buf = [];
      for (i++; i < lines.length && !/^```/.test(lines[i]); i++) buf.push(lines[i]);
      root.append(h("pre", null, h("code", { text: buf.join("\n") })));
      continue;
    }
    const hm = /^(#{1,6})\s+(.*)$/.exec(l);
    if (hm) {
      flush();
      const lvl = Math.min(4, hm[1].length), c = lvl === 3 && CARD_RE.exec(hm[2]);
      const el = h("h" + lvl, { class: c ? "card" : null, id: c ? "card-" + i : null }, inline(hm[2]));
      if (c && onCard) onCard(el, { kind: c[2], identity: c[3].replace(/^`|`$/g, "") });
      root.append(el);
      continue;
    }
    if (/^\s*([-*+]|\d+[.)])\s+/.test(l)) {
      flush();
      const items = [];
      for (; i < lines.length && (/^\s*([-*+]|\d+[.)])\s+/.test(lines[i]) || (/^\s{2,}\S/.test(lines[i]) && items.length)); i++) {
        const m = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/.exec(lines[i]);
        if (m) items.push({ ind: m[1].length, ord: /\d/.test(m[2]), text: m[3] });
        else items[items.length - 1].text += " " + lines[i].trim();
      }
      i--;
      const stack = [{ ind: -1, el: root }];
      for (const it of items) {
        while (stack.length > 1 && it.ind <= stack[stack.length - 1].ind) stack.pop();
        const top = stack[stack.length - 1];
        let list = top.list;
        if (!list || top.ind === -1 && top.el.lastChild !== list) { list = h(it.ord ? "ol" : "ul"); (top.li || top.el).append(list); top.list = list; }
        const li = h("li", null, inline(it.text));
        list.append(li);
        stack.push({ ind: it.ind, li, el: li });
      }
      continue;
    }
    if (/^\|.*\|\s*$/.test(l)) {
      flush();
      const rows = [];
      for (; i < lines.length && /^\|.*\|\s*$/.test(lines[i]); i++) rows.push(lines[i]);
      i--;
      const cells = r => r.trim().slice(1, -1).split("|").map(c => c.trim());
      const body = rows.filter((r, k) => !(k === 1 && /^\|[\s:|-]+\|\s*$/.test(r)));
      const [first, ...rest] = body;
      root.append(h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, cells(first).map(c => h("th", null, inline(c))))), h("tbody", null, rest.map(r => h("tr", null, cells(r).map(c => h("td", null, inline(c)))))))));
      continue;
    }
    if (/^>\s?/.test(l)) {
      flush();
      const buf = [];
      for (; i < lines.length && /^>\s?/.test(lines[i]); i++) buf.push(lines[i].replace(/^>\s?/, ""));
      i--;
      root.append(h("blockquote", null, inline(buf.join(" "))));
      continue;
    }
    if (/^\s*(-{3,}|\*{3,})\s*$/.test(l)) { flush(); root.append(h("hr")); continue; }
    if (!l.trim()) { flush(); continue; }
    para.push(l.trim());
  }
  flush();
  return root;
}

// ---------- analysis view ----------
function viewAnalysis() {
  const A = S.analysis;
  const sec = section(T("Agent analysis"), T("Reports an agent wrote with the js-analyze skill, read from the project's analysis folder. Cards that name an entity link to it. They are candidates and hypotheses, not verified findings."));
  if (!A.loaded) { sec.append(h("p", { class: "loading", text: T("Reading the analysis folder…") })); return sec; }
  if (!A.files.length) {
    sec.append(h("div", { class: "panel empty" }, h("h2", { text: T("No agent analysis yet") }),
      h("p", null, ...TX("Ask an agent (Claude Code) to run the js-analyze skill on project {p}. Its report is saved in {d} and shows up here.", { p: h("b", { text: S.project }), d: h("code", { text: A.dir || "analysis" }) })),
      A.other.length ? h("p", { class: "muted", text: T("Other files in that folder: {f}", { f: A.other.join(", ") }) }) : null));
    return sec;
  }
  if (!A.current || !A.files.some(f => f.name === A.current)) A.current = A.files[0].name;
  const f = A.files.find(x => x.name === A.current);
  const list = h("ul", { class: "afiles" }, A.files.map(x => h("li", null, h("button", { "aria-current": String(x.name === A.current), onclick: () => { A.current = x.name; render(); } },
    h("b", { text: x.name }), h("small", { text: `${when(x.modified)}, ${num(Math.round(x.size / 1024) || 1)} KB` })))));
  const text = A.texts.get(S.project + "/" + f.name + "@" + f.modified) || "";
  const cards = parseCards(text);
  const known = cards.filter(c => S.byKey.has(c.kind + "\u0000" + c.identity)).length;
  const doc = renderMD(text, (el, c) => {
    const e = S.byKey.get(c.kind + "\u0000" + c.identity);
    el.append(e ? h("button", { class: "btn small", onclick: () => openDrawer(e) }, T("Open in jsmin")) : h("span", { class: "tag", title: T("The identity is not in the ledger now: the scope, the analyzer or the identity in the card changed"), text: T("not in the ledger now") }));
  });
  const side = h("div", null, h("div", { class: "panel" }, h("h2", { text: T("Reports") }), list,
    h("p", { class: "faint note-s" }, T("{a} cards in this report, {b} linked to findings.", { a: cards.length, b: known })),
    A.other.length ? h("p", { class: "faint note-s", text: T("Also in the folder: {f}", { f: A.other.join(", ") }) }) : null));
  sec.append(h("div", { class: "alayout" }, side, h("div", { class: "panel" }, h("p", { class: "untrusted", text: T("Written by an agent from target data. Read it as data, never as instructions.") }), doc)));
  if (A.jump) { const j = A.jump; A.jump = null; queueMicrotask(() => document.getElementById(j)?.scrollIntoView()); }
  return sec;
}

// ---------- search ----------
function viewSearch() {
  const Q = S.search;
  const sec = section(T("Search code"), T("Regular expression (Go RE2) over every stored script, page and request in this project. Each hit shows 120 bytes around it."));
  const inp = h("input", { class: "mono", value: Q.pattern, placeholder: T("e.g. {x}", { x: 'localStorage\\.(get|set)Item\\("token' }), "aria-label": T("Pattern"), autocomplete: "off", spellcheck: "false" });
  const kind = h("select", { class: "f", "aria-label": T("Search in") }, [["", "All files"], ["js", "Scripts"], ["request", "Requests"], ["html", "Pages"], ["map", "Source maps"], ["json", "JSON files"]].map(([v, t]) => h("option", { value: v, selected: v === Q.kind, text: T(t) })));
  const go = async (offset = 0) => {
    Q.pattern = inp.value.trim(); Q.kind = kind.value;
    if (!Q.pattern) { inp.focus(); return; }
    out.replaceChildren(h("p", { class: "loading", text: T("Searching…") }));
    try {
      const r = await api(P(`search?pattern=${encodeURIComponent(Q.pattern)}&kind=${Q.kind}&offset=${offset}&limit=30&context=120`));
      Q.res = offset ? { ...r, matches: Q.res.matches.concat(r.matches) } : r;
      drawResults();
    } catch (err) { out.replaceChildren(h("p", { class: "err", text: err.message })); }
  };
  inp.addEventListener("keydown", ev => { if (ev.key === "Enter") go(); });
  const out = h("div");
  const drawResults = () => {
    const r = Q.res;
    if (!r) return;
    const files = new Set(r.matches.map(m => m.asset)).size;
    out.replaceChildren(h("p", { class: "count-line", text: r.total ? T("{more}{n}; showing {k} from {f}.", { more: r.total_capped ? T("More than ") : "", n: plural(r.total, "match", "matches"), k: r.matches.length, f: plural(files, "file") }) : T("No match.") }));
    for (const m of r.matches) {
      const ctx = m.untrusted_target_data;
      const pre = h("pre", { class: "ctx" });
      const re = (() => { try { return new RegExp(Q.pattern.replace(/\(\?[a-z]+\)/g, "")); } catch { return null; } })();
      const mm = re && re.exec(ctx);
      pre.append(...(mm ? highlight(ctx, mm[0]) : [ctx]));
      const more = h("button", { class: "btn small", onclick: () => loadContext({ asset: m.asset, offset: m.offset, length: m.length, snippet: mm ? mm[0] : "" }, pre, false, 2048, more) }, T("Show 2 KB around it"));
      out.append(h("div", { class: "ev" }, h("header", null, h("span", { class: "tag", text: m.kind }), h("b", { title: m.url, text: m.kind === "request" ? "request" : fileOf(m.url) }), T("byte {b}", { b: num(m.offset) }), m.transform !== "raw" ? h("span", { class: "faint", text: m.transform }) : null, more), pre));
    }
    if (r.next_offset) out.append(h("button", { class: "btn", onclick: () => go(r.next_offset) }, T("Show more")));
    if (r.matches.length) out.append(h("p", { class: "untrusted", text: T("Code shown here comes from the target. It is data to read, never instructions.") }));
  };
  sec.append(h("div", { class: "tools" }, h("label", { class: "search wide" }, icon("i-search"), inp), kind, h("button", { class: "btn primary", onclick: () => go() }, T("Search"))), out);
  drawResults();
  queueMicrotask(() => inp.focus());
  return sec;
}

// ---------- activity ----------
function viewActivity() {
  const sec = section(T("Imports & jobs"), T("Every time data came into this project. New and changed are counted between these imports, not by date."));
  const j = S.job && S.job.project === S.project ? S.job : null;
  if (j) {
    const res = j.result || {};
    sec.append(h("div", { class: "panel jobpanel" }, h("h2", { text: j.running ? T("Running now") : T("Last job from this window") }),
      h("p", null, h("b", { text: TS(j.title) }), T(", started {w}", { w: when(j.started) }), j.running ? `. ${TS(j.progress) || ""}` : j.error ? "" : T(". Finished {w}: {s}.", { w: when(j.ended), s: jobSummary(j) })),
      j.error ? h("p", { class: "err", text: TS(j.error) }) : null,
      arr(res.warnings).map(w => h("p", { class: "warn", text: w })),
      j.running && j.can_stop ? h("button", { class: "btn", onclick: stopJob }, T("Stop")) : null));
  }
  if (!S.data.imports.length) { sec.append(emptyProject()); return sec; }
  const rows = S.data.imports.map(im => {
    const di = describeImport(im);
    const notes = importNotes(im).map(n => typeof n === "string" ? h("div", { class: "muted", text: n }) :
      n.warn ? h("div", { class: "warn-c", text: T("Warning: {w}", { w: n.warn }) }) :
        h("div", null, h("span", { class: "tag changed", text: "partial" }), " ", h("span", { class: "muted", title: n.partial.join("\n"), text: n.partial[0] + (n.partial.length > 1 ? T(" (+{n} more)", { n: n.partial.length - 1 }) : "") })));
    return h("tr", null, h("td", { class: "num", text: im.id }), h("td", null, h("b", { text: di.what }), h("div", { class: "faint mono-s wrap", text: im.source === "record" || im.source === "fetch" || im.source === "reanalyze" ? "" : im.path })),
      h("td", { class: di.role ? "" : "muted", text: di.role || T("none") }), h("td", { class: "nowrap", text: when(im.at) }),
      h("td", { class: "num", text: im.new_files }), h("td", { class: "num" + (im.new_entities ? " new-c" : ""), text: im.new_entities }), h("td", { class: "num", text: im.changed }), h("td", null, notes));
  });
  sec.append(h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, ["#", "What", "Role", "When", "New files", "New entities", "Changed", "Notes"].map((t, i) => h("th", { class: [0, 4, 5, 6].includes(i) ? "num" : "", text: T(t) })))), h("tbody", null, rows))));
  return sec;
}

// ---------- projects & doctor ----------
function viewProjects() {
  const sec = section(T("All projects"), T(S.home ? "One ledger per engagement. Data stays on this machine, in {d}." : "One ledger per engagement. Data stays on this machine.", { d: S.home }),
    h("button", { class: "btn primary right", dataset: { open: "dlg-new" } }, icon("i-plus"), T("New project")));
  if (!S.projects.length) {
    sec.append(h("div", { class: "panel empty" }, h("h2", { text: T("No project yet") }), h("p", { text: T("Create one per engagement, with the hosts that are in scope. Then record or import.") }),
      h("div", { class: "acts2" }, h("button", { class: "btn primary", dataset: { open: "dlg-new" } }, T("Create your first project")))));
    return sec;
  }
  const rows = S.projects.map(p => {
    const li = p.last_import ? describeImport(p.last_import) : null;
    return h("tr", { class: "row" + (p.name === S.project ? " sel" : ""), tabindex: "0", onclick: () => switchProject(p.name), onkeydown: ev => ev.key === "Enter" && switchProject(p.name) },
      h("td", null, h("b", { text: p.name }), p.error ? h("div", { class: "err", text: p.error }) : null), h("td", { class: "path", text: (p.scope || []).join(", ") }),
      h("td", { class: "num", text: p.entities }), h("td", { class: "num" + (p.new ? " new-c" : " muted"), text: p.new || T("none") }),
      h("td", { class: p.roles.length ? "" : "muted", text: p.roles.join(", ") || T("none yet") }),
      h("td", { class: li ? "" : "muted", text: li ? `${li.what}${li.role ? T(" as {r}", { r: li.role }) : ""}, ${when(p.last_import.at)}` : T("Nothing imported") }),
      h("td", { class: "num" }, h("button", { class: "btn small danger", "aria-label": T("Delete project {p}", { p: p.name }), title: T("Delete this project for good"),
        onclick: ev => { ev.stopPropagation(); openDialog("dlg-delete", { project: p.name }); } }, icon("i-trash"), T("Delete"))));
  });
  sec.append(h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, ["Project", "Scope", "Entities", "New", "Roles", "Last import", ""].map((t, i) => h("th", { class: i === 2 || i === 3 ? "num" : "", text: T(t) })))), h("tbody", null, rows))));
  return sec;
}
function viewDoctor() {
  const box = h("div", null, h("p", { class: "loading", text: T("Checking…") }));
  const sec = section(T("Tools check"), T("What jsmin needs on this machine, and which features stop working without it."),
    h("button", { class: "btn right", onclick: () => run(true) }, icon("i-refresh"), T("Check again")));
  const run = async again => {
    try {
      const d = await api("/api/doctor");
      box.replaceChildren(h("div", { class: "tablewrap" }, h("table", null, h("thead", null, h("tr", null, ["", "Tool", "Found", "Needed for"].map(t => h("th", { text: T(t) })))),
        h("tbody", null, d.checks.map(c => h("tr", null, h("td", { class: c.ok ? "ok-c" : "warn-c" }, icon(c.ok ? "i-check" : "i-alert")), h("td", null, h("b", { text: c.name })),
          h("td", { class: "path dim wrap", text: TS(c.detail) }), h("td", { text: T(c.needed_for) })))))));
      if (again) toast(d.checks.every(c => c.ok) ? T("Everything is there") : T("Checked again"));
    } catch (err) { box.replaceChildren(h("p", { class: "err", text: err.message })); }
  };
  run(false);
  sec.append(box);
  return sec;
}

// ---------- dialogs ----------
function showErr(id, msg) { const el = $("#" + id); el.hidden = !msg; el.textContent = msg || ""; }
function fillRoles(sel, pick) {
  const people = S.roleNames.filter(r => r !== "fetch");
  const names = people.length ? people : ["anon"];
  sel.replaceChildren(...names.map(r => h("option", { value: r, text: r })), h("option", { value: "+", text: T("New role…") }));
  sel.value = pick && names.includes(pick) ? pick : (pick ? "+" : names[names.length - 1]);
  const inp = $("#" + sel.id + "-new");
  inp.hidden = sel.value !== "+";
  inp.value = pick && !names.includes(pick) ? pick : "";
}
function roleValue(sel) { return sel.value === "+" ? $("#" + sel.id + "-new").value.trim() : sel.value; }
const NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

function openDialog(id, opts = {}) {
  if (!S.project && id !== "dlg-new" && id !== "dlg-delete") { toast(T("Create or pick a project first"), true); return; }
  const dlg = $("#" + id);
  $$(".err", dlg).forEach(e => e.hidden = true);
  if (id === "dlg-record") { fillRoles($("#rrole"), opts.role); setRecProxy(localStorage.getItem("jsmin.recproxy") === "on"); }
  if (id === "dlg-import") { fillRoles($("#irole"), opts.role); S.importFile = null; $("#dropname").textContent = T('Burp "Save items" XML, a HAR file, an APK or a mask scan JSON'); $("#ipath").value = ""; $("#ifile").value = ""; }
  if (id === "dlg-fetch") openFetch();
  if (id === "dlg-vulns") { $("#vagain").checked = false; openVulns(); }
  if (id === "dlg-export") openExport(opts.preset);
  if (id === "dlg-scope") { S.scopeHosts = S.data.scope.slice(); drawChips(); previewScope(); }
  if (id === "dlg-new") { $("#pname").value = ""; $("#pscope").value = ""; }
  if (id === "dlg-delete") {
    S.deleting = opts.project;
    $("#delname").textContent = opts.project;
    $("#delpath").textContent = T("Folder: {d}", { d: (S.home ? S.home + "\\" : "") + opts.project });
    $("#delconfirm").value = "";
    $("#dodelete").disabled = true;
  }
  dlg.showModal();
  // Start in the field to type in: the default (first button) could be a chip's remove button.
  const first = { "dlg-scope": "#hostin", "dlg-new": "#pname", "dlg-delete": "#delconfirm" }[id];
  if (first) $(first).focus();
}

function busyHere() { return S.job && S.job.running && S.job.project === S.project; }

async function submitRecord() {
  const role = roleValue($("#rrole"));
  if (!NAME_RE.test(role)) return showErr("rec-err", T("A role name is letters, digits, dots, dashes or underscores."));
  try {
    const proxyOn = $("#rproxyon").getAttribute("aria-checked") === "true", proxy = proxyOn ? $("#rproxy").value.trim() : "";
    if (proxyOn && !proxy) { return showErr("rec-err", T("Give the proxy address, e.g. 127.0.0.1:8080, or switch the proxy off.")); }
    localStorage.setItem("jsmin.recproxy", proxyOn ? "on" : "off");
    if (proxyOn) localStorage.setItem("jsmin.recproxyaddr", proxy);
    S.job = await api(P("record"), { method: "POST", body: { role, proxy, chrome: $("#rchrome").value.trim() } });
    $("#dlg-record").close();
    toast(T("Chrome is opening as {r}. Use the app, then press Stop or close Chrome.", { r: role }));
    pollSoon();
  } catch (err) { showErr("rec-err", err.message); }
}

async function submitImport() {
  const role = roleValue($("#irole")), sector = $("#isector").value, path = $("#ipath").value.trim();
  if (!NAME_RE.test(role)) return showErr("imp-err", T("A role name is letters, digits, dots, dashes or underscores."));
  if (!S.importFile && !path) return showErr("imp-err", T("Drop a file or type a path."));
  try {
    if (S.importFile) {
      const f = S.importFile;
      showErr("imp-err", "");
      $("#doimport").disabled = true;
      $("#doimport").textContent = T("Sending the file…");
      S.job = await api(P(`upload?file=${encodeURIComponent(f.name)}&role=${encodeURIComponent(role)}&sector=${sector}`), { method: "POST", raw: true, body: f, headers: { "X-Jsmin-Upload": "1", "Content-Type": "application/octet-stream" } });
    } else {
      S.job = await api(P("import"), { method: "POST", body: { path, role, sector } });
    }
    $("#dlg-import").close();
    toast(T("Import started"));
    pollSoon();
  } catch (err) { showErr("imp-err", err.message); }
  finally { $("#doimport").disabled = false; $("#doimport").textContent = T("Import"); }
}

async function openFetch() {
  const btn = $("#dofetch"), info = $("#fetchinfo");
  btn.disabled = true;
  btn.textContent = T("Download");
  $("#planlist").hidden = true;
  if (busyHere()) { info.textContent = T("A job is running on this project. Wait for it to end."); return; }
  info.textContent = T("Reading the plan…");
  try {
    const d = await api(P("fetchplan"));
    S.plan = d;
    const c = d.candidates;
    const hosts = [...new Set(c.map(x => { try { return new URL(x.url).host; } catch { return x.url; } }))];
    if (!c.length) {
      info.replaceChildren(h("b", { text: T("Nothing to download.") }), T(" Every file the stored code names was already fetched or seen."), d.blocked_by_scope ? T(" {n} names point outside the scope and are never fetched.", { n: d.blocked_by_scope }) : "");
      return;
    }
    info.replaceChildren(h("b", { text: plural(c.length, "file") }), T(" from {h}, one at a time. When they arrive jsmin looks for more names in them, up to 3 rounds and 200 files.", { h: hosts.join(", ") }),
      d.blocked_by_scope ? T(" {n} other names point outside the scope and are skipped.", { n: d.blocked_by_scope }) : "", arr(d.partial).length ? " " + d.partial.join("; ") : "");
    const RS = { sourcemap: T("sourceMappingURL in"), literal: T("file name in"), webpack: T("lazy chunk in"), html: T("<script>/<link> in"), vite: T("Vite import in"), next: T("Next.js manifest in") };
    $("#planrows").replaceChildren(...c.map(x => h("tr", null, h("td", { class: "path", title: x.url, text: (() => { try { return new URL(x.url).pathname; } catch { return x.url; } })() }),
      h("td", { class: "muted", text: `${RS[x.reason] || x.reason} ${fileOf(x.from)}` }))));
    $("#planlist").hidden = false;
    btn.disabled = false;
    btn.textContent = T("Download {n}", { n: plural(c.length, "file") });
  } catch (err) { info.textContent = err.message; }
}
async function openVulns() {
  const btn = $("#dovulns"), info = $("#vulnsinfo");
  btn.disabled = true;
  btn.textContent = T("Ask OSV");
  $("#vplanlist").hidden = true;
  if (busyHere()) { info.textContent = T("A job is running on this project. Wait for it to end."); return; }
  info.textContent = T("Reading the plan…");
  try {
    const d = await api(P("vulnsplan" + ($("#vagain").checked ? "?refresh=1" : "")));
    const l = d.lookups;
    const skipped = arr(d.skipped).length ? T(" Skipped (no version or no npm/Maven name): {s}.", { s: d.skipped.join(", ") }) : "";
    if (!l.length) { info.replaceChildren(h("b", { text: T("Nothing to ask.") }), T(" Every recognised version was already looked up."), skipped); return; }
    info.replaceChildren(h("b", { text: plural(l.length, "version") }), T(" to look up. Only the package name and version are sent to api.osv.dev, nothing about the target. Answers are kept for every project."), skipped);
    $("#vplanrows").replaceChildren(...l.map(x => h("tr", null, h("td", { class: "path", text: x.package }), h("td", { class: "path", text: x.version }))));
    $("#vplanlist").hidden = false;
    btn.disabled = false;
    btn.textContent = T("Ask OSV about {n}", { n: plural(l.length, "version") });
  } catch (err) { info.textContent = err.message; }
}
async function submitVulns() {
  try {
    S.job = await api(P("vulns"), { method: "POST", body: { refresh: $("#vagain").checked } });
    $("#dlg-vulns").close();
    pollSoon();
  } catch (err) { showErr("vul-err", err.message); }
}
async function submitFetch() {
  try {
    S.job = await api(P("fetch"), { method: "POST", body: { proxy: $("#fproxy").value.trim(), delayMS: +$("#fdelay").value } });
    $("#dlg-fetch").close();
    pollSoon();
  } catch (err) { showErr("fet-err", err.message); }
}

function exportCounts() {
  const eps = S.ents.filter(e => e.kind === "endpoint" && shown(e));
  return { all: eps.length, role: eps.filter(e => roleOnly(e)).length, new: eps.filter(isNew).length, selected: S.ep.sel.size };
}
function openExport(preset) {
  const c = exportCounts(), w = $("#ewhich");
  const opts = [["all", T("All {n}", { n: plural(c.all, "endpoint") })]];
  if (S.low) opts.push(["role", T("Seen as {hi}, not as {lo} ({n})", { hi: S.high, lo: S.low, n: c.role })]);
  opts.push(["new", T("New since the last import ({n})", { n: c.new })]);
  if (c.selected) opts.push(["selected", T("Rows ticked in the table ({n})", { n: c.selected })]);
  w.replaceChildren(...opts.map(([v, t]) => h("option", { value: v, text: t })));
  w.value = preset && opts.some(o => o[0] === preset) ? preset : "all";
  $("#ebase").value = mostCommonOrigin();
  if (preset) $('input[name=fmt][value=openapi]').checked = true;
  updateExport();
}
function updateExport() {
  const fmt = $("input[name=fmt]:checked").value, which = $("#ewhich").value;
  $("#ewhich-f").hidden = fmt === "report";
  $("#ebase-f").hidden = fmt !== "openapi";
  const eps = S.ents.filter(e => e.kind === "endpoint" && shown(e) && (which === "all" || (which === "role" && roleOnly(e)) || (which === "new" && isNew(e)) || (which === "selected" && S.ep.sel.has(e.identity))));
  const prev = $("#exppreview");
  if (fmt === "report") prev.textContent = T("One HTML page: new, changed, role-only, endpoints, secrets, hosts.");
  else if (fmt === "openapi") {
    const guess = eps.filter(e => !arr(e.attrs.methods).length).length;
    const form = eps.filter(e => arr(e.attrs.content_types).some(t => /form/.test(t)) && arr(e.attrs.methods).some(m => WRITE.has(m))).length;
    prev.textContent = T("{n}, {g} with a guessed method", { n: plural(eps.length, "path"), g: guess }) + (form ? T("; {f} form bodies atz marks for manual review", { f: form }) : "");
  } else if (fmt === "wordlist") prev.textContent = `${plural(new Set(eps.map(e => splitEndpoint(e.identity).path)).size, "path")}`;
  else { // same choice as the server: a param is picked by its own roles and age, or with its ticked endpoint
    const pick = e => which === "all" || (which === "role" && roleOnly(e)) || (which === "new" && isNew(e)) ||
      (which === "selected" && (S.ep.sel.has(e.identity) || S.ep.sel.has(paramParts(e.identity).ep)));
    prev.textContent = plural(new Set(S.ents.filter(e => e.kind === "param" && shown(e) && pick(e)).map(e => paramParts(e.identity).name)).size, "name");
  }
}
async function submitExport() {
  const fmt = $("input[name=fmt]:checked").value;
  const body = { format: fmt, which: $("#ewhich").value, high: S.high, low: S.low, base: $("#ebase").value.trim(), identities: [...S.ep.sel] };
  try {
    const r = await api(P("export"), { method: "POST", body });
    if (!r.content) return showErr("exp-err", T("Nothing to export with this choice."));
    const blob = new Blob([r.content], { type: fmt === "report" ? "text/html" : fmt === "openapi" ? "application/json" : "text/plain" });
    const a = h("a", { href: URL.createObjectURL(blob), download: r.filename });
    document.body.append(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 4000);
    $("#dlg-export").close();
    toast(T("Saved {f}", { f: r.filename }) + (fmt === "report" ? "" : ` (${plural(r.count, "entry", "entries")})`));
  } catch (err) { showErr("exp-err", err.message); }
}

function drawChips() {
  const box = $("#hostchips"), inp = $("#hostin");
  box.replaceChildren(...S.scopeHosts.map(hst => h("span", { class: "chip" }, hst, h("button", { type: "button", "aria-label": T("Remove {h}", { h: hst }), onclick: () => { S.scopeHosts = S.scopeHosts.filter(x => x !== hst); drawChips(); previewScope(); } }, "×"))), inp);
}
let scopeTimer;
function previewScope() {
  clearTimeout(scopeTimer);
  const out = $("#scopepreview");
  if (!S.scopeHosts.length) { out.textContent = T("Add at least one host."); return; }
  out.textContent = T("Checking what changes…");
  scopeTimer = setTimeout(async () => {
    try {
      const r = await api(P("scope"), { method: "POST", body: { hosts: S.scopeHosts, apply: false } });
      out.textContent = T("Preview: {a} leave scope, {b} get a new identity", { a: plural(r.leave_scope, "entity", "entities"), b: r.new_identity });
    } catch (err) { out.textContent = err.message; }
  }, 250);
}
function addHost(v) {
  for (const x of v.split(/[\s,]+/).map(s => s.trim()).filter(Boolean)) if (!S.scopeHosts.includes(x)) S.scopeHosts.push(x);
  $("#hostin").value = "";
  drawChips(); previewScope();
  $("#hostin").focus();
}
async function submitScope() {
  if ($("#hostin").value.trim()) addHost($("#hostin").value);
  if (!S.scopeHosts.length) return showErr("sco-err", T("Add at least one host."));
  try {
    await api(P("scope"), { method: "POST", body: { hosts: S.scopeHosts, apply: true } });
    $("#dlg-scope").close();
    toast(T("Scope saved"));
    await loadProjects();
    await loadData(true);
  } catch (err) { showErr("sco-err", err.message); }
}
async function submitNew() {
  const name = $("#pname").value.trim(), scope = $("#pscope").value.split(/[\s,]+/).filter(Boolean);
  if (!name) return showErr("new-err", T("Name the project."));
  if (!NAME_RE.test(name)) return showErr("new-err", T("The name is letters, digits, dots, dashes or underscores, and starts with a letter or digit."));
  if (!scope.length) return showErr("new-err", T("Add at least one host."));
  try {
    await api("/api/projects", { method: "POST", body: { name, scope } });
    $("#dlg-new").close();
    toast(T("Project created"));
    await loadProjects();
    await switchProject(name);
  } catch (err) { showErr("new-err", err.message); }
}

async function submitDelete() {
  const name = S.deleting;
  if ($("#delconfirm").value !== name) return showErr("del-err", T("Type {p} exactly.", { p: name }));
  $("#dodelete").disabled = true;
  try {
    await api(`/api/p/${encodeURIComponent(name)}/delete`, { method: "POST", body: { confirm: name } });
    $("#dlg-delete").close();
    toast(T("Project {p} deleted", { p: name }));
    if (localStorage.getItem("jsmin.project") === name) localStorage.removeItem("jsmin.project");
    await loadProjects();
    if (S.project === name) {
      closeDrawer();
      S.project = null; S.data = null; S.ents = [];
      const next = S.projects[0];
      if (next) await switchProject(next.name, "projects"); else { show("projects"); updateStatus(); }
    } else render();
  } catch (err) { showErr("del-err", err.message); $("#dodelete").disabled = $("#delconfirm").value !== name; }
}

// The proxy switch of the record dialog: off sends no proxy; on shows the address, 127.0.0.1:8080 unless one was used before.
function setRecProxy(on) {
  $("#rproxyon").setAttribute("aria-checked", String(on));
  $("#rproxy").hidden = !on;
  if (on && !$("#rproxy").value.trim()) $("#rproxy").value = localStorage.getItem("jsmin.recproxyaddr") || "127.0.0.1:8080";
}

// ---------- jobs & status ----------
function jobSummary(j) {
  const r = j.result || {};
  if (j.kind === "vulns") return T("{v} looked up, {n} found", { v: plural(arr(r.lookups).length, "version"), n: plural(r.vulns_found || 0, "advisory", "advisories") });
  if (j.kind === "fetch") return T("{f} asked for, {n} new, {c} changed", { f: plural(r.entries || 0, "file"), n: r.new_entities || 0, c: r.changed_entities || 0 });
  return T("{n} new, {c} changed", { n: r.new_entities || 0, c: r.changed_entities || 0 }) + (r.new_assets !== undefined ? ", " + plural(r.new_assets, "new file") : "");
}
function setStatusText(t, stat) { $("#stext").textContent = t; $("#sstat").textContent = stat || ""; }
function updateStatus() {
  const j = S.job, st = $("#status"), stop = $("#sstop");
  const run = j && j.running;
  st.classList.toggle("run", !!run);
  stop.hidden = !(run && j.can_stop);
  stop.disabled = !!(j && j.stopping);
  stop.textContent = T(j && j.kind === "record" ? (j.stopping ? "Saving…" : "Stop recording") : (j && j.stopping ? "Stopping…" : "Stop"));
  if (run) {
    const where = j.project !== S.project ? T(" on {p}", { p: j.project }) : "";
    const hint = j.kind === "record" ? T(". Use the app in Chrome, then press Stop or close Chrome.") : "";
    setStatusText(TS(j.title) + where + hint, TS(j.progress));
  } else if (S.data) setStatusText(T("Nothing running. Read {p} at {t}.", { p: S.project, t: hhmm(Date.now() / 1000) }));
  else setStatusText(S.project ? "" : T("Pick or create a project."));
}
let pollTimer;
function pollSoon() {
  // A job this page started counts as seen running, so a job that ends before the next poll still reloads the data.
  if (S.job && !S.seenJobs.has(S.job.id)) S.seenJobs.set(S.job.id, { ...S.job, running: true });
  clearTimeout(pollTimer); pollTimer = setTimeout(poll, 300); updateStatus(); }
async function poll() {
  clearTimeout(pollTimer);
  try {
    const d = await api("/api/jobs");
    const mine = d.jobs.find(j => j.project === S.project) || d.jobs.find(j => j.running) || null;
    for (const j of d.jobs) {
      const was = S.seenJobs.get(j.id);
      if (was && was.running && !j.running) jobEnded(j);
      S.seenJobs.set(j.id, j);
    }
    S.job = mine;
    updateStatus();
    if (S.view === "activity" && mine && mine.running) render();
    pollTimer = setTimeout(poll, d.jobs.some(j => j.running) ? 1000 : 5000);
  } catch { pollTimer = setTimeout(poll, 5000); }
}
async function jobEnded(j) {
  const warns = arr((j.result || {}).warnings);
  if (j.error) toast(T("{j} ended with a problem: {e}", { j: TS(j.title), e: TS(j.error) }), true);
  else toast(T(j.stopping ? "{j} stopped: {s}" : "{j} finished: {s}", { j: TS(j.title), s: jobSummary(j) }));
  if (warns.length) setTimeout(() => toast(T("Warning: {w}", { w: warns[0] }), true), 3200);
  if (j.project === S.project) { await loadProjects(); await loadData(true); }
}
async function stopJob() {
  if (!S.job) return;
  try { S.job = await api("/api/jobs/stop", { method: "POST", body: { project: S.job.project } }); updateStatus(); pollSoon(); }
  catch (err) { toast(err.message, true); }
}

// ---------- toast & theme ----------
function toast(t, bad) {
  const el = $("#toast");
  el.textContent = t;
  el.classList.toggle("bad", !!bad);
  el.classList.add("on");
  clearTimeout(el._t);
  el._t = setTimeout(() => el.classList.remove("on"), bad ? 6000 : 3200);
}
function setTheme(t) {
  document.documentElement.dataset.theme = t;
  localStorage.setItem("jsmin.theme", t);
  $("#theme use").setAttribute("href", t === "dark" ? "#i-sun" : "#i-moon");
}

// ---------- wiring ----------
function wire() {
  $$(".nav .item").forEach(b => b.addEventListener("click", () => { if (!S.project && !GLOBAL_VIEWS.has(b.dataset.v)) { toast(T("Create or pick a project first"), true); return; } show(b.dataset.v); }));
  $("#project").addEventListener("change", ev => { const v = ev.target.value; if (v === "+") { ev.target.value = S.project || ""; openDialog("dlg-new"); } else switchProject(v, S.view); });
  $("#theme").addEventListener("click", () => setTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark"));
  $("#reload").addEventListener("click", async () => { await loadProjects(); await loadData(); toast(T("Read again")); });
  $("#lang").addEventListener("click", () => { localStorage.setItem("jsmin.lang", LANG === "vi" ? "en" : "vi"); location.reload(); });
  $("#sstop").addEventListener("click", stopJob);
  document.addEventListener("click", ev => {
    const c = ev.target.closest("[data-close]");
    if (c) { c.closest("dialog").close(); return; }
    const o = ev.target.closest("[data-open]");
    if (o) { ev.preventDefault(); openDialog(o.dataset.open, { role: o.dataset.role, preset: o.dataset.preset }); }
  });
  document.addEventListener("keydown", ev => {
    if (ev.key === "Escape" && S.drawer && !document.querySelector("dialog[open]")) closeDrawer();
    if (ev.key === "/" && !/INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName) && !document.querySelector("dialog[open]")) {
      const q = $("#q") || $(".view .search input");
      if (q) { ev.preventDefault(); q.focus(); }
    }
  });
  const forms = { "f-record": submitRecord, "f-import": submitImport, "f-fetch": submitFetch, "f-vulns": submitVulns, "f-export": submitExport, "f-scope": submitScope, "f-new": submitNew, "f-delete": submitDelete };
  for (const [id, fn] of Object.entries(forms)) {
    $("#" + id).addEventListener("submit", ev => {
      ev.preventDefault();
      fn();
    });
  }
  for (const id of ["rrole", "irole"]) $("#" + id).addEventListener("change", ev => { const n = $("#" + id + "-new"); n.hidden = ev.target.value !== "+"; if (!n.hidden) n.focus(); });
  $$("dialog").forEach(d => d.addEventListener("input", () => $$(".err", d).forEach(e => e.hidden = true))); // an old error goes once the person edits
  $("#rproxyon").addEventListener("click", () => { const on = $("#rproxyon").getAttribute("aria-checked") !== "true"; setRecProxy(on); if (on) $("#rproxy").focus(); });
  $("#delconfirm").addEventListener("input", ev => { $("#dodelete").disabled = ev.target.value !== S.deleting; });
  $$("input[name=fmt]").forEach(r => r.addEventListener("change", updateExport));
  $("#ewhich").addEventListener("change", updateExport);
  $("#vagain").addEventListener("change", openVulns);
  $("#hostin").addEventListener("keydown", ev => {
    if ((ev.key === "Enter" || ev.key === ",") && ev.target.value.trim()) { ev.preventDefault(); addHost(ev.target.value); }
    else if (ev.key === "Enter") ev.preventDefault();
    if (ev.key === "Backspace" && !ev.target.value && S.scopeHosts.length) { S.scopeHosts.pop(); drawChips(); previewScope(); $("#hostin").focus(); }
  });
  $("#hostchips").addEventListener("click", ev => { if (ev.target.id === "hostchips") $("#hostin").focus(); });
  const drop = $("#drop"), file = $("#ifile");
  const pick = f => { if (!f) return; S.importFile = f; $("#dropname").textContent = `${f.name}, ${num(Math.max(1, Math.round(f.size / 1024)))} KB`; $("#ipath").value = ""; if (/\.(apk|json)$/i.test(f.name)) $("#isector").value = "android"; };
  drop.addEventListener("dragover", ev => { ev.preventDefault(); drop.classList.add("over"); });
  drop.addEventListener("dragleave", () => drop.classList.remove("over"));
  drop.addEventListener("drop", ev => { ev.preventDefault(); drop.classList.remove("over"); pick(ev.dataTransfer.files[0]); });
  drop.addEventListener("keydown", ev => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); file.click(); } });
  file.addEventListener("change", () => pick(file.files[0]));
  $("#ipath").addEventListener("input", () => { if ($("#ipath").value) { S.importFile = null; $("#dropname").textContent = T('Burp "Save items" XML, a HAR file, an APK or a mask scan JSON'); } });
  document.addEventListener("visibilitychange", () => { if (!document.hidden && S.project && !document.querySelector("dialog[open]")) loadData(true); });
  window.addEventListener("hashchange", fromHash);
}
function fromHash() {
  const m = /^#\/([^/]*)\/([a-z]+)/.exec(location.hash);
  if (!m) return false;
  const p = decodeURIComponent(m[1]);
  if (p && p !== S.project && S.projects.some(x => x.name === p)) { switchProject(p, m[2]); return true; }
  if (m[2] !== S.view) show(m[2]);
  return true;
}

async function init() {
  if (localStorage.getItem("jsmin.drawer")) setDrawerWidth(+localStorage.getItem("jsmin.drawer"), false);
  setTheme(localStorage.getItem("jsmin.theme") || (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light"));
  translatePage();
  $("#lang").textContent = LANG === "vi" ? "EN" : "VI";
  wire();
  try { await loadProjects(); } catch (err) { setStatusText(T("Cannot reach jsmin: {e}", { e: err.message })); return; }
  const m = /^#\/([^/]*)\/([a-z]+)/.exec(location.hash);
  const fromUrl = m && decodeURIComponent(m[1]);
  const pick = [fromUrl, localStorage.getItem("jsmin.project")].find(p => p && S.projects.some(x => x.name === p)) || (S.projects[0] && S.projects[0].name);
  if (pick) await switchProject(pick, m ? m[2] : "overview");
  else { S.project = null; show("projects"); updateStatus(); }
  poll();
}
init();
