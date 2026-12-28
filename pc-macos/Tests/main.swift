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
        precondition(Clipboard.read(allowFiles: false, board: board).pullPayload["reason"] as? String == "requester")
        precondition(Clipboard.read(allowFiles: true, board: board).pullPayload["paths"] as? [String] == [icon])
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
        precondition(Clipboard.read(allowFiles: true, board: board).pullPayload["reason"] as? String == "unsupported")
        let paths = Array(CommandLine.arguments.dropFirst())
        let files = try message(["event": "publish", "kind": "files", "paths": paths])
        precondition(Clipboard.publish(files, board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == paths)
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        precondition(Clipboard.read(allowFiles: true, board: board).pullPayload["paths"] as? [String] == paths)
        precondition(FileDropView.paths(from: board) == paths)
        let drop = FileDropView(frame: NSRect(x: 0, y: 0, width: 24, height: 24))
        let point = NSPoint(x: 12, y: 12)
        let scope = FileDropView.Scope(helper: UUID(), group: "home", epoch: 1, session: 2)
        let first = FileDropView.Target(scope: scope, id: "phone")
        var destination: FileDropView.Target? = nil
        var warnings = 0, delivered: [String] = [], highlights: [Bool] = []
        drop.destination = { destination }
        drop.onUnavailable = { warnings += 1 }
        drop.onHover = { highlights.append($0) }
        drop.onDrop = { [weak drop] request in
            precondition(request.paths == paths)
            delivered.append(request.target.id)
            if delivered.count == 1 { precondition(drop?.performDrop(from: board, mask: .copy, at: point) == false) }
        }
        precondition(drop.beginDrag(from: board, mask: .copy).isEmpty)
        precondition(drop.updateDrag(mask: .copy).isEmpty && warnings == 1 && highlights.isEmpty)
        destination = first
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        destination = FileDropView.Target(scope: scope, id: "tablet")
        precondition(drop.updateDrag(mask: .copy).isEmpty && highlights == [true, false])
        destination = first // A stale entry cannot become valid again without re-entering.
        precondition(drop.updateDrag(mask: .copy).isEmpty)
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        let replacements: [FileDropView.Scope] = [
            .init(helper: scope.helper, group: "work", epoch: 1, session: 2),
            .init(helper: scope.helper, group: "home", epoch: 2, session: 2),
            .init(helper: scope.helper, group: "home", epoch: 1, session: 3),
            .init(helper: UUID(), group: "home", epoch: 1, session: 2)
        ]
        for replacement in replacements {
            destination = first
            precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
            destination = FileDropView.Target(scope: replacement, id: first.id)
            precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        }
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
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        board.clearContents()
        precondition(board.setString("https://example.org/", forType: .URL))
        precondition(!drop.performDrop(from: board, mask: .copy, at: point))
        precondition(drop.beginDrag(from: board, mask: .copy).isEmpty)
        board.clearContents()
        precondition(board.setString("selected text", forType: .string))
        precondition(drop.beginDrag(from: board, mask: .copy).isEmpty)
        precondition(delivered == [first.id] && highlights.last == false)
        precondition(DropZone.modifiers("ctrl+shift") == [.control, .shift])
        precondition(DropZone.modifiers("cmd+cmd") == nil && DropZone.modifiers("") == nil)
        precondition(Clipboard.publish(kind: "text", paths: [], text: "示例\nAirClip://pair?token=example", board: board))
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        let suite = UUID().uuidString
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        try verifyPullSources(defaults: defaults, message: message)
        try verifyDesktopPull(board: board)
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
        a.mask = 0; a.blockedReason = "策略不可用"
        peers.update([a, b], preferred: a.id)
        precondition(peers.destination?.mask == 0 && peers.destination?.blockedReason == a.blockedReason)
        precondition(peers.rows[0]["mask"] as? Int == 0 && peers.rows[0]["blockedReason"] as? String == a.blockedReason)
        precondition(peers.rows[1]["mask"] as? Int == 1 && peers.rows[1]["blockedReason"] as? String == "")
        var server = b
        server.lanOnline = false
        server.serverOnline = true
        server.mask = 1
        server.pending = true
        server.policyMask = 7
        server.conflict = 6
        server.address = "127.0.0.1:1234"
        peers.update([a, server], preferred: a.id)
        precondition(peers.peer(b.id)?.presence == "仅服务器在线" && peers.peer(b.id)?.available == false)
        precondition(peers.rows[1]["online"] as? Bool == true && peers.rows[1]["lan"] as? Bool == false)
        precondition(peers.rows[1]["policyMask"] as? Int == 7 && peers.rows[1]["conflict"] as? Int == 6)
        precondition(peers.rows[1]["pending"] as? Bool == true && peers.rows[1]["address"] as? String == server.address)
        precondition(peers.rows[1]["canStore"] as? Bool == false && peers.rows[1]["canDirect"] as? Bool == false)
        server.mask = 0
        server.conflict = 0
        server.canStore = true
        peers.update([a, server], preferred: a.id)
        precondition(peers.rows[1]["canStore"] as? Bool == true && peers.rows[1]["available"] as? Bool == false)
        server.canDirect = true
        peers.update([a, server], preferred: a.id)
        precondition(server.prefersP2P && server.presence == "仅服务器在线" && !server.available)
        precondition(peers.rows[1]["canDirect"] as? Bool == true && peers.rows[1]["lanOnline"] as? Bool == false)
        server.serverOnline = false
        precondition(!server.prefersP2P)
        server.serverOnline = true
        server.lanOnline = true
        for mask in 0...7 {
            server.mask = mask
            precondition(server.available == (mask & 1 == 1))
            precondition(server.prefersP2P == (mask & 1 == 0))
        }
        a.mask = nil; a.blockedReason = nil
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
        precondition(try! history.clear(history.review(.all)!, retrying: [])) // A receiving batch can have a gap between files.
        precondition(history.text(textID) == nil && history.records.isEmpty)
        history.update(try job("three", 2, "paused", remote: true), group: peers.group)
        history.update(try job("two", 1, "running"), group: peers.group)
        precondition(history.tasks.compactMap { $0["ID"] as? String } == ["one", "two", "three"])
        precondition(history.tasks[0]["State"] as? String == "done" && history.tasks[0]["Cancellable"] as? Bool == false)
        precondition(history.tasks[0]["path"] == nil && history.tasks[0]["Path"] == nil)
        history.update(transfer, group: peers.group)
        precondition(history.tasks.compactMap { $0["Bytes"] as? Int64 } == [100, 30, 30])
        precondition(history.review(.all) == nil) // A replay did not restore the cleared record.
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
        let both = try message(["event":"transfer", "id":"three", "batch":"batch", "target":"phone",
                                   "direction":"send", "index":2, "total":3, "phase":"paused", "pausable":true,
                                "remotePaused":true, "localPaused":true])
        history.update(both, group: peers.group)
        precondition(history.control("resume", id: "three", value: "")?["id"] as? String == "three")
        precondition(history.control("resume", id: "", value: selectedJobs)?["ids"] as? [String] == ["three"])
        let carrier = try message(["event":"transfer", "id":"three", "batch":"batch", "target":"phone",
                                   "direction":"send", "index":2, "total":3, "phase":"running", "pausable":true,
                                   "wholePaused":true, "localPaused":false])
        history.update(carrier, group: peers.group)
        precondition(history.control("resume", id: "three", value: "") == nil)
        precondition(history.control("resume", id: "", value: selectedJobs)?["ids"] as? [String] == ["three"])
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
        precondition(try! history.clear(history.review(.all)!, retrying: []))
        history.flush()
        precondition(Journal(folder: folder).records.isEmpty && FileManager.default.fileExists(atPath: icon))
        try verifyLegacyHistory(folder: folder, icon: icon, message: message)
        try verifyTaskEvents(folder: folder, message: message)
        try verifyUnconfirmedHistory(folder: folder, message: message)
        try verifyTextBoundary(folder: folder, board: board, message: message)
        try verifyJournal(folder: folder, message: message)
        try verifyHistoryScopes(folder: folder, message: message)
        try verifyResumeDuringClear(folder: folder, message: message)
        try verifyLANInterrupt(folder: folder, message: message)
        try verifyAutomaticCopy(board: board, icon: icon, folder: folder, message: message)
        print("Passed AppKit pasteboards, drag keys, offline target safety and journal checks")
    }

    @MainActor private static func verifyDesktopPull(board: NSPasteboard) throws {
        for platform in ["windows", "macOS"] {
            var peer = Device(id: "desk", name: "PC", platform: platform, online: true,
                              lanOnline: true, canPull: true, pullKey: "fixture")
            precondition(peer.phoneAvailable)
            peer.lanOnline = false
            peer.serverOnline = true
            precondition(!peer.phoneAvailable)
            peer.lanOnline = true
            peer.mask = 0
            precondition(!peer.phoneAvailable)
        }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("pull #1.txt"), link = dir.appendingPathComponent("link")
        try Data("fixture".utf8).write(to: file)
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: file)
        for paths in [[], [file.path, file.path], [link.path], [dir.path], [file.path + ".gone"]] {
            precondition(PhonePull.receivedFile(paths, directory: dir.path) == nil)
        }
        precondition(PhonePull.receivedFile([file.path], directory: dir.deletingLastPathComponent().path) == nil)
        let valid = PhonePull.receivedFile([file.path], directory: dir.path)!
        let pull = PhonePull(id: "read", target: "pc", session: 1, epoch: 2,
                             revision: board.changeCount, key: "fixture", useDefault: false)
        precondition(pull.write(valid as NSURL, to: board) == .copied)
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == [file.path])
        board.clearContents()
        precondition(board.setString("local", forType: .string))
        let changed = board.changeCount
        precondition(pull.write(valid as NSURL, to: board) == .preserved && board.changeCount == changed)
        precondition(board.string(forType: .string) == "local")
        let stream = try FileHandle(forWritingTo: file)
        try stream.truncate(atOffset: 25 * 1024 * 1024 + 1)
        try stream.close()
        precondition(PhonePull.receivedFile([file.path], directory: dir.path) == nil)
        print("Verified desktop pull eligibility, inbox URL, file limit and pasteboard ownership")
    }

    @MainActor private static func verifyPullSources(defaults: UserDefaults, message: (Command) throws -> CoreEvent) throws {
        let frame = try message(["event": "devices", "target": "win", "defaultPull": "and-a", "devices": [
            ["id": "win", "name": "PC", "platform": "windows", "online": true],
            ["id": "and-a", "name": "手机", "platform": "android", "online": true, "canPull": true,
             "pullKey": "choice-a", "lastSeen": 1767200000],
            ["id": "and-b", "name": "手机", "platform": "android", "online": true, "canPull": true,
             "pullKey": "choice-b", "canDefaultPull": true]]])
        let list = frame.devices!
        var devices = Devices(defaults)
        func refresh() { devices.update(list, preferred: frame.target, defaultPull: frame.defaultPull!) }
        refresh()
        precondition(devices.selected == "win" && devices.defaultPull == "and-a")
        precondition(devices.rows[1]["lastSeen"] as? Int64 == 1767200000 && devices.rows[2]["lastSeen"] as? Int64 == 0)
        precondition(devices.matchesPhone("and-a", key: "choice-a", useDefault: true))
        precondition(!devices.matchesPhone("and-b", key: "choice-b", useDefault: true))
        precondition(devices.matchesPhone("and-b", key: "choice-b", useDefault: false))
        let change: Command = ["expectedPull": "and-a", "pullKey": "choice-b"]
        precondition(devices.defaultPullCommand("and-b", request: change, session: 7)?["id"] as? String == "and-b")
        precondition(devices.defaultPullCommand("and-b", request: ["expectedPull": "", "pullKey": "choice-b"], session: 7) == nil)
        precondition(devices.defaultPullCommand("", request: ["expectedPull": "and-a", "pullKey": ""], session: 7) != nil)
        devices.select("and-b")
        refresh()
        precondition(devices.selected == "and-b" && devices.preferred == "win" && devices.defaultPull == "and-a")
        devices = Devices(defaults)
        refresh()
        precondition(devices.selected == "win" && devices.defaultPull == "and-a")
        let pending = PhonePull(id: "one", target: "and-a", session: 7, epoch: 0, revision: 1, key: "choice-a", useDefault: true)
        precondition(pending.matches(devices))
        var replaced = list[1]
        replaced.pullChanged = true
        devices.update([list[0], replaced, list[2]], preferred: "win", defaultPull: "and-a")
        precondition(!pending.matches(devices) && devices.rows[1]["pullKey"] as? String == "")
        devices.update([list[0], list[2]], preferred: "win", defaultPull: "and-a")
        precondition(!pending.matches(devices) && devices.defaultPull == "and-a" && devices.selected == "win")
        devices.update(list, preferred: "win", defaultPull: "and-b")
        precondition(!pending.matches(devices) && devices.selected == "win")
        devices.reset(groupChanged: false)
        precondition(devices.defaultPull.isEmpty && devices.selected.isEmpty)
        print("Verified independent send and pull preferences, temporary choices and stale identities")
    }

    @MainActor private static func verifyLegacyHistory(folder: URL, icon: String,
                                                       message: (Command) throws -> CoreEvent) throws {
        // v1.6.0 contains no clipboard outcomes. A later save must keep its rows.
        let old: Command = ["id": "legacy", "name": "image.png", "peer": "phone", "target": "peer",
                            "kind": "image", "path": icon, "group": "A", "at": "2025-01-01T00:00:00Z",
                            "sending": false, "size": 1, "state": "success", "note": ""]
        let url = folder.appendingPathComponent("history.json")
        try JSONSerialization.data(withJSONObject: [old]).write(to: url)
        var history = Journal(folder: folder)
        precondition(history.review(.batch, id: "legacy") == nil && history.review(.one, id: "legacy")?.ids == ["legacy"])
        precondition(history.records.first?.id == "legacy" && history.records[0].hasFile)
        history.update(try message(["event": "transfer", "id": "later", "direction": "send", "phase": "failed"]), group: "A")
        history.flush()
        let restored = Journal(folder: folder)
        precondition(restored.records.count == 2 && restored.records[1].id == "legacy")
        precondition(restored.records[1].clipboardPreserved == nil && restored.records[1].clipboardFailed == nil)
        try FileManager.default.removeItem(at: url)
    }

    @MainActor private static func verifyLANInterrupt(folder: URL, message: (Command) throws -> CoreEvent) throws {
        let first = try message(["event":"transfer", "id":"lan", "phase":"running", "direction":"send",
                                 "target":"peer", "path":"/fixture", "lanResume":"proof", "lanPreflight":true])
        // No new progress after checkpoint: the last helper frame still says preflight.
        for (checkpoint, count) in [(false, 0), (true, 0), (true, 199), (true, 200), (true, 201)] {
            let dir = folder.appendingPathComponent("lan-interrupt-\(checkpoint)-\(count)")
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
            var history = Journal(folder: dir)
            let lanIndex = count.isMultiple(of: 2) ? count : 0
            for i in 0...count {
                if i == lanIndex {
                    history.update(first, group: "test")
                    if checkpoint {
                        history.checkpointLAN("lan") { saved in precondition(saved) }
                        history.flush()
                        precondition(Journal(folder: dir).records.first?.lanResume == "proof")
                    }
                } else {
                    history.update(try message(["event":"transfer", "id":"other-\(i)", "phase":"running",
                                                "direction":"send"]), group: "test")
                }
            }
            history.interrupt(group: "test")
            history.flush()
            for state in [history, Journal(folder: dir)] {
                precondition(state.records.count == min(200, count + 1) && state.active.isEmpty)
                let lan = state.records.filter { $0.target == "peer" }
                precondition(lan.count == 1 && lan[0].canRetry(group: "test"))
                precondition(lan[0].lanResume == (checkpoint ? "proof" : nil), "lost checkpoint after interrupt")
                precondition((lan[0].unconfirmed == true) == checkpoint)
            }
        }
        // Deterministic eviction control: place the only proof beyond the first 200.
        let dir = folder.appendingPathComponent("lan-capacity")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        let done = try message(["event":"transfer", "phase":"success", "direction":"receive"])
        let completed = (0..<200).map { _ in Record(done, group: "test") }
        var proof = Record(first, group: "test")
        proof.state = "failed"
        proof.unconfirmed = true
        try JSONEncoder().encode(completed + [proof]).write(to: dir.appendingPathComponent("history.json"))
        let restored = Journal(folder: dir).records
        precondition(restored.count == 200 && restored.filter { $0.lanResume == "proof" }.count == 1)
        precondition(!restored.contains { $0.id == completed.last?.id })
        print("Verified LAN interruption before/after checkpoint and recovery across the 200-row limit")
    }

    @MainActor private static func verifyResumeDuringClear(folder: URL, message: (Command) throws -> CoreEvent) throws {
        let dir = folder.appendingPathComponent("resume-clear")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        var history = Journal(folder: dir)
        let running = try message(["event":"transfer", "id":"active", "phase":"running", "direction":"send",
                                   "target":"peer", "path":"/fixture", "lanResume":"checkpoint", "kind":"file"])
        history.update(running, group: "test")
        history.update(try message(["event":"transfer", "id":"old", "phase":"failed", "direction":"send"]), group: "test")
        let cleared = try history.clear(history.review(.all)!, retrying: [])
        precondition(cleared && history.records.isEmpty && history.active.count == 1)
        let restarted = Journal(folder: dir)
        precondition(restarted.records.count == 1 && restarted.records[0].lanResume == "checkpoint")
        precondition(restarted.records[0].canRetry(group: "test") && !restarted.records[0].canRetry(group: "other"))
        history.update(try message(["event":"transfer", "id":"active", "phase":"success", "direction":"send"]), group: "test")
        history.flush()
        precondition(Journal(folder: dir).records.map(\.state) == ["success"])
        print("Verified active LAN checkpoint survives scoped history clearing")
    }

    @MainActor private static func verifyHistoryScopes(folder: URL, message: (Command) throws -> CoreEvent) throws {
        let path = folder.appendingPathComponent("same-name.bin")
        let payload = Data([1, 3, 5])
        try payload.write(to: path)
        var journal = Journal(folder: folder)
        func event(_ id: String, _ batch: String, _ index: Int, _ phase: String,
                   _ direction: String = "send", _ peer: String = "peer") throws -> CoreEvent {
            try message(["event":"transfer", "id":id, "batch":batch, "index":index, "total":4,
                         "direction":direction, "target":peer, "name":"same-name.bin", "phase":phase,
                         "path":path.path, "pausable":true, "cancellable":true])
        }
        let a = try event("a", "first", 0, "running")
        journal.update(a, group: "G")
        journal.update(try event("b", "second", 0, "paused"), group: "G")
        journal.update(try event("q", "second", 1, "queued"), group: "G")
        journal.update(try event("s", "first", 1, "stored"), group: "G")
        journal.update(try event("a", "second", 0, "failed"), group: "G")
        precondition(journal.active["a"]?.batch == "first" && journal.records.isEmpty)
        for op in ["pause", "resume", "cancel"] {
            precondition(journal.control(op, id: "", value: #"{"ids":["a","b"],"whole":true}"#) == nil)
            let id = op == "resume" ? "b" : "a"
            precondition(journal.control(op, id: id, value: "")?["id"] as? String == id)
        }
        let failed = journal.update(try event("f", "first", 2, "failed"), group: "G")!
        let done = journal.update(try event("d", "first", 3, "success"), group: "G")!
        let other = journal.update(try event("o", "second", 2, "failed"), group: "G")!
        let received = journal.update(try event("r", "first", 2, "success", "receive"), group: "G")!
        let peer = journal.update(try event("p", "first", 2, "cancelled", "send", "elsewhere"), group: "G")!
        let old = journal.update(try event("old", "first", 2, "failed"), group: "old")!
        let batch = journal.review(.batch, id: failed.id)!
        precondition(batch.ids == [failed.id, done.id] && batch.title.contains("批次"))
        precondition(journal.review(.failed)?.ids == [failed.id, other.id, old.id])
        precondition(journal.review(.received)?.ids == [received.id])
        precondition(journal.review(.sent)?.ids == [old.id, peer.id, done.id, failed.id, other.id])
        precondition(journal.review(.all, id: failed.id) == nil && journal.review(.one) == nil)
        precondition(journal.review(.batch, id: "first") == nil && journal.review(.batch, id: "a") == nil)
        precondition(try! !journal.clear(batch, retrying: [failed.id]))
        journal.flush()
        let restored = Journal(folder: folder)
        precondition(restored.review(.batch, id: done.id)?.ids == batch.ids && restored.active.isEmpty)
        precondition(restored.revision == 0 && !restored.canPublish(ids: ["r"]))
        let rows = restored.rows(group: "G")
        precondition(rows.filter { $0["Batch"] as? String == done.id }.count == 2)
        let json = try JSONSerialization.data(withJSONObject: rows)
        precondition(!String(decoding: json, as: UTF8.self).contains("elsewhere"))
        precondition(rows.allSatisfy { $0["Path"] == nil && $0["target"] == nil })
        // Accepting a retry consumes only the original failed record, not its namesake.
        journal.removeFailure(other.id, retried: true)
        precondition(try! !journal.clear(batch, retrying: []))
        precondition(journal.review(.one, id: other.id) == nil && journal.review(.one, id: failed.id) != nil)
        let tasks = journal.tasks.compactMap { $0["ID"] as? String }
        precondition(try! journal.clear(journal.review(.batch, id: done.id)!, retrying: []))
        precondition(journal.records.map(\.id) == [old.id, peer.id, received.id])
        precondition(journal.tasks.compactMap { $0["ID"] as? String } == tasks && journal.active.count == 4)
        precondition(journal.review(.batch, id: done.id) == nil)
        let text = try message(["event":"transfer", "id":"txt", "direction":"receive", "kind":"text",
                                "phase":"success", "text":"memory only"])
        let textID = journal.update(text, group: "G")!.id
        precondition(try! journal.clear(journal.review(.one, id: received.id)!, retrying: []))
        precondition(journal.text(textID) == "memory only")
        precondition(try! journal.clear(journal.review(.received)!, retrying: []))
        precondition(journal.text(textID) == nil && journal.update(text, group: "G") == nil)
        precondition(try! journal.clear(journal.review(.failed)!, retrying: []))
        precondition(Journal(folder: folder).records.map(\.id) == [peer.id])
        precondition(try! journal.clear(journal.review(.sent)!, retrying: []))
        precondition(Journal(folder: folder).records.isEmpty && journal.active.count == 4)
        let current = try Data(contentsOf: path)
        precondition(current == payload)
        var broken = Journal(folder: path) // Not a directory: the atomic write must fail.
        let retained = broken.update(text, group: "G")!.id
        let review = broken.review(.all)!
        do {
            _ = try broken.clear(review, retrying: [])
            preconditionFailure("Reported a failed clear as successful")
        } catch {
            precondition(broken.revision == review.revision && broken.text(retained) == "memory only")
        }
        print("Verified scoped history, persistence failure, batch control and retry isolation")
    }

    @MainActor private static func verifyTextBoundary(folder: URL, board: NSPasteboard,
                                                      message: (Command) throws -> CoreEvent) throws {
        let dir = folder.appendingPathComponent("boundary")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        var history = Journal(folder: dir)
        for unit in ["x", "é"] {
            for bytes in [65536, 65537] {
                let id = unit + String(bytes)
                let body = String(repeating: unit, count: 65536 / unit.utf8.count) + (bytes > 65536 ? "!" : "")
                let base: Command = ["event":"transfer", "id":id, "direction":"receive", "kind":"text", "size":bytes]
                history.update(try message(base.merging(["phase":"running"]) { _, value in value }),
                               group: "test", boardRevision: { board.changeCount })
                board.clearContents()
                precondition(board.setString("LOCAL-NEW", forType: .string))
                let revision = board.changeCount
                let publish = try message(["event":"publish", "ids":[id], "kind":"text", "text":body])
                var end = base
                end["phase"] = "success"
                end["auto"] = true
                if bytes <= 65536 { end["text"] = body } // match helper IPC limit
                let completed = try message(end)
                if unit == "é" { history.update(completed, group: "test") }
                let result = Clipboard.publishReceived(publish, journal: history, board: board)
                precondition(result == .preserved && revision == board.changeCount && board.string(forType: .string) == "LOCAL-NEW")
                let records = history.published(ids: [id], result: .preserved)
                let row = unit == "é" ? records[0] : history.update(completed, group: "test")!
                let notice = row.clipboardNotice(canCopy: history.text(row.id) != nil)
                if bytes == 65536 {
                    precondition(history.text(row.id) == body && notice.contains("重新复制"))
                } else {
                    precondition(history.text(row.id) == nil && notice.contains("文本未保存") && notice.contains("重发"))
                    var failed = row
                    failed.apply(.failed, partial: false)
                    precondition(failed.clipboardNotice(canCopy: false).contains("文本未保存"))
                }
            }
        }
        history.flush()
        let disk = try String(contentsOf: dir.appendingPathComponent("history.json"), encoding: .utf8)
        precondition(!disk.contains("xxxxxxxx") && !disk.contains("éééé") && !disk.contains("LOCAL-NEW"))
        print("Verified 65536/65537 UTF-8 byte boundary and unsaved-text notices on a private pasteboard")
    }

    @MainActor private static func verifyUnconfirmedHistory(folder: URL, message: (Command) throws -> CoreEvent) throws {
        let dir = folder.appendingPathComponent("uncertain")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        let path = dir.appendingPathComponent("original.txt")
        try Data("fixture".utf8).write(to: path)
        var history = Journal(folder: dir)
        func send(_ id: String, _ phase: String, _ route: String, _ extra: Command = [:]) throws {
            let fields: Command = ["event": "transfer", "id": id, "name": id, "phase": phase, "direction": "send",
                                   "target": "fixture", "path": path.path, "kind": "file", "size": 7, "done": 7, "route": route]
            history.update(try message(fields.merging(extra) { _, new in new }), group: "test")
        }
        for route in ["stream", "offline"] {
            try send(route, "failed", route, ["unconfirmed": true])
            try send(route, "cancelled", route) // replay cannot downgrade the terminal result
            try send("interrupted-" + route, "running", route)
        }
        try send("before-route", "running", "", ["done": 0])
        try send("stale-route", "running", "p2p", ["done": 0])
        try send("ordinary-lan", "running", "lan")
        try send("late-cancel", "failed", "lan", ["unconfirmed": true])
        precondition(history.active.count == 5 && history.records.count == 3)
        try send("verify", "failed", "lan", ["lanResume": "same-proof", "unconfirmed": true])
        try send("preflight", "failed", "lan")
        try send("early", "cancelled", "")
        history.interrupt(group: "test")
        history.flush()
        for state in [history, Journal(folder: dir)] {
            precondition(state.records.count == 11 && state.active.isEmpty)
            for record in state.records {
                let row = record.row(group: "test", canCopyText: false)
                let verify = record.name == "verify"
                let safe = record.name == "preflight" || record.name == "early"
                precondition(record.hasFile && !record.canRetry(group: "different"))
                precondition(row["CanRetry"] as? Bool == (safe || verify), "Unsafe retry: " + record.name)
                precondition(row["CanResume"] as? Bool == verify && row["Unconfirmed"] as? Bool == !safe)
                if verify { precondition(record.lanResume == "same-proof") }
            }
        }
        print("Verified restart: no replay after unknown, stale, LAN or relay progress; LAN verification and preflight retry stay distinct")
    }

    @MainActor private static func verifyTaskEvents(folder: URL, message: (Command) throws -> CoreEvent) throws {
        var history = Journal(folder: folder)
        func event(_ phase: String, _ id: String = "upload") throws -> CoreEvent {
            try message(["event":"transfer", "id":id, "phase":phase, "direction":"send", "target":"phone-A",
                         "path":"/synthetic", "kind":"file", "done":9, "size":9, "route":"offline",
                         "cancellable":true, "pausable":true, "unconfirmed":id == "ambiguous"])
        }
        for phase in ["queued", "running", "paused", "running", "stored", "running", "future"] {
            let task = try event(phase)
            precondition(history.update(task, group: "A") == nil && history.records.isEmpty)
            if phase == "queued" {
                precondition(history.control("pause", id: "upload", value: "") == nil)
                precondition(history.control("cancel", id: "upload", value: "") != nil)
            }
        }
        precondition(history.active["upload"]?.phase == "stored")
        precondition(history.control("cancel", id: "upload", value: "") == nil)
        let done = try event("success")
        let result = history.update(done, group: "A")!
        precondition(result.route == "offline" && result.bytes == 9 && result.target == "phone-A")
        let revision = history.revision
        for phase in ["success", "running", "failed", "stored"] { history.update(try event(phase), group: "A") }
        precondition(history.active.isEmpty && history.records.count == 1 && history.revision == revision)
        for id in ["ambiguous", "ordinary"] {
            let failure = history.update(try event("failed", id), group: "A")!
            precondition(failure.canRetry(group: "A") == (id == "ordinary") && !failure.canRetry(group: "B"))
        }
        history.flush()
        let restored = Journal(folder: folder)
        precondition(!restored.records[1].canRetry(group: "A"))
        history.update(try event("stored", "interrupted"), group: "A")
        history.interrupt(group: "A")
        precondition(!history.records[0].canRetry(group: "A"))
        precondition(try! history.clear(history.review(.all)!, retrying: []))
        precondition(history.update(done, group: "B") == nil && history.records.isEmpty)
        history.flush()
    }

    @MainActor private static func verifyAutomaticCopy(board: NSPasteboard, icon: String, folder: URL,
                                                       message: (Command) throws -> CoreEvent) throws {
        var journal = Journal(folder: folder)
        defer { journal.flush() }
        var captures = 0
        func receive(_ id: String, _ phase: String, kind: String = "text") throws -> Record? {
            var fields: Command = ["event": "transfer", "direction": "receive", "phase": phase, "id": id,
                                   "kind": kind == "files" ? "file" : kind, "auto": true, "awaitDelivery": true]
            if kind == "text" { fields["text"] = "remote" }
            if id == "first" || id == "second" {
                fields["batch"] = "pair"
                fields["index"] = id == "first" ? 0 : 1
            }
            let evt = try message(fields)
            return journal.update(evt, group: "test", boardRevision: { captures += 1; return board.changeCount })
        }
        func localCopy() {
            board.clearContents()
            precondition(board.setString("new-local", forType: .string))
        }
        func publish(_ ids: [String], _ kind: String, _ expected: Clipboard.AutoCopy) throws {
            let before = board.changeCount
            var fields: Command = ["event": "publish", "kind": kind, "ids": ids]
            if kind == "text" { fields["text"] = "remote" } else { fields["paths"] = ids.map { _ in icon } }
            let evt = try message(fields)
            guard let result = Clipboard.publishReceived(evt, journal: journal, board: board) else {
                precondition(!journal.canPublish(ids: ids) && expected == .preserved && before == board.changeCount)
                return
            }
            precondition(result == expected)
            if result == .preserved { precondition(before == board.changeCount) }
            _ = journal.published(ids: ids, result: result)
            precondition(!journal.canPublish(ids: ids) && journal.publicationRevision(ids: ids) == nil)
        }
        _ = try receive("early", "running")
        precondition(!journal.canPublish(ids: ["early", "early"]) && !journal.canPublish(ids: ["early", "unknown"]))
        localCopy()
        _ = try receive("early", "paused")
        _ = try receive("early", "running")
        precondition(captures == 1)
        try publish(["early"], "text", .preserved)
        let record = try receive("early", "success")!
        precondition(record.clipboardPreserved == true && record.clipboardFailed != true && record.state == "success")
        precondition(journal.records.count == 1 && !record.clipboardNotice(canCopy: false).contains("重发"))
        precondition(record.clipboardNotice(canCopy: true).contains("保留") && journal.text(record.id) == "remote")
        precondition(board.string(forType: .string) == "new-local")
        try publish(["early"], "text", .preserved)
        precondition(Clipboard.publish(kind: "text", paths: [], text: journal.text(record.id), board: board))
        precondition(board.string(forType: .string) == "remote" && journal.records.count == 1)
        _ = try receive("missing", "running", kind: "file")
        let revision = board.changeCount
        let missing = try message(["event": "publish", "kind": "files", "ids": ["missing"],
                                   "paths": [icon + ".missing"]])
        precondition(Clipboard.publishReceived(missing, journal: journal, board: board) == .failed)
        precondition(board.changeCount == revision && board.string(forType: .string) == "remote")
        _ = journal.published(ids: ["missing"], result: .failed)
        let failure = try receive("missing", "success", kind: "file")!
        precondition(failure.clipboardFailed == true && failure.clipboardPreserved != true && !failure.hasFile)
        for kind in ["text", "files", "image"] {
            _ = try receive(kind, "running", kind: kind)
            _ = try receive(kind, "success", kind: kind)
            localCopy()
            try publish([kind], kind, .preserved)
            precondition(journal.records.first?.clipboardPreserved == true && board.string(forType: .string) == "new-local")
            _ = try receive("clean-" + kind, "running", kind: kind)
            try publish(["clean-" + kind], kind, .copied)
            _ = try receive("clean-" + kind, "success", kind: kind)
            precondition(journal.records.first?.clipboardFailed != true)
            precondition(Clipboard.read(allowFiles: true, board: board).payload["kind"] as? String == kind)
        }
        _ = try receive("first", "running")
        _ = try receive("first", "success")
        localCopy()
        _ = try receive("second", "running")
        try publish(["first", "second"], "files", .preserved)
        _ = try receive("second", "success")
        precondition(board.string(forType: .string) == "new-local")
        _ = try receive("old", "running")
        _ = try receive("new", "running")
        try publish(["new"], "text", .copied)
        try publish(["old"], "text", .preserved)
        _ = try receive("old", "success")
        _ = try receive("new", "success")
        for phase in ["cancelled", "failed", "duplicate"] {
            _ = try receive(phase, "running")
            _ = try receive(phase, phase)
            precondition(journal.publicationRevision(ids: [phase]) == nil)
        }
        let progress = try message(["event": "transfer", "id": "missed", "direction": "receive",
                                    "phase": "running", "done": 5])
        journal.update(progress, group: "test", boardRevision: { board.changeCount })
        _ = try receive("missed", "running")
        try publish(["missed"], "text", .preserved)
        _ = try receive("missed", "success")
        let orphan = try receive("no-start", "success")
        precondition(orphan?.clipboardPreserved == true && !journal.canPublish(ids: ["no-start"]))
        try publish(["no-start"], "text", .preserved)
        _ = try receive("partial", "running", kind: "file")
        _ = try receive("partial", "success", kind: "file")
        precondition(try! journal.clear(journal.review(.all)!, retrying: []))
        try publish(["partial"], "files", .copied)
        _ = try receive("disabled", "running")
        _ = journal.published(ids: ["disabled"], result: .copied)
        precondition(journal.publicationRevision(ids: ["disabled"]) == nil)
        _ = try receive("disabled", "success")
        _ = try receive("group", "running")
        journal.forgetText()
        _ = try receive("group", "running")
        precondition(journal.publicationRevision(ids: ["group"]) == nil)
        _ = try receive("restart", "running")
        journal.interrupt(group: "test")
        precondition(journal.publicationRevision(ids: ["restart"]) == nil)
        try verifyPendingFiles(board: board, message: message)
        print("Passed automatic receive revision guards on private pasteboard")
    }

    @MainActor private static func verifyPendingFiles(board: NSPasteboard, message: (Command) throws -> CoreEvent) throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }
        var journal = Journal(folder: nil)
        let before = board.changeCount
        let paths = ["a", "b", "c"].map { dir.appendingPathComponent($0) }
        for (i, url) in paths.enumerated() {
            try Data([1]).write(to: url)
            for phase in ["running", "success"] {
                let event = try message(["event": "transfer", "phase": phase, "direction": "receive", "kind": "file",
                                         "batch": i == 2 ? "other" : "pair", "index": i == 2 ? 0 : i,
                                         "id": url.lastPathComponent, "path": phase == "success" ? url.path : "", "awaitDelivery": true])
                journal.update(event, group: "test", boardRevision: { board.changeCount })
            }
        }
        func files(_ ids: [String], _ indices: [Int]) throws -> CoreEvent {
            try message(["event": "publish", "kind": "files", "ids": ids, "paths": indices.map { paths[$0].path }])
        }
        for bad in try [files(["a", "c"], [0, 2]), files(["a", "b"], [0]), files(["a", "b"], [1, 0]), files(["b", "a"], [1, 0])] {
            precondition(Clipboard.publishReceived(bad, journal: journal, board: board) == nil && board.changeCount == before)
        }
        let valid = try files(["a", "b"], [0, 1])
        precondition(journal.acceptsPublication(valid) && journal.unchangedFiles(ids: valid.ids!))
        try Data([2]).write(to: paths[0], options: .atomic)
        precondition(Clipboard.publishReceived(valid, journal: journal, board: board) == .failed && board.changeCount == before)
        let partial = journal.published(ids: valid.ids!, result: .failed, partial: true)
        precondition(partial.count == 2 && partial.allSatisfy { $0.clipboardNotice(canCopy: false).contains("批次不完整") })
        precondition(journal.published(ids: valid.ids!, result: .copied).isEmpty)
        let single = try files(["c"], [2])
        precondition(Clipboard.publishReceived(single, journal: journal, board: board) == .copied)
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == [paths[2].path])
    }

    @MainActor private static func verifyJournal(folder: URL, message: (Command) throws -> CoreEvent) throws {
        var history = Journal(folder: folder)
        let file = folder.appendingPathComponent("received.txt")
        let payload = Data("synthetic".utf8)
        try payload.write(to: file)
        func receive(_ id: String, _ phase: String, _ extra: Command = [:]) throws -> CoreEvent {
            let fields: Command = ["event": "transfer", "id": id, "phase": phase, "auto": true,
                                   "direction": "receive", "kind": "text"]
            return try message(fields.merging(extra) { _, new in new })
        }
        func row(_ journal: Journal, _ id: String) -> Command {
            journal.rows(group: "test").first { $0["ID"] as? String == id }!
        }
        func checkFailure(_ journal: Journal, _ id: String, canCopy: Bool) {
            let item = row(journal, id)
            precondition(item["State"] as? String == "success" && item["ClipboardFailed"] as? Bool == true)
            precondition(item["CanCopy"] as? Bool == canCopy)
            let note = item["Note"] as! String
            precondition(note.contains("重新复制") == canCopy && !note.contains("重发"))
        }
        // J07: an offline timeout has no route, even after a restart.
        let timeout = try message(["event": "transfer", "phase": "failed", "direction": "send",
                                   "target": "offline", "id": "timeout", "path": file.path, "route": ""])
        let failed = history.update(timeout, group: "test")!
        precondition(row(history, failed.id)["Route"] as? String == "" && failed.canRetry(group: "test"))
        let preview = history.review(.all)!
        // J24: interleave two writes before their respective transfers finish.
        let limit = "private-body" + String(repeating: "é", count: 32762)
        precondition(limit.utf8.count == 65536)
        for id in ["short", "other", "long", "pair"] {
            history.update(try receive(id, "running"), group: "test")
        }
        precondition(history.tasks.allSatisfy { $0["Route"] as? String == "" })
        let publish = try message(["event": "publish", "ids": ["short"], "kind": "text"])
        precondition(history.published(ids: publish.ids!, result: .failed).isEmpty)
        precondition(!history.canPublish(ids: publish.ids!))
        precondition(history.published(ids: publish.ids!, result: .copied).isEmpty)
        precondition(history.published(ids: ["other"], result: .copied).isEmpty)
        let good = history.update(try receive("other", "success", ["route": "lan"]), group: "test")!
        precondition(row(history, good.id)["Route"] as? String == "lan" && good.clipboardFailed != true)
        let short = history.update(try receive("short", "success", ["text": limit]), group: "test")!
        checkFailure(history, short.id, canCopy: true)
        precondition(history.text(short.id) == limit)
        history.update(try receive("delayed", "running"), group: "test")
        let delayed = try receive("delayed", "success", ["text": "small"])
        precondition(history.update(delayed, group: "test") == nil)
        let small = history.published(ids: ["delayed"], result: .failed)
        precondition(small.count == 1 && history.text(small[0].id) == "small")
        checkFailure(history, small[0].id, canCopy: true)
        let settled = history.revision
        precondition(history.update(delayed, group: "test") == nil && history.revision == settled)
        precondition(!history.canPublish(ids: ["delayed"]))
        let disabled = try receive("disabled", "success", ["auto": false, "path": file.path])
        precondition(history.update(disabled, group: "test") != nil)
        precondition(history.published(ids: ["delayed", "disabled"], result: .failed).isEmpty)
        history.update(try receive("gone", "running"), group: "test")
        let noFile = try receive("gone", "success", ["kind": "file", "path": folder.appendingPathComponent("gone").path])
        precondition(history.update(noFile, group: "test") == nil)
        let gone = history.published(ids: ["gone"], result: .failed)
        checkFailure(history, gone[0].id, canCopy: false)
        for (id, text) in [("long", limit + "!"), ("pair", "AirClip://pair?token=example")] {
            precondition(history.published(ids: [id], result: .failed).isEmpty)
            let record = history.update(try receive(id, "success", ["text": text]), group: "test")!
            checkFailure(history, record.id, canCopy: false)
            precondition(history.text(record.id) == nil)
        }
        // An atomic batch can be published after its first file has already finished.
        history.update(try receive("first", "running"), group: "test")
        let first = try receive("first", "success", ["kind": "file", "path": file.path])
        precondition(history.update(first, group: "test") == nil)
        let fileID = history.records[0].id
        history.update(try receive("second", "running"), group: "test")
        let beforePublish = history.review(.all)!
        precondition(history.published(ids: ["first", "second", "unknown"], result: .failed).isEmpty)
        precondition(history.revision == beforePublish.revision)
        let finished = history.published(ids: ["first", "second"], result: .failed)
        precondition(finished.map(\.id) == [fileID] && !(try! history.clear(beforePublish, retrying: [])))
        checkFailure(history, fileID, canCopy: true)
        let second = try receive("second", "success", ["kind": "file", "path": file.path])
        precondition(history.update(second, group: "test") == nil) // atomic delivery already announced
        let secondID = history.records[0].id
        checkFailure(history, secondID, canCopy: true)
        let originalCount = history.records.count
        history.update(try receive("retry", "running"), group: "test")
        let duplicate = try receive("retry", "duplicate")
        precondition(history.update(duplicate, group: "test") == nil)
        precondition(history.active["retry"] == nil && history.records.count == originalCount)
        for automatic in [false, true] {
            let id = automatic ? "off-midway" : "on-midway"
            history.update(try receive(id, "running"), group: "test")
            let held = try receive(id, "success", ["auto": automatic, "awaitDelivery": true, "path": file.path])
            precondition(history.update(held, group: "test") == nil)
            let resolved = history.published(ids: [id], result: automatic ? .copied : .failed)
            precondition(resolved.count == 1 && (resolved[0].clipboardFailed == true) == !automatic)
        }
        // J18: protect the newly completed records, then confirm against a fresh version.
        precondition(!(try! history.clear(preview, retrying: [])))
        history.flush()
        let restored = Journal(folder: folder)
        precondition(restored.records.map(\.id) == history.records.map(\.id))
        precondition(row(restored, failed.id)["Route"] as? String == "")
        checkFailure(restored, short.id, canCopy: false)
        checkFailure(restored, fileID, canCopy: true)
        let disk = try String(contentsOf: folder.appendingPathComponent("history.json"), encoding: .utf8)
        precondition(!disk.contains("private-body") && !disk.contains("token=example"))
        precondition(try! history.clear(history.review(.all)!, retrying: []))
        history.flush()
        let contents = try Data(contentsOf: file)
        precondition(Journal(folder: folder).records.isEmpty && contents == payload)

        // Go can flush just the first file on inactivity, with no active task left.
        let partial = try receive("partial", "success", ["kind": "file", "path": file.path,
            "batch": "gap", "index": 0, "total": 2, "awaitDelivery": true])
        let ids = ["partial"]
        var pending = Journal(folder: nil)
        precondition(pending.update(partial, group: "test") == nil && pending.active.isEmpty)
        let removed = pending.records[0].id
        for i in 0..<200 {
            pending.update(try receive("later-\(i)", "failed"), group: "test")
        }
        precondition(pending.records.count == 200 && !pending.records.contains { $0.id == removed })
        precondition(pending.canPublish(ids: ids))
        let revision = pending.revision
        precondition(pending.published(ids: ids, result: .failed).isEmpty)
        precondition(!pending.canPublish(ids: ids) && pending.revision == revision)
        for changeGroup in [true, false] {
            var cleared = Journal(folder: folder)
            cleared.update(partial, group: "test")
            precondition((try! cleared.clear(cleared.review(.all)!, retrying: [])) && cleared.canPublish(ids: ids))
            if changeGroup { cleared.forgetText() } else { cleared.interrupt(group: "test") }
            precondition(!cleared.canPublish(ids: ids) && cleared.records.isEmpty)
        }
    }
}
