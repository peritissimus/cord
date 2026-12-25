import AppKit
import Foundation
import Observation

/// Mirrors the phone's screen in a window on the Mac and forwards mouse and
/// keyboard to it, by running scrcpy (https://github.com/Genymobile/scrcpy)
/// against the USB-connected phone. Cord only launches and stops it.
@MainActor
@Observable
final class PhoneMirror {
    private(set) var running = false
    private(set) var error: String?

    private var process: Process?
    private var stderrTail = ""

    init() {
        // Don't leave a mirror window behind when Cord quits.
        NotificationCenter.default.addObserver(
            forName: NSApplication.willTerminateNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.process?.terminate() }
        }
    }

    func toggle(device: String?, serial: String?) {
        running ? stop() : start(device: device, serial: serial)
    }

    func stop() {
        process?.terminate()
    }

    func start(device: String?, serial: String?) {
        guard process == nil else { return }
        error = nil
        guard let scrcpy = Self.find("scrcpy") else {
            error = "scrcpy not found: brew install scrcpy"
            return
        }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: scrcpy)
        p.arguments = [
            // The daemon's phone, or without one the phone on the cable.
            serial.map { "--serial=\($0)" } ?? "--select-usb",
            "--stay-awake",                 // keep the screen on while mirrored (and plugged in)
            "--window-title", device.map { "Cord · \($0)" } ?? "Cord",
        ]
        // Apps launched from Finder get a bare PATH; point scrcpy at the same adb as the daemon.
        var env = ProcessInfo.processInfo.environment
        if let adb = Self.find("adb") { env["ADB"] = adb }
        env["PATH"] = (Self.searchPath + [env["PATH"] ?? ""]).joined(separator: ":")
        p.environment = env

        let errPipe = Pipe()
        p.standardError = errPipe
        p.standardOutput = FileHandle.nullDevice
        stderrTail = ""
        errPipe.fileHandleForReading.readabilityHandler = { [weak self] h in
            let chunk = String(decoding: h.availableData, as: UTF8.self)
            guard !chunk.isEmpty else { return }
            Task { @MainActor in
                guard let self else { return }
                self.stderrTail = String((self.stderrTail + chunk).suffix(2000))
            }
        }
        p.terminationHandler = { [weak self] proc in
            errPipe.fileHandleForReading.readabilityHandler = nil
            let status = proc.terminationStatus
            let reason = proc.terminationReason
            Task { @MainActor in
                guard let self else { return }
                self.process = nil
                self.running = false
                // Closing the window or Stop exits cleanly; anything else is worth showing.
                if reason == .exit && status != 0 {
                    self.error = Self.summarize(self.stderrTail)
                }
            }
        }
        do {
            try p.run()
            process = p
            running = true
        } catch {
            self.error = "could not start scrcpy: \(error.localizedDescription)"
        }
    }

    // MARK: Helpers

    private static let searchPath = ["/opt/homebrew/bin", "/usr/local/bin"]
    /// scrcpy + adb bundled by the prebuilt installer; last, so a Homebrew
    /// install wins (same order as the daemon's findADB).
    private static let bundled = "/usr/local/lib/cord/scrcpy"

    private static func find(_ name: String) -> String? {
        let env = ProcessInfo.processInfo.environment["PATH"]?.split(separator: ":").map(String.init) ?? []
        for dir in env + searchPath + [bundled] {
            let path = (dir as NSString).appendingPathComponent(name)
            if FileManager.default.isExecutableFile(atPath: path) { return path }
        }
        return nil
    }

    /// scrcpy's last ERROR line, lowercased to match the panel's voice.
    private static func summarize(_ log: String) -> String {
        let lines = log.split(separator: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
        if let line = lines.last(where: { $0.hasPrefix("ERROR:") }) {
            return "mirror: " + line.dropFirst("ERROR:".count).trimmingCharacters(in: .whitespaces).lowercased()
        }
        return "mirror stopped unexpectedly"
    }
}
