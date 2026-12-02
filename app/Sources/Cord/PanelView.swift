import AppKit
import Charts
import SwiftUI

/// The popover shown from the menu bar item.
struct PanelView: View {
    let model: TetherModel
    @Environment(\.openURL) private var openURL

    private var status: TetherStatus { model.status }
    private var connected: Bool { status.state == .connected }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            header
            if connected {
                speedTiles
                chart
                stats
            } else {
                guidance
            }
            Divider()
            actions
        }
        .padding(16)
        .frame(width: 340)
        .animation(.smooth(duration: 0.3), value: status.state)
    }

    // MARK: Header

    private var header: some View {
        HStack(spacing: 12) {
            Image(nsImage: NSApp.applicationIconImage)
                .resizable()
                .frame(width: 40, height: 40)
            VStack(alignment: .leading, spacing: 2) {
                Text("Cord").font(.headline)
                HStack(spacing: 6) {
                    Circle()
                        .fill(stateColor)
                        .frame(width: 7, height: 7)
                        .shadow(color: stateColor.opacity(0.7), radius: connected ? 3 : 0)
                    Text(status.message)
                        .font(.subheadline)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            }
            Spacer(minLength: 0)
        }
    }

    private var stateColor: Color {
        switch status.state {
        case .connected: .green
        case .starting: .orange
        case .paused, .waiting: .gray
        case .unauthorized, .tetheringMode, .error: .red
        }
    }

    // MARK: Connected

    private var speedTiles: some View {
        HStack(spacing: 10) {
            SpeedTile(label: "Download", systemImage: "arrow.down", value: status.downRate, tint: .cordWarm)
            SpeedTile(label: "Upload", systemImage: "arrow.up", value: status.upRate, tint: .cordPink)
        }
    }

    private var chart: some View {
        Chart(model.history) { s in
            AreaMark(x: .value("Time", s.date), y: .value("Down", s.down), series: .value("Dir", "Down"))
                .foregroundStyle(.linearGradient(colors: [.cordWarm.opacity(0.45), .cordWarm.opacity(0.02)],
                                                 startPoint: .top, endPoint: .bottom))
                .interpolationMethod(.monotone)
            LineMark(x: .value("Time", s.date), y: .value("Down", s.down), series: .value("Dir", "Down"))
                .foregroundStyle(Color.cordWarm)
                .lineStyle(StrokeStyle(lineWidth: 1.6))
                .interpolationMethod(.monotone)
            LineMark(x: .value("Time", s.date), y: .value("Up", s.up), series: .value("Dir", "Up"))
                .foregroundStyle(Color.cordPink)
                .lineStyle(StrokeStyle(lineWidth: 1.2, dash: [3, 2]))
                .interpolationMethod(.monotone)
        }
        .chartXAxis(.hidden)
        .chartYAxis {
            AxisMarks(position: .trailing, values: .automatic(desiredCount: 3)) { v in
                AxisGridLine().foregroundStyle(.quaternary)
                AxisValueLabel {
                    if let d = v.as(Double.self) { Text(Format.compactRate(Int64(d))) }
                }
            }
        }
        .frame(height: 90)
    }

    private var stats: some View {
        Grid(alignment: .leading, horizontalSpacing: 16, verticalSpacing: 6) {
            GridRow {
                StatLabel("Data used")
                Text("\(Format.bytes(status.downTotal)) ↓  \(Format.bytes(status.upTotal)) ↑")
            }
            GridRow {
                StatLabel("Connections")
                Text("\(status.connections)")
            }
            if let since = status.since {
                GridRow {
                    StatLabel("Connected")
                    Text(since, style: .relative) + Text(" ago")
                }
            }
        }
        .font(.callout)
        .monospacedDigit()
    }

    // MARK: Not connected

    @ViewBuilder
    private var guidance: some View {
        switch status.state {
        case .waiting:
            Hint(systemImage: "cable.connector", title: "Plug in your phone",
                 lines: ["USB debugging on", "USB mode: File transfer", "Mobile data on"])
        case .unauthorized:
            Hint(systemImage: "hand.tap", title: "Allow this Mac on your phone",
                 lines: ["Unlock the phone and tap “Allow” on the USB debugging prompt."])
        case .tetheringMode:
            Hint(systemImage: "exclamationmark.triangle", title: "Phone is in USB tethering mode",
                 lines: ["macOS can’t use it. Pull down notifications, tap the USB notice and choose File transfer."])
        case .paused:
            Hint(systemImage: "pause.circle", title: "Paused",
                 lines: ["Your Mac is using its normal network. Resume to route through the phone."])
        case .starting:
            HStack(spacing: 10) {
                ProgressView().controlSize(.small)
                Text(status.message).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.vertical, 6)
        case .error:
            Hint(systemImage: "exclamationmark.triangle",
                 title: model.daemonReachable ? "Something went wrong" : "Cord service isn’t running",
                 lines: [model.daemonReachable ? status.message : "Reinstall with: make install"])
        case .connected:
            EmptyView()
        }
    }

    // MARK: Actions

    private var actions: some View {
        HStack(spacing: 8) {
            if status.state == .paused {
                Button { model.resume() } label: { Label("Resume", systemImage: "play.fill") }
                    .buttonStyle(.borderedProminent)
                    .tint(.cordWarm)
            } else {
                Button { model.pause() } label: { Label("Pause", systemImage: "pause.fill") }
                    .disabled(!model.daemonReachable)
            }
            Button { model.reconnect() } label: { Label("Reconnect", systemImage: "arrow.clockwise") }
                .disabled(!model.daemonReachable || status.state == .paused)
            Spacer()
            Menu {
                Button("Open Dashboard") { openURL(model.dashboardURL) }
                    .disabled(!connected)
                Button("Show Logs") {
                    NSWorkspace.shared.open(URL(fileURLWithPath: "/usr/local/var/cord"))
                }
                Divider()
                Button("Quit Cord Menu") { NSApp.terminate(nil) }
            } label: {
                Image(systemName: "ellipsis.circle")
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
        }
        .controlSize(.regular)
    }
}

// MARK: - Pieces

private struct SpeedTile: View {
    let label: String
    let systemImage: String
    let value: Int64
    let tint: Color

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Label(label, systemImage: systemImage)
                .font(.caption.weight(.medium))
                .foregroundStyle(tint)
            Text(Format.rate(value))
                .font(.system(.title3, design: .rounded).weight(.semibold))
                .monospacedDigit()
                .contentTransition(.numericText(value: Double(value)))
                .animation(.snappy, value: value)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(10)
        .background(tint.opacity(0.1), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
    }
}

private struct StatLabel: View {
    let text: String
    init(_ text: String) { self.text = text }
    var body: some View { Text(text).foregroundStyle(.secondary) }
}

private struct Hint: View {
    let systemImage: String
    let title: String
    let lines: [String]

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            Image(systemName: systemImage)
                .font(.title2)
                .foregroundStyle(Color.cordWarm)
                .frame(width: 28)
            VStack(alignment: .leading, spacing: 4) {
                Text(title).font(.callout.weight(.semibold))
                ForEach(lines, id: \.self) { line in
                    Text(line).font(.callout).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(12)
        .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
    }
}

extension Color {
    /// The icon's cord colours.
    static let cordWarm = Color(red: 1.0, green: 0.55, blue: 0.33)
    static let cordPink = Color(red: 1.0, green: 0.36, blue: 0.56)
}
