import SwiftUI

// View state lives in small ObservableObjects, not @State: since the macOS 27
// SDK, @State is a macro that builds only with full Xcode, and this project
// builds with just the Command Line Tools.

struct ContentView: View {
    @EnvironmentObject private var model: Model
    @StateObject private var drop = Hover()

    var body: some View {
        NavigationSplitView {
            Sidebar().navigationSplitViewColumnWidth(min: 220, ideal: 240)
        } detail: {
            VStack(spacing: 0) {
                if let e = model.incoming { IncomingBar(progress: e) }
                if model.tab == .files, !model.phones.isEmpty {
                    if model.sending, let p = model.progress { SmallProgress(progress: p) }
                    else if let p = model.progress, !p.ok, p.type == "done" { ResultPanel(progress: p, small: true) }
                    FilesView(mac: model.macFiles, phone: model.phoneFiles)
                } else {
                    GeometryReader { space in
                        ScrollView {
                            page
                                .padding(Space.large)
                                .frame(maxWidth: 760, minHeight: space.size.height, alignment: .top)
                                .frame(maxWidth: .infinity)
                        }
                    }
                    .overlay { if drop.on { DropHint() } }
                    .dropDestination(for: URL.self) { urls, _ in
                        model.send(urls.filter(\.isFileURL))
                        return true
                    } isTargeted: { drop.on = $0 }
                }
            }
            .background(Color(nsColor: .windowBackgroundColor))
            .toolbar {
                ToolbarItem(placement: .principal) {
                    Picker("Show", selection: $model.tab) {
                        Text("Send").tag(Model.Tab.send)
                        Text("Files").tag(Model.Tab.files)
                    }
                    .pickerStyle(.segmented).fixedSize()
                }
            }
            .navigationTitle(model.phone?.name ?? "DroidDrop")
            .navigationSubtitle(model.phone?.note ?? "")
        }
        .sheet(isPresented: $model.showPairing) { PairSheet(host: model.pairHost) }
        .sheet(isPresented: $model.showFolders) {
            if let phone = model.phone { FolderSheet(phone: phone, path: model.folder) }
        }
        .alert("DroidDrop", isPresented: .init(get: { model.alert != nil }, set: { if !$0 { model.alert = nil } })) {
            Button("OK") {}
        } message: { Text(model.alert ?? "") }
        .background {
            // On a view of its own, since one view shows only one alert.
            Color.clear.alert("Forget \(model.forgetting?.name ?? "this phone")?",
                              isPresented: .init(get: { model.forgetting != nil }, set: { if !$0 { model.forgetting = nil } }),
                              presenting: model.forgetting) { p in
                Button("Forget", role: .destructive) { model.forget(p) }
                Button("Cancel", role: .cancel) {}
            } message: { _ in Text("To use it over Wi-Fi again, you have to pair it again. Files on the phone and on this Mac stay.") }
        }
    }

    @ViewBuilder private var page: some View {
        VStack(alignment: .leading, spacing: Space.medium) {
            if let p = model.progress {
                if model.sending { SendingPanel(progress: p) } else { ResultPanel(progress: p) }
                if !model.failures.isEmpty { FailurePanel() }
                if model.sending { QueueRow() } else { OptionsPanel() }
            } else if model.phones.isEmpty {
                if model.loaded { SetupGuide() } else { ProgressView().frame(maxWidth: .infinity, minHeight: 300) }
            } else {
                StartPanel()
                OptionsPanel()
                if !model.history.isEmpty { HistoryPanel() }
            }
        }
    }
}

// MARK: - Sidebar

private struct Sidebar: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        // Not a ScrollView: under the title bar, macOS may draw one lower than where it takes clicks.
        VStack(alignment: .leading, spacing: 4) {
            Text("Phones").font(.caption.weight(.semibold)).foregroundStyle(.secondary).padding(.horizontal, 8)
            ForEach(model.phones) { PhoneRow(phone: $0) }
            if model.phones.isEmpty {
                Text(model.loaded ? "No phones yet" : "Looking for phones").foregroundStyle(.secondary).padding(8)
            }
            if model.hiddenCount > 0 {
                Button("Show \(model.hiddenCount) Hidden") { model.showHidden() }
                    .buttonStyle(.link).font(.caption).padding(.horizontal, 8).padding(.top, 4)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .safeAreaInset(edge: .bottom) {
            VStack(alignment: .leading, spacing: Space.small) {
                if let problem = model.usbProblem {
                    Text(problem).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                }
                Button { model.pairHost = ""; model.showPairing = true } label: {
                    Label("Pair over Wi-Fi", systemImage: "plus").frame(maxWidth: .infinity)
                }
                .controlSize(.large)
                Link(destination: Links.support) {
                    Label("Support DroidDrop", systemImage: "heart").frame(maxWidth: .infinity)
                }
                .font(.callout).foregroundStyle(.secondary).help("Opens Ko-fi in your browser")
            }
            .padding(12)
        }
    }
}

private struct PhoneRow: View {
    @EnvironmentObject private var model: Model
    @StateObject private var hover = Hover()
    let phone: Phone

    private var selected: Bool { model.selection == phone.id }

    private func item(_ a: Model.Action) -> some View {
        Button(a.rawValue) { model.perform(a, phone) }.disabled(!model.can(a, phone))
    }

    var body: some View {
        HStack(spacing: 0) {
            Button { model.choose(phone) } label: {
                HStack(spacing: 10) {
                    Badge(symbol: phone.link == .usb ? "cable.connector" : "wifi", tint: phone.ready ? .brand : .secondary)
                    VStack(alignment: .leading, spacing: 1) {
                        Text(phone.name).fontWeight(.medium).lineLimit(1)
                        Text(phone.note).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                    }
                    Spacer(minLength: 0)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(model.sending)
            .accessibilityAddTraits(selected ? .isSelected : [])
            if !phone.paired {
                Button("Pair") { model.pairHost = phone.host; model.showPairing = true }.controlSize(.small).disabled(model.sending)
            }
        }
        .padding(8)
        .contentShape(Rectangle())
        .background(RoundedRectangle(cornerRadius: 9, style: .continuous)
            .fill(selected ? Color.brand.opacity(0.18) : Color.primary.opacity(hover.on ? 0.06 : 0)))
        .onHover { hover.on = $0 }
        .contextMenu {
            // Never empty, or a right-click does nothing.
            let all = Model.actions(for: phone)
            ForEach(all.dropLast(), id: \.self) { item($0) }
            Divider()
            item(all[all.count - 1])
        }
    }
}

// MARK: - At the top

/// Files going to or from this Mac because somebody asked for them on the phone.
private struct IncomingBar: View {
    @EnvironmentObject private var model: Model
    let progress: Progress

    var body: some View {
        HStack(spacing: 12) {
            Badge(symbol: progress.job == "incoming" ? "arrow.down" : "arrow.up", tint: done && !progress.ok ? .orange : .brand)
            VStack(alignment: .leading, spacing: 4) {
                Text(title).fontWeight(.medium).lineLimit(1)
                if !done {
                    Bar(fraction: progress.fraction ?? 0)
                    if let files = progress.active, !files.isEmpty { Text(files.map(\.name).joined(separator: ", ")).font(.caption).foregroundStyle(.secondary).lineLimit(1) }
                }
            }
            if done {
                if progress.job == "incoming", let p = progress.paths, !p.isEmpty {
                    Button("Show in Finder") { NSWorkspace.shared.activateFileViewerSelecting(p.map { URL(fileURLWithPath: $0) }) }
                }
                Button("Close") { model.incoming = nil }
            } else {
                Text("\(Format.size(Int64(progress.bytesPerSec)))/s").monospacedDigit().foregroundStyle(.secondary)
            }
        }
        .padding(12)
        .background(Color.brand.opacity(0.10))
    }

    private var done: Bool { progress.type == "done" }

    private var title: String {
        let p = progress, who = model.incomingFrom
        if !done { return p.job == "incoming" ? "Receiving \(Format.files(p.filesFound)) from \(who)" : "\(who) is getting \(Format.files(p.filesFound))" }
        if let m = p.message { return m }
        if !p.ok { return "\(Format.files(p.filesFailed)) did not make it" }
        return p.job == "incoming" ? "\(Format.files(p.filesDone + p.filesSkipped)) from \(who), in Downloads/DroidDrop" : "\(Format.files(p.filesDone + p.filesSkipped)) sent to \(who)"
    }
}

/// Progress while the file browser is open.
private struct SmallProgress: View {
    @EnvironmentObject private var model: Model
    let progress: Progress

    private var verb: String { progress.phase == "verify" ? "Checking" : model.current?.fetch.isEmpty == false ? "Getting" : "Sending" }

    private var text: String {
        let p = progress
        if let note = p.note { return note }
        if p.filesFound == 0 { return "Looking through the files" }
        if p.phase == "verify" { return "Checking \(Format.size(p.bytesChecked)) of \(Format.size(p.bytesToCheck)), \(Format.size(Int64(p.bytesPerSec)))/s" }
        let total = p.scanning ? "" : " of \(Format.size(p.bytesFound))" // not known until all are counted
        return "\(verb) \(Format.size(p.bytesMoved))\(total), \(Format.size(Int64(p.bytesPerSec)))/s"
    }

    var body: some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 6) {
                Text(text)
                    .monospacedDigit().lineLimit(1)
                Bar(fraction: progress.fraction ?? 0)
                if progress.note == nil { NowMoving(progress: progress, verb: verb, small: true).padding(.top, 2) }
            }
            Button("Stop") { model.cancel() }
        }
        .padding(12)
        .background(Color.panel)
    }
}

// MARK: - Before sending

private struct StartPanel: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(spacing: Space.medium) {
            Image(systemName: icon)
                .font(.system(size: 40, weight: .medium))
                .foregroundStyle(ready ? Color.brand : .secondary)
                .accessibilityHidden(true)
            VStack(spacing: 6) {
                Text(title).font(.system(size: 26, weight: .bold))
                Text(detail).font(.title3).foregroundStyle(.secondary)
            }
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
            if let p = model.phone, !p.paired {
                Button("Pair This Phone") { model.pairHost = p.host; model.showPairing = true }.buttonStyle(MainButton())
            } else if let p = model.phone, p.isDisconnected {
                Button("Connect") { model.connect(p) }.buttonStyle(MainButton())
            } else if let p = model.phone, p.note.hasPrefix("Pair") {
                Button("Forget This Phone") { model.forgetting = p }.buttonStyle(MainButton())
            } else {
                Button("Choose Files") { model.choose() }.buttonStyle(MainButton()).disabled(!ready)
            }
        }
        .padding(Space.large)
        .frame(maxWidth: .infinity, minHeight: 260)
        .background(RoundedRectangle(cornerRadius: 12, style: .continuous).fill(Color.brand.opacity(ready ? 0.10 : 0.04)))
    }

    private var ready: Bool { model.phone?.ready == true }

    private var icon: String {
        guard let p = model.phone else { return "iphone.slash" }
        return p.ready ? "square.and.arrow.down.on.square" : p.link == .usb ? "cable.connector" : "wifi.exclamationmark"
    }

    private var title: String { model.phone?.headline ?? "Choose a phone" }
    private var detail: String { model.phone?.advice ?? "Pick one on the left." }
}

extension Phone {
    var headline: String {
        if !paired { return "Pair with \(name)" }
        if isDisconnected { return "\(name) is disconnected" }
        return ready ? "Drop files or folders here" : "\(name) is not connected"
    }

    /// What to do next.
    var advice: String {
        if !paired { return "You only do this once." }
        if ready { return "They go straight to \(name)." }
        if isDisconnected { return "DroidDrop leaves it alone until you connect it again." }
        if link == .usb { return note + "." }
        if note.hasPrefix("Paused") { return "Your phone paused DroidDrop to save battery. Open it on the phone, and follow the steps there to stop this." }
        if note.hasPrefix("Receiving is off") { return "Open DroidDrop on the phone and turn on receiving." }
        if note.hasPrefix("Pair") { return "This Mac was removed on the phone. Forget the phone here, then pair again." }
        return "Put the phone on the same Wi-Fi as this Mac, and turn on receiving in DroidDrop."
    }
}

private struct OptionsPanel: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Badge(symbol: "folder.fill")
                VStack(alignment: .leading, spacing: 1) {
                    Text("Save to").font(.caption).foregroundStyle(.secondary)
                    Text(model.folder.isEmpty ? Model.defaultFolder : model.folder)
                        .fontWeight(.medium).lineLimit(1).truncationMode(.middle)
                }
                Spacer()
                Button("Change") { model.showFolders = true }.disabled(model.phone?.ready != true)
            }
            .padding(12)
            Divider().padding(.leading, 56)
            HStack(spacing: 12) {
                Badge(symbol: "checkmark.shield.fill")
                VStack(alignment: .leading, spacing: 1) {
                    Text("Verify contents").fontWeight(.medium)
                    Text("Compares every file afterwards and repairs any that differ. Takes longer.")
                        .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
                Spacer()
                Toggle("Verify contents", isOn: $model.verify).toggleStyle(.switch).labelsHidden()
            }
            .padding(12)
            if let p = model.phone, p.link == .wifi, p.paired {
                Divider().padding(.leading, 56)
                HStack(spacing: 12) {
                    Badge(symbol: "macbook")
                    VStack(alignment: .leading, spacing: 1) {
                        Text("Let this phone browse this Mac").fontWeight(.medium)
                        Text("Only Desktop, Documents, Downloads, Movies, Music and Pictures.")
                            .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                    Spacer()
                    Toggle("Let this phone browse this Mac", isOn: .init(get: { model.isBrowsable(p) }, set: { model.setBrowsable(p, $0) }))
                        .toggleStyle(.switch).labelsHidden()
                }
                .padding(12)
            }
        }
        .panel()
    }
}

private struct HistoryPanel: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(alignment: .leading, spacing: Space.small) {
            HStack {
                Text("Recent").font(.headline)
                Spacer()
                Button("Clear") { model.history = [] }.buttonStyle(.plain).foregroundStyle(Color.brand)
            }
            VStack(spacing: 0) {
                ForEach(model.history) { s in
                    if s.id != model.history.first?.id { Divider().padding(.leading, 56) }
                    HistoryRow(sent: s)
                }
            }
            .panel()
        }
        .padding(.top, Space.small)
    }
}

private struct HistoryRow: View {
    @EnvironmentObject private var model: Model
    let sent: Model.Sent
    private var received: Bool { sent.received == true }

    var body: some View {
        HStack(spacing: 12) {
            Badge(symbol: !sent.ok ? "exclamationmark" : received ? "arrow.down" : "arrow.up", tint: sent.ok ? .brand : .orange)
            VStack(alignment: .leading, spacing: 1) {
                Text(sent.title).fontWeight(.medium).lineLimit(1).truncationMode(.middle)
                Text(received ? "\(Format.files(sent.files)), \(Format.size(sent.bytes)) from \(sent.phone)"
                    : "\(Format.files(sent.files)), \(Format.size(sent.bytes)) to \(sent.phone), \(sent.folder.isEmpty ? Model.defaultFolder : sent.folder)")
                    .font(.caption).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
            }
            Spacer()
            Text(sent.date, format: .relative(presentation: .named)).font(.caption).foregroundStyle(.secondary)
            if received {
                Button("Show in Finder") { NSWorkspace.shared.activateFileViewerSelecting(sent.paths.map { URL(fileURLWithPath: $0) }) }
                    .disabled(sent.paths.isEmpty)
            } else {
                Button("Send Again") { model.send(sent.paths.map { URL(fileURLWithPath: $0) }, folder: sent.folder) }
                    .disabled(model.phone?.ready != true)
                    .help("Sends to the same folder on the phone chosen on the left. Files already there are skipped.")
            }
        }
        .padding(12)
    }
}

/// Covers the window while files are held over it.
private struct DropHint: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(spacing: Space.small) {
            Image(systemName: "arrow.down").font(.system(size: 40, weight: .bold))
            Text(model.sending ? "Drop to send next" : "Drop to send").font(.system(size: 26, weight: .bold))
        }
        .foregroundStyle(Color.brand)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(.regularMaterial)
        .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(Color.brand, lineWidth: 3).padding(Space.small))
        .allowsHitTesting(false)
    }
}

// MARK: - While sending

private struct SendingPanel: View {
    @EnvironmentObject private var model: Model
    let progress: Progress

    var body: some View {
        VStack(alignment: .leading, spacing: Space.medium) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(title).font(.title3.weight(.semibold))
                    Text(target).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                }
                Spacer()
                Button("Stop") { model.cancel() }.controlSize(.large)
            }
            Text(progress.fraction.map { "\(Int($0 * 100))%" } ?? "Counting files")
                .font(.system(size: progress.fraction == nil ? 34 : 64, weight: .bold))
                .monospacedDigit()
                .frame(height: 70, alignment: .leading)
            Bar(fraction: progress.fraction ?? 0)
            if let note = progress.note {
                Label(note, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
            } else if model.suggestFaster, progress.over == nil {
                Label("Wi-Fi is slow here. Plug in the phone with USB debugging on, and DroidDrop uses the cable too. The phone’s own hotspot may also be faster: the transfer carries on after you switch.",
                      systemImage: "bolt.fill")
                    .foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Stats(items: stats)
            if progress.note == nil { NowMoving(progress: progress, verb: progress.phase == "verify" ? "Checking" : fetching ? "Getting" : "Sending") }
            if progress.phase != "verify" { SpeedGraph(speeds: model.speeds) }
        }
        .padding(Space.large)
        .panel()
    }

    private var title: String {
        switch progress.phase {
        case "verify": return "Checking contents"
        case "repair": return "Repairing files that differ"
        default: return fetching ? "Getting files" : "Sending"
        }
    }

    private var fetching: Bool { model.current?.fetch.isEmpty == false }

    private var target: String {
        if fetching { return "From \(model.phone?.name ?? "the phone") to \(model.current?.to?.lastPathComponent ?? "this Mac")" }
        let folder = model.current?.folder ?? ""
        return "To \(folder.isEmpty ? Model.defaultFolder : folder) on \(model.phone?.name ?? "the phone")"
    }

    private var stats: [Stat] {
        let p = progress
        if p.phase == "verify" {
            let left = Double(p.bytesToCheck - p.bytesChecked), going = p.bytesPerSec >= 1000
            return [Stat("Speed", going ? "\(Format.size(Int64(p.bytesPerSec)))/s" : "–"),
                    Stat("Time left", going && left > 0 ? Format.time(left / p.bytesPerSec) : "–"),
                    Stat("Files", p.filesChecked.formatted(), of: p.filesToCheck.formatted()),
                    Stat("Size", Format.size(p.bytesChecked), of: Format.size(p.bytesToCheck))]
        }
        let moving = p.bytesPerSec >= 1000 && p.note == nil
        let left = Double(p.bytesFound - p.bytesMoved)
        return [Stat("Speed", moving ? "\(Format.size(Int64(p.bytesPerSec)))/s" : "–"),
                Stat("Time left", moving && !p.scanning && left > 0 ? Format.time(left / p.bytesPerSec) : "–"),
                Stat("Files", (p.filesDone + p.filesSkipped).formatted(), of: p.scanning ? nil : p.filesFound.formatted()),
                Stat("Size", Format.size(p.bytesMoved), of: p.scanning ? nil : Format.size(p.bytesFound))]
    }
}

/// Which files are moving right now, and how far each one is.
private struct NowMoving: View {
    let progress: Progress
    let verb: String
    var small = false

    var body: some View {
        if let title = progress.atOnce(verb), let files = progress.active {
            VStack(alignment: .leading, spacing: small ? 5 : Space.small) {
                Text(title).font(.caption).foregroundStyle(.secondary).monospacedDigit()
                ForEach(Array(files.enumerated()), id: \.offset) { _, f in
                    VStack(spacing: small ? 2 : 4) {
                        HStack(spacing: 12) {
                            Text(f.name).lineLimit(1).truncationMode(.middle)
                            Spacer(minLength: 0)
                            Text("\(Format.size(f.done)) of \(Format.size(f.size))").monospacedDigit().foregroundStyle(.secondary).lineLimit(1).layoutPriority(1)
                        }
                        .font(small ? .caption : .callout)
                        Bar(fraction: f.size > 0 ? Double(f.done) / Double(f.size) : 1, height: small ? 3 : 4)
                    }
                    .help(f.path)
                    .accessibilityElement(children: .combine)
                }
            }
        }
    }
}

private struct Bar: View {
    let fraction: Double
    var height: CGFloat = 10
    @Environment(\.accessibilityReduceMotion) private var still

    var body: some View {
        GeometryReader { g in
            Capsule().fill(Color.primary.opacity(0.08))
                .overlay(alignment: .leading) {
                    Capsule().fill(Color.brand).frame(width: fraction > 0 ? max(g.size.width * fraction, height) : 0)
                }
        }
        .frame(height: height)
        .animation(still ? nil : .linear(duration: 0.25), value: fraction)
        .accessibilityElement()
        .accessibilityLabel("Progress")
        .accessibilityValue(Text(fraction, format: .percent.precision(.fractionLength(0))))
    }
}

private struct Stat: Identifiable {
    let label, value: String
    let total: String?
    var id: String { label }

    init(_ label: String, _ value: String, of total: String? = nil) {
        self.label = label
        self.value = value
        self.total = total
    }
}

/// Equal columns, so numbers do not push each other around as they change.
private struct Stats: View {
    let items: [Stat]

    var body: some View {
        HStack(alignment: .top, spacing: Space.medium) {
            ForEach(items) { s in
                VStack(alignment: .leading, spacing: 2) {
                    Text(s.label).font(.caption).foregroundStyle(.secondary)
                    Text(s.value).font(.title3.weight(.semibold)).monospacedDigit().lineLimit(1).minimumScaleFactor(0.75)
                    if let t = s.total { Text("of \(t)").font(.caption).monospacedDigit().foregroundStyle(.secondary) }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityElement(children: .combine)
            }
        }
    }
}

private struct SpeedGraph: View {
    let speeds: [Double]

    var body: some View {
        let top = max(speeds.max() ?? 0, 1)
        VStack(spacing: 6) {
            HStack {
                Text("Last 30 seconds")
                Spacer()
                if top > 1000 { Text("Peak \(Format.size(Int64(top)))/s").monospacedDigit() }
            }
            .font(.caption).foregroundStyle(.secondary)
            graph(top)
        }
        .accessibilityHidden(true)
    }

    private func graph(_ top: Double) -> some View {
        Canvas { context, size in
            guard speeds.count > 1 else { return }
            // Always spans half a minute, with the newest value at the right.
            let step = size.width / 119
            let start = size.width - CGFloat(speeds.count - 1) * step
            var line = Path()
            for (i, v) in speeds.enumerated() {
                let p = CGPoint(x: start + CGFloat(i) * step, y: size.height - 2 - CGFloat(v / top) * (size.height - 4))
                if i == 0 { line.move(to: p) } else { line.addLine(to: p) }
            }
            var area = line
            area.addLine(to: CGPoint(x: size.width, y: size.height))
            area.addLine(to: CGPoint(x: start, y: size.height))
            area.closeSubpath()
            context.fill(area, with: .color(.brand.opacity(0.15)))
            context.stroke(line, with: .color(.brand), style: .init(lineWidth: 2, lineJoin: .round))
        }
        .frame(height: 72)
        .overlay(alignment: .bottom) { Rectangle().fill(Color.hairline).frame(height: 1) }
    }
}

private struct QueueRow: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        HStack(spacing: 12) {
            Badge(symbol: "plus")
            Text(model.waiting.isEmpty ? "Drop more files to send them next" : "\(model.waiting.count) more waiting").fontWeight(.medium)
            Spacer()
            Button("Add Files") { model.choose() }
        }
        .padding(12)
        .panel()
    }
}

// MARK: - Afterwards

private struct ResultPanel: View {
    @EnvironmentObject private var model: Model
    let progress: Progress
    /// One bar, for above the file browser. The card's heading always takes its full height, which macOS also
    /// measures at no width at all, so there it would push the window's contents up under the title bar.
    var small = false

    var body: some View {
        if small { bar } else { card }
    }

    private var bar: some View {
        HStack(spacing: 12) {
            Image(systemName: "exclamationmark.triangle.fill").font(.title2).foregroundStyle(.orange).accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text("\(title), \(Format.size(progress.bytesDone)) \(fetched ? "saved" : "sent")").fontWeight(.semibold).lineLimit(1)
                if let detail { Text(detail).font(.callout).foregroundStyle(.secondary).lineLimit(2).help(detail) }
            }
            Spacer(minLength: 0)
            Button("Try Again") { model.sendAgain() }.disabled(model.phone?.ready != true)
            Button("Close") { model.dismissResult() }
        }
        .padding(12)
        .background(Color.panel)
    }

    private var card: some View {
        VStack(alignment: .leading, spacing: Space.medium) {
            HStack(spacing: Space.medium) {
                Image(systemName: progress.ok ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                    .font(.system(size: 40)).foregroundStyle(progress.ok ? Color.brand : .orange).accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 2) {
                    Text(title).font(.system(size: 26, weight: .bold))
                    if let detail { Text(detail).foregroundStyle(.secondary).textSelection(.enabled) }
                }
                .fixedSize(horizontal: false, vertical: true)
            }
            Stats(items: stats)
            HStack {
                if progress.ok {
                    Button("Done") { model.dismissResult() }.buttonStyle(MainButton())
                    if fetched { Button("Show in Finder") { NSWorkspace.shared.activateFileViewerSelecting((progress.paths ?? []).map { URL(fileURLWithPath: $0) }) }.controlSize(.large) }
                } else {
                    Button("Try Again") { model.sendAgain() }.buttonStyle(MainButton()).disabled(model.phone?.ready != true)
                    Button("Close") { model.dismissResult() }.controlSize(.large)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Space.large)
        .panel()
    }

    private var title: String {
        let p = progress
        if p.ok { return p.filesDone == 0 ? "Everything was already there" : "\(Format.files(p.filesDone)) \(fetched ? "saved" : "sent")" }
        return p.message == nil ? "\(Format.files(p.filesFailed)) not \(fetched ? "saved" : "sent")" : "The transfer stopped"
    }

    private var fetched: Bool { model.current?.fetch.isEmpty == false }

    private var detail: String? {
        if progress.message?.hasPrefix("stopped") == true { return "Try again to carry on. Files that arrived are skipped." }
        if let m = progress.message { return m }
        if !progress.ok { return "Try again to get the rest. Files that arrived are skipped." }
        return progress.filesChecked > 0 ? "Every file matches the copy on your Mac." : nil
    }

    private var stats: [Stat] {
        let p = progress
        var s = [Stat("Sent", Format.size(p.bytesDone))]
        if p.bytesDone > 0 { s.append(Stat("Average speed", "\(Format.size(Int64(p.bytesPerSec)))/s")) }
        if p.filesSkipped > 0 { s.append(Stat("Already there", Format.files(p.filesSkipped))) }
        if p.filesRepaired > 0 { s.append(Stat("Repaired", Format.files(p.filesRepaired))) }
        if p.filesFailed > 0 && p.message != nil { s.append(Stat("Failed", Format.files(p.filesFailed))) }
        return s
    }
}

private struct FailurePanel: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(alignment: .leading, spacing: Space.small) {
            Text("Problems").font(.headline)
            LazyVStack(alignment: .leading, spacing: 0) {
                ForEach(model.failures) { f in
                    if f.id != model.failures.first?.id { Divider().padding(.leading, 12) }
                    VStack(alignment: .leading, spacing: 1) {
                        Text((f.path as NSString).lastPathComponent).fontWeight(.medium).lineLimit(1).truncationMode(.middle)
                        Text(f.reason).font(.caption).foregroundStyle(.secondary)
                    }
                    .help(f.path)
                    .padding(12)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .panel()
        }
    }
}

// MARK: - No phone yet

private struct SetupGuide: View {
    @EnvironmentObject private var model: Model

    var body: some View {
        VStack(alignment: .leading, spacing: Space.medium) {
            VStack(alignment: .leading, spacing: 6) {
                Text("Connect your Android phone").font(.system(size: 26, weight: .bold))
                Text("It shows up on the left as soon as it is ready.").font(.title3).foregroundStyle(.secondary)
            }
            .padding(.bottom, Space.small)
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .top, spacing: Space.medium) { usb(tall: true).frame(minWidth: 300); wifi(tall: true).frame(minWidth: 300) }
                    .fixedSize(horizontal: false, vertical: true)
                VStack(spacing: Space.medium) { usb(tall: false); wifi(tall: false) }
            }
        }
    }

    private func usb(tall: Bool) -> some View {
        Method(tall: tall, symbol: "cable.connector", title: "USB cable", about: "The fastest way. Nothing to install on the phone.", steps: [
            "In Settings, open About phone and tap Build number seven times.",
            "In Developer options, turn on USB debugging.",
            "Plug in the phone and tap Allow on its screen.",
        ]) { EmptyView() }
    }

    private func wifi(tall: Bool) -> some View {
        Method(tall: tall, symbol: "wifi", title: "Wi-Fi or hotspot", about: "No cable. Needs the DroidDrop app on the phone.", steps: [
            "Open DroidDrop on the phone and turn on receiving.",
            "Tap Pair a computer to get a code.",
            "Enter the code here.",
        ]) {
            Button("Enter Code") { model.pairHost = ""; model.showPairing = true }.buttonStyle(MainButton())
        }
    }
}

private struct Method<Action: View>: View {
    let tall: Bool
    let symbol, title, about: String
    let steps: [String]
    @ViewBuilder let action: Action

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Badge(symbol: symbol)
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.title3.weight(.semibold))
                Text(about).foregroundStyle(.secondary)
            }
            ForEach(Array(steps.enumerated()), id: \.offset) { i, step in
                HStack(alignment: .firstTextBaseline, spacing: Space.small) {
                    Text("\(i + 1)").font(.body.weight(.semibold)).monospacedDigit().foregroundStyle(Color.brand).frame(width: 12)
                    Text(step)
                }
            }
            action
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, maxHeight: tall ? .infinity : nil, alignment: .topLeading)
        .padding(Space.large)
        .panel()
    }
}
