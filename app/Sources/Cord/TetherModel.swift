import Foundation
import Observation
import UserNotifications

/// The phone's radio and power state (daemon: PhoneInfo).
struct PhoneInfo: Decodable, Equatable {
    var carrier: String?
    var tech: String?
    var bands: [String]?
    var level: Int
    var lteRsrp: Int?
    var nrRsrp: Int?
    var lteSinr: Int?
    var nrSinr: Int?
    var dataOn: Bool
    var roaming: Bool
    var battery: Int
    var charging: String?
    var tempC: Double?

    enum CodingKeys: String, CodingKey {
        case carrier = "operator", tech, bands, level, roaming, battery, charging
        case lteRsrp = "lte_rsrp", nrRsrp = "nr_rsrp", lteSinr = "lte_sinr", nrSinr = "nr_sinr"
        case dataOn = "data_on", tempC = "temp_c"
    }
}

/// Data used in the current billing cycle (daemon: Usage).
struct Usage: Decodable, Equatable {
    var period: String
    var resetDay: Int
    var capBytes: Int64
    var usedBytes: Int64
    var cycleEnd: Date?
    /// Stop the phone's data at the allowance (daemon: cut_off).
    var cutOff = false
    /// Running past a reached allowance until then.
    var overrideUntil: Date?

    enum CodingKeys: String, CodingKey {
        case period
        case resetDay = "reset_day", capBytes = "cap_bytes", usedBytes = "used_bytes", cycleEnd = "cycle_end"
        case cutOff = "cut_off", overrideUntil = "override_until"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        period = try c.decode(String.self, forKey: .period)
        resetDay = try c.decode(Int.self, forKey: .resetDay)
        capBytes = try c.decode(Int64.self, forKey: .capBytes)
        usedBytes = try c.decode(Int64.self, forKey: .usedBytes)
        cycleEnd = try c.decodeIfPresent(String.self, forKey: .cycleEnd).flatMap(GoDate.parse)
        cutOff = (try? c.decodeIfPresent(Bool.self, forKey: .cutOff)) ?? false
        overrideUntil = (try? c.decodeIfPresent(String.self, forKey: .overrideUntil))?.flatMap(GoDate.parse)
    }
}

/// The Mac's own network (daemon: Uplink).
struct Uplink: Decodable, Equatable {
    var interface: String?
    var name: String?
    var online: Bool
}

struct Warning: Decodable, Equatable, Identifiable {
    var code: String
    var message: String
    var id: String { code }
}

enum GoDate {
    /// Go encodes RFC 3339 with nanoseconds, e.g. 2026-12-03T00:43:36.435349+05:30
    static func parse(_ s: String) -> Date? {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f.date(from: s) ?? ISO8601DateFormatter().date(from: s)
    }
}

/// Mirrors the daemon's /status payload.
struct TetherStatus: Decodable, Equatable {
    enum State: String, Decodable {
        case waiting, unauthorized, tetheringMode = "tethering_mode", starting, connected, standby, paused, capped, error
    }

    var state: State
    var message: String
    var device: String?
    var serial: String?
    var since: Date?
    var upTotal: Int64
    var downTotal: Int64
    var upRate: Int64
    var downRate: Int64
    var connections: Int
    var ipv6 = false
    var phone: PhoneInfo?
    var usage: Usage?
    var warnings: [Warning] = []
    var uplink: Uplink?
    var preferWifi = true

    enum CodingKeys: String, CodingKey {
        case state, message, device, serial, since, connections, ipv6, phone, usage, warnings, uplink
        case preferWifi = "prefer_wifi"
        case upTotal = "up_total", downTotal = "down_total", upRate = "up_rate", downRate = "down_rate"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        state = (try? c.decode(State.self, forKey: .state)) ?? .error
        message = try c.decode(String.self, forKey: .message)
        device = try c.decodeIfPresent(String.self, forKey: .device)
        serial = try? c.decodeIfPresent(String.self, forKey: .serial)
        upTotal = try c.decode(Int64.self, forKey: .upTotal)
        downTotal = try c.decode(Int64.self, forKey: .downTotal)
        upRate = try c.decode(Int64.self, forKey: .upRate)
        downRate = try c.decode(Int64.self, forKey: .downRate)
        connections = try c.decode(Int.self, forKey: .connections)
        since = try c.decodeIfPresent(String.self, forKey: .since).flatMap(GoDate.parse)
        ipv6 = try c.decodeIfPresent(Bool.self, forKey: .ipv6) ?? false
        // Decode the newer fields leniently, so an older daemon still works.
        phone = try? c.decodeIfPresent(PhoneInfo.self, forKey: .phone)
        usage = try? c.decodeIfPresent(Usage.self, forKey: .usage)
        warnings = (try? c.decodeIfPresent([Warning].self, forKey: .warnings)) ?? []
        uplink = try? c.decodeIfPresent(Uplink.self, forKey: .uplink)
        preferWifi = (try? c.decodeIfPresent(Bool.self, forKey: .preferWifi)) ?? true
    }

    init(state: State, message: String) {
        self.state = state
        self.message = message
        upTotal = 0; downTotal = 0; upRate = 0; downRate = 0; connections = 0
    }
}

struct RateSample: Identifiable {
    let id: Int
    let date: Date
    let down: Double
    let up: Double
}

@MainActor
@Observable
final class TetherModel {
    private(set) var status = TetherStatus(state: .starting, message: "Looking for Cord…")
    private(set) var daemonReachable = true
    private(set) var history: [RateSample] = []

    private let base = URL(string: "http://127.0.0.1:9091")!
    let dashboardURL = URL(string: "http://127.0.0.1:9090/ui/")!
    private let session: URLSession = {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.timeoutIntervalForRequest = 2
        cfg.connectionProxyDictionary = [:] // talk to localhost directly
        return URLSession(configuration: cfg)
    }()
    private var sampleID = 0
    static let historyLength = 90

    init() {
        Task { await self.poll() }
    }

    private func poll() async {
        while !Task.isCancelled {
            await refresh()
            try? await Task.sleep(for: .seconds(1))
        }
    }

    func refresh() async {
        do {
            let (data, _) = try await session.data(from: base.appending(path: "status"))
            let s = try JSONDecoder().decode(TetherStatus.self, from: data)
            daemonReachable = true
            notifyNewWarnings(s.warnings)
            status = s
        } catch {
            daemonReachable = false
            status = TetherStatus(state: .error, message: "Cord service isn’t running")
        }
        record()
    }

    private func record() {
        sampleID += 1
        let connected = status.state == .connected
        history.append(RateSample(
            id: sampleID, date: .now,
            down: connected ? Double(status.downRate) : 0,
            up: connected ? Double(status.upRate) : 0))
        if history.count > Self.historyLength {
            history.removeFirst(history.count - Self.historyLength)
        }
    }

    // MARK: Data plan

    /// Sets the billing period, reset day, cap (0 = none) and cut-off; optionally zeroes the counter.
    func setPlan(period: String, resetDay: Int, capBytes: Int64, cutOff: Bool, reset: Bool = false) {
        var req = URLRequest(url: base.appending(path: "usage"))
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONSerialization.data(withJSONObject: [
            "period": period, "reset_day": resetDay, "cap_bytes": capBytes, "cut_off": cutOff, "reset": reset,
        ])
        Task {
            _ = try? await session.data(for: req)
            await refresh()
        }
    }

    /// Lets the phone's data run past a reached allowance: for some hours,
    /// until the plan resets (hours nil), or stops it again (cancel).
    func overrideCap(hours: Double? = nil, cancel: Bool = false) {
        var req = URLRequest(url: base.appending(path: "usage/override"))
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let body: [String: Any] = cancel ? ["cancel": true]
            : hours.map { ["hours": $0] } ?? ["rest_of_period": true]
        req.httpBody = try? JSONSerialization.data(withJSONObject: body)
        Task {
            _ = try? await session.data(for: req)
            await refresh()
        }
    }

    // MARK: Notifications

    /// Codes worth interrupting for; the rest only show in the panel.
    private static let notifyCodes: Set<String> = ["no_data", "data_stalled", "roaming", "too_hot", "cap_near", "cap_reached"]
    private var shownWarnings: Set<String> = []
    private var askedForNotifications = false

    /// Posts a notification when a warning first appears (again after it clears).
    private func notifyNewWarnings(_ warnings: [Warning]) {
        let current = Set(warnings.map(\.code))
        let fresh = warnings.filter { Self.notifyCodes.contains($0.code) && !shownWarnings.contains($0.code) }
        shownWarnings = current
        guard !fresh.isEmpty, Bundle.main.bundleIdentifier != nil else { return }
        let center = UNUserNotificationCenter.current()
        if !askedForNotifications {
            askedForNotifications = true
            center.requestAuthorization(options: [.alert, .sound]) { _, _ in }
        }
        for w in fresh {
            let content = UNMutableNotificationContent()
            content.title = "Cord"
            content.body = w.message
            center.add(UNNotificationRequest(identifier: "cord.\(w.code)", content: content, trigger: nil))
        }
    }

    /// Use the Mac's own network (Wi-Fi, Ethernet) when it works; phone only as fallback.
    func setPreferWifi(_ on: Bool) {
        var req = URLRequest(url: base.appending(path: "prefs"))
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONSerialization.data(withJSONObject: ["prefer_wifi": on])
        Task {
            _ = try? await session.data(for: req)
            await refresh()
        }
    }

    func pause() { post("pause") }
    func resume() { post("resume") }
    func reconnect() { post("restart") }

    private func post(_ path: String) {
        var req = URLRequest(url: base.appending(path: path))
        req.httpMethod = "POST"
        Task {
            _ = try? await session.data(for: req)
            await refresh()
        }
    }
}
