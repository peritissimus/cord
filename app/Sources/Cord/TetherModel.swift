import Foundation
import Observation

/// Mirrors the daemon's /status payload.
struct TetherStatus: Decodable, Equatable {
    enum State: String, Decodable {
        case waiting, unauthorized, tetheringMode = "tethering_mode", starting, connected, paused, error
    }

    var state: State
    var message: String
    var device: String?
    var since: Date?
    var upTotal: Int64
    var downTotal: Int64
    var upRate: Int64
    var downRate: Int64
    var connections: Int

    enum CodingKeys: String, CodingKey {
        case state, message, device, since, connections
        case upTotal = "up_total", downTotal = "down_total", upRate = "up_rate", downRate = "down_rate"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        state = (try? c.decode(State.self, forKey: .state)) ?? .error
        message = try c.decode(String.self, forKey: .message)
        device = try c.decodeIfPresent(String.self, forKey: .device)
        upTotal = try c.decode(Int64.self, forKey: .upTotal)
        downTotal = try c.decode(Int64.self, forKey: .downTotal)
        upRate = try c.decode(Int64.self, forKey: .upRate)
        downRate = try c.decode(Int64.self, forKey: .downRate)
        connections = try c.decode(Int.self, forKey: .connections)
        if let s = try c.decodeIfPresent(String.self, forKey: .since) {
            // Go encodes RFC 3339 with nanoseconds, e.g. 2026-12-03T00:43:36.435349+05:30
            let f = ISO8601DateFormatter()
            f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            since = f.date(from: s) ?? ISO8601DateFormatter().date(from: s)
        }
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
