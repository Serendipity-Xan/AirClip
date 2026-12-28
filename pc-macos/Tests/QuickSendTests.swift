import AppKit

@MainActor
private final class MockKeys: KeyRegistry {
    var registered: [String: UInt32] = [:]
    var taken = ""
    var press: ((UInt32, Bool) -> Void)?
    func start(_ press: @escaping (UInt32, Bool) -> Void) -> Bool { self.press = press; return true }
    func register(_ key: SendKey, id: UInt32) -> Bool {
        guard key.name != taken, registered[key.name] == nil else { return false }
        registered[key.name] = id
        return true
    }
    func unregister(_ id: UInt32) { registered = registered.filter { $0.value != id } }
    func stop() { registered = [:]; press = nil }
    func hit(_ name: String) {
        let id = registered[name]!
        press?(id, true); press?(id, true); press?(id, false)
    }
}

@main
struct QuickSendTests {
    @MainActor static func main() throws {
        _ = NSApplication.shared
        let suite = UUID().uuidString
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let keys = MockKeys()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(suite)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }
        let files = ["1 a.txt", "第二份 #%.txt"].map { dir.appendingPathComponent($0) }
        for file in files { try Data().write(to: file) }
        let paths = files.map(\.path)
        var pushes = 0, deliveries = 0, target = "A", errors: [String] = []
        var selection: Result<[String], FinderSelectionError> = .success(paths)
        let service = QuickSend(defaults: defaults, destination: { target }, send: { items, id in
            precondition(items == paths && id == "A"); deliveries += 1
        }, clipboard: { pushes += 1 }, failure: { errors.append($0) }, registry: keys, selection: { selection })
        service.start()
        precondition(keys.registered.isEmpty)
        for invalid in ["A", "Shift+S", "Ctrl++S", "Ctrl+F13", "Cmd+Cmd+F", "Ctrl+V+S", "Cmd+V"] {
            precondition(!service.save(.filesKey, invalid).isEmpty)
        }
        precondition(service.save(.filesKey, "Ctrl+Alt+S").isEmpty)
        precondition(!service.save(.clipboardKey, "Option+Ctrl+S").isEmpty)
        precondition(service.save(.clipboardKey, "Cmd+Shift+F9").isEmpty)
        let first = keys.registered
        keys.taken = "Ctrl+P"
        precondition(!service.save(.clipboardKey, keys.taken).isEmpty)
        precondition(service.clipboardKey == "Shift+Cmd+F9" && service.filesKey == "Ctrl+Option+S")
        precondition(keys.registered == first && !service.keysError.isEmpty)
        keys.hit("Shift+Cmd+F9"); keys.hit("Ctrl+Option+S")
        precondition(pushes == 1 && deliveries == 1)
        target = ""; selection = .failure(.denied)
        keys.hit("Ctrl+Option+S")
        precondition(errors.last?.contains("接收设备") == true && deliveries == 1)
        target = "A"
        for reason in [FinderSelectionError.inactive, .denied, .unavailable] {
            selection = .failure(reason)
            keys.hit("Ctrl+Option+S"); precondition(errors.last == reason.message)
        }
        selection = .success([]); keys.hit("Ctrl+Option+S")
        precondition(pushes == 1 && deliveries == 1)
        precondition(service.save(.filesKey, "").isEmpty)
        precondition(keys.registered.count == 1 && keys.registered[service.clipboardKey] == first[service.clipboardKey])
        precondition(service.save(.clipboardKey, "Ctrl+Option+S").isEmpty)
        precondition(service.save(.filesKey, "Shift+Cmd+F9").isEmpty)
        keys.hit("Ctrl+Option+S"); precondition(pushes == 2)
        service.stop(); precondition(keys.registered.isEmpty)
        service.start(); precondition(service.filesKey == "Shift+Cmd+F9" && keys.registered.count == 2)
        service.stop(); keys.taken = service.filesKey; service.start()
        precondition(keys.registered.count == 1 && !service.keysError.isEmpty)
        precondition(service.save(.clipboardKey, "Ctrl+5").isEmpty)
        precondition(service.filesKey == keys.taken && keys.registered["Ctrl+5"] != nil)
        precondition(service.save(.filesKey, "").isEmpty)
        precondition(service.save(.clipboardKey, "").isEmpty)
        service.stop(); service.start(); precondition(keys.registered.isEmpty)
        defer { service.stop() }

        precondition(service.save(.filesKey, "Ctrl+S").isEmpty)
        selection = .success(paths + [dir.path]); keys.hit("Ctrl+S")
        precondition(deliveries == 1 && pushes == 2)

        let phone = Device(id: "A", name: "Phone", platform: "android")
        let other = Device(id: "B", name: "Phone", platform: "android")
        let scope = FileDropView.Scope(helper: UUID(), group: "home", epoch: 1, session: 7)
        let work = FileDropView.Scope(helper: scope.helper, group: "work", epoch: 1, session: 7)
        let frozen = DropZone.Destinations(scope: scope, peers: [phone])
        var hidden = phone
        hidden.hidden = true
        precondition(frozen.resolve("A", in: .init(scope: work, peers: [phone])) == nil)
        precondition(frozen.resolve("A", in: .init(scope: scope, peers: [other])) == nil)
        precondition(frozen.resolve("A", in: .init(scope: scope, peers: [hidden])) == nil)
        precondition(frozen.resolve("B", in: .init(scope: scope, peers: [other])) == nil)
        precondition(frozen.resolve("A", in: .init(scope: scope, peers: [other, phone]))?.id == "A")

        // AppKit snapshots local URLs, not filesystem availability. Even a
        // vanished item must reach the helper with the rest of the selection.
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        let missing = dir.appendingPathComponent("gone", isDirectory: false)
        precondition(board.writeObjects([files[0] as NSURL, missing as NSURL]))
        let drop = FileDropView(frame: NSRect(x: 0, y: 0, width: 32, height: 32))
        var clock: Int64 = 0
        drop.nowMs = { clock }
        drop.destination = {
            clock += 2_000 // Even the first release-time resolution may be slow.
            return frozen.resolve("A", in: frozen)
        }
        var snapshot: Command = [:]
        drop.onDrop = { snapshot = $0.command }
        precondition(drop.beginDrag(from: board, mask: .copy) == .copy)
        clock = 100_000
        precondition(drop.performDrop(from: board, mask: .copy, at: NSPoint(x: 8, y: 8)),
                     "AppKit rejected a local URL before helper preflight")
        precondition(clock > 100_000 && snapshot["startedAtMs"] as? Int64 == 100_000)
        precondition(snapshot["session"] as? UInt64 == 7)
        precondition(snapshot["target"] as? String == "A")
        precondition(snapshot["paths"] as? [String] == [files[0].path, missing.path])

        let start = NSPoint(x: 40, y: 40), near = NSPoint(x: 44.99, y: 40), moved = NSPoint(x: 40, y: 56)
        var threshold = DragTrigger()
        threshold.begin(at: start)
        precondition(!threshold.match(at: near, dragged: false, modifiers: true))
        precondition(threshold.match(at: NSPoint(x: 45, y: 40), dragged: false, modifiers: true))
        precondition(!threshold.match(at: moved, dragged: false, modifiers: true))
        threshold.end()
        precondition(threshold.match(at: moved, dragged: true, modifiers: true))
        var delayed = DragTrigger()
        delayed.begin(at: start)
        precondition(!delayed.match(at: start, dragged: false, modifiers: true))
        precondition(!delayed.match(at: moved, dragged: true, modifiers: false))
        precondition(delayed.match(at: moved, dragged: false, modifiers: true))
        delayed.end()
        precondition(delayed.match(at: moved, dragged: true, modifiers: true))
        for keyFirst in [true, false] {
            var trigger = DragTrigger()
            trigger.begin(at: start)
            precondition(!trigger.match(at: start, dragged: false, modifiers: keyFirst))
            if !keyFirst { precondition(!trigger.match(at: moved, dragged: false, modifiers: false)) }
            // No pasteboard revision, file type or subsequent motion is needed.
            precondition(trigger.match(at: moved, dragged: false, modifiers: true))
            precondition(!trigger.match(at: moved, dragged: true, modifiers: true))
            trigger.end()
            precondition(!trigger.match(at: start, dragged: false, modifiers: true))
            precondition(!trigger.match(at: moved, dragged: false, modifiers: false))
            trigger.end()
            precondition(trigger.match(at: moved, dragged: true, modifiers: true))
        }
        print("Verified independent shortcuts, Finder selection, permission errors and drag ordering")
    }
}
