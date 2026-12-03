import AppKit
import Charts
import SwiftUI

/// The popover shown from the menu bar item. Deliberately quiet: monochrome,
/// monospaced figures, hairline dividers, one status accent.
struct PanelView: View {
    let model: TetherModel
    let mirror: PhoneMirror
    @Environment(\.openURL) private var openURL

    private var status: TetherStatus { model.status }
    private var connected: Bool { status.state == .connected }
    /// Mirroring needs an authorised adb device, not a working tether.
    /// If the daemon is down we can't tell, so let scrcpy try.
    private var phonePresent: Bool {
        !model.daemonReachable || ![.waiting, .unauthorized].contains(status.state)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
                .padding(.horizontal, 14)
                .padding(.top, 12)
                .padding(.bottom, 10)
            Hairline()
            if connected {
                throughput.padding(14)
                Hairline()
                details.padding(.horizontal, 14).padding(.vertical, 10)
            } else {
                guidance.padding(14)
            }
            Hairline()
            if let err = mirror.error {
                Text(err)
                    .font(.system(size: 10.5, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 14)
                    .padding(.top, 8)
            }
            footer
                .padding(.horizontal, 8)
                .padding(.vertical, 6)
        }
        .frame(width: 300)
    }

    // MARK: Header

    private var header: some View {
        HStack(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: 3) {
                Text("CORD")
                    .font(.system(size: 11, weight: .semibold, design: .monospaced))
                    .tracking(1.5)
                Text(subtitle)
                    .font(.system(size: 11, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            Spacer()
            StatusBadge(state: status.state)
        }
    }

    private var subtitle: String {
        switch status.state {
        case .connected:
            var parts = [status.device ?? "phone", "usb"]
            if let since = status.since { parts.append(Format.uptime(since: since)) }
            return parts.joined(separator: " · ")
        default:
            return status.message.lowercased()
        }
    }

    // MARK: Connected

    private var throughput: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(alignment: .top, spacing: 0) {
                Metric(label: "DOWN", value: Format.rate(status.downRate))
                Metric(label: "UP", value: Format.rate(status.upRate))
            }
            chart
        }
    }

    private var chart: some View {
        Chart(model.history) { s in
            LineMark(x: .value("t", s.date), y: .value("bps", s.down), series: .value("d", "down"))
                .foregroundStyle(Color.primary.opacity(0.85))
                .lineStyle(StrokeStyle(lineWidth: 1))
                .interpolationMethod(.monotone)
            LineMark(x: .value("t", s.date), y: .value("bps", s.up), series: .value("d", "up"))
                .foregroundStyle(Color.primary.opacity(0.35))
                .lineStyle(StrokeStyle(lineWidth: 1))
                .interpolationMethod(.monotone)
        }
        .chartXAxis(.hidden)
        .chartYScale(domain: 0...chartCeiling)
        .chartYAxis {
            AxisMarks(position: .trailing, values: [0, chartCeiling]) { v in
                AxisGridLine(stroke: StrokeStyle(lineWidth: 0.5, dash: [2, 3]))
                    .foregroundStyle(.quaternary)
                AxisValueLabel {
                    if let d = v.as(Double.self) {
                        Text(Format.compactRate(Int64(d)).trimmingCharacters(in: .whitespaces))
                            .font(.system(size: 9, design: .monospaced))
                            .foregroundStyle(.tertiary)
                            .frame(width: 34, alignment: .trailing)
                    }
                }
            }
        }
        .frame(height: 56)
    }

    /// Y-axis top snapped to 1-2-5 steps (min 1 MB/s), so the chart only
    /// rescales when traffic crosses a step instead of every second.
    private var chartCeiling: Double {
        let peak = model.history.map { max($0.down, $0.up) }.max() ?? 0
        var step = 1_000_000.0
        while true {
            for m in [1.0, 2.0, 5.0] where peak <= step * m { return step * m }
            step *= 10
        }
    }

    private var details: some View {
        VStack(spacing: 5) {
            Row(key: "RX", value: Format.bytes(status.downTotal))
            Row(key: "TX", value: Format.bytes(status.upTotal))
            Row(key: "CONNS", value: "\(status.connections)")
            Row(key: "ROUTE", value: "utun99 → adb:1080")
        }
    }

    // MARK: Not connected

    @ViewBuilder
    private var guidance: some View {
        switch status.state {
        case .waiting:
            Checklist(title: "Waiting for device",
                      items: ["usb debugging enabled", "usb mode: file transfer", "mobile data on"])
        case .unauthorized:
            Checklist(title: "Authorization required",
                      items: ["unlock phone", "accept “allow usb debugging”"])
        case .tetheringMode:
            Checklist(title: "Unsupported usb mode",
                      items: ["phone is in rndis tethering", "switch usb mode to file transfer"])
        case .paused:
            Checklist(title: "Paused", items: ["routing via default network"])
        case .starting:
            HStack(spacing: 8) {
                ProgressView().controlSize(.mini)
                Text(status.message.lowercased())
                    .font(.system(size: 11, design: .monospaced))
                    .foregroundStyle(.secondary)
            }
        case .error:
            Checklist(title: model.daemonReachable ? "Error" : "Service not running",
                      items: [model.daemonReachable ? status.message.lowercased() : "run: make install"])
        case .connected:
            EmptyView()
        }
    }

    // MARK: Footer

    private var footer: some View {
        HStack(spacing: 2) {
            if status.state == .paused {
                FooterButton(title: "Resume", systemImage: "play") { model.resume() }
            } else {
                FooterButton(title: "Pause", systemImage: "pause") { model.pause() }
                    .disabled(!model.daemonReachable)
            }
            FooterButton(title: "Reconnect", systemImage: "arrow.clockwise") { model.reconnect() }
                .disabled(!model.daemonReachable || status.state == .paused)
            FooterButton(title: mirror.running ? "Stop" : "Mirror",
                         systemImage: mirror.running ? "stop" : "rectangle.on.rectangle") {
                mirror.toggle(device: status.device)
            }
            .disabled(!mirror.running && !phonePresent)
            .help("Show the phone's screen in a window and control it with mouse and keyboard (scrcpy)")
            Spacer()
            Menu {
                Button("Connections…") { openURL(model.dashboardURL) }
                    .disabled(!connected)
                Button("Logs…") { NSWorkspace.shared.open(URL(fileURLWithPath: "/usr/local/var/cord")) }
                Divider()
                Button("Quit") { NSApp.terminate(nil) }
            } label: {
                Image(systemName: "ellipsis")
                    .font(.system(size: 11, weight: .medium))
                    .frame(width: 24, height: 22)
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
        }
    }
}

// MARK: - Components

private struct Hairline: View {
    var body: some View {
        Rectangle().fill(Color.primary.opacity(0.08)).frame(height: 1)
    }
}

private struct StatusBadge: View {
    let state: TetherStatus.State

    var body: some View {
        HStack(spacing: 5) {
            Circle()
                .fill(color)
                .frame(width: 6, height: 6)
            Text(label)
                .font(.system(size: 10, weight: .medium, design: .monospaced))
                .tracking(0.8)
                .foregroundStyle(state == .connected ? Color.primary : Color.secondary)
        }
        .padding(.horizontal, 7)
        .padding(.vertical, 3)
        .overlay(Capsule().strokeBorder(Color.primary.opacity(0.12), lineWidth: 1))
    }

    private var label: String {
        switch state {
        case .connected: "LIVE"
        case .starting: "INIT"
        case .paused: "PAUSED"
        case .waiting: "IDLE"
        case .unauthorized: "AUTH"
        case .tetheringMode, .error: "ERROR"
        }
    }

    private var color: Color {
        switch state {
        case .connected: .green
        case .starting: .orange
        case .paused, .waiting: .secondary
        case .unauthorized, .tetheringMode, .error: .red
        }
    }
}

private struct Metric: View {
    let label: String
    let value: String

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(label)
                .font(.system(size: 9, weight: .medium, design: .monospaced))
                .tracking(1.2)
                .foregroundStyle(.tertiary)
            Text(value)
                .font(.system(size: 17, weight: .medium, design: .monospaced))
                .monospacedDigit()
                .lineLimit(1)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct Row: View {
    let key: String
    let value: String

    var body: some View {
        HStack {
            Text(key)
                .tracking(1.2)
                .foregroundStyle(.tertiary)
            Spacer()
            Text(value)
                .foregroundStyle(.secondary)
                .monospacedDigit()
        }
        .font(.system(size: 10.5, design: .monospaced))
    }
}

private struct Checklist: View {
    let title: String
    let items: [String]

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(title)
                .font(.system(size: 12, weight: .medium))
            ForEach(items, id: \.self) { item in
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Text("—").foregroundStyle(.quaternary)
                    Text(item).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .font(.system(size: 11, design: .monospaced))
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct FooterButton: View {
    let title: String
    let systemImage: String
    let action: () -> Void
    @State private var hovering = false
    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        Button(action: action) {
            HStack(spacing: 5) {
                Image(systemName: systemImage).font(.system(size: 9, weight: .semibold))
                Text(title).font(.system(size: 11))
            }
            .padding(.horizontal, 8)
            .frame(height: 22)
            .background(RoundedRectangle(cornerRadius: 5)
                .fill(Color.primary.opacity(hovering && isEnabled ? 0.08 : 0)))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .foregroundStyle(isEnabled ? Color.primary : Color.secondary.opacity(0.5))
        .onHover { hovering = $0 }
    }
}
