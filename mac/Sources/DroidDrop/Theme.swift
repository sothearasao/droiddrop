import AppKit
import SwiftUI

// One accent (the green of the app icon), one panel, one spacing scale.

enum Links {
    static let support = URL(string: "https://ko-fi.com/saosotheara")!
}

enum Space {
    static let small: CGFloat = 8, medium: CGFloat = 16, large: CGFloat = 24
}

extension Color {
    static let brand = Color(nsColor: NSColor(name: nil) { appearance in
        appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            ? NSColor(srgbRed: 0.27, green: 0.76, blue: 0.62, alpha: 1)
            : NSColor(srgbRed: 0.12, green: 0.44, blue: 0.36, alpha: 1)
    })
    static let panel = Color(nsColor: .controlBackgroundColor)
    static let hairline = Color(nsColor: .separatorColor)
}

extension View {
    /// The one container style, used for every group of content.
    func panel() -> some View {
        background(RoundedRectangle(cornerRadius: 12, style: .continuous).fill(Color.panel))
            .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(Color.hairline))
    }
}

/// The main action. There is at most one on screen.
struct MainButton: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View { Face(configuration: configuration) }

    private struct Face: View {
        let configuration: Configuration
        @Environment(\.isEnabled) private var enabled
        @Environment(\.colorScheme) private var scheme
        @StateObject private var hover = Hover()

        var body: some View {
            configuration.label
                .font(.body.weight(.semibold))
                .foregroundStyle(scheme == .dark ? Color.black : Color.white)
                .padding(.horizontal, 20)
                .frame(height: 36)
                .background(RoundedRectangle(cornerRadius: 9, style: .continuous).fill(Color.brand))
                .brightness(configuration.isPressed ? -0.08 : hover.on ? 0.05 : 0)
                .opacity(enabled ? 1 : 0.4)
                .onHover { hover.on = $0 }
        }
    }
}

final class Hover: ObservableObject {
    @Published var on = false
}

/// An icon in a tinted square, as used in rows.
struct Badge: View {
    let symbol: String
    var tint = Color.brand

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: 15, weight: .semibold))
            .foregroundStyle(tint)
            .frame(width: 32, height: 32)
            .background(RoundedRectangle(cornerRadius: 8, style: .continuous).fill(tint.opacity(0.14)))
            .accessibilityHidden(true)
    }
}

enum Format {
    private static let sizes: ByteCountFormatter = {
        let f = ByteCountFormatter()
        f.countStyle = .file
        f.allowsNonnumericFormatting = false // no "Zero KB"
        return f
    }()
    static func size(_ n: Int64) -> String { sizes.string(fromByteCount: n) }
    static func files(_ n: Int) -> String { n == 1 ? "1 file" : "\(n.formatted()) files" }

    static func time(_ seconds: Double) -> String {
        let f = DateComponentsFormatter()
        f.unitsStyle = .abbreviated
        f.maximumUnitCount = 2
        return f.string(from: max(seconds, 1)) ?? "–"
    }
}
