import Foundation
import Darwin

struct Device: Decodable, Equatable {
    let id, name, platform: String
}

struct CoreEvent: Decodable {
    let event: String
    let name, dir, qr, version, message, id, kind, text: String?
    let auto, joined: Bool?
    let paths: [String]?
    let devices: [Device]?
}

typealias Command = [String: Any]

// The helper owns all network traffic. Keep both pipes independent so large
// screenshots cannot block incoming events or the AppKit run loop.
final class Core {
    private let helper = Process()
    private let input = Pipe()
    private let output = Pipe()
    private let writer = DispatchQueue(label: "AirClip.commands")
    private let reader = DispatchQueue(label: "AirClip.events")
    private var stopped = false // main queue only
    var onEvent: ((CoreEvent) -> Void)?
    var onError: ((String) -> Void)?
    var onWarning: ((String) -> Void)?

    func start() throws {
        let manager = FileManager.default
        let support = try manager.url(for: .applicationSupportDirectory, in: .userDomainMask,
                                      appropriateFor: nil, create: true).appendingPathComponent("AirClip")
        try manager.createDirectory(at: support, withIntermediateDirectories: true,
                                    attributes: [.posixPermissions: 0o700])
        let downloads = try manager.url(for: .downloadsDirectory, in: .userDomainMask,
                                        appropriateFor: nil, create: false)
        helper.executableURL = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/airclip-core")
        helper.arguments = [support.path]
        helper.standardInput = input
        helper.standardOutput = output
        helper.standardError = FileHandle.nullDevice
        signal(SIGPIPE, SIG_IGN)
        try helper.run()
        reader.async { self.readLines() }
        send(["op": "init", "dir": downloads.appendingPathComponent("AirClip").path])
    }

    func send(_ command: Command) {
        enqueue { command }
    }

    func enqueue(_ build: @escaping () -> Command?) {
        guard !stopped else { return }
        writer.async {
            guard let command = build() else { return }
            do {
                var line = try JSONSerialization.data(withJSONObject: command, options: .withoutEscapingSlashes)
                // Leave room for the helper's 128 MiB line limit. Always answer reads.
                if line.count >= (128 << 20) {
                    DispatchQueue.main.async { self.onWarning?("剪贴板内容过大，请改为发送文件。") }
                    guard let id = command["id"] as? String else { return }
                    line = try JSONSerialization.data(withJSONObject: ["op": "clipboard", "kind": "empty", "id": id])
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
        do {
            while let chunk = try output.fileHandleForReading.read(upToCount: 65536), !chunk.isEmpty {
                var start = chunk.startIndex
                for end in chunk.indices where chunk[end] == 10 {
                    pending.append(chunk[start..<end])
                    if let event = try? decoder.decode(CoreEvent.self, from: pending) {
                        DispatchQueue.main.async { self.onEvent?(event) }
                    } else {
                        DispatchQueue.main.async { self.onWarning?("无法解析传输服务的消息。") }
                    }
                    pending.removeAll(keepingCapacity: true)
                    start = end + 1
                }
                pending.append(chunk[start...])
            }
        } catch { /* EOF and I/O failure both disconnect the helper. */ }
        DispatchQueue.main.async { self.disconnected() }
    }

    private func disconnected() {
        guard !stopped else { return }
        onError?("传输服务已断开，请退出并重新打开 AirClip。")
        stop()
    }

    func stop() {
        guard !stopped else { return }
        stopped = true
        onEvent = nil
        onError = nil
        onWarning = nil
        writer.async { try? self.input.fileHandleForWriting.close() }
        if helper.isRunning { helper.terminate() }
    }
}
