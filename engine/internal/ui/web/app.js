const $ = (q, at = document) => at.querySelector(q);
let token = sessionStorage.token, state = { phones: [] }, phoneId = localStorage.phone, finished = 0;

// ---- Talking to the program

async function call(name, body = {}) {
  const r = await fetch("/api/" + name, { method: "POST", headers: { "X-Token": token }, body: JSON.stringify(body) }).catch(() => { throw new Error("DroidDrop is not running any more. Open it again."); });
  const text = await r.text();
  let out; try { out = JSON.parse(text); } catch { out = { error: text }; }
  if (!r.ok) throw new Error(out.error || r.statusText);
  return out;
}
const tell = e => { $("#message p").textContent = e.message || e; $("#message").showModal(); };
const act = (name, body) => call(name, body).catch(tell);

async function listen() {
  const r = await fetch("/api/events", { headers: { "X-Token": token } });
  if (!r.ok) throw new Error(await r.text());
  const read = r.body.pipeThrough(new TextDecoderStream()).getReader();
  for (let rest = ""; ;) {
    const { value, done } = await read.read();
    if (done) throw new Error("DroidDrop was closed. Open it again.");
    const lines = (rest + value).split("\n"); rest = lines.pop();
    const last = lines.filter(Boolean).pop();
    if (last) { state = JSON.parse(last); found = state.phones; show(); }
  }
}

// ---- Words

const size = n => { const u = ["bytes", "KB", "MB", "GB", "TB"]; let i = 0; while (n >= 1000 && i < 4) { n /= 1000; i++; } return (i < 2 ? Math.round(n) : n.toFixed(1).replace(/\.0$/, "")) + " " + u[i]; };
const files = n => n === 1 ? "1 file" : n.toLocaleString() + " files";
const day = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", year: "numeric" });
const compare = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" }).compare;
const el = (tag, props = {}, ...kids) => { const e = Object.assign(document.createElement(tag), props); e.append(...kids.filter(k => k != null)); return e; };
const icon = (path, cls = "") => { const t = document.createElement("template"); t.innerHTML = `<svg viewBox="0 0 20 20" class="${cls}" aria-hidden="true"><path d="${path}"/></svg>`; return t.content.firstChild; };
const FOLDER = "M2 5.5A1.5 1.5 0 0 1 3.500 4H8l1.600 2H16.500A1.500 1.500 0 0 1 18 7.500v7A1.500 1.500 0 0 1 16.500 16h-13A1.500 1.500 0 0 1 2 14.500z", FILE = "M5 2.500h6.500L15 6v11.500H5zM11.500 2.500V6H15", CABLE = "M10 18v-6M7 5v4a3 3 0 0 0 6 0V5zM8.500 5V2.500M11.500 5V2.500", WIFI = "M3 8a10 10 0 0 1 14 0M5.500 11a6.500 6.500 0 0 1 9 0M8.200 13.800a2.800 2.800 0 0 1 3.600 0M10 16.500v0";

const phone = () => state.phones.find(p => p.id === phoneId);
const online = () => !!phone() && (phone().ready || state.busy);
const kindOf = () => state.machine === "Mac" ? "Mac" : "computer";

// ---- One side

class Pane {
  constructor(root, side) {
    Object.assign(this, { root, side, path: null, crumbs: [], files: [], shown: [], picked: new Set(), at: 0, from: 0, back: [], by: "name", down: false, turn: 0 });
    root.append($("#pane").content.cloneNode(true));
    this.list = $(".list", root);
    $("input", root).oninput = () => { this.at = 0; this.draw(); };
    $(".reload", root).onclick = () => this.reload();
    $(".back", root).onclick = () => { const p = this.back.pop(); if (p != null) this.load(p); };
    for (const b of root.querySelectorAll(".cols button")) b.onclick = () => { this.down = this.by === b.dataset.by && !this.down; this.by = b.dataset.by; this.draw(); };
    $(".move", root).onclick = () => move(this, this.chosen().map(f => f.name));
    this.list.onclick = e => { const r = e.target.closest(".row"); if (r) this.pick(+r.dataset.i, e); else if (this.picked.size) { this.picked.clear(); this.mark(); } };
    this.list.ondblclick = e => { const r = e.target.closest(".row"); if (r) this.enter(this.shown[+r.dataset.i]); };
    this.list.onkeydown = e => this.key(e);
    this.list.ondragstart = e => this.drag(e);
    root.ondragover = e => this.over(e);
    root.ondragleave = e => { if (!root.contains(e.relatedTarget)) { this.unhint(); settle(); } };
    root.ondrop = e => { this.drop(e); dragging = null; settle(); };
  }
  join(name) { return this.side === "there" ? (this.path ? this.path + "/" + name : name) : this.path.endsWith(state.sep) ? this.path + name : this.path + state.sep + name; }
  open(path) { if (path !== this.path) { if (this.path != null) this.back.push(this.path); return this.load(path); } }
  reload() { if (this.path != null) return this.load(this.path); }
  async load(path) {
    const mine = ++this.turn, moved = path !== this.path;
    if (moved) { this.files = []; this.picked.clear(); this.at = 0; $("input", this.root).value = ""; }
    this.path = path; this.problem = null; this.loading = true; if (moved) this.draw();
    try {
      const r = this.side === "here" ? await call("list", { path }) : await call("phone", { id: phoneId, path });
      if (mine !== this.turn) return;
      this.files = r.files || []; this.crumbs = r.crumbs; this.free = r.free; this.total = r.total;
      if (this.side === "here") { this.path = r.path; localStorage.folder = r.path; }
      const names = new Set(this.files.map(f => f.name)); for (const n of this.picked) if (!names.has(n)) this.picked.delete(n);
    } catch (e) { if (mine !== this.turn) return; this.files = []; this.problem = e.message; }
    this.loading = false; this.draw();
  }
  chosen() { return this.shown.filter(f => this.picked.has(f.name)); }
  draw() {
    if (dragging || !here.quiet() || !there.quiet()) { this.stale = true; return; } // rows must not change under a drag
    this.stale = false;
    const find = $("input", this.root).value.trim().toLowerCase(), by = this.by;
    this.shown = this.files.filter(f => f.name.toLowerCase().includes(find)).sort((a, b) => (b.dir - a.dir) || (this.down ? -1 : 1) * (by === "name" ? compare(a.name, b.name) : a[by] - b[by]) || compare(a.name, b.name));
    for (const b of this.root.querySelectorAll(".cols button")) b.dataset.by === by ? b.setAttribute("aria-sort", this.down ? "descending" : "ascending") : b.removeAttribute("aria-sort");
    $("ol", this.root).replaceChildren(...this.crumbs.map(c => el("li", {}, el("button", { type: "button", textContent: c.name, onclick: () => this.open(c.path) }))));
    $("ol", this.root).scrollLeft = 1e6;
    $(".back", this.root).disabled = !this.back.length;
    this.list.replaceChildren(...this.shown.map((f, i) => {
      const r = el("div", { className: "row", draggable: true, id: this.side + i, title: f.name }, el("span", { className: "name" }, icon(f.dir ? FOLDER : FILE, f.dir ? "dir" : ""), el("i", { textContent: f.name })), el("span", { textContent: f.dir ? "–" : size(f.size) }), el("span", { textContent: day.format(f.mtime * 1000) }));
      r.dataset.i = i; r.setAttribute("role", "option"); return r;
    }));
    this.mark();
  }
  mark() {
    this.at = Math.max(0, Math.min(this.at, this.shown.length - 1));
    for (const r of this.list.children) { const i = +r.dataset.i; r.setAttribute("aria-selected", this.picked.has(this.shown[i].name)); r.classList.toggle("at", i === this.at); }
    this.shown.length ? this.list.setAttribute("aria-activedescendant", this.side + this.at) : this.list.removeAttribute("aria-activedescendant");
    const c = this.chosen(), there = this.side === "there", b = $(".move", this.root);
    $("footer span", this.root).textContent = c.length ? `${c.length} selected` + (c.some(f => f.dir) ? "" : ", " + size(c.reduce((n, f) => n + f.size, 0))) : this.shown.length === 1 ? "1 item" : `${this.shown.length.toLocaleString()} items`;
    const room = $(".room", this.root); room.hidden = !this.free || there && !online();
    if (!room.hidden) { $("small", room).textContent = size(this.free) + " free" + (this.total ? " of " + size(this.total) : ""); $("progress", room).hidden = !this.total; if (this.total) $("progress", room).value = 1 - this.free / this.total; room.classList.toggle("low", this.free < 2e9); }
    b.textContent = there ? `← Save to ${kindOf()}` : "Send to phone →"; b.disabled = !c.length || !online();
    this.cover();
  }
  cover() {
    const e = $(".empty", this.root), p = phone(), off = this.side === "there" && !online();
    this.list.hidden = off; $(".cols", this.root).hidden = off; $("nav", this.root).hidden = off;
    const kids = off ? advice(p) : this.problem ? [el("span", { textContent: this.problem }), el("button", { type: "button", textContent: "Try again", onclick: () => this.reload() })]
      : !this.shown.length && !this.loading ? [el("span", { textContent: $("input", this.root).value ? "Nothing found" : "This folder is empty" })] : [];
    e.replaceChildren(...kids); e.hidden = !kids.length;
  }
  pick(i, e) {
    const n = this.shown[i].name;
    if (e.shiftKey) { if (!e.ctrlKey) this.picked.clear(); for (let k = Math.min(i, this.from); k <= Math.max(i, this.from); k++) if (this.shown[k]) this.picked.add(this.shown[k].name); }
    else if (e.ctrlKey || e.metaKey) { this.picked.has(n) ? this.picked.delete(n) : this.picked.add(n); this.from = i; }
    else { this.picked = new Set([n]); this.from = i; }
    this.at = i; this.mark();
    if (this.picked.size && other(this).picked.size) { other(this).picked.clear(); other(this).mark(); } // one obvious next step
  }
  key(e) {
    const step = { ArrowDown: 1, ArrowUp: -1, PageDown: 12, PageUp: -12, Home: -1e9, End: 1e9 }[e.key];
    if (step && this.shown.length) { e.preventDefault(); const i = Math.max(0, Math.min(this.shown.length - 1, this.at + step)); if (e.ctrlKey) { this.at = i; this.mark(); } else this.pick(i, { shiftKey: e.shiftKey }); this.list.children[i].scrollIntoView({ block: "nearest" }); }
    else if (e.key === "Enter" && this.shown[this.at]) this.enter(this.shown[this.at]);
    else if (e.key === " " && this.shown[this.at]) { e.preventDefault(); this.pick(this.at, { ctrlKey: true }); }
    else if (e.key === "Backspace") $(".back", this.root).click();
    else if (e.key === "a" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); this.picked = new Set(this.shown.map(f => f.name)); this.mark(); }
  }
  enter(f) {
    if (f.dir) return this.open(this.join(f.name));
    this.side === "here" ? act("open", { path: this.join(f.name) }) : act("get", { id: phoneId, paths: [this.join(f.name)], open: true });
  }
  drag(e) {
    const r = e.target.closest(".row"), f = this.shown[+r.dataset.i];
    if (!this.picked.has(f.name)) this.pick(+r.dataset.i, {});
    dragging = { pane: this, names: this.chosen().map(f => f.name) };
    e.dataTransfer.setData("application/x-droiddrop", this.side); e.dataTransfer.effectAllowed = "copy";
    if (dragging.names.length > 1) { const b = el("b", { textContent: files(dragging.names.length), style: "" }); b.className = "ghost"; e.dataTransfer.setDragImage(r, 20, 16); }
  }
  // A drop is welcome from the other side, and on the phone's side from any program.
  welcome(e) { const t = e.dataTransfer.types; return (this.side === "here" || online()) && (t.includes("application/x-droiddrop") ? dragging && dragging.pane !== this : t.includes("Files") && this.side === "there"); }
  folder(e) { const r = e.target.closest?.(".row"), f = r && this.shown[+r.dataset.i]; return f?.dir ? { r, name: f.name } : null; }
  over(e) {
    e.preventDefault();
    if (!this.welcome(e)) { e.dataTransfer.dropEffect = "none"; return; }
    e.dataTransfer.dropEffect = "copy";
    const f = this.folder(e), h = $(".hint", this.root);
    this.list.querySelector(".into")?.classList.remove("into"); f?.r.classList.add("into");
    h.hidden = false; h.classList.toggle("row-only", !!f);
    const to = this.side === "there" ? "Send to " + (f ? this.join(f.name) : target()) : "Save in " + (f ? f.name : this.crumbs.at(-1)?.name);
    if (h.textContent !== to) h.replaceChildren(el("b", { textContent: to }));
  }
  quiet() { return $(".hint", this.root).hidden; }
  unhint() { $(".hint", this.root).hidden = true; this.list.querySelector(".into")?.classList.remove("into"); }
  drop(e) {
    e.preventDefault(); const ok = this.welcome(e), f = this.folder(e); this.unhint(); if (!ok) return;
    if (dragging && e.dataTransfer.types.includes("application/x-droiddrop")) return move(dragging.pane, dragging.names, f?.name);
    bring([...e.dataTransfer.items].map(i => i.webkitGetAsEntry?.()).filter(Boolean), f ? this.join(f.name) : target()).catch(tell);
  }
}
let dragging = null;
addEventListener("dragend", () => { dragging = null; here.unhint(); there.unhint(); settle(); });
/** Shows what changed while something was being dragged. */
const settle = () => { for (const p of [here, there]) if (p.stale) p.draw(); };
addEventListener("dragover", e => e.preventDefault()); addEventListener("drop", e => e.preventDefault()); // never leave this page

/** Where files go on the phone: the open folder. The top itself is not a place for files. */
const target = () => there.path || "Download/DroidDrop";
const other = p => p === here ? there : here;

function move(from, names, into) {
  if (!names.length) return;
  const paths = names.map(n => from.join(n)), to = other(from);
  if (from === here) act("send", { id: phoneId, paths, to: into ? to.join(into) : target(), verify: $("#verify").checked });
  else act("get", { id: phoneId, paths, to: into ? to.join(into) : to.path });
}

/** Takes in files dropped from another program, then sends them. */
async function bring(entries, to) {
  const id = [...crypto.getRandomValues(new Uint8Array(12))].map(b => b.toString(16).padStart(2, "0")).join("");
  const put = async (path, file) => {
    const q = new URLSearchParams({ id, path, ...(file ? { mtime: file.lastModified } : { dir: 1 }) });
    const r = await fetch("/api/upload?" + q, { method: "PUT", headers: { "X-Token": token }, body: file || "" });
    if (!r.ok) throw new Error(await r.text());
  };
  const walk = async (e, path) => {
    if (e.isFile) return put(path, await new Promise((ok, no) => e.file(ok, no)));
    await put(path);
    const reader = e.createReader();
    for (let some; (some = await new Promise((ok, no) => reader.readEntries(ok, no))).length;) for (const k of some) await walk(k, path + "/" + k.name);
  };
  busyNote = "Reading what you dropped"; show();
  try { for (const e of entries) await walk(e, e.name); await call("send", { id: phoneId, upload: id, to, verify: $("#verify").checked }); }
  finally { busyNote = ""; show(); }
}
let busyNote = "";

// ---- Showing the state

function advice(p) {
  if (!p) return [el("b", { textContent: state.phones.length ? "Choose a phone" : state.loaded ? "No phone yet" : "Looking for phones" }),
    ...(state.phones.length || !state.loaded ? [] : [el("span", { textContent: "Plug in a phone with USB debugging on, or pair one over Wi-Fi." }), el("button", { type: "button", textContent: "Pair over Wi-Fi", onclick: () => pairing() })])];
  if (!p.paired) return [el("b", { textContent: "Pair with " + p.name }), el("span", { textContent: "You only do this once." }), el("button", { type: "button", className: "main", textContent: "Pair", onclick: () => pairing(p) })];
  if (p.state === "disconnected") return [el("b", { textContent: p.name + " is disconnected" }), el("span", { textContent: "DroidDrop leaves it alone until you connect it again." }), el("button", { type: "button", className: "main", textContent: "Connect", onclick: () => act("connect", { id: p.id, on: true }) })];
  const why = p.link === "usb" ? p.note + "." : { paused: "Your phone paused DroidDrop to save battery. Open it on the phone, and follow the steps there to stop this.", off: "Open DroidDrop on the phone and turn on receiving.", unpaired: "This computer was removed on the phone. Forget the phone here, then pair again." }[p.state] || "Put the phone on the same Wi-Fi as this computer, and turn on receiving in DroidDrop.";
  return [el("b", { textContent: p.name + " is not connected" }), el("span", { textContent: why }), p.link === "wifi" ? el("button", { type: "button", textContent: "Forget this phone", onclick: () => forget(p) }) : null].filter(Boolean);
}

/** Every phone that was found, with the hidden ones; the one somebody clicked; and those they hid. */
let found = [], chosen = null, hidden = new Set(JSON.parse(localStorage.hidden || "[]"));
const emulator = p => p.id.startsWith("emulator-"), canHide = p => p.link === "usb" || !p.paired; // others are forgotten instead
const hide = ids => { hidden = new Set(ids); localStorage.hidden = JSON.stringify(ids); show(); };
/** Wireless debugging of a phone that is here already, through its own app; and those somebody wants to see all the same. */
const kept = k => new Set(JSON.parse(localStorage[k] || "[]")), keep = (k, s) => localStorage[k] = JSON.stringify([...s]);
const doubles = kept("doubles"), shown = kept("shown"), wireless = p => p.link === "usb" && /:|\._adb/.test(p.id), apps = () => found.filter(p => p.link === "wifi" && p.paired);
/** adb gives an address or only a name; with a name, it is the same phone if there is just one of each. */
function findDoubles() {
  const on = apps().filter(p => p.ready), w = found.filter(wireless), ip = s => s.split(":")[0];
  for (const p of w) if (p.id.includes(":") ? on.some(a => ip(a.host) === ip(p.id)) : on.length === 1 && w.length === 1) if (!doubles.has(p.id)) { doubles.add(p.id); keep("doubles", doubles); }
}
const isHidden = p => canHide(p) && hidden.has(p.id) || doubles.has(p.id) && !shown.has(p.id) && apps().length > 0;
const showHidden = () => { for (const id of doubles) shown.add(id); keep("shown", shown); hide([]); };
const choose = id => { chosen = phoneId = localStorage.phone = id; };
/** Which phone to use. One that somebody chose stays, ready or not, so files never go to another by surprise. */
function pick(list) {
  const now = list.find(p => p.id === phoneId), real = list.filter(p => !emulator(p));
  return (list.find(p => p.id === chosen) || (now?.ready ? now : real.find(p => p.ready) || now || real[0] || list[0]))?.id;
}
/** Asks first, since the phone has to be paired again afterwards. */
function forget(p) {
  const d = $("#forget"); $("h1", d).textContent = `Forget ${p.name}?`; d.showModal(); $(".cancel", d).focus();
  $(".cancel", d).onclick = () => d.close();
  $("form", d).onsubmit = () => { if (chosen === p.id) chosen = null; act("forget", { id: p.id }); };
}
/** What a right-click on a phone offers. */
function menu(e, p) {
  e.preventDefault(); if (state.busy) return;
  const m = $("#menu"), r = e.currentTarget.getBoundingClientRect(), keys = !e.clientX && !e.clientY;
  const b = el("button", { type: "button", textContent: canHide(p) ? emulator(p) ? "Hide this emulator" : "Hide this phone" : "Forget this phone…", onclick: () => {
    m.hidePopover(); if (!canHide(p)) return forget(p);
    if (chosen === p.id) chosen = null; shown.delete(p.id); keep("shown", shown); hide([...hidden, p.id]);
  } });
  const off = p.state === "disconnected", c = !p.paired ? null : el("button", { type: "button", textContent: off ? "Connect" : "Disconnect", disabled: !off && !p.ready, onclick: () => { m.hidePopover(); if (p.id === phoneId) choose(p.id); act("connect", { id: p.id, on: off }); } });
  m.replaceChildren(...[c, b].filter(Boolean)); m.style.left = (keys ? r.x + 12 : e.clientX) + "px"; m.style.top = (keys ? r.bottom : e.clientY) + "px"; m.showPopover(); $("button:enabled", m).focus();
}

let lastPhones = "", lastKey = "", paired = "";
function show() {
  findDoubles(); const away = found.filter(isHidden).length; state.phones = found.filter(p => !isHidden(p));
  const fresh = paired && state.phones.find(p => p.id === paired);
  if (fresh) { paired = ""; choose(fresh.id); }
  if (!state.busy || !phone()) phoneId = pick(state.phones);
  const key = JSON.stringify([state.phones, phoneId, state.loaded, away]);
  if (key !== lastPhones) {
    lastPhones = key;
    $("#phones").replaceChildren(...(state.phones.length ? state.phones.map(p => {
      const li = el("li", { className: p.ready ? "" : "away", oncontextmenu: e => menu(e, p) }, el("button", { type: "button", className: "pick", onclick: () => { if (state.busy) return; choose(p.id); show(); } }, icon(p.link === "usb" && !wireless(p) ? CABLE : WIFI), el("span", {}, el("b", { textContent: p.name }), el("small", { textContent: p.note }))),
        p.paired ? null : el("button", { type: "button", className: "small", textContent: "Pair", onclick: () => pairing(p) }));
      if (p.id === phoneId) li.setAttribute("aria-current", "true"); return li;
    }) : [el("li", { className: "none", textContent: state.loaded ? "No phones yet" : "Looking for phones" })]), ...(away ? [el("li", { className: "none" }, el("button", { type: "button", className: "small", textContent: `Show ${away} hidden`, onclick: showHidden }))] : []));
    $(".title", there.root).textContent = phone()?.name || "Phone";
  }
  $("#usb").hidden = !state.usb; $("#usb p").textContent = state.getAdb ? "To use USB, DroidDrop needs adb, a small tool from Google. Setting up downloads it from google.com under Google's terms." : state.usb;
  $("#get-adb").hidden = !state.getAdb; $("#get-adb").disabled = state.getting; $("#get-adb").textContent = state.getting ? "Downloading" : "Set up USB";
  const p = phone(); $("#browse-row").hidden = !(p?.link === "wifi" && p.paired);
  $("#browse").checked = !!p?.browse; $("#browse-row span").textContent = `Let ${p?.name || "this phone"} browse this ${kindOf()}`;
  $("#keep").checked = state.keep; $("#version").textContent = "Version " + state.version;
  bars();
  const now = JSON.stringify([phoneId, online()]);
  if (now !== lastKey) { const changed = JSON.parse(lastKey || "[]")[0] !== phoneId; lastKey = now; if (changed) { there.back = []; there.path = null; there.files = []; there.crumbs = []; there.free = 0; there.picked.clear(); } if (online()) there.load(there.path ?? ""); else there.draw(); }
  if (state.finished !== finished) { finished = state.finished; here.reload(); if (online()) there.reload(); }
  here.mark(); there.mark();
  document.body.dataset.finished = state.finished; // for tests
}

function bars() {
  const q = state.progress, box = $("#progress"), job = state.job;
  const reveal = ps => ps?.length ? el("button", { type: "button", textContent: "Show in folder", onclick: () => act("open", { path: ps[0], reveal: true }) }) : null;
  const moved = p => (p.bytesDone || 0) + (p.bytesSkipped || 0);
  const meter = p => { const verify = p.phase === "verify", total = verify ? p.bytesToCheck : p.scanning ? 0 : p.bytesFound; const m = el("progress", { max: total || 1 }); if (total) m.value = verify ? p.bytesChecked : moved(p); return m; };
  // The files on the move right now, and how far each one is.
  const now = (p, verb) => { const fs = p.active || []; if (!fs.length || p.note) return []; const n = Math.max(p.streams || 0, fs.length);
    return [el("small", { className: "now", textContent: `${verb} ${files(fs.length)}` + (n > fs.length ? ` over ${n} connections` : n > 1 ? " at once" : "") + ({ both: ", using Wi-Fi and USB", usb: ", using USB" }[p.over] || "") }),
      el("ul", { className: "now" }, ...fs.map(f => el("li", { title: f.path }, el("span", { textContent: f.path.split("/").pop() }), el("small", { textContent: `${size(f.done)} of ${size(f.size)}` }), el("progress", { max: f.size || 1, value: f.size ? f.done : 1 }))))]; };
  if (busyNote) { box.hidden = false; box.replaceChildren(el("div", {}, el("p", { textContent: busyNote }), el("progress"))); }
  else if (!q || !job || job.open && q.type === "done" && q.ok) box.hidden = true;
  else if (state.busy) {
    const verb = q.phase === "verify" ? "Checking" : job.kind === "send" ? "Sending" : "Getting";
    const text = q.note || (!q.filesFound ? "Looking through the files" : q.phase === "verify" ? `Checking ${size(q.bytesChecked || 0)} of ${size(q.bytesToCheck || 0)}, ${size(q.bytesPerSec || 0)}/s` : `${verb} ${size(moved(q))}${q.scanning ? "" : ` of ${size(q.bytesFound || 0)}`}, ${size(q.bytesPerSec || 0)}/s`) + (state.waiting ? `, ${state.waiting} more waiting` : "");
    box.hidden = false; box.replaceChildren(el("div", {}, el("p", { textContent: text }), meter(q), ...now(q, verb)), el("button", { type: "button", textContent: "Stop", onclick: () => act("stop") }));
  } else {
    const send = job.kind === "send", n = q.filesDone || 0;
    const text = q.message ? q.message[0].toUpperCase() + q.message.slice(1) : !q.ok ? `${files(q.filesFailed || 0)} not ${send ? "sent" : "saved"}. Try again to get the rest.` : !n && !q.filesRepaired ? "Everything was already there" + (q.filesChecked ? ", and every file matches" : "") : `${files(n)} ${send ? "sent" : "saved"}, ${size(q.bytesDone || 0)}` + (q.filesRepaired ? `. ${files(q.filesRepaired)} differed and ${q.filesRepaired === 1 ? "was" : "were"} repaired.` : q.filesChecked ? ". Every file matches." : "");
    box.hidden = false;
    box.replaceChildren(el("div", {}, el("p", { textContent: text }), state.failures.length ? el("ul", {}, ...state.failures.slice(0, 100).map(f => el("li", { textContent: `${f.path.split(/[\\/]/).pop()}: ${f.reason}` }))) : null),
      ...[!q.ok && !job.once ? el("button", { type: "button", textContent: "Try again", onclick: () => act(job.kind, { id: job.phone.id, paths: job.paths, to: job.to, verify: job.verify }) }) : null, send ? null : reveal(q.paths), el("button", { type: "button", textContent: "Close", onclick: () => act("dismiss") })].filter(Boolean));
  }
  const i = state.incoming, bar = $("#incoming"); bar.hidden = !i; if (!i) return;
  const into = i.job === "incoming", done = i.type === "done";
  const text = !done ? into ? `Receiving ${files(i.filesFound)} from ${i.from}` : `${i.from} is getting ${files(i.filesFound)}` : i.message || (!i.ok ? `${files(i.filesFailed)} did not make it` : `${files(i.filesDone + i.filesSkipped)} ${into ? `from ${i.from}, in Downloads${state.sep}DroidDrop` : `sent to ${i.from}`}`);
  bar.replaceChildren(el("div", {}, el("p", { textContent: text }), ...(done ? [] : [meter(i), ...now(i, into ? "Getting" : "Sending")])), ...(done ? [into ? reveal(i.paths) : null, el("button", { type: "button", textContent: "Close", onclick: () => act("dismiss", { incoming: true }) })].filter(Boolean) : []));
}

// ---- Pairing and settings

function pairing(p) {
  const d = $("#pairing"), f = $("form", d); f.reset(); $(".error", d).textContent = ""; f.host.value = p?.host || ""; d.showModal(); (p ? f.code : f.host).focus();
  $(".cancel", d).onclick = () => d.close();
  f.onsubmit = async e => {
    e.preventDefault(); const b = $(".main", d); b.disabled = true; $(".error", d).textContent = "";
    const host = f.host.value.trim(), known = state.phones.find(p => p.host === host);
    try { paired = (await call("pair", { host, code: f.code.value.trim(), name: known?.name || "" })).id; d.close(); show(); }
    catch (x) { $(".error", d).textContent = x.message; } finally { b.disabled = false; }
  };
}
$("#pair").onclick = () => pairing();
$("#get-adb").onclick = () => act("adb");
$("#browse").onchange = e => act("browse", { id: phoneId, on: e.target.checked });
$("#keep").onchange = e => act("keep", { on: e.target.checked });
$("#verify").checked = localStorage.verify === "1"; $("#verify").onchange = e => localStorage.verify = e.target.checked ? "1" : "0";
$("#support").onclick = () => act("support");
$("#quit").onclick = () => act("quit");

const here = new Pane($("#here"), "here"), there = new Pane($("#there"), "there");
async function begin() {
  const key = location.hash.slice(1);
  if (key) { history.replaceState(null, "", "/"); const r = await fetch("/api/enter", { method: "POST", body: JSON.stringify({ key }) }); if (!r.ok) throw new Error(await r.text()); token = sessionStorage.token = (await r.json()).token; }
  const events = listen();
  const { home, places, drives } = await call("places");
  const pick = el("select", { ariaLabel: "Go to a folder" }, el("option", { textContent: "This computer", value: "" }), el("optgroup", { label: "Folders" }, ...places.map(p => el("option", { textContent: p.name, value: p.path }))), drives.length ? el("optgroup", { label: "Drives" }, ...drives.map(p => el("option", { textContent: p.name, value: p.path }))) : null);
  pick.onchange = () => { if (pick.value) here.open(pick.value); pick.value = ""; };
  $(".title", here.root).replaceChildren(pick);
  const first = localStorage.folder || places.find(p => p.name === "Downloads")?.path || home;
  await here.load(first); if (here.problem) await here.load(home);
  addEventListener("focus", () => here.reload());
  await events;
}
begin().catch(e => { document.body.classList.add("over"); tell(e); });
