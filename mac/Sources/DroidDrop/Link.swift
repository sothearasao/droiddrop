import Foundation

/// Keeps the engine connected to one paired phone, to receive files and know its state.
@MainActor
final class PhoneLink {
    let id: String
    let browse: Bool
    private var process: Process?
    private var input: Pipe? // the engine stops when this closes, even if the app crashes
    private var stopped = false

    init(id: String, browse: Bool, onEvent: @escaping @MainActor (Progress) -> Void) {
        self.id = id
        self.browse = browse
        Task {
            while !stopped {
                await run(onEvent)
                try? await Task.sleep(nanoseconds: 3_000_000_000)
            }
        }
    }

    private func run(_ onEvent: @escaping @MainActor (Progress) -> Void) async {
        let p = Process(), out = Pipe(), keep = Pipe()
        p.executableURL = Engine.binary
        p.arguments = ["link", "--until-eof", "--wifi", id] + (browse ? ["--browse"] : [])
        p.standardInput = keep
        p.standardOutput = out
        p.standardError = FileHandle.nullDevice
        guard (try? p.run()) != nil else { return }
        process = p
        input = keep
        for await e in Engine.events(out) { onEvent(e) }
        process = nil
    }

    func stop() {
        stopped = true
        process?.terminate()
        input = nil
    }
}
