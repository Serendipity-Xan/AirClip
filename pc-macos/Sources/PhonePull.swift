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
            report(event.message ?? "拉取失败，请保持手机 AirClip 在前台。", error: true, notify: false)
            return
        }
        guard let data = event.body, !data.isEmpty, let item = phoneItem(event.kind, data) else {
            report("手机剪贴板内容无效。", error: true, notify: false)
            return
        }
        let pasteboard = board ?? .general
        guard pasteboard.changeCount == pull.revision else {
            report("本机剪贴板已有新内容，未覆盖。", error: true, notify: false)
            return
        }
        pasteboard.prepareForNewContents(with: .currentHostOnly)
        let copied = pasteboard.writeObjects([item])
        report(copied ? "已将手机剪贴板写入本机。" : "无法写入本机剪贴板。", error: !copied, notify: false)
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
