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
            precondition(!service.save(files: invalid, clipboard: ""))
        }
        precondition(!service.save(files: "Ctrl+Alt+S", clipboard: "Option+Ctrl+S"))
        precondition(service.save(files: "Ctrl+Alt+S", clipboard: "Cmd+Shift+F9"))
        let first = keys.registered
        keys.taken = "Ctrl+P"
        precondition(!service.save(files: "Ctrl+5", clipboard: keys.taken))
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
        precondition(service.save(files: "Shift+Cmd+F9", clipboard: "Ctrl+Option+S"))
        keys.hit("Ctrl+Option+S"); precondition(pushes == 2)
        service.stop(); precondition(keys.registered.isEmpty)
        service.start(); precondition(service.filesKey == "Shift+Cmd+F9" && keys.registered.count == 2)
        precondition(service.save(files: "", clipboard: ""))
        service.stop(); service.start(); precondition(keys.registered.isEmpty)
        defer { service.stop() }

        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        var error: NSString?
        func invoke(_ items: [URL]) {
            board.clearContents(); error = nil
            precondition(board.writeObjects(items.map { $0 as NSURL }))
            service.sendViaAirClip(board, userData: nil, error: &error)
        }
        invoke(files); precondition(error == nil && deliveries == 2)
        invoke([files[0], dir]); precondition(error != nil && deliveries == 2)
        target = ""; invoke(files); precondition(error != nil && deliveries == 2)
        board.clearContents(); board.setString("text", forType: .string); error = nil
        service.sendViaAirClip(board, userData: nil, error: &error)
        precondition(error != nil && pushes == 2 && deliveries == 2)

        for keyFirst in [true, false] {
            var trigger = DragTrigger()
            trigger.begin(count: 9)
            precondition(!trigger.match(count: 9, file: true, modifiers: keyFirst))
            precondition(!trigger.match(count: 10, file: false, modifiers: true))
            if !keyFirst { precondition(!trigger.match(count: 10, file: true, modifiers: false)) }
            precondition(trigger.match(count: 10, file: true, modifiers: true))
            precondition(!trigger.match(count: 10, file: true, modifiers: true))
            trigger.end(); precondition(!trigger.match(count: 11, file: true, modifiers: true))
        }
        print("Verified shortcut transactions, Finder service delivery, permission errors and drag ordering")
    }
}
