import SwiftUI

@MainActor
private final class FolderBrowser: ObservableObject {
    let phone: Phone
    @Published var path: String
    @Published var names: [String] = []
    @Published var picked: String?
    @Published var newName = ""
    @Published var problem: String?
    @Published var loading = false

    init(phone: Phone, path: String) {
        self.phone = phone
        self.path = path
    }

    func open(_ next: String) {
        path = next
        picked = nil
        problem = nil
        names = []
        loading = true
        Task {
            do {
                let found = try await Engine.folders(on: phone, in: next)
                if path == next { names = found }
            } catch {
                if path == next { problem = error.localizedDescription }
            }
            if path == next { loading = false }
        }
    }

    func join(_ name: String) -> String { path.isEmpty ? name : path + "/" + name }

    var parent: String { path.split(separator: "/").dropLast().joined(separator: "/") }

    var newNameIsValid: Bool {
        let n = newName.trimmingCharacters(in: .whitespaces)
        return !n.isEmpty && !n.hasPrefix(".") && !n.contains("/")
    }

    /// The folder selected in the list, or else the one that is open.
    var choice: String { picked.map(join) ?? path }
}

struct FolderSheet: View {
    @EnvironmentObject private var model: Model
    @Environment(\.dismiss) private var dismiss
    @StateObject private var browser: FolderBrowser

    init(phone: Phone, path: String) {
        _browser = StateObject(wrappedValue: FolderBrowser(phone: phone, path: path))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Choose a folder on \(browser.phone.name)").font(.title3.bold())
            HStack {
                Button { browser.open(browser.parent) } label: { Image(systemName: "chevron.left") }
                    .disabled(browser.path.isEmpty).help("Back").accessibilityLabel("Back")
                Text(browser.path.isEmpty ? "Phone storage" : browser.path).lineLimit(1).truncationMode(.head)
                Spacer()
                if browser.loading { ProgressView().controlSize(.small) }
            }
            List(browser.names, id: \.self, selection: $browser.picked) { name in
                Label(name, systemImage: "folder.fill").listItemTint(.brand)
            }
            .contextMenu(forSelectionType: String.self) { _ in } primaryAction: { names in
                if let n = names.first { browser.open(browser.join(n)) }
            }
            .overlay {
                if let p = browser.problem { Text(p).foregroundStyle(.red).multilineTextAlignment(.center).padding() }
                else if browser.names.isEmpty && !browser.loading { Text("No folders in here").foregroundStyle(.secondary) }
            }
            HStack {
                TextField("New folder", text: $browser.newName, prompt: Text("New folder name")).labelsHidden()
                Button("Use New Folder") {
                    choose(browser.join(browser.newName.trimmingCharacters(in: .whitespaces)))
                }
                .disabled(!browser.newNameIsValid)
            }
            Text("Double-click a folder to open it. A folder you send goes inside the chosen one, or fills it if both have the same name. Files already in the chosen folder are replaced if they have the same name but a different size or date.")
                .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            HStack {
                Button("Use Default") { choose("") }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Choose") { choose(browser.choice) }
                    .keyboardShortcut(.defaultAction)
                    .disabled(browser.choice.isEmpty)
            }
        }
        .padding(20)
        .frame(width: 460, height: 480)
        .onAppear { browser.open(browser.path) }
    }

    private func choose(_ folder: String) {
        model.folder = folder
        dismiss()
    }
}

@MainActor
private final class PairForm: ObservableObject {
    @Published var host: String
    @Published var code = ""
    @Published var problem: String?
    @Published var busy = false

    init(host: String) { self.host = host }
}

struct PairSheet: View {
    @EnvironmentObject private var model: Model
    @Environment(\.dismiss) private var dismiss
    @StateObject private var form: PairForm

    init(host: String) { _form = StateObject(wrappedValue: PairForm(host: host)) }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Pair over Wi-Fi").font(.title3.bold())
            Text("Open DroidDrop on the phone, turn on receiving, and tap “Pair a computer”. Both devices must be on the same Wi-Fi network, or the Mac on the phone’s hotspot.")
                .fixedSize(horizontal: false, vertical: true)
            Form {
                TextField("Phone address", text: $form.host, prompt: Text("192.168.1.20"))
                TextField("Code", text: $form.code, prompt: Text("ABCD-EFGH")).font(.body.monospaced())
            }
            if let problem = form.problem { Text(problem).foregroundStyle(.red).fixedSize(horizontal: false, vertical: true) }
            HStack {
                if form.busy { ProgressView().controlSize(.small) }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Pair") {
                    form.busy = true
                    form.problem = nil
                    Task {
                        form.problem = await model.pair(host: form.host.trimmingCharacters(in: .whitespaces), code: form.code)
                        form.busy = false
                        if form.problem == nil { dismiss() }
                    }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(form.busy || form.host.isEmpty || form.code.isEmpty)
            }
        }
        .padding(20)
        .frame(width: 400)
    }
}
