import AppKit
import Charts
import SwiftUI

/// The popover shown from the menu bar item. Deliberately quiet: monochrome,
/// monospaced figures, hairline dividers, one status accent.
struct PanelView: View {
    let model: TetherModel
    let mirror: PhoneMirror
    @Environment(\.openURL) private var openURL
    @State private var editingPlan = false
    @State private var showingSessions = false
    @State private var sessions: [PhoneSession] = []

    private var status: TetherStatus { model.status }
    private var connected: Bool { status.state == .connected }
    /// Mirroring needs an authorised adb device, not a working tether.
    /// If the daemon is down we can't tell, so let scrcpy try.
    private var phonePresent: Bool {
        !model.daemonReachable || ![.waiting, .unauthorized].contains(status.state)
    }

    var body: some View {
        VStack(spacing: 0) {
            if showingSessions {
                SessionPanel(sessions: sessions) { showingSessions = false }
            } else {
                overview
            }
        }
        .task(id: showingSessions) {
            let previews = showingSessions
            while !Task.isCancelled {
                let current = await PhoneSession.load(previews: previews)
                guard !Task.isCancelled else { return }
                sessions = current
                try? await Task.sleep(for: .seconds(2))
            }
        }
        .onDisappear {
            sessions = []
            showingSessions = false
        }
    }

    private var overview: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
                .padding(.horizontal, 14)
                .padding(.top, 12)
                .padding(.bottom, 10)
            Hairline()
            if !status.warnings.isEmpty {
                warningList.padding(.horizontal, 14).padding(.vertical, 10)
                Hairline()
            }
            if status.state == .capped {
                guidance.padding(14)
                Hairline()
                plan.padding(.horizontal, 14).padding(.vertical, 10)
            } else if status.state == .standby {
                guidance.padding(14)
                Hairline()
                if let phone = status.phone {
                    radio(phone).padding(.horizontal, 14).padding(.vertical, 10)
                    Hairline()
                }
                plan.padding(.horizontal, 14).padding(.vertical, 10)
            } else if connected {
                throughput.padding(14)
                Hairline()
                if let phone = status.phone {
                    radio(phone).padding(.horizontal, 14).padding(.vertical, 10)
                    Hairline()
                }
                plan.padding(.horizontal, 14).padding(.vertical, 10)
                Hairline()
                details.padding(.horizontal, 14).padding(.vertical, 10)
            } else {
                guidance.padding(14)
            }
            Hairline()
            Button { showingSessions = true } label: {
                HStack(spacing: 8) {
                    Image(systemName: "rectangle.stack")
                    Text("Background sessions")
                    Spacer()
                    Text("\(sessions.count)").monospacedDigit().foregroundStyle(.secondary)
                    Image(systemName: "chevron.right").font(.system(size: 10)).foregroundStyle(.tertiary)
                }
                .font(.system(size: 12))
                .padding(.horizontal, 14)
                .frame(height: 40)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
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
            Row(key: "IP", value: status.ipv6 ? "v4 + v6" : "v4")
            Row(key: "ROUTE", value: "utun99 → adb:1080")
        }
    }

    // MARK: Warnings

    private var warningList: some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(status.warnings) { w in
                HStack(alignment: .firstTextBaseline, spacing: 7) {
                    Circle()
                        .fill(Self.severe.contains(w.code) ? Color.red : Color.orange)
                        .frame(width: 6, height: 6)
                        .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
                    Text(w.message)
                        .font(.system(size: 11))
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private static let severe: Set<String> = ["no_data", "data_stalled", "too_hot", "cap_reached"]

    // MARK: Radio

    private func radio(_ p: PhoneInfo) -> some View {
        VStack(spacing: 5) {
            HStack(alignment: .center, spacing: 8) {
                SignalBars(level: p.level)
                Text([p.tech, p.carrier].compactMap { $0 }.joined(separator: " · ").uppercased())
                    .font(.system(size: 11, weight: .medium, design: .monospaced))
                    .lineLimit(1)
                Spacer()
                if let bands = p.bands, !bands.isEmpty {
                    Text(bands.joined(separator: "+"))
                        .font(.system(size: 10.5, design: .monospaced))
                        .foregroundStyle(.secondary)
                }
            }
            if let signal = Format.signal(p) {
                Row(key: "SIGNAL", value: signal)
            }
            Row(key: "PHONE", value: Format.power(p))
        }
    }

    // MARK: Data plan

    @ViewBuilder
    private var plan: some View {
        if editingPlan, let u = status.usage {
            PlanEditor(usage: u, onSave: { period, day, cap, cutOff, reset in
                model.setPlan(period: period, resetDay: day, capBytes: cap, cutOff: cutOff, reset: reset)
                editingPlan = false
            }, onCancel: { editingPlan = false })
        } else if let u = status.usage {
            Button { editingPlan = true } label: { usageSummary(u) }
                .buttonStyle(.plain)
                .help("Set your data plan's allowance and reset day")
        }
    }

    private func usageSummary(_ u: Usage) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text(u.period == "daily" ? "TODAY" : "THIS CYCLE")
                    .tracking(1.2)
                    .foregroundStyle(.tertiary)
                Spacer()
                Text(u.capBytes > 0
                     ? "\(Format.bytes(u.usedBytes)) / \(Format.bytes(u.capBytes))"
                     : Format.bytes(u.usedBytes))
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
            }
            .font(.system(size: 10.5, design: .monospaced))
            if u.capBytes > 0 {
                UsageBar(fraction: Double(u.usedBytes) / Double(u.capBytes))
            }
            HStack {
                Text(Format.resets(u) + (u.cutOff && u.capBytes > 0 ? " · stops at limit" : ""))
                Spacer()
                if let until = u.overrideUntil, until > .now, u.usedBytes >= u.capBytes {
                    Button("Stop now") { model.overrideCap(cancel: true) }
                        .buttonStyle(.link)
                        .help("Running past the allowance until \(until.formatted(date: .omitted, time: .shortened)); stop the phone's data again")
                }
            }
            .font(.system(size: 10, design: .monospaced))
            .foregroundStyle(.tertiary)
        }
        .contentShape(Rectangle())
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
        case .capped:
            VStack(alignment: .leading, spacing: 10) {
                Checklist(title: "Data plan used up",
                          items: ["phone data off until the plan resets",
                                  "routing via default network"])
                HStack(spacing: 8) {
                    Button("Resume 1 hour") { model.overrideCap(hours: 1) }
                    Button("Until reset") { model.overrideCap() }
                        .help("Run past the allowance until the plan resets; the carrier may charge or slow you down")
                }
                .controlSize(.small)
            }
        case .standby:
            Checklist(title: "Standby",
                      items: ["internet via \((status.uplink?.name ?? "wi-fi").lowercased())",
                              "phone takes over if it drops"])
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
                .disabled(!model.daemonReachable || status.state == .paused || status.state == .capped)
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
                Button("Data Plan…") { editingPlan = true }
                    .disabled(!(connected || status.state == .standby || status.state == .capped) || status.usage == nil)
                Toggle("Prefer Wi-Fi", isOn: Binding(
                    get: { status.preferWifi },
                    set: { model.setPreferWifi($0) }))
                    .disabled(!model.daemonReachable)
                    .help("Use the Mac's own network when it works; use the phone only when it doesn't")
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
        case .standby: "STANDBY"
        case .paused: "PAUSED"
        case .capped: "CAPPED"
        case .waiting: "IDLE"
        case .unauthorized: "AUTH"
        case .tetheringMode, .error: "ERROR"
        }
    }

    private var color: Color {
        switch state {
        case .connected: .green
        case .starting: .orange
        case .standby, .paused, .waiting: .secondary
        case .capped: .orange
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

/// Four rising bars, filled up to Android's 0-4 signal level.
private struct SignalBars: View {
    let level: Int

    var body: some View {
        HStack(alignment: .bottom, spacing: 1.5) {
            ForEach(1...4, id: \.self) { i in
                RoundedRectangle(cornerRadius: 0.8)
                    .fill(i <= level ? Color.primary : Color.primary.opacity(0.18))
                    .frame(width: 3, height: 3 + CGFloat(i) * 2.2)
            }
        }
        .frame(height: 12, alignment: .bottom)
        .accessibilityLabel("Signal \(level) of 4")
    }
}

private struct UsageBar: View {
    let fraction: Double

    var body: some View {
        GeometryReader { g in
            ZStack(alignment: .leading) {
                Capsule().fill(Color.primary.opacity(0.08))
                Capsule()
                    .fill(fraction >= 1 ? Color.red : fraction >= 0.8 ? Color.orange : Color.primary.opacity(0.7))
                    .frame(width: g.size.width * min(1, max(0, fraction)))
            }
        }
        .frame(height: 3)
    }
}

/// Inline editor for the billing period, reset day and allowance.
private struct PlanEditor: View {
    let onSave: (String, Int, Int64, Bool, Bool) -> Void
    let onCancel: () -> Void
    @State private var daily: Bool
    @State private var resetDay: Int
    @State private var capGB: String
    @State private var cutOff: Bool
    @State private var resetCounter = false

    init(usage: Usage, onSave: @escaping (String, Int, Int64, Bool, Bool) -> Void, onCancel: @escaping () -> Void) {
        self.onSave = onSave
        self.onCancel = onCancel
        _cutOff = State(initialValue: usage.cutOff)
        _daily = State(initialValue: usage.period == "daily")
        _resetDay = State(initialValue: usage.resetDay)
        _capGB = State(initialValue: usage.capBytes > 0 ? Format.gb(usage.capBytes) : "")
    }

    private var capBytes: Int64? {
        let t = capGB.trimmingCharacters(in: .whitespaces).replacingOccurrences(of: ",", with: ".")
        if t.isEmpty { return 0 }
        guard let v = Double(t), v >= 0 else { return nil }
        return Int64(v * 1_000_000_000)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Data plan").font(.system(size: 12, weight: .medium))
            Picker("", selection: $daily) {
                Text("Monthly").tag(false)
                Text("Daily").tag(true)
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            HStack {
                Text("Allowance").foregroundStyle(.secondary)
                Spacer()
                TextField("none", text: $capGB)
                    .textFieldStyle(.roundedBorder)
                    .multilineTextAlignment(.trailing)
                    .frame(width: 70)
                Text("GB").foregroundStyle(.secondary)
            }
            if !daily {
                Stepper(value: $resetDay, in: 1...28) {
                    HStack {
                        Text("Resets on day").foregroundStyle(.secondary)
                        Spacer()
                        Text("\(resetDay)").monospacedDigit()
                    }
                }
            }
            Toggle("Stop phone data at the allowance", isOn: $cutOff)
                .toggleStyle(.checkbox)
                .foregroundStyle(.secondary)
                .disabled((capBytes ?? 0) == 0)
                .help("Like a modem's data limit: Cord stops using the phone until the plan resets, unless you resume")
            Toggle("Zero the counter now", isOn: $resetCounter)
                .toggleStyle(.checkbox)
                .foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Cancel", action: onCancel)
                Button("Save") {
                    if let cap = capBytes { onSave(daily ? "daily" : "monthly", resetDay, cap, cutOff && cap > 0, resetCounter) }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(capBytes == nil)
            }
            .controlSize(.small)
        }
        .font(.system(size: 11))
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
