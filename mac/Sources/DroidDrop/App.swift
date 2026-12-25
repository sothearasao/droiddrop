import SwiftUI

@main
struct DroidDropApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @StateObject private var model = Model()

    var body: some Scene {
        Window("DroidDrop", id: "main") {
            ContentView()
                .environmentObject(model)
                .frame(minWidth: 700, minHeight: 480)
                .tint(.brand)
                .onAppear { model.start() }
        }
        .defaultSize(width: 1120, height: 680)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("Send Files…") { model.choose() }.keyboardShortcut("o")
            }
            CommandGroup(replacing: .help) {
                Link("DroidDrop Website", destination: URL(string: "https://sothearasao.github.io/droiddrop/")!)
                Link("Support DroidDrop", destination: Links.support)
            }
        }
        MenuBarExtra("DroidDrop", systemImage: "arrow.down.circle") { TrayMenu().environmentObject(model) }
    }
}

private struct TrayMenu: View {
    @EnvironmentObject private var model: Model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        ForEach(model.phones.filter(\.paired)) { Text("\($0.name): \($0.note)") }
        if model.phones.filter(\.paired).isEmpty { Text("No phone connected") }
        Divider()
        Button("Open DroidDrop") { openWindow(id: "main"); NSApp.activate(ignoringOtherApps: true) }
        Button("Show Received Files") {
            try? FileManager.default.createDirectory(at: Model.inbox, withIntermediateDirectories: true)
            NSWorkspace.shared.open(Model.inbox)
        }
        Link("Support DroidDrop", destination: Links.support)
        Divider()
        Button("Quit DroidDrop") { NSApp.terminate(nil) }
    }
}
