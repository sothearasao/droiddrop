import AppKit

final class AppDelegate: NSObject, NSApplicationDelegate {
    static weak var model: Model?

    // Stays in the menu bar, so the phone can send at any time.
    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { false }

    func applicationWillTerminate(_ note: Notification) {
        MainActor.assumeIsolated { Self.model?.stopLinks() }
    }

    func applicationShouldTerminate(_ app: NSApplication) -> NSApplication.TerminateReply {
        MainActor.assumeIsolated {
            guard let model = Self.model, model.sending else { return .terminateNow }
            let a = NSAlert()
            a.messageText = "Stop the transfer and quit?"
            a.informativeText = "Files already sent stay on the phone. Send again later to carry on."
            a.addButton(withTitle: "Quit")
            a.addButton(withTitle: "Keep Sending")
            guard a.runModal() == .alertFirstButtonReturn else { return .terminateCancel }
            model.cancel()
            return .terminateNow
        }
    }
}
