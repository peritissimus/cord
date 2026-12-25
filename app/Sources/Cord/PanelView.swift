import AppKit
import Charts
import SwiftUI

/// The popover shown from the menu bar item.
struct PanelView: View {
    let model: TetherModel
    let mirror: PhoneMirror
    var snapshot = false
    @Environment(\.openURL) private var openURL
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
    @State private var editingPlan = false
    @State private var showingSessions = false
    @State private var showingRadio = false
    @State private var showDetails = false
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
        .background {
            // Static renders have no desktop behind them to sample.
            if reduceTransparency || snapshot {
                CordStyle.background
            } else {
                PanelBackdrop()
                    .overlay(CordStyle.background.opacity(0.18))
                    .allowsHitTesting(false)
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
        VStack(spacing: 0) {
            header
            if editingPlan, let u = status.usage {
                PlanEditor(usage: u, onSave: { period, day, cap, cutOff, reset in
                    model.setPlan(period: period, resetDay: day, capBytes: cap, cutOff: cutOff, reset: reset)
                    editingPlan = false
                }, onCancel: { editingPlan = false })
                .padding(16)
            } else {
                ViewThatFits(in: .vertical) {
                    dashboard.fixedSize(horizontal: false, vertical: true)
                    ScrollView { dashboard }
                }
                .frame(maxHeight: max(280, (NSScreen.main?.visibleFrame.height ?? 800) - 200))
                sessionButton
                Divider().padding(.horizontal, 16)
                if let err = mirror.error {
                    notice(err, severe: true).padding(.bottom, 10)
                }
                footer
            }
        }
        .frame(width: CordStyle.width)
        .onDisappear { editingPlan = false }
    }

    private var header: some View {
        HStack(spacing: 8) {
            Circle().fill(statusColor).frame(width: 7, height: 7)
            Text(stateLabel)
                .font(.system(size: 14, weight: .semibold))
                .fixedSize()
            Spacer(minLength: 4)
            if status.state == .standby {
                let network = status.uplink?.name ?? "Wi-Fi"
                HStack(spacing: 5) {
                    Image(systemName: network == "Wi-Fi" ? "wifi" : "network")
                    Text(network).lineLimit(1)
                }
                .help("Using \(network). Cord switches to USB if this connection drops.")
                .foregroundStyle(.secondary)
            } else if connected, let since = status.since {
                Text(Format.uptime(since: since))
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
            }
            // ImageRenderer cannot draw the AppKit-backed menu.
            if snapshot { moreIcon } else { options }
        }
        .font(.system(size: 12))
        .padding(.leading, 17)
        .padding(.trailing, 4)
        .frame(height: 48)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Cord")
    }

    private var stateLabel: String {
        switch status.state {
        case .connected: "USB active"
        case .starting: "Connecting"
        case .standby: "Standby"
        case .paused: "Paused"
        case .capped: "Limit reached"
        case .waiting: "Waiting for phone"
        case .unauthorized: "Permission needed"
        case .tetheringMode: "Check USB mode"
        case .error: model.daemonReachable ? "Connection error" : "Service offline"
        }
    }

    private var statusColor: Color {
        switch status.state {
        case .connected, .standby: return CordStyle.mint
        case .paused, .waiting: return .secondary
        case .starting, .capped: return .orange
        case .unauthorized, .tetheringMode, .error: return .red
        }
    }

    @ViewBuilder
    private var dashboard: some View {
        VStack(alignment: .leading, spacing: 0) {
            if connected {
                throughput
            } else if status.state != .standby {
                VStack(alignment: .leading, spacing: 0) { guidance }
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, 6)
                    .padding(.vertical, 6)
            }
            ForEach(status.warnings) { warning in
                notice(warning.message, severe: Self.severe.contains(warning.code))
                    .padding(.top, 8)
            }
            if !connected && status.state != .standby {
                Color.clear.frame(height: 10)
            }
            if (connected || status.state == .standby) && (status.phone != nil || status.device != nil) {
                Divider().padding(.horizontal, 6)
                if let phone = status.phone {
                    radio(phone)
                } else if let device = status.device {
                    Label(device, systemImage: "iphone").padding(.vertical, 12)
                }
            }
            if connected {
                details
            }
            if let usage = status.usage, connected || status.state == .standby || status.state == .capped {
                Divider().padding(.horizontal, 6)
                usageSummary(usage)
            }
        }
        .padding(.horizontal, 10)
    }

    private var sessionButton: some View {
        Button { showingSessions = true } label: {
            HStack(spacing: 10) {
                Text("Sessions")
                Spacer()
                Text("\(sessions.count)")
                    .monospacedDigit()
                    .foregroundStyle(sessions.isEmpty ? Color.secondary : CordStyle.mint)
                chevron
            }
            .padding(.horizontal, 6)
            .frame(height: 40)
            .contentShape(Rectangle())
        }
        .buttonStyle(CordButtonStyle())
        .help("Manage background sessions")
        .padding(.horizontal, 10)
    }

    private var chevron: some View {
        Image(systemName: "chevron.right")
            .font(.system(size: 9, weight: .medium))
            .foregroundStyle(.tertiary)
            .accessibilityHidden(true)
    }

    // MARK: Traffic

    private var throughput: some View {
        VStack(spacing: 10) {
            HStack(spacing: 10) {
                metric("Download", "arrow.down", status.downRate, .primary)
                Spacer(minLength: 0)
                metric("Upload", "arrow.up", status.upRate, .secondary)
            }
            chart
        }
        .padding(.horizontal, 6)
        .padding(.top, 4)
        .padding(.bottom, 12)
    }

    private func metric(_ name: String, _ icon: String, _ rate: Int64, _ color: Color) -> some View {
        let parts = Format.rate(rate)
        return HStack(alignment: .firstTextBaseline, spacing: 4) {
            Image(systemName: icon).font(.system(size: 12, weight: .medium))
            Text(parts.value).font(.system(size: 20, weight: .medium)).monospacedDigit()
            Text(parts.unit).font(.system(size: 11))
        }
        .foregroundStyle(color)
        .lineLimit(1).minimumScaleFactor(0.8)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(name), \(parts.value) \(parts.unit)")
    }

    private var chart: some View {
        let ceiling = chartCeiling
        let scale = Format.rate(Int64(ceiling))
        return Chart(model.history) { sample in
            LineMark(x: .value("Time", sample.date), y: .value("Bytes per second", sample.down),
                     series: .value("Direction", "Download"))
                .foregroundStyle(Color.primary.opacity(0.88))
                .lineStyle(StrokeStyle(lineWidth: 1.3))
                .interpolationMethod(.monotone)
            LineMark(x: .value("Time", sample.date), y: .value("Bytes per second", sample.up),
                     series: .value("Direction", "Upload"))
                .foregroundStyle(Color.secondary)
                .lineStyle(StrokeStyle(lineWidth: 1, dash: [3, 2]))
                .interpolationMethod(.monotone)
        }
        .chartXAxis(.hidden)
        .chartYScale(domain: 0...ceiling)
        .chartYAxis(.hidden)
        .frame(height: 38)
        .help("Download (solid) and upload (dashed). Scale up to \(scale.value) \(scale.unit).")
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
        VStack(spacing: 0) {
            Button { showDetails.toggle() } label: {
                HStack(spacing: 10) {
                    Text("Connections")
                    Spacer()
                    Text("\(status.connections)").monospacedDigit().foregroundStyle(.secondary)
                    chevron.rotationEffect(.degrees(showDetails ? 90 : 0))
                }
                .padding(.horizontal, 6)
                .frame(height: 40)
                .contentShape(Rectangle())
            }
            .buttonStyle(CordButtonStyle())
            .accessibilityValue(showDetails ? "Expanded" : "Collapsed")
            if showDetails {
                VStack(spacing: 6) {
                    detail("Received", Format.bytes(status.downTotal))
                    detail("Sent", Format.bytes(status.upTotal))
                    detail("IP", status.ipv6 ? "IPv4 + IPv6" : "IPv4")
                    detail("Route", "utun99 → adb:1080")
                }
                .font(.system(size: 12)).monospacedDigit()
                .padding(.horizontal, 6)
                .padding(.bottom, 12)
            }
        }
    }

    private func detail(_ label: String, _ value: String) -> some View {
        HStack {
            Text(label).foregroundStyle(.secondary)
            Spacer()
            Text(value)
        }
        .accessibilityElement(children: .combine)
    }

    private static let severe: Set<String> = ["no_data", "data_stalled", "too_hot", "cap_reached"]

    private func notice(_ text: String, severe: Bool) -> some View {
        let color: Color = severe ? .red : .orange
        return HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(color)
            Text(text).fixedSize(horizontal: false, vertical: true)
        }
        .font(.system(size: 12))
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(color.opacity(0.09), in: RoundedRectangle(cornerRadius: 10))
    }

    private func radio(_ phone: PhoneInfo) -> some View {
        VStack(spacing: 0) {
            Button { showingRadio.toggle() } label: {
                VStack(spacing: 6) {
                    HStack(spacing: 6) {
                        Text(status.device ?? "Phone").fontWeight(.medium).lineLimit(1)
                        chevron.rotationEffect(.degrees(showingRadio ? 90 : 0))
                        Spacer()
                        HStack(spacing: 5) {
                            Text("\(phone.battery)%")
                            Image(systemName: batteryIcon(phone))
                                .font(.system(size: 15))
                                .foregroundStyle(phone.battery <= 15 ? Color.red : .primary)
                        }
                        .fixedSize()
                        .help(Format.power(phone))
                        .accessibilityLabel("Battery \(Format.power(phone))")
                    }
                    HStack(spacing: 6) {
                        SignalBars(level: phone.level)
                        Text([phone.carrier, phone.tech].compactMap { $0 }.joined(separator: " · "))
                            .lineLimit(1)
                        Spacer()
                        if let t = phone.tempC, t > 0 {
                            Text(String(format: "%.0f°C", t))
                        }
                    }
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
                }
                .monospacedDigit()
                .padding(.horizontal, 6)
                .padding(.vertical, 10)
                .contentShape(Rectangle())
            }
            .buttonStyle(CordButtonStyle())
            .accessibilityValue(showingRadio ? "Expanded" : "Collapsed")
            .help("Phone details")
            if showingRadio {
                VStack(spacing: 6) {
                    if let signal = Format.signal(phone) { detail("Signal", signal) }
                    if let bands = phone.bands, !bands.isEmpty { detail("Bands", bands.joined(separator: "+")) }
                    detail("Power", Format.power(phone))
                }
                .font(.system(size: 12)).monospacedDigit()
                .padding(.horizontal, 6)
                .padding(.bottom, 12)
            }
        }
    }

    private func batteryIcon(_ phone: PhoneInfo) -> String {
        if phone.charging == "charging" { return "battery.100.bolt" }
        let level = min(4, max(0, (phone.battery + 12) / 25)) * 25
        return "battery.\(level)percent"
    }

    private func usageSummary(_ u: Usage) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Button { editingPlan = true } label: {
                VStack(alignment: .leading, spacing: 8) {
                    HStack(spacing: 10) {
                        Text(u.period == "daily" ? "Today" : "This cycle")
                        Spacer(minLength: 0)
                        Text(u.capBytes > 0
                             ? "\(Format.bytes(u.usedBytes)) / \(Format.bytes(u.capBytes))"
                             : Format.bytes(u.usedBytes))
                            .monospacedDigit().fontWeight(.medium)
                            .lineLimit(1).minimumScaleFactor(0.8)
                        chevron
                    }
                    if u.capBytes > 0 {
                        UsageBar(fraction: Double(u.usedBytes) / Double(u.capBytes))
                    }
                    let reset = Format.resets(u)
                    if u.capBytes > 0 && !reset.isEmpty {
                        Text(reset +
                             (u.cutOff && u.capBytes > 0 ? " · Stops at limit" : ""))
                            .font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
                .padding(.horizontal, 6)
                .padding(.vertical, u.capBytes > 0 ? 10 : 0)
                .frame(minHeight: 40)
                .contentShape(Rectangle())
            }
            .buttonStyle(CordButtonStyle())
            .help(["Edit data plan", Format.resets(u)].filter { !$0.isEmpty }.joined(separator: " · "))
            if let until = u.overrideUntil, until > .now, u.usedBytes >= u.capBytes {
                HStack {
                    Text("Limit paused until \(until.formatted(date: .omitted, time: .shortened))")
                    Spacer()
                    Button("Stop now") { model.overrideCap(cancel: true) }
                }
                .font(.system(size: 12)).padding(.bottom, 8)
            }
        }
    }

    @ViewBuilder
    private var guidance: some View {
        switch status.state {
        case .waiting:
            Label("Connect your Android phone by USB.", systemImage: "cable.connector")
            Text("Enable USB debugging, choose File transfer and turn on mobile data.")
                .foregroundStyle(.secondary).padding(.top, 6)
        case .unauthorized:
            Text("Unlock your phone and accept “Allow USB debugging”.")
        case .tetheringMode:
            Text("Turn off USB tethering on your phone and choose File transfer.")
        case .paused:
            Text("Your Mac is using its default network. Resume to use Cord again.")
        case .capped:
            Text("Phone data is off until your plan resets. Extra charges may apply if you resume.")
            HStack(spacing: 8) {
                Button("Resume 1 hour") { model.overrideCap(hours: 1) }
                Button("Until reset") { model.overrideCap() }
            }.padding(.top, 10)
        case .starting:
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text(status.message)
            }
        case .error:
            Text(model.daemonReachable ? status.message : "Cord can’t reach its service. Check the installation and try again.")
        case .standby, .connected:
            EmptyView()
        }
    }

    // MARK: Actions

    private var footer: some View {
        HStack(spacing: 0) {
            if status.state == .paused {
                FooterButton(title: "Resume", systemImage: "play.fill") { model.resume() }
            } else {
                FooterButton(title: "Pause", systemImage: "pause.fill") { model.pause() }
                    .disabled(!model.daemonReachable)
            }
            FooterButton(title: "Reconnect", systemImage: "arrow.clockwise") { model.reconnect() }
                .disabled(!model.daemonReachable || status.state == .paused || status.state == .capped)
            FooterButton(title: mirror.running ? "Stop" : "Mirror",
                         systemImage: mirror.running ? "stop.fill" : "rectangle.on.rectangle") {
                mirror.toggle(device: status.device, serial: status.serial)
            }
            .disabled(!mirror.running && !phonePresent)
            .help("Show and control the phone in a window")
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 3)
    }

    private var moreIcon: some View {
        Image(systemName: "ellipsis")
            .font(.system(size: 14, weight: .medium))
            .frame(width: 40, height: 40)
            .contentShape(Rectangle())
    }

    private var options: some View {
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
            moreIcon
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .accessibilityLabel("Cord options")
        .fixedSize()
    }
}

/// Sample the desktop once behind the whole panel, including the sessions view.
private struct PanelBackdrop: NSViewRepresentable {
    func makeNSView(context: Context) -> NSVisualEffectView {
        let view = NSVisualEffectView()
        view.material = .popover
        view.blendingMode = .behindWindow
        view.state = .active
        return view
    }

    func updateNSView(_ view: NSVisualEffectView, context: Context) {}
}

enum CordStyle {
    static let width: CGFloat = 304

    // Keep the surfaces neutral in either system appearance.
    private static func adaptive(_ light: UInt32, _ dark: UInt32) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            let rgb = appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light
            return NSColor(srgbRed: CGFloat(rgb >> 16) / 255, green: CGFloat((rgb >> 8) & 255) / 255,
                           blue: CGFloat(rgb & 255) / 255, alpha: 1)
        })
    }

    static let background = adaptive(0xFAFAFA, 0x191919)
    static let surface = adaptive(0xEEEEEE, 0x252525)
    static let mint = adaptive(0x007552, 0x65E4B0)
}

struct CordButtonStyle: ButtonStyle {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.isEnabled) private var enabled
    @State private var hovered = false

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .background {
                RoundedRectangle(cornerRadius: 7).fill(Color.primary.opacity(hovered && enabled ? 0.07 : 0))
            }
            .opacity(enabled ? 1 : 0.45)
            .scaleEffect(configuration.isPressed && !reduceMotion ? 0.96 : 1)
            .animation(reduceMotion ? nil : .easeOut(duration: 0.12), value: configuration.isPressed)
            .onHover { hovered = $0 }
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
                    .fill(fraction >= 1 ? Color.red : fraction >= 0.8 ? Color.orange : CordStyle.mint)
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
        guard let v = Double(t), v >= 0, v * 1_000_000_000 < Double(Int64.max) else { return nil }
        return Int64(v * 1_000_000_000)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Data plan").font(.system(size: 15, weight: .semibold))
            HStack {
                Text("Billing period").foregroundStyle(.secondary)
                Spacer()
                Picker("Billing period", selection: $daily) {
                    Text("Monthly").tag(false)
                    Text("Daily").tag(true)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
            }
            HStack {
                Text("Allowance").foregroundStyle(.secondary)
                Spacer()
                TextField("No limit", text: $capGB)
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
            Toggle("Reset usage now", isOn: $resetCounter)
                .toggleStyle(.checkbox)
                .foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Cancel", action: onCancel).keyboardShortcut(.cancelAction)
                Button("Save") {
                    if let cap = capBytes { onSave(daily ? "daily" : "monthly", resetDay, cap, cutOff && cap > 0, resetCounter) }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(capBytes == nil)
            }
            .controlSize(.regular)
        }
        .font(.system(size: 13))
    }
}

private struct FooterButton: View {
    let title: String
    let systemImage: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: 5) {
                Image(systemName: systemImage).font(.system(size: 11)).foregroundStyle(.secondary)
                Text(title).font(.system(size: 12))
            }
            .lineLimit(1)
            .frame(maxWidth: .infinity, minHeight: 40)
            .padding(.horizontal, 1)
            .contentShape(Rectangle())
        }
        .buttonStyle(CordButtonStyle())
    }
}
