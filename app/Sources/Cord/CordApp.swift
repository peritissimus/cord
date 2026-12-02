import AppKit
import SwiftUI

@main
struct CordApp: App {
    @State private var model = TetherModel()

    init() {
        // Dev aid: `Cord --snapshot out.png` renders the live panel to a PNG and exits.
        let args = CommandLine.arguments
        if let i = args.firstIndex(of: "--snapshot"), i + 1 < args.count {
            let path = args[i + 1]
            let model = _model.wrappedValue
            Task { @MainActor in
                try? await Task.sleep(for: .seconds(6)) // collect a few samples
                let renderer = ImageRenderer(content:
                    PanelView(model: model)
                        .background(Color(nsColor: .windowBackgroundColor))
                        .environment(\.colorScheme, .dark))
                renderer.scale = 2
                if let img = renderer.nsImage, let tiff = img.tiffRepresentation,
                   let rep = NSBitmapImageRep(data: tiff),
                   let png = rep.representation(using: .png, properties: [:]) {
                    try? png.write(to: URL(fileURLWithPath: path))
                }
                exit(0)
            }
        }
    }

    var body: some Scene {
        MenuBarExtra {
            PanelView(model: model)
        } label: {
            MenuBarLabel(status: model.status)
        }
        .menuBarExtraStyle(.window)
    }
}

/// The menu bar item: a cable glyph, plus live download speed while connected.
struct MenuBarLabel: View {
    let status: TetherStatus

    var body: some View {
        HStack(spacing: 4) {
            Image(nsImage: Self.symbol(for: status.state))
            if status.state == .connected {
                Text(Format.compactRate(status.downRate))
                    .monospacedDigit()
            }
        }
    }

    static func symbol(for state: TetherStatus.State) -> NSImage {
        let names: [String]
        switch state {
        case .connected: names = ["cable.connector"]
        case .starting: names = ["arrow.triangle.2.circlepath"]
        case .paused: names = ["pause.circle"]
        case .waiting: names = ["cable.connector.slash", "cable.connector"]
        case .unauthorized, .tetheringMode, .error: names = ["exclamationmark.triangle"]
        }
        for name in names {
            if let img = NSImage(systemSymbolName: name, accessibilityDescription: "Cord") {
                img.isTemplate = true
                return img
            }
        }
        return NSImage()
    }
}

enum Format {
    static func bytes(_ n: Int64) -> String {
        n.formatted(.byteCount(style: .file, spellsOutZero: false))
    }

    /// Fixed-shape rates so figures don't jump: "53 B/s", "1.0 KB/s", "12.4 MB/s".
    static func rate(_ n: Int64) -> String {
        let v = Double(n)
        switch v {
        case 1_000_000_000...: return String(format: "%.2f GB/s", v / 1_000_000_000)
        case 1_000_000...: return String(format: "%.1f MB/s", v / 1_000_000)
        case 1_000...: return String(format: "%.1f KB/s", v / 1_000)
        default: return "\(n) B/s"
        }
    }

    /// "4m 12s", "2h 05m"
    static func uptime(since: Date) -> String {
        let s = max(0, Int(Date.now.timeIntervalSince(since)))
        if s < 60 { return "\(s)s" }
        if s < 3600 { return "\(s / 60)m \(String(format: "%02d", s % 60))s" }
        return "\(s / 3600)h \(String(format: "%02d", (s % 3600) / 60))m"
    }

    /// Short enough for the menu bar: "840K", "12.4M".
    static func compactRate(_ n: Int64) -> String {
        let v = Double(n)
        switch v {
        case 1_000_000...: return String(format: "%.1fM", v / 1_000_000)
        case 1_000...: return String(format: "%.0fK", v / 1_000)
        default: return "\(n)B"
        }
    }
}
