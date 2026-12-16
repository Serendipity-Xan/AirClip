import AppKit

// Exercise the real macOS pasteboard encodings on a private pasteboard.
// Never replace the user's clipboard, including when running tests locally.
@main
struct PasteboardTests {
    @MainActor static func main() throws {
        _ = NSApplication.shared
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        func message(_ fields: [String: Any]) throws -> CoreEvent {
            let data = try JSONSerialization.data(withJSONObject: fields)
            return try JSONDecoder().decode(CoreEvent.self, from: data)
        }
        let text = try message(["event": "publish", "kind": "text", "text": "Mac 互传\n第二行"])
        precondition(Clipboard.publish(text, board: board))
        let read = Clipboard.read(allowFiles: false, board: board)
        precondition(read.payload["text"] as? String == text.text)
        let icon = CommandLine.arguments[1]
        let image = try message(["event": "publish", "kind": "image", "paths": [icon]])
        precondition(Clipboard.publish(image, board: board))
        let data = Clipboard.read(allowFiles: false, board: board).payload["png"] as? String
        precondition(data?.hasPrefix("iVBORw0KGgo") == true)
        let paths = Array(CommandLine.arguments.dropFirst())
        let files = try message(["event": "publish", "kind": "files", "paths": paths])
        precondition(Clipboard.publish(files, board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == paths)
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        precondition(FileDropView.paths(from: board) == paths)
        precondition(DropZone.modifiers("ctrl+shift") == [.control, .shift])
        precondition(DropZone.modifiers("cmd+cmd") == nil && DropZone.modifiers("") == nil)
        precondition(Clipboard.publish(kind: "text", paths: [], text: "示例\nAirClip://pair?token=example", board: board))
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        let suite = UUID().uuidString
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        var peers = Devices(defaults)
        let a = Device(id: "a", name: "A", platform: "android")
        let b = Device(id: "b", name: "B", platform: "android")
        peers.update([a, b])
        precondition(peers.destination == nil)
        peers.select(a.id, persist: true)
        peers.update([])
        peers.update([b])
        precondition(peers.destination == nil && peers.selected == a.id)
        peers.select(b.id)
        precondition(peers.destination == b && Devices(defaults).preferred == a.id)
        peers.reset()
        precondition(peers.known.isEmpty && peers.preferred.isEmpty)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        var history = Journal(folder: folder)
        let transfer = try message(["event": "transfer", "phase": "success", "direction": "receive",
                                    "id": "test", "name": "文本", "kind": "text", "text": "private-body", "path": icon])
        history.update(transfer, group: peers.group)
        history.flush()
        let reloaded = Journal(folder: folder)
        precondition(reloaded.records.count == 1 && reloaded.text(reloaded.records[0].id) == nil)
        let disk = try String(contentsOf: folder.appendingPathComponent("history.json"), encoding: .utf8)
        precondition(!disk.contains("private-body"))
        history.clear()
        history.flush()
        precondition(Journal(folder: folder).records.isEmpty && FileManager.default.fileExists(atPath: icon))
        print("Passed AppKit pasteboards, drag keys, offline target safety and journal checks")
    }
}
