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
        let original = try Data(contentsOf: URL(fileURLWithPath: icon))
        let image = try message(["event": "publish", "kind": "image", "paths": [icon]])
        precondition(Clipboard.publish(image, board: board))
        let data = Clipboard.read(allowFiles: false, board: board).payload["png"] as? String
        precondition(data?.hasPrefix("iVBORw0KGgo") == true)
        precondition(Clipboard.publish(kind: "files", paths: [icon], board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == [icon])
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        let unchanged = try Data(contentsOf: URL(fileURLWithPath: icon))
        precondition(unchanged == original)
        for marker in ["org.nspasteboard.ConcealedType", "org.nspasteboard.TransientType"] {
            let item = NSPasteboardItem()
            item.setString("private", forType: .string)
            item.setData(Data(), forType: .init(marker))
            board.clearContents()
            precondition(board.writeObjects([item]))
            precondition(Clipboard.read(allowFiles: true, board: board).payload["kind"] as? String == "empty")
        }
        precondition(Clipboard.publish(kind: "text", paths: [], text: "file:///private/test", board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["kind"] as? String == "empty")
        let preview = NSPasteboardItem()
        preview.setString("airclip://pair?token=example", forType: .string)
        preview.setData(original, forType: .png)
        board.clearContents()
        precondition(board.writeObjects([preview]))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["kind"] as? String == "empty")
        let directory = URL(fileURLWithPath: icon).deletingLastPathComponent()
        board.clearContents()
        precondition(board.writeObjects([directory as NSURL]))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["kind"] as? String == "empty")
        precondition(Clipboard.read(allowFiles: true, allowFolders: true, board: board).payload["paths"] as? [String] == [directory.path])
        let paths = Array(CommandLine.arguments.dropFirst())
        let files = try message(["event": "publish", "kind": "files", "paths": paths])
        precondition(Clipboard.publish(files, board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == paths)
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        precondition(FileDropView.paths(from: board) == paths)
        let drop = FileDropView(frame: NSRect(x: 0, y: 0, width: 24, height: 24))
        let point = NSPoint(x: 12, y: 12)
        let first = FileDropView.Target(group: "home", id: "phone")
        var destination: FileDropView.Target? = nil
        var warnings = 0, delivered: [String] = [], highlights: [Bool] = []
        drop.destination = { destination }
        drop.onUnavailable = { warnings += 1 }
        drop.onHover = { highlights.append($0) }
        drop.onDrop = { id, files in precondition(files == paths); delivered.append(id) }
        precondition(drop.beginDrag(from: board, mask: .copy).isEmpty)
        precondition(drop.updateDrag(mask: .copy).isEmpty && warnings == 1 && highlights.isEmpty)
        destination = first
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        destination = FileDropView.Target(group: first.group, id: "tablet")
        precondition(drop.updateDrag(mask: .copy).isEmpty && highlights == [true, false])
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        destination = first
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        destination = FileDropView.Target(group: "work", id: first.id)
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        destination = first
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        destination = nil
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        destination = first
        precondition(drop.beginDrag(from: board, mask: .move).isEmpty)
        precondition(drop.updateDrag(mask: .copy) == .copy)
        drop.draggingExited(nil)
        precondition(!drop.performDrop(from: board, mask: .copy, at: point) && delivered.isEmpty)
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        precondition(drop.performDrop(from: board, mask: .copy, at: point))
        precondition(delivered == [first.id] && highlights.last == false)
        precondition(DropZone.modifiers("ctrl+shift") == [.control, .shift])
        precondition(DropZone.modifiers("cmd+cmd") == nil && DropZone.modifiers("") == nil)
        precondition(Clipboard.publish(kind: "text", paths: [], text: "示例\nAirClip://pair?token=example", board: board))
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        let suite = UUID().uuidString
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        var peers = Devices(defaults)
        var a = Device(id: "a", name: "同名手机", platform: "android")
        var b = Device(id: "b", name: "同名手机", platform: "android")
        defaults.set(try JSONEncoder().encode([a, b]), forKey: "known")
        defaults.set(a.id, forKey: "defaultTarget")
        defaults.set(b.id, forKey: "lastTarget")
        let legacy = Devices.legacySettings(defaults)
        precondition((legacy["legacyDevices"] as? [[String: String]])?.count == 2)
        precondition(legacy["legacyTarget"] as? String == a.id && peers.destination == nil)
        a.online = false; a.alias = "私人手机"; b.online = true; b.alias = "工作手机"
        peers.update([a, b], preferred: a.id)
        precondition(Devices.legacySettings(defaults).isEmpty)
        precondition(peers.targets.map(\.name) == ["工作手机"] && peers.online.count == 1)
        precondition(peers.destination?.id == a.id && peers.destination?.name == "私人手机")
        precondition(peers.dropTargets(waitingFor: a.id).map(\.id) == [a.id, b.id])
        precondition(peers.dropTargets(waitingFor: "").map(\.id) == [b.id])
        a.keep = true
        peers.update([a, b], preferred: a.id)
        precondition(peers.targets.count == 2 && peers.online.count == 1)
        precondition(peers.dropTargets(waitingFor: a.id).map(\.id) == [a.id, b.id])
        peers.select(b.id)
        peers.update([a, b], preferred: a.id)
        precondition(peers.selected == b.id && peers.preferred == a.id)
        peers.update([])
        precondition(peers.destination == nil && peers.targets.isEmpty)
        peers.update([a, b], preferred: a.id)
        precondition(peers.selected == b.id)
        peers = Devices(defaults)
        peers.update([a, b], preferred: a.id)
        precondition(peers.destination?.id == a.id)
        a.hidden = true; a.online = true
        peers.update([b, a], preferred: "")
        peers.select(a.id)
        precondition(peers.destination == nil && peers.peer(a.id) == nil && peers.targets.count == 1)
        precondition(peers.dropTargets(waitingFor: a.id).map(\.id) == [b.id])
        a.hidden = false; a.alias = ""
        peers.update([b, a], preferred: "")
        precondition(peers.destination == nil && peers.peer(a.id)?.name == a.name)
        peers.select(a.id)
        peers.update([b], preferred: "")
        precondition(peers.destination == nil && peers.known.count == 1)
        peers.select(b.id)
        precondition(peers.destination?.id == b.id && peers.preferred.isEmpty)
        let originalGroup = peers.group
        peers.reset(groupChanged: false)
        precondition(peers.selected.isEmpty && peers.preferred.isEmpty && peers.group == originalGroup)
        peers.reset()
        precondition(peers.known.isEmpty && peers.preferred.isEmpty && peers.group != originalGroup)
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
        history.removeFailure(history.records[0].id)
        precondition(history.records.count == 1)
        let sensitive = try message(["event": "transfer", "phase": "success", "id": "pair-link",
                                     "kind": "text", "text": "注意 AirClip://Pair?token=sample"])
        history.update(sensitive, group: peers.group)
        precondition(history.text(history.records[0].id) == nil)
        func job(_ id: String, _ index: Int, _ phase: String, remote: Bool = false) throws -> CoreEvent {
            try message(["event": "transfer", "phase": phase, "direction": "send", "batch": "batch", "index": index,
                         "total": 3, "id": id, "target": "phone", "name": "example", "path": icon,
                         "size": 100, "done": phase == "success" ? 100 : 30, "speed": 5,
                         "pausable": true, "cancellable": true, "remotePaused": remote])
        }
        history.update(try job("one", 0, "running"), group: peers.group)
        history.update(try job("one", 0, "success"), group: peers.group)
        precondition(history.tasks.isEmpty)
        let textID = reloaded.records[0].id
        precondition(history.text(textID) == "private-body")
        history.clear() // A receiving batch can have a gap between files.
        precondition(history.text(textID) == nil && history.records.isEmpty)
        history.update(try job("three", 2, "paused", remote: true), group: peers.group)
        history.update(try job("two", 1, "running"), group: peers.group)
        precondition(history.tasks.compactMap { $0["ID"] as? String } == ["one", "two", "three"])
        precondition(history.tasks[0]["State"] as? String == "done" && history.tasks[0]["Cancellable"] as? Bool == false)
        precondition(history.tasks[0]["path"] == nil && history.tasks[0]["Path"] == nil)
        history.update(transfer, group: peers.group)
        precondition(history.tasks.compactMap { $0["Bytes"] as? Int64 } == [100, 30, 30])
        history.clear()
        history.flush()
        precondition(history.records.isEmpty && Journal(folder: folder).records.isEmpty)
        precondition(history.tasks.compactMap { $0["ID"] as? String } == ["one", "two", "three"])
        precondition(history.tasks.compactMap { $0["Bytes"] as? Int64 } == [100, 30, 30])
        let selectedJobs = #"{"ids":["one","two","two","three","stale"],"whole":true}"#
        let pauseCommand = history.control("pause", id: "", value: selectedJobs)
        precondition(pauseCommand?["ids"] as? [String] == ["two"] && pauseCommand?["whole"] as? Bool == true)
        precondition(history.control("cancel", id: "", value: selectedJobs)?["ids"] as? [String] == ["three", "two"])
        precondition(history.control("pause", id: "two", value: selectedJobs) == nil)
        precondition(history.control("resume", id: "three", value: "") == nil)
        precondition(history.control("cancel", id: "", value: "invalid") == nil)
        history.update(try job("two", 1, "failed"), group: peers.group)
        let failure = history.records[0]
        precondition(failure.canRetry(group: peers.group) && !failure.canRetry(group: "different-group"))
        history.removeFailure(failure.id)
        history.flush()
        precondition(!Journal(folder: folder).records.contains { $0.id == failure.id })
        precondition(history.active.count == 1 && FileManager.default.fileExists(atPath: icon))
        history.interrupt(group: peers.group)
        precondition(history.tasks.isEmpty && history.records[0].state == "failed")
        history.clear()
        history.flush()
        precondition(Journal(folder: folder).records.isEmpty && FileManager.default.fileExists(atPath: icon))
        print("Passed AppKit pasteboards, drag keys, offline target safety and journal checks")
    }
}
