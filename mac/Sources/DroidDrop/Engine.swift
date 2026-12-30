import Foundation

/// One phone in the list, on USB or Wi-Fi.
struct Phone: Identifiable, Equatable, Hashable {
    enum Link: Hashable { case usb, wifi }
    var id: String
    var name: String
    var link: Link
    var host = ""
    var paired = true
    var ready: Bool
    var note: String

    /// The person disconnected it, so DroidDrop leaves it alone.
    var isDisconnected: Bool { paired && note == Self.disconnected }
    static let disconnected = "Disconnected"
    /// Android running in a window on this Mac.
    var isEmulator: Bool { id.hasPrefix("emulator-") }
    /// adb reaches it over the network, not a cable.
    var isWireless: Bool { link == .usb && (id.contains(":") || id.contains("._adb")) }
    var onCable: Bool { link == .usb && !isWireless }
    /// A paired phone on Wi-Fi is forgotten instead.
    var canHide: Bool { link == .usb || !paired }
}

/// A progress line from the engine.
struct Progress: Decodable, Equatable {
    var type = "progress"
    var job: String?
    var state: String?
    var paths: [String]?
    var message: String?
    var path: String?
    var filesFound = 0
    var bytesFound: Int64 = 0
    var filesDone = 0
    var filesSkipped = 0
    var filesFailed = 0
    var bytesDone: Int64 = 0
    var bytesSkipped: Int64 = 0
    var bytesPerSec = 0.0
    var scanning = true
    var ok = false
    var phase = "send"
    var note: String?
    var filesChecked = 0
    var filesToCheck = 0
    var bytesChecked: Int64 = 0
    var bytesToCheck: Int64 = 0
    var filesRepaired = 0
    var active: [Active]?
    var streams: Int?
    /// "both" when Wi-Fi and the cable are used together, or "usb" when Wi-Fi is gone.
    var over: String?

    /// A file on the move right now.
    struct Active: Decodable, Equatable {
        let path: String
        let size: Int64
        let done: Int64
        var name: String { (path as NSString).lastPathComponent }
    }
}

extension Progress {
    var bytesMoved: Int64 { bytesDone + bytesSkipped }

    /// How many files move at the same time, such as "Sending 4 files at once".
    func atOnce(_ verb: String) -> String? {
        guard let files = active?.count, files > 0 else { return nil }
        let n = max(streams ?? 0, files), what = files == 1 ? "1 file" : "\(files) files"
        let way = over == "both" ? ", using Wi-Fi and USB" : over == "usb" ? ", using USB" : ""
        if n > files { return "\(verb) \(what) over \(n) connections" + way }
        return "\(verb) \(what)" + (n > 1 ? " at once" : "") + way
    }

    /// How far along the current step is, or nil while files are still being counted.
    var fraction: Double? {
        let (done, total) = phase == "verify" ? (bytesChecked, bytesToCheck) : (bytesMoved, scanning ? 0 : bytesFound)
        return total > 0 ? min(max(Double(done) / Double(total), 0), 1) : nil
    }
}

extension Progress {
    /// A link's own events have few fields, so missing ones keep their defaults.
    static func decode(_ line: String) -> Progress? {
        struct Link: Decodable { let type: String; let state: String }
        let data = Data(line.utf8)
        if let p = try? JSONDecoder().decode(Progress.self, from: data) { return p }
        guard let l = try? JSONDecoder().decode(Link.self, from: data) else { return nil }
        var p = Progress(type: l.type)
        p.state = l.state
        return p
    }
}

struct EngineError: LocalizedError {
    let errorDescription: String?
}

/// Runs the Go program inside the app bundle, which does the actual sending.
enum Engine {
    static var binary: URL {
        if let p = ProcessInfo.processInfo.environment["DROIDDROP_ENGINE"] { return URL(fileURLWithPath: p) }
        return Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/droiddrop")
    }

    static func run(_ args: [String]) async throws -> Data {
        try await Task.detached {
            let p = Process(), out = Pipe(), err = Pipe()
            p.executableURL = binary
            p.arguments = args
            p.standardInput = FileHandle.nullDevice
            p.standardOutput = out
            p.standardError = err
            try p.run()
            // Output here is far below the pipe's size, so reading in turn cannot block.
            let data = out.fileHandleForReading.readDataToEndOfFile()
            let message = String(decoding: err.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
            p.waitUntilExit()
            guard p.terminationStatus == 0 else {
                let text = message.trimmingCharacters(in: .whitespacesAndNewlines)
                throw EngineError(errorDescription: text.hasPrefix("error: ") ? String(text.dropFirst(7)) : text)
            }
            return data
        }.value
    }

    private static func usbNote(_ serial: String) -> String {
        Phone(id: serial, name: "", link: .usb, ready: true, note: "").isWireless ? "Wireless debugging" : "USB"
    }

    static func phones() async throws -> (phones: [Phone], usbProblem: String?) {
        struct Reply: Decodable {
            struct USB: Decodable { let serial, model, state: String }
            struct WiFi: Decodable { let id, name, host, state: String; let paired, online: Bool }
            let usb: [USB]
            let wifi: [WiFi]
            let usbError: String?
        }
        let r = try JSONDecoder().decode(Reply.self, from: await run(["devices", "--json", "--quick"]))
        let usb = r.usb.map { d in
            Phone(id: d.serial, name: d.model, link: .usb, ready: d.state == "device",
                  note: d.state == "device" ? (d.serial.hasPrefix("emulator-") ? "Emulator on this Mac" : usbNote(d.serial)) : d.state == "unauthorized" ? "Allow USB debugging on the phone" : "USB, \(d.state)")
        }
        let wifi = r.wifi.map { d in
            Phone(id: d.id, name: d.name, link: .wifi, host: d.host, paired: d.paired, ready: d.paired && d.online,
                  note: d.paired ? "Wi-Fi" : "Wi-Fi, not paired")
        }
        // The same phone may be here twice, and its own app is the better way.
        return (usb.filter { !$0.isWireless } + wifi + usb.filter(\.isWireless), r.usbError)
    }

    /// Lists the folders inside a folder of the phone's shared storage. "" is the top.
    static func folders(on phone: Phone, in path: String) async throws -> [String] {
        try JSONDecoder().decode([String].self, from: await run(["folders"] + target(phone) + ["--json", "--", path]))
    }

    static func files(on phone: Phone, in path: String) async throws -> Listing {
        try JSONDecoder().decode(Listing.self, from: await run(["ls"] + target(phone) + ["--json", "--space", "--", path]))
    }

    private static func target(_ phone: Phone) -> [String] { [phone.link == .usb ? "--usb" : "--wifi", phone.id] }

    /// Starts a transfer. An empty folder means the default one. Lines arrive on the main actor, and the stream ends when the engine exits.
    static func send(_ files: [URL], to phone: Phone, folder: String, verify: Bool, notUSB: [String] = []) throws -> (Process, AsyncStream<Progress>) {
        let leave = phone.link == .wifi && !notUSB.isEmpty ? ["--not-usb", notUSB.joined(separator: ",")] : []
        return try start(["send"] + target(phone) + ["--json", "--dest", folder] + leave + (verify ? ["--verify"] : []) + ["--"] + files.map(\.path))
    }

    /// Fetches files and folders from the phone into a folder on the Mac.
    static func get(_ paths: [String], from phone: Phone, to folder: URL) throws -> (Process, AsyncStream<Progress>) {
        try start(["get"] + target(phone) + ["--json", "--to", folder.path, "--"] + paths)
    }

    private static func start(_ args: [String]) throws -> (Process, AsyncStream<Progress>) {
        let p = Process(), out = Pipe()
        p.executableURL = binary
        p.arguments = args
        p.standardInput = FileHandle.nullDevice
        p.standardOutput = out
        p.standardError = FileHandle.nullDevice
        try p.run()
        return (p, events(out))
    }

    /// Each program is read on a thread of its own. FileHandle's own line reader waits on one thread for
    /// all of them, so a link with nothing to say would hold back the progress of every transfer.
    static func events(_ out: Pipe) -> AsyncStream<Progress> {
        AsyncStream<Progress> { c in
            let thread = Thread {
                let from = out.fileHandleForReading
                var rest = Data()
                while case let some = from.availableData, !some.isEmpty {
                    rest.append(some)
                    while let end = rest.firstIndex(of: 10) {
                        if let e = Progress.decode(String(decoding: rest[..<end], as: UTF8.self)) { c.yield(e) }
                        rest = Data(rest[(end + 1)...])
                    }
                }
                c.finish()
            }
            thread.name = "engine output"
            thread.start()
        }
    }
}
