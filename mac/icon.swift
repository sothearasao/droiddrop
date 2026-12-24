// Draws the app icon into an .iconset folder: swift icon.swift OUT.iconset
import AppKit

let out = CommandLine.arguments[1]
try FileManager.default.createDirectory(atPath: out, withIntermediateDirectories: true)
for (points, scale) in [(16, 1), (16, 2), (32, 1), (32, 2), (128, 1), (128, 2), (256, 1), (256, 2), (512, 1), (512, 2)] {
    let px = points * scale
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px, bitsPerSample: 8, samplesPerPixel: 4,
                               hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    let t = NSAffineTransform()
    t.scale(by: CGFloat(px) / 1024)
    t.concat()
    NSColor(srgbRed: 0x1F / 255, green: 0x6F / 255, blue: 0x5C / 255, alpha: 1).setFill()
    NSBezierPath(roundedRect: NSRect(x: 100, y: 100, width: 824, height: 824), xRadius: 185, yRadius: 185).fill()
    NSColor.white.setFill()
    let arrow = NSBezierPath()
    for (i, p) in [(462, 760), (562, 760), (562, 530), (680, 530), (512, 350), (344, 530), (462, 530)].enumerated() {
        let q = NSPoint(x: p.0, y: p.1)
        if i == 0 { arrow.move(to: q) } else { arrow.line(to: q) }
    }
    arrow.close()
    arrow.fill()
    NSBezierPath(roundedRect: NSRect(x: 312, y: 250, width: 400, height: 56), xRadius: 28, yRadius: 28).fill()
    let name = "icon_\(points)x\(points)\(scale == 2 ? "@2x" : "").png"
    try rep.representation(using: .png, properties: [:])!.write(to: URL(fileURLWithPath: out + "/" + name))
}
