// Run by scripts/mac-test.sh, since the Command Line Tools have no XCTest.
import Foundation

func start(_ script: String) -> Pipe {
    let p = Process(), out = Pipe()
    p.executableURL = URL(fileURLWithPath: "/bin/sh")
    p.arguments = ["-c", script]
    p.standardOutput = out
    try! p.run()
    return out
}
func check(_ ok: Bool, _ what: String) {
    print(ok ? "ok: \(what)" : "FAIL: \(what)")
    if !ok { exit(1) }
}

// A phone that is connected but has nothing to say must not hold back a transfer's progress.
let link = Engine.events(start("echo '{\"type\":\"link\",\"state\":\"connected\"}'; exec sleep 30"))
var heard = link.makeAsyncIterator()
let state = await heard.next()?.state
check(state == "connected", "hears from the link")
let began = Date()
var seen: [Int64] = [], first = 99.0
for await e in Engine.events(start("for i in 1 2 3; do printf '{\"type\":\"progress\",\"filesFound\":9,\"bytesFound\":9,\"filesDone\":0,\"filesSkipped\":0,\"filesFailed\":0,\"bytesDone\":'$i',\"bytesSkipped\":0,\"bytesPerSec\":1,\"scanning\":false,\"ok\":false,\"phase\":\"send\",\"filesChecked\":0,\"filesToCheck\":0,\"bytesChecked\":0,\"bytesToCheck\":0,\"filesRepaired\":0}\\n'; sleep 0.3; done")) {
    if seen.isEmpty { first = Date().timeIntervalSince(began) }
    seen.append(e.bytesDone)
}
check(seen == [1, 2, 3], "every progress line arrives")
check(first < 1, "progress is not held back by a silent link (first after \(String(format: "%.2f", first)) s)")

// The phone in use only changes when somebody chooses another, or it is gone.
let off = Phone(id: "wifi", name: "Mine", link: .wifi, ready: false, note: "")
let on = Phone(id: "wifi", name: "Mine", link: .wifi, ready: true, note: "")
let cable = Phone(id: "usb", name: "Mine", link: .usb, ready: true, note: "")
let fake = Phone(id: "emulator-5554", name: "sdk", link: .usb, ready: true, note: "")
check(Model.pick(from: [fake, off], chosen: "wifi", now: "wifi") == "wifi", "a chosen phone stays when it is not ready")
check(Model.pick(from: [cable, on], chosen: nil, now: "wifi") == "wifi", "a phone in use stays when another is ready too")
check(Model.pick(from: [cable, off], chosen: nil, now: "wifi") == "usb", "a ready phone is picked when nobody chose")
check(Model.pick(from: [fake, off], chosen: nil, now: nil) == "wifi", "a real phone comes before an emulator")
check(Model.pick(from: [fake], chosen: "usb", now: "usb") == "emulator-5554", "another is picked when the phone is gone")
check(Model.pick(from: [fake, cable], chosen: "usb", now: "emulator-5554") == "usb", "a chosen phone is used again when it is back")
check(Model.pick(from: [], chosen: "usb", now: "usb") == nil, "nothing is picked from an empty list")
check(cable.canHide && fake.canHide && !on.canHide, "every phone can be hidden or forgotten")

// A right-click always offers something that fits the phone.
let stranger = Phone(id: "new", name: "New", link: .wifi, paired: false, ready: false, note: "")
check(Model.actions(for: cable) == [.send, .browse, .folder, .disconnect, .hide], "menu of a USB phone")
check(Model.actions(for: on) == [.send, .browse, .folder, .disconnect, .forget], "menu of a Wi-Fi phone")
check(Model.actions(for: fake).last == .hideEmulator && Model.actions(for: stranger) == [.pair, .hide], "menu of an emulator and a new phone")
await MainActor.run {
    let m = Model()
    check(m.can(.send, on) && !m.can(.send, off) && m.can(.forget, off), "files need a connected phone")
    m.perform(.forget, on)
    check(m.forgetting == on, "asks before it forgets a phone")
    m.sending = true
    check(Model.actions(for: on).allSatisfy { !m.can($0, on) }, "nothing changes during a transfer")
}

var moving = Progress.decode("{\"type\":\"progress\",\"filesFound\":1,\"bytesFound\":9,\"filesDone\":0,\"filesSkipped\":0,\"filesFailed\":0,\"bytesDone\":1,\"bytesSkipped\":0,\"bytesPerSec\":1,\"scanning\":false,\"ok\":false,\"phase\":\"send\",\"filesChecked\":0,\"filesToCheck\":0,\"bytesChecked\":0,\"bytesToCheck\":0,\"filesRepaired\":0,\"active\":[{\"path\":\"a\",\"size\":9,\"done\":1}],\"streams\":6,\"over\":\"both\"}")!
check(moving.atOnce("Sending") == "Sending 1 file over 6 connections, using Wi-Fi and USB", "says that the cable is used too")
moving.over = nil
check(moving.atOnce("Sending") == "Sending 1 file over 6 connections", "says nothing about the cable otherwise")
let left = Phone(id: "wifi", name: "Mine", link: .wifi, ready: false, note: Phone.disconnected)
check(Model.actions(for: left).contains(.connect) && !Model.actions(for: left).contains(.disconnect), "a disconnected phone can be connected")

for (id, wireless) in [("adb-3B66-x._adb-tls-connect._tcp", true), ("192.168.1.5:5555", true), ("3B66B700", false), ("emulator-5554", false)] {
    check(Phone(id: id, name: "", link: .usb, ready: true, note: "").isWireless == wireless, "\(id) is \(wireless ? "" : "not ")wireless")
}

// One phone, one entry.
let app = Phone(id: "a", name: "Mine", link: .wifi, host: "10.0.0.9:47474", ready: true, note: "")
let appOff = Phone(id: "a", name: "Mine", link: .wifi, host: "10.0.0.9:47474", ready: false, note: "")
let tls = Phone(id: "adb-3B-x._adb-tls-connect._tcp", name: "PYF", link: .usb, ready: true, note: "")
let byAddress = Phone(id: "10.0.0.9:5555", name: "PYF", link: .usb, ready: true, note: "")
let elsewhere = Phone(id: "10.0.0.7:5555", name: "Other", link: .usb, ready: true, note: "")
check(Model.doubles(in: [app, tls]) == [tls.id] && Model.doubles(in: [app, byAddress]) == [byAddress.id], "wireless debugging of the same phone is a double")
check(Model.doubles(in: [app, elsewhere]).isEmpty && Model.doubles(in: [appOff, tls]).isEmpty && Model.doubles(in: [tls]).isEmpty, "another phone, or the only way to one, is not")
check(Model.doubles(in: [app, tls, elsewhere]).isEmpty && Model.doubles(in: [app, cable]).isEmpty, "nor when it is not clear, nor a phone on a cable")
