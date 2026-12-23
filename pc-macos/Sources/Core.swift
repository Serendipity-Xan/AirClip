import Foundation
import Darwin

struct Device: Codable, Equatable {
    let id: String
    var name: String
    let platform: String
    var alias: String? = nil
    var online: Bool? = nil
    var hidden: Bool? = nil
    var keep: Bool? = nil
    var mask: Int? = nil
    var blockedReason: String? = nil
    var lanOnline, serverOnline, pending: Bool?
    var policyMask, conflict: Int?
    var address: String?

    // Keep availability LAN-only. Direct is permission to attempt P2P, not a live connection.
    var canStore, canDirect, canPull: Bool?
    var lastSeen: Int64?
    var pullKey: String?
    var pullChanged, canDefaultPull: Bool?
    var phoneAvailable: Bool {
        guard !id.isEmpty, hidden != true, online == true, canPull == true,
              pullChanged != true, pullKey?.isEmpty == false else { return false }
        switch platform.lowercased() {
        case "android": return true
        case "windows", "macos": return available
        default: return false
        }
    }
    var prefersP2P: Bool { !available && canDirect == true && serverOnline == true }
    var lan: Bool { lanOnline ?? (online == true && serverOnline != true) }
    var available: Bool { lan && ((mask ?? 1) & 1) != 0 }
    var presence: String {
        if lan { return serverOnline == true ? "局域网与服务器在线" : "局域网在线" }
        return serverOnline == true ? "仅服务器在线" : "离线"
    }
}

// Relay handles are local to a helper session. Only display metadata
// crosses into the page, never a transfer URL, body or sender's wire ID.
struct RelayItem: Decodable, Equatable {
    let id, target: String
    let name, device, kind, route, batch: String?
    let size, expiresAtMs: Int64?
    let inFlight: Bool?
    let index, total: Int?

    var expired: Bool {
        guard let ms = expiresAtMs, ms > 0 else { return false }
        return Date(timeIntervalSince1970: Double(ms) / 1000) <= Date()
    }

    var row: Command {
        ["id": id, "target": target, "name": name ?? "", "device": device ?? "",
         "kind": kind ?? "", "route": route ?? "", "batch": batch ?? "",
         "inFlight": inFlight == true, "expiresAtMs": expiresAtMs ?? 0,
         "size": size ?? -1, "index": index ?? 0, "total": max(1, total ?? 1)]
    }
}

struct CoreEvent: Decodable {
    let event: String
    let name, dir, qr, version, message, id, kind, text: String?
    let auto, joined, lanReady, cancellable, pausable, remotePaused: Bool?
    let direction, device, target, phase, path: String?
    let storageOffer: String?
    let lanResume: String? // private journal commitment, never sent to WebKit
    let lanPreflight: Bool? // first-send gate has not requested a checkpoint
    let body: Data? // Private phoneClipboard bytes, decoded off the main queue.
    let size, done, speed, deadlineMs: Int64?
    let paths, ids: [String]?
    let devices: [Device]?
    let defaultPull: String?
    let items, outgoing: [RelayItem]?
    let uri, batch, route, singleImageMode, batchMode: String?
    let index, total, lanPort, activePort, cacheDays, cacheMB: Int?
    let allowFiles, groupChanged, localPaused, wholePaused, awaitDelivery: Bool?
    let unconfirmed, partial: Bool?
    let transferSequence: UInt64?
    let groupEpoch, session: UInt64?
    let op, deviceID, serverURL, status, token: String?
    let totalBytes: Int64?
    let hasToken, sendLANOnly, disconnected, connected, generated: Bool?
    let relayMaxThreads, mb: Int?
    let hours: Double?
}

typealias Command = [String: Any]

// The helper owns all network traffic. Keep both pipes independent so large
// screenshots cannot block incoming events or the AppKit run loop.
final class Core {
    let instanceID = UUID()
    private let helper = Process()
    private let input = Pipe()
    private let output = Pipe()
    private let writer = DispatchQueue(label: "AirClip.commands")
    private let reader = DispatchQueue(label: "AirClip.events")
    private var stopped = false // main queue only
    private(set) var groupEpoch: UInt64 = 0 // captured when enqueuing, before asynchronous payload preparation
    private var afterExit: [() -> Void] = []
    var running: Bool { helper.isRunning }

    func whenExited(_ finish: @escaping () -> Void) {
        if helper.isRunning { afterExit.append(finish) } else { finish() }
    }

    private func didExit() {
        let callbacks = afterExit
        afterExit.removeAll()
        for finish in callbacks { finish() }
    }
    var onEvent: ((CoreEvent) -> Void)?
    var onError: ((String) -> Void)?
    var onWarning: ((String) -> Void)?

    static func supportFolder() throws -> URL {
        let manager = FileManager.default
        let support = try manager.url(for: .applicationSupportDirectory, in: .userDomainMask,
                                      appropriateFor: nil, create: true).appendingPathComponent("AirClip")
        try manager.createDirectory(at: support, withIntermediateDirectories: true,
                                    attributes: [.posixPermissions: 0o700])
        return support
    }

    func start() throws {
        let support = try Core.supportFolder()
        let downloads = try FileManager.default.url(for: .downloadsDirectory, in: .userDomainMask,
                                        appropriateFor: nil, create: false)
        helper.executableURL = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/airclip-core")
        helper.arguments = [support.path]
        helper.standardInput = input
        helper.standardOutput = output
        helper.standardError = FileHandle.nullDevice
        signal(SIGPIPE, SIG_IGN)
        helper.terminationHandler = { [weak self] _ in
            DispatchQueue.main.async { self?.didExit() }
        }
        try helper.run()
        reader.async { self.readLines() }
        let initial: Command = ["op": "init", "dir": downloads.appendingPathComponent("AirClip").path]
        send(initial.merging(Devices.legacySettings()) { current, _ in current })
    }

    func send(_ command: Command) {
        enqueue { command }
    }

    func enqueue(_ build: @escaping () -> Command?) {
        guard !stopped else { return }
        let epoch = groupEpoch
        writer.async {
            guard var command = build() else { return }
            command["groupEpoch"] = epoch
            do {
                var line = try JSONSerialization.data(withJSONObject: command, options: .withoutEscapingSlashes)
                // Leave room for the helper's 128 MiB line limit. Always answer reads.
                if line.count >= (128 << 20) {
                    DispatchQueue.main.async { self.onWarning?("剪贴板内容过大，请改为发送文件。") }
                    guard let id = command["id"] as? String else { return }
                    line = try JSONSerialization.data(withJSONObject: ["op": "clipboard", "kind": "error", "reason": "unsupported", "id": id, "groupEpoch": epoch])
                }
                line.append(10)
                try self.input.fileHandleForWriting.write(contentsOf: line)
            } catch {
                DispatchQueue.main.async { self.disconnected() }
            }
        }
    }

    private func readLines() {
        let decoder = JSONDecoder()
        var pending = Data()
        let fd = output.fileHandleForReading.fileDescriptor
        var buffer = [UInt8](repeating: 0, count: 65536)
        while true {
            // A pipe frame can be much smaller than the read buffer. Deliver
            // each available fragment immediately, even if the helper goes idle.
            let count = buffer.withUnsafeMutableBytes { Darwin.read(fd, $0.baseAddress, $0.count) }
            if count < 0 && errno == EINTR { continue }
            guard count > 0 else { break }
            let chunk = Data(buffer.prefix(count))
            do {
                var start = chunk.startIndex
                for end in chunk.indices where chunk[end] == 10 {
                    pending.append(chunk[start..<end])
                    if let event = try? decoder.decode(CoreEvent.self, from: pending) {
                        DispatchQueue.main.async {
                            if event.event == "paired", let epoch = event.groupEpoch { self.groupEpoch = epoch }
                            self.onEvent?(event)
                        }
                    } else {
                        DispatchQueue.main.async { self.onWarning?("无法解析传输服务的消息。") }
                    }
                    pending.removeAll(keepingCapacity: pending.count < 65536)
                    start = end + 1
                }
                pending.append(chunk[start...])
                if pending.count >= 128 << 20 { break }
            }
        }
        DispatchQueue.main.async { self.disconnected() }
    }

    private func disconnected() {
        guard !stopped else { return }
        onError?("传输服务已断开。")
        stop()
    }

    func stop() {
        guard !stopped else { return }
        stopped = true
        onEvent = nil
        onError = nil
        onWarning = nil
        // EOF lets the helper cancel transfers and close its listeners first.
        let process = helper
        writer.async { try? self.input.fileHandleForWriting.close() }
        DispatchQueue.global().asyncAfter(deadline: .now() + 3) {
            if process.isRunning { process.terminate() }
        }
    }
}
