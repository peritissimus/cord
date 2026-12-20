import AppKit
import Darwin
import SwiftUI

/// The display socket is unique even when two clients choose the same name.
struct PhoneSession: Identifiable, Sendable {
    struct Info: Decodable, Sendable {
        let name: String
        let display: Int
        let agent: String?
        let state: String?
        let backend: String?
        let persistent: Bool?
        let notice: String?

        var owner: String {
            let raw = agent ?? "MCP"
            switch raw.lowercased() {
            case "codex", "codex-mcp-client", "codex_cli_rs": return "Codex"
            case "claude", "claude-code", "claude-ai": return "Claude Code"
            default: return raw
            }
        }
        var manual: Bool { state == "manual" }
        var recovering: Bool { state == "recovering" }
        var status: String {
            switch state {
            case "manual": return "You · " + owner + " paused"
            case "recovering": return "Reconnecting · " + owner
            case "detached": return owner + " · Detached"
            case "reopen app": return owner + " · Reopen app"
            default: return owner
            }
        }
        let package: String?
        let memoryKB: Int?
        let preview: Data?
        let error: String?
    }

    let id: URL
    let info: Info

    static func load(previews: Bool) async -> [PhoneSession] {
        let directory = URL.cachesDirectory.appending(path: "Cord/sessions")
        let files = (try? FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)) ?? []
        return await withTaskGroup(of: PhoneSession?.self) { group in
            for file in files where file.pathExtension == "sock" {
                group.addTask {
                    guard let info = exchange(file, previews ? "preview" : "info") else { return nil }
                    return PhoneSession(id: file, info: info)
                }
            }
            var result: [PhoneSession] = []
            for await row in group {
                if let row { result.append(row) }
            }
            return result.sorted { $0.info.display < $1.info.display }
        }
    }

    func send(_ command: String) async -> String? {
        guard let result = Self.exchange(id, command) else { return "Could not reach this session." }
        return result.error
    }

    // One short, bounded request per connection. Only the visible session
    // panel requests frames. The server returns JPEG bytes in memory.
    private static func exchange(_ url: URL, _ command: String) -> Info? {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return nil }
        defer { Darwin.close(fd) }
        var timeout = timeval(tv_sec: command == "preview" ? 10 : 2, tv_usec: 0)
        var yes: Int32 = 1
        guard setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &yes, socklen_t(MemoryLayout.size(ofValue: yes))) == 0,
              setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout.size(ofValue: timeout))) == 0
        else { return nil }
        var addr = sockaddr_un()
        let path = url.path.utf8CString
        guard path.count <= MemoryLayout.size(ofValue: addr.sun_path) else { return nil }
        addr.sun_family = sa_family_t(AF_UNIX)
        addr.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &addr.sun_path) { $0.copyBytes(from: path.map { UInt8(bitPattern: $0) }) }
        let connected = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connected == 0 else { return nil }
        let request = command + "\n"
        guard request.withCString({ Darwin.write(fd, $0, request.utf8.count) }) == request.utf8.count else { return nil }
        var bytes = Data()
        var buffer = [UInt8](repeating: 0, count: 8192)
        while bytes.count < 512 * 1024 {
            let count = Darwin.read(fd, &buffer, buffer.count)
            guard count > 0 else { break }
            bytes.append(contentsOf: buffer.prefix(count))
            if bytes.last == 10 { break }
        }
        return try? JSONDecoder().decode(Info.self, from: bytes)
    }
}

struct SessionPanel: View {
    let sessions: [PhoneSession]
    let back: () -> Void
    @State private var confirming: URL?
    @State private var pending: URL?
    @State private var closed: Set<URL> = []
    @State private var error: String?

    private var rows: [PhoneSession] { sessions.filter { !closed.contains($0.id) } }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 2) {
                Button(action: back) {
                    Image(systemName: "chevron.left")
                        .frame(width: 40, height: 42)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Back to Cord")
                Text("SESSIONS")
                    .font(.system(size: 11, weight: .semibold, design: .monospaced))
                    .tracking(1.2)
                Spacer()
                Text("\(rows.count) open")
                    .font(.system(size: 11, design: .monospaced))
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
                    .padding(.trailing, 14)
            }
            Divider()
            if rows.isEmpty {
                VStack(spacing: 8) {
                    Image(systemName: "rectangle.stack")
                        .font(.system(size: 22, weight: .light))
                        .foregroundStyle(.secondary)
                    Text("No background sessions").font(.system(size: 13, weight: .medium))
                    Text("Ask an agent to open an app in a named Cord session.")
                        .multilineTextAlignment(.center)
                        .foregroundStyle(.secondary)
                        .font(.system(size: 12))
                        .frame(maxWidth: 210)
                }
                .frame(maxWidth: .infinity, minHeight: 164)
            } else if rows.count > 3 {
                ScrollView { sessionList }.frame(height: 444)
            } else {
                sessionList
            }
            if let error {
                Text(error).font(.caption).foregroundStyle(.secondary).padding(12)
            }
        }
        .frame(width: 300)
    }

    private var sessionList: some View {
        VStack(spacing: 0) {
            ForEach(rows) { row in
                HStack(spacing: 12) {
                    Button { control(row) } label: {
                        SessionThumbnail(info: row.info)
                    }
                    .buttonStyle(.plain)
                    .disabled(!canControl(row))
                    .help(row.info.manual ? "Return control to the agent" : "Open this display and pause the agent")
                    .accessibilityLabel("\(row.info.manual ? "Return control of" : "Take over") \(row.info.name)")
                    VStack(alignment: .leading, spacing: 5) {
                        HStack(spacing: 5) {
                            Text(row.info.name).font(.system(size: 13, weight: .semibold))
                                .lineLimit(1).truncationMode(.middle).help(row.info.name)
                            if row.info.persistent == true {
                                Image(systemName: "pin.fill").font(.system(size: 10))
                                    .foregroundStyle(.secondary).help("Kept after the agent exits")
                            }
                            Spacer(minLength: 2)
                            Text("#\(row.info.display)").font(.system(size: 11, design: .monospaced))
                                .foregroundStyle(.secondary).monospacedDigit()
                        }
                        HStack(spacing: 6) {
                            Circle().fill(row.info.recovering ? Color.orange :
                                row.info.manual ? .accentColor : row.info.state == "detached" ? .secondary : .green)
                                .frame(width: 6, height: 6)
                            Text(row.info.status).font(.system(size: 11, weight: .medium))
                                .lineLimit(1).help(row.info.status)
                        }
                        if confirming == row.id {
                            Text("Unsaved work may be lost.").font(.caption)
                            HStack {
                                Button("Cancel") { confirming = nil }
                                Button("Close", role: .destructive) { send("close", row) }
                                    .disabled(pending != nil)
                            }.controlSize(.small)
                        } else {
                            Text(row.info.notice ?? row.info.package ?? (row.info.recovering ? "Waiting for phone" : "Loading app…"))
                                .font(.system(size: 10.5, design: .monospaced))
                                .foregroundStyle(.secondary)
                                .lineLimit(1).truncationMode(.middle)
                                .help(row.info.notice ?? row.info.package ?? "")
                            HStack(spacing: 5) {
                                Image(systemName: "memorychip")
                                Text(row.info.memoryKB.map { "\(($0 + 512) / 1024) MiB" } ?? "—")
                                if let backend = row.info.backend {
                                    Text("·").foregroundStyle(.tertiary)
                                    Text(backend == "native" ? "Native" : "scrcpy")
                                }
                            }
                            .font(.system(size: 11)).monospacedDigit().foregroundStyle(.secondary)
                            .help("Android app memory (PSS), excluding display overhead")
                            HStack(spacing: 8) {
                                if row.info.backend != nil {
                                    Button(row.info.manual ? "Hand back" : "Take over") { control(row) }
                                        .disabled(!canControl(row))
                                }
                                Button("Close…") { error = nil; confirming = row.id }
                                    .disabled(pending != nil)
                            }
                            .controlSize(.small).padding(.top, 3)
                        }
                    }
                }
                .padding(.horizontal, 14)
                .frame(height: 148)
                if row.id != rows.last?.id { Divider().padding(.leading, 14) }
            }
        }
    }

    private func canControl(_ row: PhoneSession) -> Bool {
        row.info.backend != nil && !row.info.recovering && pending == nil && confirming == nil
    }

    private func control(_ row: PhoneSession) {
        send(row.info.manual ? "release" : "takeover", row)
    }

    private func send(_ command: String, _ row: PhoneSession) {
        pending = row.id
        Task {
            error = await row.send(command)
            if error == nil && command == "close" { closed.insert(row.id) }
            pending = nil
            confirming = nil
        }
    }
}

private struct SessionThumbnail: View {
    let info: PhoneSession.Info
    @State private var hovering = false
    @Environment(\.isEnabled) private var enabled
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ZStack {
            Color.primary.opacity(0.045)
            if let bytes = info.preview, let image = NSImage(data: bytes) {
                Image(nsImage: image).resizable().scaledToFit()
            } else {
                Image(systemName: info.recovering ? "arrow.triangle.2.circlepath" : "iphone")
                    .foregroundStyle(.tertiary)
            }
            if enabled && hovering {
                Color.black.opacity(0.45)
                Image(systemName: info.manual ? "arrow.uturn.backward" : "arrow.up.left.and.arrow.down.right")
                    .foregroundStyle(.white)
            }
        }
        .frame(width: 55, height: 122)
        .clipShape(RoundedRectangle(cornerRadius: 7))
        .overlay(RoundedRectangle(cornerRadius: 7).strokeBorder(.primary.opacity(0.12), lineWidth: 1))
        .onHover { hovering = $0 }
        .animation(reduceMotion ? nil : .easeOut(duration: 0.14), value: hovering)
    }
}
