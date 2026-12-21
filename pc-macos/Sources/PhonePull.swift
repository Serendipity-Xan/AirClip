import AppKit
import ImageIO

// A selection key is a helper-local handle. Never send a fingerprint or binding to WebKit.
extension Devices {
    func matchesPhone(_ id: String, key: String, useDefault: Bool) -> Bool {
        guard !key.isEmpty, let phone = peer(id), phone.phoneAvailable, phone.pullKey == key else { return false }
        return !useDefault || defaultPull == id
    }

    func defaultPullCommand(_ id: String, request: Command, session: UInt64) -> Command? {
        guard let expected = request["expectedPull"] as? String, expected == defaultPull, id != expected,
              let key = request["pullKey"] as? String,
              id.isEmpty ? key.isEmpty : (peer(id)?.canDefaultPull == true && matchesPhone(id, key: key, useDefault: false)) else { return nil }
        return ["op": "defaultPull", "id": id, "pullKey": key, "expectedPull": expected, "session": session]
    }
}

struct PhonePull {
    let id, target: String
    let session, epoch: UInt64
    let revision: Int
    let key: String
    let useDefault: Bool

    // The helper publishes only a fully validated file. Never expose paths to the page.
    static func receivedFile(_ paths: [String]?, directory: String?) -> URL? {
        guard let paths, paths.count == 1, let path = paths.first, path.hasPrefix("/"), !path.contains("\0"),
              let directory, directory.hasPrefix("/"), !directory.contains("\0") else { return nil }
        let file = URL(fileURLWithPath: path)
        let inbox = URL(fileURLWithPath: directory, isDirectory: true).resolvingSymlinksInPath()
        guard file.deletingLastPathComponent().resolvingSymlinksInPath().path == inbox.path,
              let attributes = try? FileManager.default.attributesOfItem(atPath: path),
              attributes[.type] as? FileAttributeType == .typeRegular,
              let bytes = attributes[.size] as? NSNumber, bytes.int64Value <= 25 * 1024 * 1024,
              FileManager.default.isReadableFile(atPath: path) else { return nil }
        return file
    }

    @MainActor func write(_ item: NSPasteboardWriting, to board: NSPasteboard) -> Clipboard.AutoCopy {
        guard board.changeCount == revision else { return .preserved }
        let cleared = board.prepareForNewContents(with: .currentHostOnly)
        guard board.changeCount == cleared else { return .preserved }
        return board.writeObjects([item]) ? .copied : .failed
    }

    func matches(_ devices: Devices) -> Bool {
        devices.matchesPhone(target, key: key, useDefault: useDefault)
    }
}

extension AppDelegate {
    func phoneCommand(_ target: String, request: Command, board: NSPasteboard) -> Command? {
        guard !exiting, state != nil, let network = networkInfo,
              let session = network.session, let epoch = network.groupEpoch, epoch == core.groupEpoch,
              request["session"] as? String == String(session), request["groupEpoch"] as? String == String(epoch),
              target != network.deviceID, let key = request["pullKey"] as? String,
              let useDefault = request["useDefault"] as? Bool,
              devices.matchesPhone(target, key: key, useDefault: useDefault) else { return nil }
        let id = UUID().uuidString
        phonePull = PhonePull(id: id, target: target, session: session, epoch: epoch, revision: board.changeCount,
                              key: key, useDefault: useDefault)
        return ["op": "pullPhone", "id": id, "target": target, "session": session,
                "pullKey": key, "useDefault": useDefault]
    }

    func invalidatePhonePull(silently: Bool = false) {
        guard let pull = phonePull else { return }
        phonePull = nil
        core.send(["op": "cancelPhone", "id": pull.id])
        guard !silently else { return }
        report("设备或连接已变化，已取消拉取。", error: true, notify: false)
    }

    func handlePhoneClipboard(_ event: CoreEvent, board: NSPasteboard?) {
        guard let pull = phonePull, event.id == pull.id else { return }
        phonePull = nil
        guard !exiting, state != nil, event.target == pull.target, event.session == pull.session,
              event.groupEpoch == pull.epoch, core.groupEpoch == pull.epoch,
              networkInfo?.session == pull.session, networkInfo?.groupEpoch == pull.epoch,
              pull.matches(devices) else {
            report("设备或连接已变化，未写入剪贴板。", error: true, notify: false)
            return
        }
        if event.kind == "error" {
            report(event.message ?? "拉取失败，请检查来源设备。", error: true, notify: false)
            return
        }
        if event.kind == "queued" {
            report("对方将单独发送文件，请在传输记录中查看接收结果。")
            return
        }
        let item: NSPasteboardWriting
        let file = event.kind == "files"
        if file {
            guard let url = PhonePull.receivedFile(event.paths, directory: state?.dir) else {
                report("拉取的文件不可用，请检查接收文件夹。", error: true, notify: false)
                return
            }
            item = url as NSURL
        } else {
            guard let data = event.body, !data.isEmpty, let content = phoneItem(event.kind, data) else {
                report("来源设备的剪贴板内容无效。", error: true, notify: false)
                return
            }
            item = content
        }
        let pasteboard = board ?? .general
        let prefix = file ? "文件已保存到接收文件夹。" : ""
        switch pull.write(item, to: pasteboard) {
        case .preserved: report(prefix + "本机剪贴板已有新内容，未覆盖。", notify: false)
        case .copied: report(prefix + "已写入本机剪贴板。", notify: false)
        default: report(prefix + "无法写入本机剪贴板。", error: true, notify: false)
        }
    }

    private func phoneItem(_ kind: String?, _ data: Data) -> NSPasteboardItem? {
        let item = NSPasteboardItem()
        switch kind {
        case "text":
            guard let text = String(data: data, encoding: .utf8), item.setString(text, forType: .string) else { return nil }
        case "image":
            guard data.starts(with: [137, 80, 78, 71, 13, 10, 26, 10]),
                  let image = CGImageSourceCreateWithData(data as CFData, nil),
                  CGImageSourceGetStatus(image) == .statusComplete, CGImageSourceGetCount(image) == 1,
                  item.setData(data, forType: .png) else { return nil }
        default: return nil
        }
        return item
    }
}
