import AppKit

extension AppDelegate {
    func deviceAction(_ op: String, _ id: String) {
        guard state != nil else { return }
        switch op {
        case "pairURI":
            requestPairing(op)
            return
        case "default":
            guard id.isEmpty || devices.peer(id) != nil else { return }
        case "restore":
            guard devices.known.contains(where: { $0.id == id && $0.hidden == true }) else { return }
        case "deleteDevice":
            guard devices.known.contains(where: { $0.id == id }) else { return }
        case "remove":
            guard let peer = devices.peer(id), peer.online == false else {
                report("设备状态已变化，请重新确认。", error: true)
                return
            }
        case "hide", "pin", "unpin":
            guard devices.peer(id) != nil else { return }
        default: return
        }
        if (op == "hide" || op == "deleteDevice") && phonePull?.target == id { invalidatePhonePull() }
        // Only apply changes from the helper's persisted device snapshot.
        core.send(["op": op, "id": id])
    }

    func requestPairing(_ op: String) {
        guard qrReady, let session = networkInfo?.session, !inBackground else {
            report("请先连接局域网或服务器。", error: true)
            return
        }
        let id = UUID().uuidString
        networkRequests = networkRequests.filter { $0.value.op != op }
        networkRequests[id] = NetworkRequest(op: op, requestID: "", groupEpoch: core.groupEpoch, session: session)
        core.send(["op": op, "id": id, "session": session])
    }

    func clearPairing() {
        networkRequests = networkRequests.filter { !$0.value.pairing }
        if let sheet = pairingSheet, let parent = sheet.sheetParent { parent.endSheet(sheet) }
        pairingSheet = nil
    }

    func handlePairing(_ event: CoreEvent, board: NSPasteboard?) {
        guard let id = event.id, let request = networkRequests[id], request.op == event.event,
              request.groupEpoch == event.groupEpoch, request.session == event.session,
              core.groupEpoch == request.groupEpoch, networkInfo?.session == request.session else { return }
        networkRequests.removeValue(forKey: id)
        guard qrReady, !inBackground, !NSApp.isHidden else { return }
        if request.op == "pairQR" { presentQR(event.qr) }
        else { copyPairURI(event.uri, board: board ?? .general) }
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
