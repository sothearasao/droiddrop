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
