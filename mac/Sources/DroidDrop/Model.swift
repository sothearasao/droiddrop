import AppKit
import SwiftUI

@MainActor
final class Model: ObservableObject {
    struct Failure: Identifiable {
        let id = UUID()
        let path, reason: String
    }

    struct Request {
        let files: [URL]
        let folder: String
        let verify: Bool
        /// Paths on the phone. When set, this fetches them into `to` instead of sending.
        var fetch: [String] = []
        var to: URL?
        var openAfter = false
        /// Files dropped in Finder are fetched here first, then moved to where Finder wants them.
        var staging: URL?
        /// Takes the fetched files from `staging`, or the reason there are none. Returns where they are now.
        var deliver: ((String?) -> [String])?
    }

    /// A finished transfer, kept so it can be sent again.
    struct Sent: Codable, Identifiable {
        var id = UUID()
        var date = Date()
        let paths: [String]
        let phone, folder: String
        let files: Int
        let bytes: Int64
        let ok: Bool
        /// Set for files that came from the phone: where they are now.
        var received: Bool?

        var title: String {
            let first = paths.first.map { ($0 as NSString).lastPathComponent } ?? ""
            return paths.count > 1 ? "\(first) and \(paths.count - 1) more" : first
        }
    }

    enum Tab { case send, files }

    static let inbox = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask)[0].appendingPathComponent("DroidDrop")
    static let defaultFolder = "Download/DroidDrop"

    @Published var phones: [Phone] = []
    /// The phone in use. Change it with `choose`, or it is picked from the list.
    @Published private(set) var selection: Phone.ID?
    /// The phone the person clicked, which stays in use even while it is not ready.
    private var chosen: Phone.ID?
    /// Every phone that was found, with the hidden ones.
    private var found: [Phone] = [] { didSet { showPhones() } }
    /// Wireless debugging of a phone that is in the list already, through its own app. Remembered, so
    /// that it does not come and go with the connection.
    private var doubles = Set(UserDefaults.standard.stringArray(forKey: "doubles") ?? []) {
        didSet { UserDefaults.standard.set(Array(doubles), forKey: "doubles") }
    }
    /// Those the person wants to see all the same.
    private var shown = Set(UserDefaults.standard.stringArray(forKey: "shown") ?? []) {
        didSet { UserDefaults.standard.set(Array(shown), forKey: "shown") }
    }
    @Published private var hidden = Set(UserDefaults.standard.stringArray(forKey: "hidden") ?? []) {
        didSet { UserDefaults.standard.set(Array(hidden), forKey: "hidden"); showPhones() }
    }
    @Published var usbProblem: String?
    @Published var loaded = false
    @Published var progress: Progress?
    @Published var failures: [Failure] = []
    @Published var waiting: [Request] = []
    @Published var sending = false
    @Published var tab = UserDefaults.standard.bool(forKey: "showFiles") ? Tab.files : .send {
        didSet { UserDefaults.standard.set(tab == .files, forKey: "showFiles") }
    }
    /// What a phone is sending to this Mac, or fetching from it, at its own request.
    @Published var incoming: Progress?
    @Published var incomingFrom = ""
    @Published private var states: [String: String] = [:]
    @Published private var mayBrowse = Set(UserDefaults.standard.stringArray(forKey: "mayBrowse") ?? []) {
        didSet { UserDefaults.standard.set(Array(mayBrowse), forKey: "mayBrowse") }
    }
    /// Phones the person disconnected here. They stay paired, and connected for other programs.
    private var disconnected = Set(UserDefaults.standard.stringArray(forKey: "disconnected") ?? []) {
        didSet { UserDefaults.standard.set(Array(disconnected), forKey: "disconnected") }
    }
    private var links: [String: PhoneLink] = [:]
    let phoneFiles = PhoneBrowser()
    let macFiles = MacBrowser()
    /// Suggests a faster way when Wi-Fi has been slow for a while and much is left.
    @Published var suggestFaster = false
    @Published var showPairing = false
    @Published var pairHost = ""
    @Published var alert: String?
    /// Speed over the last half minute, for the graph.
    @Published var speeds: [Double] = []
    @Published var current: Request?
    @Published var history: [Sent] = (UserDefaults.standard.data(forKey: "history"))
        .flatMap { try? JSONDecoder().decode([Sent].self, from: $0) } ?? [] {
        didSet { UserDefaults.standard.set(try? JSONEncoder().encode(history), forKey: "history") }
    }
    @Published var showFolders = false
    /// The phone to forget, once the person confirms it.
    @Published var forgetting: Phone?
    @Published var verify = UserDefaults.standard.bool(forKey: "verify") {
        didSet { UserDefaults.standard.set(verify, forKey: "verify") }
    }
    /// The chosen folder for each phone, by id. Phones without one use the default.
    @Published private var folders = UserDefaults.standard.dictionary(forKey: "folders") as? [String: String] ?? [:] {
        didSet { UserDefaults.standard.set(folders, forKey: "folders") }
    }

    private var process: Process?
    private var last: Request?

    var phone: Phone? { phones.first { $0.id == selection } }

    /// "" stands for the default folder.
    var folder: String {
        get { selection.flatMap { folders[$0] } ?? "" }
        set { if let selection { folders[selection] = newValue.isEmpty || newValue == Self.defaultFolder ? nil : newValue } }
    }

    /// Keeps the list and the links up to date for as long as the app runs.
    func watchPhones() async {
        while !Task.isCancelled {
            if !sending && !showPairing && !showFolders { await refresh() } // leaves adb alone while it is busy
            // Looks less often when nobody is looking.
            try? await Task.sleep(nanoseconds: NSApp.isActive ? 4_000_000_000 : 15_000_000_000)
        }
    }

    func refresh() async {
        do {
            let r = try await Engine.phones()
            found = r.phones.map(describe)
            keepLinks()
            usbProblem = r.usbProblem
        } catch {
            usbProblem = error.localizedDescription
        }
        loaded = true
    }

    private func showPhones() {
        let new = Self.doubles(in: found).subtracting(doubles)
        if !new.isEmpty { doubles.formUnion(new) }
        let list = found.filter { !isHidden($0) }
        if phones != list { phones = list }
        if sending { return } // the phone stays the same until the end
        let next = Self.pick(from: list, chosen: chosen, now: selection)
        if selection != next { selection = next }
    }

    /// Which phone to use. One that somebody chose stays, ready or not, so files never go to another by surprise.
    nonisolated static func pick(from phones: [Phone], chosen: Phone.ID?, now: Phone.ID?) -> Phone.ID? {
        if let p = phones.first(where: { $0.id == chosen }) { return p.id }
        let now = phones.first { $0.id == now }, real = phones.filter { !$0.isEmulator }
        if let now, now.ready { return now.id }
        return (real.first(where: \.ready) ?? now ?? real.first ?? phones.first)?.id
    }

    func choose(_ phone: Phone) {
        guard !sending else { return }
        chosen = phone.id
        selection = phone.id
    }

    /// The wireless debugging entries that are the same phone as one connected through its app. adb gives an
    /// address or only a name; with a name, it is the same phone if there is just one of each.
    nonisolated static func doubles(in phones: [Phone]) -> Set<Phone.ID> {
        let apps = phones.filter { $0.link == .wifi && $0.paired && $0.ready }, wireless = phones.filter(\.isWireless)
        func address(_ s: String) -> Substring { s.prefix { $0 != ":" } }
        return Set(wireless.filter { w in
            w.id.contains(":") ? apps.contains { address($0.host) == address(w.id) } : apps.count == 1 && wireless.count == 1
        }.map(\.id))
    }

    private func isHidden(_ p: Phone) -> Bool {
        if p.canHide && hidden.contains(p.id) { return true }
        return doubles.contains(p.id) && !shown.contains(p.id) && found.contains { $0.link == .wifi && $0.paired }
    }
    /// How many of the phones that are here now are hidden.
    var hiddenCount: Int { found.filter(isHidden).count }
    func hide(_ phone: Phone) {
        if chosen == phone.id { chosen = nil }
        shown.remove(phone.id)
        hidden.insert(phone.id)
    }
    func showHidden() {
        shown.formUnion(doubles)
        hidden = []
    }

    /// Adds what the link knows about a paired phone.
    private func describe(_ p: Phone) -> Phone {
        var p = p
        if disconnected.contains(p.id), p.paired {
            p.ready = false
            p.note = Phone.disconnected
            return p
        }
        guard p.link == .wifi, p.paired, let s = states[p.id] else { return p }
        switch s {
        case "connected": p.ready = true; p.note = "Wi-Fi, connected"
        case "off": p.ready = false; p.note = "Receiving is off on the phone"
        case "paused": p.ready = false; p.note = "Paused by the phone to save battery"
        case "unpaired": p.ready = false; p.note = "Pair this phone again"
        case "old": p.note = "Wi-Fi. Update DroidDrop on the phone"
        default: if !p.ready { p.note = "Not on this network" }
        }
        return p
    }

    private var started = false

    /// Called when the window first shows. Goes on after it closes.
    func start() {
        guard !started else { return }
        started = true
        AppDelegate.model = self
        Task { await watchPhones() }
    }

    private func keepLinks() {
        let wanted = phones.filter { $0.link == .wifi && $0.paired && !disconnected.contains($0.id) }
        for (id, l) in links where !wanted.contains(where: { $0.id == id }) || l.browse != mayBrowse.contains(id) {
            l.stop()
            links[id] = nil
        }
        for p in wanted where links[p.id] == nil {
            let id = p.id
            links[id] = PhoneLink(id: id, browse: mayBrowse.contains(id)) { [weak self] e in self?.heard(e, from: id) }
        }
    }

    private func heard(_ e: Progress, from id: String) {
        if let s = e.state {
            states[id] = s
            found = found.map(describe)
            return
        }
        guard e.job != nil else { return }
        incoming = e
        incomingFrom = phones.first { $0.id == id }?.name ?? "your phone"
        guard e.type == "done" else { return }
        if e.job == "incoming", e.filesFound > 0 {
            remember(Sent(paths: e.paths ?? [], phone: incomingFrom, folder: "Downloads/DroidDrop",
                          files: e.filesDone + e.filesSkipped, bytes: e.bytesMoved, ok: e.ok, received: true))
        }
        if !NSApp.isActive { NSApp.requestUserAttention(.informationalRequest) }
    }

    func isBrowsable(_ p: Phone) -> Bool { mayBrowse.contains(p.id) }
    func setBrowsable(_ p: Phone, _ on: Bool) {
        if on { mayBrowse.insert(p.id) } else { mayBrowse.remove(p.id) }
        keepLinks()
    }

    func stopLinks() {
        links.values.forEach { $0.stop() }
        links = [:]
    }

    /// Fetches files from the phone.
    func get(_ paths: [String], to folder: URL? = nil, openAfter: Bool = false) {
        guard !paths.isEmpty, let phone, phone.ready || sending else { return }
        waiting.append(Request(files: [], folder: "", verify: false, fetch: paths, to: folder ?? Self.inbox, openAfter: openAfter))
        if !sending { Task { await work(phone) } }
    }

    private var promised: [(path: String, url: URL, done: (Error?) -> Void)] = []

    /// Fetches a file or folder that was dropped in Finder to exactly `url`.
    /// Finder asks for each one separately; those that come together are fetched together.
    func deliver(_ path: String, to url: URL, done: @escaping (Error?) -> Void) {
        promised.append((path, url, done))
        guard promised.count == 1 else { return }
        Task {
            try? await Task.sleep(nanoseconds: 300_000_000)
            let all = promised
            promised = []
            for (folder, files) in Dictionary(grouping: all, by: { $0.url.deletingLastPathComponent() }) { deliver(files, in: folder) }
        }
    }

    private func deliver(_ files: [(path: String, url: URL, done: (Error?) -> Void)], in folder: URL) {
        let fm = FileManager.default
        do {
            guard let phone, phone.ready || sending else { throw EngineError(errorDescription: "The phone is not connected.") }
            // On the same drive, so moving is instant.
            let staging = try fm.url(for: .itemReplacementDirectory, in: .userDomainMask, appropriateFor: folder, create: true)
            waiting.append(Request(files: [], folder: "", verify: false, fetch: files.map(\.path), to: folder, staging: staging) { problem in
                defer { try? fm.removeItem(at: staging) }
                var arrived: [String] = []
                for f in files {
                    do {
                        // After a stop, a folder may have only some of its files, so nothing is handed over.
                        if let problem { throw EngineError(errorDescription: problem) }
                        let name = (f.path as NSString).lastPathComponent
                        let from = staging.appendingPathComponent(name)
                        guard fm.fileExists(atPath: from.path) else { throw EngineError(errorDescription: "\(name) could not be fetched.") }
                        try fm.moveItem(at: from, to: f.url)
                        arrived.append(f.url.path)
                        f.done(nil)
                    } catch {
                        f.done(error)
                    }
                }
                return arrived
            })
            if !sending { Task { await work(phone) } }
        } catch {
            files.forEach { $0.done(error) }
        }
    }

    /// Forgets what is still queued.
    private func dropWaiting(_ reason: String) {
        let old = waiting
        waiting = []
        for r in old { _ = r.deliver?(reason) }
    }

    /// Opens a file from the phone with the app that handles it on the Mac.
    func preview(_ path: String) {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("DroidDrop/" + UUID().uuidString)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        get([path], to: dir, openAfter: true)
    }

    private func openFetched(_ paths: [String]) {
        for p in paths.prefix(1) {
            var url = URL(fileURLWithPath: p)
            // As with a download, macOS then checks programs before they run.
            var v = URLResourceValues()
            v.quarantineProperties = [kLSQuarantineTypeKey as String: kLSQuarantineTypeOtherDownload, kLSQuarantineAgentNameKey as String: "DroidDrop"]
            try? url.setResourceValues(v)
            NSWorkspace.shared.open(url)
        }
    }

    private func remember(_ s: Sent) {
        history = ([s] + history.filter { $0.paths != s.paths || $0.folder != s.folder }).prefix(8).map { $0 }
    }

    func choose() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = true
        panel.prompt = "Send"
        if panel.runModal() == .OK { send(panel.urls) }
    }

    /// Sends to the chosen folder, or to the given one.
    func send(_ files: [URL], folder other: String? = nil) {
        guard !files.isEmpty else { return }
        guard let phone, phone.ready || sending else {
            alert = "Choose a phone that is connected first."
            return
        }
        waiting.append(Request(files: files, folder: other ?? folder, verify: verify))
        if !sending { Task { await work(phone) } }
    }

    /// Sends the last request again. Files that already arrived are skipped.
    func sendAgain() {
        guard let last, let phone, phone.ready, !sending else { return }
        waiting.append(last)
        Task { await work(phone) }
    }

    private func work(_ phone: Phone) async {
        sending = true
        failures = []
        let awake = ProcessInfo.processInfo.beginActivity(
            options: [.userInitiated, .idleSystemSleepDisabled], reason: "Sending files to a phone")
        defer {
            ProcessInfo.processInfo.endActivity(awake)
            NSApp.dockTile.badgeLabel = nil
            sending = false
            process = nil
        }
        while !waiting.isEmpty {
            let request = waiting.removeFirst()
            last = request
            // Finder is told at once if this fails, so another try saves in the folder directly.
            last?.staging = nil
            last?.deliver = nil
            progress = Progress()
            suggestFaster = false
            speeds = []
            current = request
            var slow = 0
            do {
                let (p, events) = try request.fetch.isEmpty
                    ? Engine.send(request.files, to: phone, folder: request.folder, verify: request.verify, notUSB: Array(disconnected))
                    : Engine.get(request.fetch, from: phone, to: request.staging ?? request.to ?? Self.inbox)
                process = p
                for await e in events {
                    if e.type == "file_error" {
                        if failures.count < 500 { failures.append(.init(path: e.path ?? "", reason: e.message ?? "")) }
                    }
                    progress = e
                    if e.type == "progress", e.phase != "verify" { speeds = (speeds + [e.bytesPerSec]).suffix(120) }
                    if phone.link == .wifi, e.type == "progress", e.phase == "send", e.note == nil {
                        slow = (1..<25_000_000).contains(e.bytesPerSec) ? slow + 1 : 0
                        if slow >= 40, e.bytesFound - e.bytesMoved > 500_000_000 { suggestFaster = true } // 10 seconds
                    }
                    NSApp.dockTile.badgeLabel = e.fraction.map { "\(Int($0 * 100))%" }
                }
                if progress?.type != "done" {
                    progress = Progress(type: "done", message: "The transfer stopped unexpectedly.")
                }
            } catch {
                progress = Progress(type: "done", message: error.localizedDescription)
            }
            if let deliver = request.deliver { progress?.paths = deliver(progress?.message) }
            if let p = progress, p.filesFound > 0 {
                if request.openAfter {
                    openFetched(p.paths ?? [])
                    if p.ok && waiting.isEmpty { progress = nil } // the file itself is the result
                } else if request.fetch.isEmpty {
                    remember(Sent(paths: files(request), phone: phone.name, folder: request.folder,
                                  files: p.filesDone + p.filesSkipped, bytes: p.bytesMoved, ok: p.ok))
                } else {
                    remember(Sent(paths: p.paths ?? [], phone: phone.name, folder: request.to?.lastPathComponent ?? "",
                                  files: p.filesDone + p.filesSkipped, bytes: p.bytesMoved, ok: p.ok, received: true))
                }
            }
            if let m = progress?.message { dropWaiting(m) } // the phone is gone, so the rest would fail too
        }
        if !NSApp.isActive { NSApp.requestUserAttention(.informationalRequest) }
    }

    private func files(_ r: Request) -> [String] { r.files.map(\.path) }

    /// Goes back from the result to the start screen.
    func dismissResult() {
        progress = nil
        failures = []
    }

    func cancel() {
        dropWaiting("Stopped.")
        process?.interrupt()
    }

    func pair(host: String, code: String) async -> String? {
        do {
            var args = ["pair", "--host", host, "--code", code]
            if let known = phones.first(where: { $0.host == host && !$0.name.isEmpty }) { args += ["--name", known.name] }
            _ = try await Engine.run(args)
            await refresh()
            if let p = phones.first(where: { $0.link == .wifi && $0.paired && ($0.host == host || $0.host.hasPrefix(host + ":")) }) {
                choose(p)
                connect(p)
            }
            return nil
        } catch {
            return error.localizedDescription
        }
    }

    /// What a right-click on a phone offers.
    enum Action: String {
        case send = "Send Files…", browse = "Browse Files", folder = "Change Save Folder…", pair = "Pair This Phone…"
        case disconnect = "Disconnect", connect = "Connect"
        case hide = "Hide This Phone", hideEmulator = "Hide This Emulator", forget = "Forget This Phone…"
    }

    nonisolated static func actions(for p: Phone) -> [Action] {
        (p.paired ? [.send, .browse, .folder, p.isDisconnected ? .connect : .disconnect] : [.pair]) + [!p.canHide ? .forget : p.isEmulator ? .hideEmulator : .hide]
    }

    /// Nothing about the phones changes during a transfer, and files need a phone that is connected.
    func can(_ a: Action, _ p: Phone) -> Bool {
        if sending { return false }
        switch a {
        case .send, .browse, .folder: return p.ready
        case .disconnect: return p.ready && !receiving(from: p)
        case .forget: return !receiving(from: p)
        default: return true
        }
    }

    /// Files are on their way because somebody asked for them on the phone.
    private func receiving(from p: Phone) -> Bool { incoming.map { $0.type != "done" } == true && incomingFrom == p.name }

    /// Leaves a phone alone. Nothing changes for other programs that use it, such as over adb.
    private func disconnect(_ p: Phone) {
        if selection == p.id { chosen = p.id } // files must not go to another phone because of this
        disconnected.insert(p.id)
        states[p.id] = nil
        found = found.map(describe)
        keepLinks()
    }

    func connect(_ p: Phone) {
        guard disconnected.remove(p.id) != nil else { return }
        Task { await refresh() }
    }

    func perform(_ a: Action, _ p: Phone) {
        guard can(a, p) else { return }
        switch a {
        case .send: choose(p); choose()
        case .browse: choose(p); tab = .files
        case .folder: choose(p); showFolders = true
        case .pair: pairHost = p.host; showPairing = true
        case .disconnect: disconnect(p)
        case .connect: connect(p)
        case .hide, .hideEmulator: hide(p)
        case .forget: forgetting = p
        }
    }

    func forget(_ phone: Phone) {
        Task {
            do { _ = try await Engine.run(["forget", phone.id]) } catch { alert = error.localizedDescription }
            if chosen == phone.id { chosen = nil }
            disconnected.remove(phone.id)
            states[phone.id] = nil
            await refresh()
        }
    }
}
