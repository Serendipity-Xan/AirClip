import AppKit

enum FinderSelectionError: Error {
    case inactive, denied, unavailable

    var message: String {
        switch self {
        case .inactive: return "请在 Finder 或桌面选中文件后再按快捷键。"
        case .denied: return "请在「系统设置 › 隐私与安全性 › 自动化」允许 AirClip 访问 Finder。"
        case .unavailable: return "无法读取 Finder 选中项，请重试。"
        }
    }

    @MainActor static func read() -> Result<[String], FinderSelectionError> {
        guard NSWorkspace.shared.frontmostApplication?.bundleIdentifier == "com.apple.finder" else { return .failure(.inactive) }
        // Return a descriptor list, not a delimited string or resolved aliases.
        // No file names are interpolated into code or copied to the clipboard.
        let source = """
        with timeout of 5 seconds
            tell application "Finder"
                set picked to selection
                set urls to {}
                repeat with selectedItem in picked
                    set end of urls to (URL of selectedItem)
                end repeat
                return urls
            end tell
        end timeout
        """
        var error: NSDictionary?
        guard let script = NSAppleScript(source: source) else { return .failure(.unavailable) }
        let list = script.executeAndReturnError(&error)
        if let error = error {
            let code = (error["NSAppleScriptErrorNumber"] as? NSNumber)?.intValue
            return .failure(code == -1743 || code == -10004 ? .denied : .unavailable)
        }
        var paths: [String] = []
        for index in 0..<list.numberOfItems {
            guard let value = list.atIndex(index + 1)?.stringValue, let url = URL(string: value),
                  FileDropView.isLocalFile(url) else { return .failure(.unavailable) }
            paths.append(url.path)
        }
        return .success(paths)
    }
}

@MainActor
final class QuickSend {
    enum Binding: String, CaseIterable { case filesKey, clipboardKey }
    private let defaults: UserDefaults
    private let destination: () -> String?
    private let send: ([String], String) -> Void
    private let clipboard: () -> Void
    private let failure: (String) -> Void
    private let registry: KeyRegistry
    private let selection: () -> Result<[String], FinderSelectionError>
    private var nextID: UInt32 = 0
    private var registered: [String: UInt32] = [:]
    private var held = Set<UInt32>()
    private var errors: [Binding: String] = [:]
    var keysError: String { Binding.allCases.compactMap { errors[$0] }.joined(separator: " ") }
    var filesKey: String { defaults.string(forKey: "filesKey") ?? "" }
    var clipboardKey: String { defaults.string(forKey: "clipboardKey") ?? "" }

    init(defaults: UserDefaults, destination: @escaping () -> String?, send: @escaping ([String], String) -> Void,
         clipboard: @escaping () -> Void, failure: @escaping (String) -> Void, registry: KeyRegistry? = nil,
         selection: (() -> Result<[String], FinderSelectionError>)? = nil) {
        self.defaults = defaults
        self.destination = destination
        self.send = send
        self.clipboard = clipboard
        self.failure = failure
        self.registry = registry ?? SystemKeys()
        self.selection = selection ?? { FinderSelectionError.read() }
    }

    func start() {
        _ = save(.filesKey, filesKey)
        _ = save(.clipboardKey, clipboardKey)
    }

    func stop() {
        registry.stop()
        registered.removeAll()
        held.removeAll()
    }

    // Reserve the replacement before releasing the previous combination.
    func save(_ binding: Binding, _ value: String) -> String {
        let old = binding == .filesKey ? filesKey : clipboardKey
        let other = binding == .filesKey ? clipboardKey : filesKey
        func reject(_ reason: String) -> String {
            let message = (binding == .filesKey ? "访达选中项：" : "剪贴板：") + reason
            errors[binding] = message
            failure(message)
            return message
        }
        let key = SendKey(value)
        if !value.isEmpty && key == nil {
            return reject("不支持该快捷键，或与常用系统操作冲突。请改用 Ctrl 或 Option 组合。")
        }
        if let key = key {
            guard key != SendKey(other) else { return reject("发送文件和剪贴板的快捷键不能相同。") }
            if registered[key.name] == nil {
                guard registry.start({ [weak self] id, down in self?.handle(id, down: down) }) else {
                    return reject("系统快捷键服务不可用，请重新打开 AirClip。")
                }
                nextID &+= 1
                guard registry.register(key, id: nextID) else {
                    if registered.isEmpty { registry.stop() }
                    return reject("\(key.name) 已被占用或系统不允许注册，请更换。")
                }
                registered[key.name] = nextID
            }
        }
        let name = key?.name ?? ""
        if old != name, let id = registered.removeValue(forKey: old) {
            registry.unregister(id)
            held.remove(id)
        }
        if registered.isEmpty { registry.stop() }
        defaults.set(name, forKey: binding.rawValue)
        errors[binding] = nil
        return ""
    }

    private func handle(_ id: UInt32, down: Bool) {
        guard down else { held.remove(id); return }
        guard registered.values.contains(id), held.insert(id).inserted else { return }
        if registered[clipboardKey] == id { clipboard(); return }
        guard registered[filesKey] == id else { return }
        guard let target = destination(), !target.isEmpty else {
            failure("请在 AirClip 中确认接收设备后重试。")
            return
        }
        switch selection() {
        case .failure(let error): failure(error.message)
        case .success(let paths): if let message = deliver(paths, to: target) { failure(message) }
        }
    }

    private func deliver(_ paths: [String], to target: String?) -> String? {
        guard !paths.isEmpty else { return "请在 Finder 或桌面选中要发送的文件。" }
        guard let id = target, !id.isEmpty, destination() == id else { return "请在 AirClip 中确认接收设备后重试。" }
        guard paths.allSatisfy({ path in
            let attrs = try? FileManager.default.attributesOfItem(atPath: path)
            return attrs?[.type] as? FileAttributeType == .typeRegular && FileManager.default.isReadableFile(atPath: path)
        }) else { return "请选择可读取的普通文件。文件夹、链接或丢失的文件无法发送。" }
        send(paths, id)
        return nil
    }
}
