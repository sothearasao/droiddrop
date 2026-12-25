import AppKit
import SwiftUI
import UniformTypeIdentifiers

/// A file or folder, on the Mac or on the phone.
struct FileItem: Decodable, Identifiable, Hashable {
    let name: String
    let dir: Bool
    /// Below zero when unknown.
    let size: Int64
    let mtime: Int64

    var id: String { name }
    var date: Date { Date(timeIntervalSince1970: Double(mtime)) }
    var type: UTType { dir ? .folder : UTType(filenameExtension: (name as NSString).pathExtension) ?? .data }
}

/// What is in a folder, and how much room its storage has. Zero means unknown.
struct Listing: Decodable {
    var files: [FileItem] = []
    var free: Int64 = 0
    var total: Int64 = 0
}

extension NSPasteboard.PasteboardType {
    /// The path of a file on the phone, dragged out of the phone's side.
    /// It is not declared as data, or Finder would accept it and save the path as a file.
    static let phonePath = Self("dev.droiddrop.phone-path")
}

/// The folder that is open on one side.
@MainActor
class FileBrowser: ObservableObject {
    @Published fileprivate(set) var path: String
    @Published var files: [FileItem] = []
    @Published fileprivate(set) var free: Int64 = 0
    @Published fileprivate(set) var total: Int64 = 0
    @Published var selection: Set<String> = []
    @Published var filter = ""
    @Published var problem: String?
    @Published var loading = false
    @Published var order = [KeyPathComparator(\FileItem.name, comparator: .localizedStandard)]
    fileprivate var back: [String] = []
    private var request = 0

    init(path: String) { self.path = path }

    fileprivate func list(_ path: String) async throws -> Listing { Listing() }
    func join(_ name: String) -> String { path.isEmpty ? name : path + "/" + name }
    /// The folders above and including the open one, from the top.
    var crumbs: [(name: String, path: String)] { [] }

    var canGoBack: Bool { !back.isEmpty }

    var shown: [FileItem] {
        let f = filter.trimmingCharacters(in: .whitespaces)
        let found = f.isEmpty ? files : files.filter { $0.name.localizedCaseInsensitiveContains(f) }
        let sorted = found.sorted(using: order)
        return sorted.filter(\.dir) + sorted.filter { !$0.dir }
    }

    /// Only what can be seen, so a search never leaves hidden files selected.
    var chosen: [FileItem] { shown.filter { selection.contains($0.name) } }

    func open(_ next: String) {
        guard next != path else { return }
        back.append(path)
        load(next)
    }

    func goBack() { if let p = back.popLast() { load(p) } }
    func reload() { load(path) }

    fileprivate func load(_ next: String) {
        request += 1
        let mine = request
        if next != path {
            files = []
            filter = ""
            selection = []
        }
        path = next
        problem = nil
        loading = true
        Task {
            do {
                let found = try await list(next)
                if mine == request {
                    files = found.files
                    (free, total) = (found.free, found.total)
                    selection.formIntersection(found.files.map(\.name))
                }
            } catch {
                if mine == request { files = []; problem = error.localizedDescription }
            }
            if mine == request { loading = false }
        }
    }

    fileprivate func clear() {
        request += 1
        (path, files, selection, back, filter, problem, loading) = ("", [], [], [], "", nil, false)
        (free, total) = (0, 0)
    }
}

/// Paths are inside the phone's shared storage; "" is its top.
final class PhoneBrowser: FileBrowser {
    private(set) var phone: Phone?

    init() { super.init(path: "") }

    /// Where files go: the open folder. The top itself is not a place for files.
    var dropFolder: String { path.isEmpty ? Model.defaultFolder : path }

    override var crumbs: [(name: String, path: String)] {
        let parts = path.split(separator: "/").map(String.init)
        return [("Phone storage", "")] + parts.indices.map { (parts[$0], parts[...$0].joined(separator: "/")) }
    }

    func show(_ p: Phone) {
        let old = phone
        phone = p
        if old?.id != p.id { clear() }
        if p.ready, old?.id != p.id || old?.ready != true || files.isEmpty { reload() }
    }

    override fileprivate func list(_ path: String) async throws -> Listing {
        guard let phone else { return Listing() }
        return try await Engine.files(on: phone, in: path)
    }
}

/// Paths are full paths on this Mac.
final class MacBrowser: FileBrowser {
    static let home = NSHomeDirectory()

    init() {
        let last = UserDefaults.standard.string(forKey: "macFolder") ?? ""
        super.init(path: FileManager.default.fileExists(atPath: last) ? last : Self.home + "/Downloads")
    }

    var folder: URL { URL(fileURLWithPath: path, isDirectory: true) }

    override func join(_ name: String) -> String { path == "/" ? "/" + name : path + "/" + name }

    override var crumbs: [(name: String, path: String)] {
        let inHome = path == Self.home || path.hasPrefix(Self.home + "/")
        let base = inHome ? Self.home : ""
        let parts = path.dropFirst(base.count).split(separator: "/").map(String.init)
        return [inHome ? ("Home", Self.home) : ("Mac", "/")]
            + parts.indices.map { (parts[$0], base + "/" + parts[...$0].joined(separator: "/")) }
    }

    /// Places worth one click: the usual folders, and connected drives.
    var places: [(name: String, path: String)] {
        let usual = ["Desktop", "Documents", "Downloads", "Movies", "Music", "Pictures"].map { ($0, Self.home + "/" + $0) }
        let drives = (FileManager.default.mountedVolumeURLs(includingResourceValuesForKeys: nil, options: .skipHiddenVolumes) ?? [])
            .filter { $0.path != "/" }.map { ($0.lastPathComponent, $0.path) }
        return [("Home", Self.home)] + usual + drives
    }

    override fileprivate func load(_ next: String) {
        super.load(next)
        UserDefaults.standard.set(next, forKey: "macFolder")
    }

    override fileprivate func list(_ path: String) async throws -> Listing {
        // Not on the main thread: macOS may first ask whether DroidDrop may look here.
        try await Task.detached {
            let keys: Set<URLResourceKey> = [.isDirectoryKey, .isPackageKey, .fileSizeKey, .contentModificationDateKey]
            let folder = URL(fileURLWithPath: path, isDirectory: true)
            let disk = try? folder.resourceValues(forKeys: [.volumeAvailableCapacityForImportantUsageKey, .volumeAvailableCapacityKey, .volumeTotalCapacityKey])
            // The first is what Finder shows; drives other than the Mac's own may not have it.
            let room = disk?.volumeAvailableCapacityForImportantUsage ?? 0
            let files = try FileManager.default.contentsOfDirectory(
                at: folder, includingPropertiesForKeys: Array(keys), options: .skipsHiddenFiles
            ).map { url in
                let v = try? url.resolvingSymlinksInPath().resourceValues(forKeys: keys)
                // An app or a photo library is a folder that people treat as one file.
                let package = v?.isPackage == true
                return FileItem(name: url.lastPathComponent, dir: v?.isDirectory == true && !package,
                                size: package ? -1 : Int64(v?.fileSize ?? -1),
                                mtime: Int64(v?.contentModificationDate?.timeIntervalSince1970 ?? 0))
            }
            return Listing(files: files, free: room > 0 ? room : Int64(disk?.volumeAvailableCapacity ?? 0), total: Int64(disk?.volumeTotalCapacity ?? 0))
        }.value
    }
}

/// The Mac on the left, the phone on the right.
struct FilesView: View {
    @EnvironmentObject private var model: Model
    @ObservedObject var mac: MacBrowser
    @ObservedObject var phone: PhoneBrowser

    var body: some View {
        HStack(spacing: 0) {
            Pane(browser: mac, takes: .phonePath, dropText: { "Save in \($0 ?? mac.crumbs.last?.name ?? "this folder")" },
                 provider: { NSItemProvider(object: URL(fileURLWithPath: mac.join($0.name)) as NSURL) },
                 dropped: { items, into in
                     let paths = (items.pasteboardItems ?? []).compactMap { $0.data(forType: .phonePath) }.map { String(decoding: $0, as: UTF8.self) }
                     model.get(paths, to: into.map { URL(fileURLWithPath: mac.join($0), isDirectory: true) } ?? mac.folder)
                 },
                 open: { NSWorkspace.shared.open(URL(fileURLWithPath: mac.join($0.name))) }
            ) {
                Menu {
                    ForEach(mac.places, id: \.path) { p in Button(p.name) { mac.open(p.path) } }
                    Divider()
                    Button("Other Folder…") { if let u = pickFolder("Open") { mac.open(u.path) } }
                } label: { Label("This Mac", systemImage: "laptopcomputer").labelStyle(.titleAndIcon).fontWeight(.semibold) }
                .menuStyle(.borderlessButton).fixedSize()
            } menu: { names in
                Button("Send to Phone") { send(names) }.disabled(!online)
                Button("Show in Finder") {
                    NSWorkspace.shared.activateFileViewerSelecting(names.map { URL(fileURLWithPath: mac.join($0)) })
                }
            } action: {
                Action(title: "Send to Phone", symbol: "arrow.right", on: online && !mac.chosen.isEmpty) { send(names(mac)) }
                    .help("Sends to \(phone.dropFolder) on the phone")
            } cover: { EmptyView() }

            Divider()

            Pane(browser: phone, takes: .fileURL, dropText: { "Send to \($0.map(phone.join) ?? phone.dropFolder)" }, enabled: online,
                 provider: { f in
                     NSItemProvider(item: Data(phone.join(f.name).utf8) as NSData, typeIdentifier: NSPasteboard.PasteboardType.phonePath.rawValue)
                 },
                 promise: { f in
                     let path = phone.join(f.name)
                     return PhonePromise(path, folder: f.dir) { url, done in model.deliver(path, to: url, done: done) }
                 },
                 dropped: { items, into in
                     let urls = items.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL]
                     model.send((urls ?? []).map(\.standardizedFileURL), folder: into.map(phone.join) ?? phone.dropFolder)
                 },
                 open: { model.preview(phone.join($0.name)) }
            ) {
                Label(model.phone?.name ?? "Phone", systemImage: "candybarphone").fontWeight(.semibold).lineLimit(1)
            } menu: { names in
                Button("Save to Mac") { save(names.sorted().map(phone.join)) }
                Button("Save To…") {
                    let paths = names.sorted().map(phone.join)
                    if let u = pickFolder("Save Here") { model.get(paths, to: u) }
                }
            } action: {
                Action(title: "Save to Mac", symbol: "arrow.left", on: online && !phone.chosen.isEmpty) { save(names(phone).map(phone.join)) }
                    .help("Saves in \(mac.path)")
            } cover: {
                if !online { offline }
            }
        }
        .onAppear {
            mac.reload()
            if let p = model.phone { phone.show(p) }
        }
        .onChange(of: model.phone) { p in if let p { phone.show(p) } }
        .onChange(of: model.sending) { busy in if !busy { mac.reload(); if online { phone.reload() } } } // shows what just arrived
        .onChange(of: model.incoming?.type) { t in if t == "done" { mac.reload() } }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in mac.reload() }
        // One side has the selection, so there is one obvious next step.
        .onChange(of: mac.selection) { s in if !s.isEmpty, !phone.selection.isEmpty { DispatchQueue.main.async { phone.selection = [] } } }
        .onChange(of: phone.selection) { s in if !s.isEmpty, !mac.selection.isEmpty { DispatchQueue.main.async { mac.selection = [] } } }
    }

    private var online: Bool { model.phone?.ready == true || model.sending }

    private var offline: some View {
        VStack(spacing: 12) {
            Text(model.phone?.headline ?? "Choose a phone").font(.title3.weight(.semibold))
            Text(model.phone?.advice ?? "Pick one on the left.").foregroundStyle(.secondary)
            if let p = model.phone, !p.paired { Button("Pair This Phone") { model.pairHost = p.host; model.showPairing = true } }
        }
        .multilineTextAlignment(.center)
        .padding(Space.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
    }

    private func names(_ b: FileBrowser) -> [String] { b.chosen.map(\.name) }

    private func send(_ names: some Collection<String>) {
        model.send(names.sorted().map { URL(fileURLWithPath: mac.join($0)) }, folder: phone.dropFolder)
    }

    private func save(_ paths: [String]) { model.get(paths, to: mac.folder) }

    private func pickFolder(_ prompt: String) -> URL? {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.canCreateDirectories = true
        panel.prompt = prompt
        return panel.runModal() == .OK ? panel.url : nil
    }
}

/// The button that moves the selected files across. It stands out once there is something to move.
private struct Action: View {
    let title, symbol: String
    let on: Bool
    let run: () -> Void

    var body: some View {
        if on {
            Button(action: run) { Label(title, systemImage: symbol) }.buttonStyle(MainButton())
        } else {
            Button(action: run) { Label(title, systemImage: symbol) }.controlSize(.large).disabled(true)
        }
    }
}

/// One side: where you are, what is there, and what is selected.
private struct Pane<Title: View, Items: View, Act: View, Cover: View>: View {
    @ObservedObject var browser: FileBrowser
    @StateObject private var drop = DropState()
    let takes: NSPasteboard.PasteboardType
    /// Says where a drop goes: into the given folder in the list, or the open one.
    let dropText: (String?) -> String
    var enabled = true
    let provider: (FileItem) -> NSItemProvider
    /// What Finder and other apps get when a row is dropped there.
    var promise: ((FileItem) -> NSPasteboardWriting)?
    let dropped: (NSPasteboard, String?) -> Void
    let open: (FileItem) -> Void
    @ViewBuilder let title: Title
    @ViewBuilder let menu: (Set<String>) -> Items
    @ViewBuilder let action: Act
    @ViewBuilder let cover: Cover

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: Space.small) {
                title
                Spacer(minLength: Space.small)
                if browser.loading { ProgressView().controlSize(.small) }
                TextField("Find", text: $browser.filter).textFieldStyle(.roundedBorder).frame(minWidth: 70, maxWidth: 150)
                Button { browser.reload() } label: { Image(systemName: "arrow.clockwise") }.help("Reload").accessibilityLabel("Reload")
            }
            .padding(.horizontal, 12).frame(height: 44)
            .disabled(!enabled)
            VStack(spacing: 0) {
                path
                Divider()
                table
            }
            .disabled(!enabled)
            .overlay { cover }
            Divider()
            if enabled, browser.free > 0 { space }
            HStack(spacing: Space.small) {
                Text(status).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                Spacer(minLength: 0)
                action.fixedSize()
            }
            .padding(.horizontal, 12).frame(height: 56)
        }
        .frame(minWidth: 0, maxWidth: .infinity, maxHeight: .infinity)
        .overlay { if drop.on && enabled { hint } }
        .background {
            let rows = browser.shown
            DropArea(takes: enabled ? takes : nil, state: drop, rows: rows, promise: promise, dropped: dropped)
        }
    }

    private var hint: some View {
        ZStack(alignment: .topLeading) {
            if let row = drop.row {
                RoundedRectangle(cornerRadius: 7, style: .continuous).fill(Color.brand.opacity(0.25))
                    .overlay(RoundedRectangle(cornerRadius: 7, style: .continuous).strokeBorder(Color.brand, lineWidth: 2))
                    .frame(width: row.width, height: row.height).offset(x: row.minX, y: row.minY)
            } else {
                RoundedRectangle(cornerRadius: 10, style: .continuous).fill(Color.brand.opacity(0.12))
                    .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).strokeBorder(Color.brand, lineWidth: 3))
                    .padding(6)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .overlay(alignment: .bottom) { // clear of the folders in the list
            Text(dropText(drop.folder)).font(.title3.weight(.semibold)).multilineTextAlignment(.center)
                .padding(.horizontal, 16).padding(.vertical, 10).background(.regularMaterial, in: Capsule())
                .padding(.horizontal, 12).padding(.bottom, 70)
        }
        .allowsHitTesting(false)
    }

    /// How much room is left where the open folder is.
    private var space: some View {
        let low = browser.free < 2_000_000_000, total = browser.total
        return HStack(spacing: 10) {
            Text(Format.size(browser.free) + " free" + (total > 0 ? " of " + Format.size(total) : "")).lineLimit(1).fixedSize()
            if total > 0 {
                GeometryReader { g in
                    ZStack(alignment: .leading) {
                        Capsule().fill(Color.primary.opacity(0.12))
                        Capsule().fill(low ? Color.orange : Color.brand).frame(width: g.size.width * min(max(1 - Double(browser.free) / Double(total), 0), 1))
                    }
                }
                .frame(minWidth: 0, maxWidth: 160).frame(height: 5)
            }
            Spacer(minLength: 0)
        }
        .font(.caption).foregroundStyle(low ? AnyShapeStyle(.orange) : AnyShapeStyle(.secondary))
        .padding(.horizontal, 12).padding(.top, 8)
        .accessibilityElement(children: .combine)
    }

    private var status: String {
        let chosen = browser.chosen
        if chosen.isEmpty { return browser.files.count == 1 ? "1 item" : "\(browser.files.count.formatted()) items" }
        let known = chosen.allSatisfy { !$0.dir && $0.size >= 0 }
        return "\(chosen.count) selected" + (known ? ", \(Format.size(chosen.reduce(0) { $0 + $1.size }))" : "")
    }

    private var path: some View {
        HStack(spacing: 4) {
            Button { browser.goBack() } label: { Image(systemName: "chevron.left").frame(width: 20, height: 20).contentShape(Rectangle()) }
                .buttonStyle(.borderless).disabled(!browser.canGoBack).help("Back").accessibilityLabel("Back")
            ScrollViewReader { scroll in
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 2) {
                        let crumbs = browser.crumbs
                        ForEach(crumbs, id: \.path) { c in
                            if c.path != crumbs[0].path { Image(systemName: "chevron.right").font(.caption2).foregroundStyle(.tertiary) }
                            let here = c.path == browser.path
                            Button(c.name) { browser.open(c.path) }
                                .buttonStyle(.plain)
                                .fontWeight(here ? .semibold : .regular)
                                .foregroundStyle(here ? Color.primary : Color.brand)
                                .padding(.horizontal, 4).lineLimit(1).fixedSize().id(c.path)
                        }
                    }
                }
                .onAppear { scroll.scrollTo(browser.path, anchor: .trailing) }
                .onChange(of: browser.path) { p in scroll.scrollTo(p, anchor: .trailing) } // the open folder stays in view
            }
        }
        .padding(.horizontal, Space.small).frame(height: 30)
    }

    private var table: some View {
        Table(of: FileItem.self, selection: $browser.selection, sortOrder: $browser.order) {
            TableColumn("Name", value: \.name, comparator: .localizedStandard) { f in
                HStack(spacing: 8) {
                    Image(nsImage: NSWorkspace.shared.icon(for: f.type)).resizable().frame(width: 20, height: 20)
                    Text(f.name).lineLimit(1).truncationMode(.middle)
                }
                .help(f.name)
            }
            .width(min: 120, ideal: 150)
            TableColumn("Size", value: \.size) { f in
                Text(f.dir || f.size < 0 ? "–" : Format.size(f.size)).monospacedDigit().foregroundStyle(.secondary).lineLimit(1)
            }
            .width(min: 74, ideal: 76)
            TableColumn("Changed", value: \.mtime) { f in
                Text(f.date, format: .dateTime.day().month().year()).foregroundStyle(.secondary).lineLimit(1)
            }
            .width(min: 80, ideal: 90)
        } rows: {
            ForEach(browser.shown) { f in TableRow(f).itemProvider { provider(f) } }
        }
        .contextMenu(forSelectionType: String.self) { names in
            if !names.isEmpty {
                if names.count == 1, let f = file(names.first) { Button("Open") { go(f) } }
                menu(names)
            }
        } primaryAction: { names in
            if let f = file(names.first) { go(f) }
        }
        .overlay {
            if let p = browser.problem {
                VStack(spacing: 12) {
                    Text(p).multilineTextAlignment(.center).textSelection(.enabled)
                    Button("Try Again") { browser.reload() }
                }
                .padding(Space.large)
            } else if browser.shown.isEmpty && !browser.loading {
                Text(browser.filter.isEmpty ? "This folder is empty" : "Nothing found").foregroundStyle(.secondary)
            }
        }
    }

    private func file(_ name: String?) -> FileItem? { browser.files.first { $0.name == name } }
    private func go(_ f: FileItem) { if f.dir { browser.open(browser.join(f.name)) } else { open(f) } }
}

/// What a drag is over.
private final class DropState: ObservableObject {
    @Published var on = false
    @Published var folder: String?
    /// Where that folder's row is in the pane.
    @Published var row: CGRect?

    func set(_ on: Bool, _ folder: String? = nil, _ row: CGRect? = nil) {
        if self.on != on { self.on = on }
        if self.folder != folder { self.folder = folder }
        if self.row != row { self.row = row }
    }
}

/// Accepts one kind of drag. SwiftUI's own drop area hears only of drags that are declared as data,
/// and knows neither the row under a drag nor where Finder wants a file.
private struct DropArea: NSViewRepresentable {
    let takes: NSPasteboard.PasteboardType?
    let state: DropState
    let rows: [FileItem]
    let promise: ((FileItem) -> NSPasteboardWriting)?
    let dropped: (NSPasteboard, String?) -> Void

    func makeNSView(context: Context) -> Target { Target() }

    func updateNSView(_ v: Target, context: Context) {
        v.area = self
        if v.registered != takes {
            v.registered = takes
            v.unregisterDraggedTypes()
            if let takes { v.registerForDraggedTypes([takes]) }
        }
        if promise != nil { DispatchQueue.main.async { [weak v] in v?.offerPromises() } } // the table may not be there yet
    }

    final class Target: NSView {
        var area: DropArea?
        var registered: NSPasteboard.PasteboardType?

        override var isFlipped: Bool { true } // as in SwiftUI

        /// The table in front of this view.
        private var table: NSTableView? {
            func find(_ v: NSView) -> NSTableView? {
                if let t = v as? NSTableView, let s = t.enclosingScrollView, bounds.contains(convert(CGPoint(x: s.bounds.midX, y: s.bounds.midY), from: s)) { return t }
                for c in v.subviews { if let t = find(c) { return t } }
                return nil
            }
            return window?.contentView.flatMap(find)
        }

        func offerPromises() {
            guard let table else { return }
            table.setDraggingSourceOperationMask(.copy, forLocal: false) // else only DroidDrop itself takes them
            DragWriter.offer(from: table) { [weak self] row in self?.promise(row) }
        }

        private func promise(_ row: Int) -> NSPasteboardWriting? {
            guard let area, area.rows.indices.contains(row) else { return nil }
            return area.promise?(area.rows[row])
        }

        /// Notes the folder under the drag, if it is over one.
        private func track(_ d: NSDraggingInfo) {
            guard let area else { return }
            if let table, let clip = table.enclosingScrollView?.contentView {
                let p = table.convert(d.draggingLocation, from: nil), row = table.row(at: p)
                if table.visibleRect.contains(p), clip.bounds.contains(clip.convert(p, from: table)), area.rows.indices.contains(row), area.rows[row].dir {
                    let r = convert(table.rect(ofRow: row), from: table)
                    return area.state.set(true, area.rows[row].name, r.intersection(bounds).insetBy(dx: 8, dy: 0))
                }
            }
            area.state.set(true)
        }

        override func draggingEntered(_ d: NSDraggingInfo) -> NSDragOperation { track(d); return .copy }
        override func draggingUpdated(_ d: NSDraggingInfo) -> NSDragOperation { track(d); return .copy }
        override func draggingExited(_ d: NSDraggingInfo?) { area?.state.set(false) }
        override func draggingEnded(_ d: NSDraggingInfo) { area?.state.set(false) }
        override func performDragOperation(_ d: NSDraggingInfo) -> Bool {
            track(d)
            area?.dropped(d.draggingPasteboard, area?.state.folder)
            return true
        }
    }
}

/// Changes what a dragged row offers. SwiftUI cannot offer a file whose place Finder decides, so this
/// answers in place of the object behind its table. If a macOS version builds its table differently,
/// nothing is changed, and rows offer what SwiftUI gives them, which still works inside DroidDrop.
@MainActor
private enum DragWriter {
    private final class Offer: NSObject {
        let row: (Int) -> NSPasteboardWriting?
        init(_ row: @escaping (Int) -> NSPasteboardWriting?) { self.row = row }
    }

    private static var key: UInt8 = 0
    private static var changed: Set<ObjectIdentifier> = []

    static func offer(from table: NSTableView, row: @escaping (Int) -> NSPasteboardWriting?) {
        guard let source = table.dataSource, let type = object_getClass(source) else { return }
        objc_setAssociatedObject(table, &key, Offer(row), .OBJC_ASSOCIATION_RETAIN)
        guard changed.insert(ObjectIdentifier(type)).inserted else { return }
        let outline = table is NSOutlineView
        let name = outline ? #selector(NSOutlineViewDataSource.outlineView(_:pasteboardWriterForItem:))
            : #selector(NSTableViewDataSource.tableView(_:pasteboardWriterForRow:))
        guard let method = class_getInstanceMethod(type, name) else { return }
        if outline {
            typealias Old = @convention(c) (AnyObject, Selector, NSOutlineView, Any) -> NSPasteboardWriting?
            let old = unsafeBitCast(method_getImplementation(method), to: Old.self)
            let new: @convention(block) (AnyObject, NSOutlineView, Any) -> NSPasteboardWriting? = { me, view, item in
                (objc_getAssociatedObject(view, &key) as? Offer)?.row(view.row(forItem: item)) ?? old(me, name, view, item)
            }
            class_replaceMethod(type, name, imp_implementationWithBlock(new), method_getTypeEncoding(method))
        } else {
            typealias Old = @convention(c) (AnyObject, Selector, NSTableView, Int) -> NSPasteboardWriting?
            let old = unsafeBitCast(method_getImplementation(method), to: Old.self)
            let new: @convention(block) (AnyObject, NSTableView, Int) -> NSPasteboardWriting? = { me, view, row in
                (objc_getAssociatedObject(view, &key) as? Offer)?.row(row) ?? old(me, name, view, row)
            }
            class_replaceMethod(type, name, imp_implementationWithBlock(new), method_getTypeEncoding(method))
        }
    }
}

/// A file on the phone that is fetched when it is dropped in Finder. Inside DroidDrop only its path is used.
private final class PhonePromise: NSFilePromiseProvider, NSFilePromiseProviderDelegate {
    private static let queue: OperationQueue = { // files dropped together are fetched together, so none may wait for another
        let q = OperationQueue()
        q.maxConcurrentOperationCount = OperationQueue.defaultMaxConcurrentOperationCount
        return q
    }()
    private var path = ""
    private var deliver: (@MainActor (URL, @escaping (Error?) -> Void) -> Void)?

    convenience init(_ path: String, folder: Bool, deliver: @escaping @MainActor (URL, @escaping (Error?) -> Void) -> Void) {
        self.init()
        fileType = (folder ? UTType.folder : .data).identifier
        self.path = path
        self.deliver = deliver
        delegate = self
    }

    override func writableTypes(for p: NSPasteboard) -> [NSPasteboard.PasteboardType] { [.phonePath] + super.writableTypes(for: p) }
    override func writingOptions(forType t: NSPasteboard.PasteboardType, pasteboard p: NSPasteboard) -> NSPasteboard.WritingOptions {
        t == .phonePath ? [] : super.writingOptions(forType: t, pasteboard: p)
    }
    override func pasteboardPropertyList(forType t: NSPasteboard.PasteboardType) -> Any? {
        t == .phonePath ? Data(path.utf8) : super.pasteboardPropertyList(forType: t)
    }

    func filePromiseProvider(_ p: NSFilePromiseProvider, fileNameForType type: String) -> String { (path as NSString).lastPathComponent }
    func operationQueue(for p: NSFilePromiseProvider) -> OperationQueue { Self.queue }
    func filePromiseProvider(_ p: NSFilePromiseProvider, writePromiseTo url: URL, completionHandler done: @escaping (Error?) -> Void) {
        let deliver = deliver
        Task { @MainActor in
            if let deliver { deliver(url, done) } else { done(CocoaError(.fileWriteUnknown)) }
        }
    }
}
