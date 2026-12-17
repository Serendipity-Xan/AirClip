import AppKit

extension AppDelegate {
    func deviceAction(_ op: String, _ id: String, _ value: String) {
        guard state != nil else { return }
        switch op {
        case "pairURI":
            guard qr != nil else { report("请先连接局域网。", error: true); return }
            core.send(["op": op])
            return
        case "rename", "alias":
            if op == "alias" && devices.peer(id) == nil { return }
            let name = value.trimmingCharacters(in: .whitespacesAndNewlines)
            guard (op == "alias" || !name.isEmpty), name.unicodeScalars.count <= 48,
                  name.rangeOfCharacter(from: .controlCharacters) == nil,
                  !name.lowercased().contains("airclip://pair") else {
                report("本机名称不能为空，名称和备注最多 48 个字符。", error: true)
                return
            }
            core.send(["op": op, "id": id, "text": name])
            return
        case "default":
            guard id.isEmpty || devices.peer(id) != nil else { return }
        case "restore":
            guard devices.known.contains(where: { $0.id == id && $0.hidden == true }) else { return }
        case "remove":
            guard let peer = devices.peer(id), peer.online == false else {
                report("设备状态已变化，请重新确认。", error: true)
                return
            }
        case "hide", "pin", "unpin":
            guard devices.peer(id) != nil else { return }
        default: return
        }
        // Only apply changes from the helper's persisted device snapshot.
        core.send(["op": op, "id": id])
    }

    // This event is private to the pipe. Never place it in the desktop model,
    // journal, log, or notification. Publish both types in one pasteboard item.
    func copyPairURI(_ uri: String?, board: NSPasteboard = .general) {
        let item = NSPasteboardItem()
        guard let uri = uri, uri.hasPrefix("airclip://pair?"), uri.utf8.count < 16384,
              item.setData(Data(), forType: .init("org.nspasteboard.ConcealedType")),
              item.setString(uri, forType: .string) else {
            report("无法生成本机配对链接。", error: true)
            return
        }
        board.prepareForNewContents(with: .currentHostOnly)
        let ok = board.writeObjects([item])
        report(ok ? "已复制配对链接，请仅分享给自己的设备。" : "无法复制配对链接。", error: !ok)
    }
}
