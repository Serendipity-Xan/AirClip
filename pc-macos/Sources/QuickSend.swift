import AppKit

enum FinderSelectionError: Error {
    case inactive, denied, unavailable

    var message: String {
        switch self {
        case .inactive: return "请在 Finder 或桌面选中文件后再按快捷键。"
        case .denied: return "请在「系统设置 › 隐私与安全性 › 自动化」允许 AirClip 访问 Finder，或使用 Finder 右键服务。"
        case .unavailable: return "无法读取 Finder 选中项，请重试或使用 Finder 右键服务。"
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
final class QuickSend: NSObject {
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
    private(set) var keysError = ""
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
        super.init()
    }

    func start() {
        NSApp.servicesProvider = self
        _ = save(files: filesKey, clipboard: clipboardKey, restoring: true)
    }

    func stop() {
        NSApp.servicesProvider = nil
        registry.stop()
        registered.removeAll()
        held.removeAll()
    }

    private func reject(_ reason: String) -> Bool {
        keysError = reason
        failure(reason)
        return false
    }

    // Keep old reservations until every new one succeeds. Swapping two bindings
    // reuses the existing IDs and a conflict never partially saves the form.
    func save(files: String, clipboard: String, restoring: Bool = false) -> Bool {
        let fileKey = SendKey(files), clipKey = SendKey(clipboard)
        guard (files.isEmpty || fileKey != nil) && (clipboard.isEmpty || clipKey != nil) else {
            return reject("不支持该快捷键，或与常用系统操作冲突。请改用 Ctrl 或 Option 组合。")
        }
        if let fileKey = fileKey, fileKey == clipKey { return reject("发送文件和剪贴板的快捷键不能相同。") }
        let keys = [fileKey, clipKey].compactMap { $0 }
        if !keys.isEmpty && !registry.start({ [weak self] id, down in self?.handle(id, down: down) }) {
            return reject("系统快捷键服务不可用，请重新打开 AirClip。")
        }
        var next: [String: UInt32] = [:]
        var conflicts: [String] = []
        for key in keys {
            if let id = registered[key.name] { next[key.name] = id; continue }
            nextID &+= 1
            if registry.register(key, id: nextID) { next[key.name] = nextID }
            else { conflicts.append(key.name) }
        }
        let warning = "快捷键 \(conflicts.joined(separator: "、")) 已被占用或系统不允许注册，请更换。"
        if !conflicts.isEmpty && !restoring {
            for (name, id) in next where registered[name] == nil { registry.unregister(id) }
            return reject(warning)
        }
        for (name, id) in registered where next[name] == nil { registry.unregister(id); held.remove(id) }
        registered = next
        if registered.isEmpty { registry.stop() }
        defaults.set(fileKey?.name ?? "", forKey: "filesKey")
        defaults.set(clipKey?.name ?? "", forKey: "clipboardKey")
        if !conflicts.isEmpty { return reject(warning) }
        keysError = ""
        return true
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

    @objc(sendViaAirClip:userData:error:)
    func sendViaAirClip(_ board: NSPasteboard, userData: String?, error: AutoreleasingUnsafeMutablePointer<NSString?>) {
        let target = destination()
        if let message = deliver(FileDropView.paths(from: board), to: target) {
            error.pointee = message as NSString
            failure(message)
        }
    }

    func openServiceSettings() {
        guard let url = URL(string: "x-apple.systempreferences:com.apple.Keyboard-Settings.extension?Shortcuts"),
              NSWorkspace.shared.open(url) else {
            failure("请前往「系统设置 › 键盘 › 键盘快捷键 › 服务」管理 AirClip。")
            return
        }
    }
}
