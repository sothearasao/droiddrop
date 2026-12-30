// Tests the Windows and Linux window in a real browser, with stand-ins for the
// phone. Runs on Windows, Linux and macOS: node scripts/window-test.mjs
// Needs Go, a Chromium browser and sh. With JAVA_CP set, tests Wi-Fi too.
import { spawn, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, existsSync, readdirSync, statSync, utimesSync, rmSync } from "node:fs";
import { tmpdir, homedir, platform } from "node:os";
import { join, resolve } from "node:path";
import { randomBytes } from "node:crypto";
import http from "node:http";

const win = platform() === "win32", mac = platform() === "darwin", exe = win ? ".exe" : "";
const root = resolve(import.meta.dirname, ".."), T = mkdtempSync(join(tmpdir(), "dd-window-")), kids = []; let look = async () => {};
const wait = ms => new Promise(r => setTimeout(r, ms));
const pass = s => console.log("ok:", s);
const check = (ok, what) => { if (!ok) throw new Error(what); };
const until = async (f, what, s = 20) => { for (let i = 0; i < s * 10; i++) { const v = await f(); if (v) return v; await wait(100); } throw new Error("waited for: " + what); };
const run = (cmd, args, o = {}) => { const k = spawn(cmd, args, { stdio: ["pipe", "pipe", "inherit"], ...o }); kids.push(k); k.text = ""; k.stdout.on("data", d => k.text += d); return k; };
const same = (a, b) => existsSync(b) && readFileSync(a).equals(readFileSync(b));

async function main() {
  const bin = n => join(T, n + exe);
  for (const n of ["droiddrop", "fakephone"]) { const r = spawnSync("go", ["build", "-ldflags", "-X main.version=test", "-o", bin(n), "./cmd/" + n], { cwd: join(root, "engine"), stdio: "inherit" }); check(r.status === 0, "build"); }

  const pc = join(T, "pc"), sd = join(T, "sd"), out = join(T, "elsewhere");
  for (const d of [join(pc, "Trip", "Day 1"), join(pc, "Saved"), join(sd, "DCIM", "Camera"), join(sd, "Pictures", "Family"), join(sd, "Download"), join(out, "Dropped", "in")]) mkdirSync(d, { recursive: true });
  const file = (p, n) => { writeFileSync(p, randomBytes(n)); utimesSync(p, 1.7e9, 1.7e9); return p; };
  file(join(pc, "a & b's ភាសា.txt"), 900); file(join(pc, "Trip", "Day 1", "one.jpg"), 3e6); file(join(pc, "Trip", "two.jpg"), 40);
  file(join(sd, "DCIM", "Camera", "PXL_2.jpg"), 5e6); file(join(sd, "DCIM", "Camera", "PXL_10.jpg"), 700); file(join(out, "Dropped", "in", "x.bin"), 2e6); file(join(out, "loose.txt"), 10);

  // The shell on Windows writes C:\x as /c/x.
  const sh = win ? join(process.env.ProgramFiles, "Git", "bin", "sh.exe") : "sh", sdSh = win ? sd.replace(/^(\w):/, (_, d) => "/" + d.toLowerCase()).replaceAll("\\", "/") : sd;
  const phone = run(bin("fakephone"), ["-listen", "127.0.0.1:5137", "-sdcard", sdSh, "-sh", sh, ...(mac ? ["-path", join(root, "scripts/testdata/bin/phone")] : [])], { env: { ...process.env, FAKE_ALSO: "emulator-5554 offline model:sdk_test\nadb-X-y._adb-tls-connect._tcp device model:Twice\n" } });
  await until(() => phone.text.includes("ready"), "fake phone");
  const env = { ...process.env, DROIDDROP_ADB_DIRECT: "1", ANDROID_ADB_SERVER_PORT: "5137", DROIDDROP_ADB: bin("fakephone"), DROIDDROP_HOME: join(T, "settings"), ...(win ? {} : { HOME: join(T, "home") }) };
  if (!win) mkdirSync(join(T, "home", "Downloads"), { recursive: true });
  const app = run(bin("droiddrop"), ["ui", "--no-window"], { env });
  const url = (await until(() => /http\S+/.exec(app.text), "address"))[0], base = url.split("#")[0];

  // ---- Strangers
  const ask = (path, headers = {}, body = "{}", method = "POST") => new Promise((ok, no) => { const u = new URL(base); const q = http.request({ host: u.hostname, port: u.port, path, method, headers }, r => { r.resume(); r.on("end", () => ok(r.statusCode)); }); q.on("error", no); q.end(body); });
  check(await ask("/api/places") === 403, "answered without a token");
  check(await ask("/", { Host: "evil.example" }, "", "GET") === 403, "answered under another name");
  check(await ask("/api/enter", { Origin: "http://evil.example" }, JSON.stringify({ key: url.split("#")[1] })) === 403, "answered another page");
  pass("strangers are refused");

  // ---- A browser
  const found = [process.env.BROWSER, ...(win ? ["ProgramFiles(x86)", "ProgramFiles"].flatMap(v => ["Microsoft\\Edge\\Application\\msedge.exe", "Google\\Chrome\\Application\\chrome.exe"].map(b => join(process.env[v] || "", b))) : mac ? ["/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"] : ["/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/microsoft-edge"])].find(b => b && existsSync(b));
  check(found, "no browser");
  const browser = run(found, ["--headless=new", "--remote-debugging-port=9388", "--user-data-dir=" + join(T, "browser"), "--window-size=1120,740", ...(process.env.CI || process.env.NO_SANDBOX ? ["--no-sandbox"] : []), "about:blank"], { stdio: ["ignore", "pipe", "ignore"] });
  const tab = await until(() => fetch("http://127.0.0.1:9388/json").then(r => r.json()).then(j => j.find(t => t.type === "page")).catch(() => 0), "browser", 40);
  const ws = new WebSocket(tab.webSocketDebuggerUrl); await new Promise(r => ws.onopen = r);
  let n = 0, dragged = null; const replies = {}, errors = [];
  ws.onmessage = m => { m = JSON.parse(m.data); if (m.id) replies[m.id](m); else if (m.method === "Input.dragIntercepted") dragged = m.params.data; else if (m.method === "Runtime.exceptionThrown") errors.push(m.params.exceptionDetails.exception?.description); else if (m.method === "Log.entryAdded" && m.params.entry.level === "error") errors.push(m.params.entry.text); };
  ws.onclose = () => { for (const r of Object.values(replies)) r({ error: { message: "the browser is gone" } }); };
  const S = (method, params = {}) => new Promise((ok, no) => { if (ws.readyState !== 1) return no(new Error("the browser is gone")); replies[++n] = m => m.error ? no(new Error(method + ": " + m.error.message)) : ok(m.result); ws.send(JSON.stringify({ id: n, method, params })); });
  const ev = async e => { const r = await S("Runtime.evaluate", { expression: e, awaitPromise: true, returnByValue: true }); if (r.exceptionDetails) throw new Error(e + ": " + r.exceptionDetails.exception?.description); return r.result.value; };
  for (const d of ["Page", "Runtime", "Log"]) await S(d + ".enable");
  await S("Emulation.setDeviceMetricsOverride", { width: 1120, height: 740, deviceScaleFactor: 2, mobile: false });
  const shot = async name => { if (process.env.SHOTS) writeFileSync(join(process.env.SHOTS, name + ".png"), Buffer.from((await S("Page.captureScreenshot")).data, "base64")); };
  look = async () => { await shot("failed"); console.error(await ev(`document.body.innerText`), errors); };
  const names = side => ev(`[...document.querySelectorAll("#${side} .name i")].map(e => e.textContent)`);
  const at = (side, text) => until(() => ev(`(() => { const r = [...document.querySelectorAll("#${side} .row")].find(r => r.title === ${JSON.stringify(text)}); if (!r) return; r.scrollIntoView({ block: "nearest" }); const b = r.getBoundingClientRect(); return { x: b.x + 60, y: b.y + b.height / 2 }; })()`), `${text} on ${side}`);
  const mouse = (type, p, more = {}) => S("Input.dispatchMouseEvent", { type, x: p.x, y: p.y, button: "left", clickCount: 1, ...more });
  const click = async (p, more) => { await mouse("mousePressed", p, more); await mouse("mouseReleased", p, more); };
  const twice = async p => { await click(p); await click(p, { clickCount: 2 }); };
  const press = q => ev(`document.querySelector(${JSON.stringify(q)}).click()`);
  let ended = 0; // transfers that ended before
  const idle = async () => { ended = await until(async () => { const n = +await ev("document.body.dataset.finished"); return n > ended && n; }, "the end of a transfer", 60); await until(async () => !await ev(`[...document.querySelectorAll("#progress button")].some(b => b.textContent === "Stop")`), "the result"); };
  const dropOn = async (p, data) => { for (const type of ["dragEnter", "dragOver"]) await S("Input.dispatchDragEvent", { type, ...p, data }); const hint = await ev(`[...document.querySelectorAll(".hint")].find(h => !h.hidden)?.textContent || ""`); await shot("drop"); await S("Input.dispatchDragEvent", { type: "dragOver", ...p, data }); await S("Input.dispatchDragEvent", { type: "drop", ...p, data }); return hint; };
  const drag = async (from, to) => {
    dragged = null; await S("Input.setInterceptDrags", { enabled: true });
    await mouse("mousePressed", from); await mouse("mouseMoved", { x: from.x + 12, y: from.y + 6 }); await mouse("mouseMoved", { x: from.x + 40, y: from.y + 20 });
    await until(() => dragged, "a drag to start", 5); const hint = await dropOn(to, dragged); await mouse("mouseReleased", to); await S("Input.setInterceptDrags", { enabled: false }); return hint;
  };

  await S("Page.navigate", { url }); await until(() => ev(`!!sessionStorage.token`), "entering");
  check(await ask("/api/enter", {}, JSON.stringify({ key: url.split("#")[1] })) === 403, "a key worked twice");
  check(!(await ev("location.href")).includes("#"), "the key stayed in the address");
  await until(() => ev(`!!localStorage.folder`), "the first folder"); // it saves this itself, so not before then
  await ev(`localStorage.folder = ${JSON.stringify(pc)}`); await S("Page.reload");
  await until(async () => (await names("here")).length === 3, "this computer's files");
  await until(async () => (await names("there")).includes("DCIM"), "the phone's files");
  check((await ev(`document.querySelector("#phones [aria-current] b").textContent`)) === "Fake Phone", "a real phone comes before an emulator");
  check(/[0-9] [KMGT]B free of [0-9]/.test(await ev(`document.querySelector("#here .room").innerText`)) && /[0-9] [KMGT]B free of [0-9]/.test(await ev(`document.querySelector("#there .room").innerText`)), "free space: " + await ev(`[...document.querySelectorAll(".room")].map(r => r.innerText).join("|")`));
  await shot("start"); pass("both sides are listed");

  // ---- The list of phones
  const current = () => ev(`document.querySelector("#phones [aria-current] b").textContent`), listed = () => ev(`document.querySelector("#phones").innerText`);
  const middle = q => ev(`(() => { const b = document.querySelector(${JSON.stringify(q)}).getBoundingClientRect(); return { x: b.x + b.width / 2, y: b.y + b.height / 2 }; })()`);
  await click(await middle("#phones li:first-child .pick")); check(await current() === "sdk test", "choosing a phone");
  await wait(9000); check(await current() === "sdk test", "the list went back to another phone by itself"); // it looks for phones every few seconds
  await click(await middle("#phones li:first-child"), { button: "right" }); await until(() => ev(`document.querySelector("#menu").matches(":popover-open")`), "the menu", 3); await shot("menu");
  await click(await middle("#menu button:last-child")); await until(async () => !(await listed()).includes("sdk test"), "hiding"); check(await current() === "Fake Phone", "the phone after hiding");
  await wait(5000); check(!(await listed()).includes("sdk test"), "a hidden phone came back");
  await press("#phones .none button"); await until(async () => (await listed()).includes("sdk test"), "showing hidden ones"); check(await current() === "Fake Phone", "the phone after showing");
  await until(async () => (await names("there")).includes("DCIM"), "the phone's files again"); pass("a chosen phone stays, and a right-click hides one");
  await click(await middle("#phones [aria-current]"), { button: "right" }); await shot("menu"); await click(await middle("#menu button")); await until(async () => /Fake Phone\s*Disconnected/.test(await listed()), "disconnecting");
  await wait(5000); check(/Fake Phone\s*Disconnected/.test(await listed()), "a disconnected phone came back"); check(await current() === "Fake Phone", "another phone was chosen after disconnecting");
  await until(() => ev(`/is disconnected/.test(document.querySelector("#there .empty").textContent)`), "saying so"); await shot("disconnected"); await press("#there .empty button.main");
  await until(async () => await ev(`!document.querySelector("#there .list").hidden`) && (await names("there")).includes("DCIM"), "the files after connecting again"); await wait(1000); pass("disconnects a phone, and connects it again");

  // ---- Buttons
  await twice(await at("there", "Pictures")); await at("there", "Family");
  await click(await at("here", "Trip")); await click(await at("here", "a & b's ភាសា.txt"), { modifiers: mac ? 4 : 2 });
  check(/2 selected/.test(await ev(`document.querySelector("#here footer").textContent`)), "selecting two");
  await press("#here .move"); await idle(); await at("there", "Trip");
  check(same(join(pc, "Trip", "Day 1", "one.jpg"), join(sd, "Pictures", "Trip", "Day 1", "one.jpg")) && same(join(pc, "a & b's ភាសា.txt"), join(sd, "Pictures", "a & b's ភាសា.txt")), "sent files differ");
  await shot("sent"); pass("sends files and folders to the open folder");
  await ev(`document.querySelector("#verify").click()`); await press("#here .move"); await idle();
  check(/already there|matches/.test(await ev(`document.querySelector("#progress").textContent`)), "second send: " + await ev(`document.querySelector("#progress").textContent`));
  pass("a second send skips and compares");

  // ---- Dragging
  check(await drag(await at("here", "Trip"), await at("there", "Family")) === "Send to Pictures/Family", "where a drop goes");
  await until(() => existsSync(join(sd, "Pictures", "Family", "Trip", "two.jpg")), "a drop onto a folder"); await idle();
  pass("drops onto a folder on the phone");
  await press("#there nav button:not(.icon)"); await twice(await at("there", "DCIM")); await twice(await at("there", "Camera")); await at("there", "PXL_2.jpg");
  check((await names("there")).join() === "PXL_2.jpg,PXL_10.jpg", "numbers are sorted as numbers");
  await click(await at("there", "PXL_2.jpg")); await click(await at("there", "PXL_10.jpg"), { modifiers: 8 });
  await drag(await at("there", "PXL_10.jpg"), await at("here", "Saved"));
  await until(() => same(join(sd, "DCIM", "Camera", "PXL_2.jpg"), join(pc, "Saved", "PXL_2.jpg")) && existsSync(join(pc, "Saved", "PXL_10.jpg")), "phone files in a folder here"); await idle();
  check(Math.abs(statSync(join(pc, "Saved", "PXL_2.jpg")).mtimeMs / 1000 - 1.7e9) < 3, "the date was lost");
  pass("drops phone files into a folder here");
  await S("Input.setInterceptDrags", { enabled: true });
  await dropOn(await at("there", "PXL_2.jpg"), { items: [], files: [join(out, "Dropped"), join(out, "loose.txt")], dragOperationsMask: 1 });
  await until(() => same(join(out, "Dropped", "in", "x.bin"), join(sd, "DCIM", "Camera", "Dropped", "in", "x.bin")) && existsSync(join(sd, "DCIM", "Camera", "loose.txt")), "files dropped from another program"); await idle();
  await until(() => !existsSync(join(T, "settings", "temp")) || !readdirSync(join(T, "settings", "temp")).length, "temporary copies to go");
  pass("takes files dropped from other programs");

  // ---- Stopping
  const big = join(sd, "DCIM", "Camera", "big.bin"); writeFileSync(big, Buffer.alloc(1)); const chunk = randomBytes(64e6); for (let i = 0; i < 24; i++) writeFileSync(big, chunk, { flag: "a" });
  await press("#there .reload"); await click(await at("there", "big.bin")); await press("#there .move");
  await until(() => ev(`[...document.querySelectorAll("#progress button")].some(b => b.textContent === "Stop")`), "Stop");
  await until(() => ev(`[...document.querySelectorAll("#progress ul.now li")].some(l => /big\\.bin/.test(l.textContent) && l.querySelector("progress").value > 0)`), "the file on the move"); await shot("moving");
  check(/Getting 1 file/.test(await ev(`document.querySelector("#progress small.now").textContent`)), "how many at once");
  await ev(`[...document.querySelectorAll("#progress button")].find(b => b.textContent === "Stop").click()`); await idle();
  check(/[Ss]topped/.test(await ev(`document.querySelector("#progress").textContent`)) && !existsSync(join(pc, "big.bin")), "stopping: " + await ev(`document.querySelector("#progress").textContent`));
  rmSync(big); pass("stops when asked, and leaves nothing half done");

  // ---- Wi-Fi
  if (process.env.JAVA_CP) {
    const shared = join(T, "shared"); mkdirSync(join(shared, "Movies"), { recursive: true }); file(join(shared, "Movies", "clip.mp4"), 4e6);
    const recv = run(process.env.JAVA_HOME ? join(process.env.JAVA_HOME, "bin", "java" + exe) : "java", ["-cp", process.env.JAVA_CP, "dev.droiddrop.core.TestReceiverKt", join(T, "wifi"), join(T, "state"), "47484", "47475", shared]);
    const code = (await until(() => /CODE=(\S+)/.exec(recv.text), "receiver", 40))[1];
    await press("#pair"); await ev(`(() => { const f = document.querySelector("#pairing form"); f.host.value = "127.0.0.1:47484"; f.code.value = ${JSON.stringify(code)}; f.requestSubmit(); })()`);
    await until(async () => /connected/.test(await ev(`document.querySelector("#phones").textContent`)), "the link", 40);
    await until(async () => (await names("there")).join() === "Movies", "the Wi-Fi phone's files"); await shot("wifi"); pass("pairs over Wi-Fi and stays connected");
    await until(async () => !(await listed()).includes("Twice"), "one entry for one phone"); await press("#phones .none button"); await until(async () => (await listed()).includes("Twice"), "showing it all the same"); pass("lists a phone once, though adb has it too");
    recv.stdin.write("send " + join(shared, "Movies", "clip.mp4") + "\n");
    const inbox = await ev(`fetch("/api/places", { method: "POST", headers: { "X-Token": sessionStorage.token }, body: "{}" }).then(r => r.json()).then(j => j.places.find(p => p.name === "Downloads").path)`);
    await until(() => same(join(shared, "Movies", "clip.mp4"), join(inbox, "DroidDrop", "clip.mp4")), "a file from the phone", 30); await until(async () => /1 file from/.test(await ev(`document.querySelector("#incoming").textContent`)), "the message about it"); await shot("incoming");
    pass("receives what the phone sends, in Downloads"); rmSync(join(inbox, "DroidDrop", "clip.mp4"));
    recv.stdin.write("list \n"); await until(() => /ERROR .*Let this phone browse/.test(recv.text), "a refusal"); await press("#browse");
    await until(async () => { recv.stdin.write("list \n"); await wait(700); return /LIST .*Downloads\//.test(recv.text); }, "browsing", 30);
    recv.stdin.write("list Downloads/../..\n"); recv.stdin.write("list Downloads/..\\..\n"); await until(() => (recv.text.match(/ERROR This folder is not shared/g) || []).length === 2, "refusing to leave the shared folders");
    pass("the phone sees only the shared folders, and only if allowed");
    await click(await at("here", "Trip")); await twice(await at("there", "Movies")); await at("there", "clip.mp4"); await click(await at("here", "Trip")); ended = +await ev("document.body.dataset.finished"); await press("#here .move"); await idle();
    check(same(join(pc, "Trip", "Day 1", "one.jpg"), join(shared, "Movies", "Trip", "Day 1", "one.jpg")), "Wi-Fi copy differs"); pass("sends over Wi-Fi");
    const ask = async () => { await click(await middle("#phones [aria-current]"), { button: "right" }); await click(await middle("#menu button:last-child")); check(await ev(`document.querySelector("#forget").open`), "it did not ask first"); };
    const paired = () => JSON.parse(readFileSync(join(T, "settings", "devices.json"))).length;
    await ask(); await shot("forget"); await press("#forget .cancel"); await wait(500); check(paired() === 1, "forgotten after Cancel");
    await ask(); await press("#forget .main"); await until(() => paired() === 0, "forgetting"); await until(async () => await current() === "Fake Phone", "the phone after forgetting"); pass("asks before it forgets a phone");
  }
  check(await ev(`!!document.querySelector("#support").offsetWidth`), "no way to support it");
  check(!errors.length, "errors on the page:\n" + errors.join("\n"));

  // ---- Closing
  const gone = new Promise(r => app.on("exit", r)); await press("#quit");
  check(await Promise.race([gone.then(() => true), wait(8000)]), "did not quit"); check(!existsSync(join(T, "settings", "running.json")), "left its address behind"); pass("quits");
}
let bad; try { await main(); console.log("All passed."); } catch (e) { bad = e; console.error("FAIL:", e.message); await look().catch(() => {}); }
for (const k of kids) k.kill(); await wait(800); try { rmSync(T, { recursive: true, force: true, maxRetries: 5 }); } catch {}
process.exit(bad ? 1 : 0);
