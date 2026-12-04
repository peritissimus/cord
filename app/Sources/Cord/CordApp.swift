import AppKit
import SwiftUI

@main
struct CordApp: App {
    @State private var model = TetherModel()
    @State private var mirror = PhoneMirror()

    init() {
        // Dev aid: `Cord --snapshot out.png` renders the live panel to a PNG and exits.
        let args = CommandLine.arguments
        if let i = args.firstIndex(of: "--snapshot"), i + 1 < args.count {
            let path = args[i + 1]
            let model = _model.wrappedValue
            let mirror = _mirror.wrappedValue
            Task { @MainActor in
                try? await Task.sleep(for: .seconds(6)) // collect a few samples
                let renderer = ImageRenderer(content:
                    PanelView(model: model, mirror: mirror)
                        .background(Color(nsColor: .windowBackgroundColor))
                        .environment(\.colorScheme, .dark))
                renderer.scale = 2
                writePNG(renderer.nsImage, to: path)

                // Menu bar glyph in each state, on light and dark bars.
                func sample(_ st: TetherStatus.State, _ rate: Int64) -> TetherStatus {
                    var s = TetherStatus(state: st, message: "\(st)"); s.downRate = rate; s.upRate = rate / 50; return s
                }
                let samples = [sample(.connected, 12_400_000), sample(.connected, 506_000),
                               sample(.connected, 0), sample(.waiting, 0),
                               sample(.paused, 0), sample(.error, 0)]
                let strip = HStack(spacing: 0) {
                    ForEach([Color.white, Color(white: 0.16)], id: \.self) { bg in
                        VStack(alignment: .leading, spacing: 6) {
                            ForEach(Array(samples.enumerated()), id: \.offset) { _, s in
                                Image(nsImage: MenuBarLabel.render(s)).renderingMode(.template)
                                    .foregroundStyle(bg == .white ? Color.black : Color.white)
                            }
                        }
                        .padding(10).background(bg)
                    }
                }
                let r2 = ImageRenderer(content: strip)
                r2.scale = 4
                writePNG(r2.nsImage, to: path.replacingOccurrences(of: ".png", with: "-menubar.png"))
                exit(0)
            }
        }
    }

    var body: some Scene {
        MenuBarExtra {
            PanelView(model: model, mirror: mirror)
        } label: {
            MenuBarLabel(status: model.status)
        }
        .menuBarExtraStyle(.window)
    }
}

/// The menu bar item. Rendered to a fixed-size template image so the status
/// item never changes width while the speed ticks (no shifting neighbours).
struct MenuBarLabel: View {
    let status: TetherStatus

    var body: some View {
        Image(nsImage: Self.render(status))
    }

    @MainActor
    static func render(_ status: TetherStatus) -> NSImage {
        let connected = status.state == .connected
        // Two stacked rows, like classic network meters: ↑ up over ↓ down,
        // arrow pinned left, figure right-aligned in a fixed-width column.
        func row(_ arrow: String, _ value: Int64) -> some View {
            HStack(spacing: 0) {
                Text(arrow)
                Spacer(minLength: 3)
                Text(Format.barRate(value)).monospacedDigit().fixedSize()
            }
        }
        let content = HStack(spacing: 4) {
            CordGlyph(state: status.state)
                .frame(width: 15, height: 15)
            if connected {
                VStack(alignment: .trailing, spacing: -1.5) {
                    row("↑", status.upRate)
                    row("↓", status.downRate)
                }
                .font(.system(size: 9, weight: .medium))
                .frame(width: 54)
            }
        }
        .foregroundStyle(Color.black)
        .frame(height: 22)

        let renderer = ImageRenderer(content: content)
        renderer.scale = NSScreen.main?.backingScaleFactor ?? 2
        let image = renderer.nsImage ?? NSImage()
        image.isTemplate = true // macOS tints it for light/dark menu bars
        image.accessibilityDescription = "Cord: \(status.message)"
        return image
    }
}

/// Menu bar glyph derived from the app icon: a phone with a cord curling out
/// into a signal dot. Dimmed when not connected; a small mark shows trouble.
struct CordGlyph: View {
    let state: TetherStatus.State

    var body: some View {
        Canvas { ctx, size in
            let s = size.width / 16
            func p(_ x: Double, _ y: Double) -> CGPoint { CGPoint(x: x * s, y: y * s) }
            let line = StrokeStyle(lineWidth: 1.35 * s, lineCap: .round, lineJoin: .round)
            let active = state == .connected || state == .starting

            // Phone body
            let phone = Path(roundedRect: CGRect(origin: p(1.5, 1.0), size: CGSize(width: 5.8 * s, height: 10.6 * s)),
                             cornerRadius: 1.6 * s)
            ctx.stroke(phone, with: .color(.black), style: line)

            // Cord: straight out of the bottom, sweeping round and up to the right
            var cord = Path()
            cord.move(to: p(4.4, 11.6))
            cord.addCurve(to: p(13.2, 5.4), control1: p(4.4, 15.6), control2: p(13.2, 14.4))
            ctx.stroke(cord, with: .color(.black.opacity(active ? 1 : 0.4)), style: line)

            // Cord end: solid when live, hollow when idle, ring + bar on trouble
            let dot = Path(ellipseIn: CGRect(x: 11.5 * s, y: 1.8 * s, width: 3.4 * s, height: 3.4 * s))
            switch state {
            case .connected, .starting:
                ctx.fill(dot, with: .color(.black))
            case .standby, .paused, .capped, .waiting:
                ctx.stroke(dot, with: .color(.black.opacity(0.4)), style: StrokeStyle(lineWidth: 1.2 * s))
            case .unauthorized, .tetheringMode, .error:
                ctx.stroke(dot, with: .color(.black), style: StrokeStyle(lineWidth: 1.2 * s))
                var slash = Path()
                slash.move(to: p(11.2, 5.6))
                slash.addLine(to: p(15.2, 1.4))
                ctx.stroke(slash, with: .color(.black), style: line)
            }
        }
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

    /// "-84 dBm LTE · -80 dBm 5G"
    static func signal(_ p: PhoneInfo) -> String? {
        var parts: [String] = []
        if let r = p.lteRsrp, r != 0 { parts.append("\(r) dBm LTE") }
        if let r = p.nrRsrp, r != 0 { parts.append("\(r) dBm 5G") }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// "100% · full · 39°C"
    static func power(_ p: PhoneInfo) -> String {
        var parts = ["\(p.battery)%"]
        if let c = p.charging { parts.append(c) }
        if let t = p.tempC, t > 0 { parts.append(String(format: "%.0f°C", t)) }
        return parts.joined(separator: " · ")
    }

    /// "50" or "1.5" for a byte count in GB, for editing.
    static func gb(_ n: Int64) -> String {
        let v = Double(n) / 1_000_000_000
        return v == v.rounded() ? String(format: "%.0f", v) : String(format: "%.1f", v)
    }

    /// "resets tomorrow" / "resets 1 Jan"
    static func resets(_ u: Usage) -> String {
        guard let end = u.cycleEnd else { return "" }
        if u.period == "daily" { return "resets at midnight" }
        return "resets " + end.formatted(.dateTime.day().month(.abbreviated))
    }

    /// "4m 12s", "2h 05m"
    static func uptime(since: Date) -> String {
        let s = max(0, Int(Date.now.timeIntervalSince(since)))
        if s < 60 { return "\(s)s" }
        if s < 3600 { return "\(s / 60)m \(String(format: "%02d", s % 60))s" }
        return "\(s / 3600)h \(String(format: "%02d", (s % 3600) / 60))m"
    }

    /// Menu bar rows: "0 KB/s", "506 KB/s", "1.2 MB/s", "24 MB/s".
    static func barRate(_ n: Int64) -> String {
        let v = Double(n)
        switch v {
        case 10_000_000...: return String(format: "%.0f MB/s", v / 1_000_000)
        case 1_000_000...: return String(format: "%.1f MB/s", v / 1_000_000)
        default: return String(format: "%.0f KB/s", v / 1_000)
        }
    }

    /// Always 5 characters for the menu bar: "12.4M", " 840K", "   0B".
    static func compactRate(_ n: Int64) -> String {
        let v = Double(n)
        let s: String
        switch v {
        case 100_000_000...: s = String(format: "%.0fM", v / 1_000_000)
        case 1_000_000...: s = String(format: "%.1fM", v / 1_000_000)
        case 1_000...: s = String(format: "%.0fK", v / 1_000)
        default: s = "\(n)B"
        }
        return String(repeating: " ", count: max(0, 5 - s.count)) + s
    }
}

@MainActor
private func writePNG(_ image: NSImage?, to path: String) {
    guard let image, let tiff = image.tiffRepresentation,
          let rep = NSBitmapImageRep(data: tiff),
          let png = rep.representation(using: .png, properties: [:]) else { return }
    try? png.write(to: URL(fileURLWithPath: path))
}
