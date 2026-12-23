import AppKit
import Carbon
import WebKit

// Compiled into a disposable second app on the runner. No test commands or
// simulated peers are included in the signed download.
@main @MainActor
struct DesktopSmoke {
    static func main() {
        if CommandLine.arguments.count == 2, let pid = Int32(CommandLine.arguments[1]) {
            let windows = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]
            guard windows?.contains(where: {
                ($0[kCGWindowOwnerPID as String] as? Int32) == pid && ($0[kCGWindowLayer as String] as? Int) == 0
            }) == true else { exit(1) }
            print("Found visible product window")
            exit(0)
        }
        setbuf(stdout, nil)
        DispatchQueue.global().asyncAfter(deadline: .now() + 180) {
            fputs("Desktop smoke exceeded 180 seconds\n", stderr)
            _exit(2)
        }
        let started = ProcessInfo.processInfo.systemUptime
        let app = NSApplication.shared
        let delegate = AppDelegate()
        app.delegate = delegate
        Task { @MainActor in
            do {
                try await wait("Initial window and bridge") { delegate.loaded && delegate.state != nil && !delegate.rendering }
                let cold = ProcessInfo.processInfo.systemUptime
                print("Instrumented launch to first native and web state (ms):", Int((cold - started) * 1000))
                try await exercise(delegate)
                print("Verified WKWebView, navigation, bridge, menu, release and reopen")
                app.terminate(nil)
            } catch {
                let diagnostics = try? await delegate.web?.evaluateJavaScript("[document.readyState, typeof window.airclipUpdate, document.querySelectorAll('nav button').length, document.styleSheets.length, !!document.querySelector('#drop')].join(',')")
                print("Native state", delegate.state != nil, "bridge", delegate.loaded, "pending", delegate.rendering, "document", diagnostics as? String ?? "unavailable")
                fputs("Desktop smoke failed: \(error.localizedDescription)\n", stderr)
                exit(1)
            }
        }
        withExtendedLifetime(delegate) { app.run() }
    }

    static func wait(_ label: String, until condition: () -> Bool) async throws {
        for _ in 0..<200 {
            if condition() { return }
            try await Task.sleep(nanoseconds: 100_000_000)
        }
        throw NSError(domain: "Desktop", code: 1, userInfo: [NSLocalizedDescriptionKey: label])
    }

    static func check(_ d: AppDelegate, _ script: String) async throws {
        let result = try await d.web?.evaluateJavaScript(script)
        guard result as? Bool == true else {
            throw NSError(domain: "Desktop", code: 2, userInfo: [NSLocalizedDescriptionKey: script])
        }
    }

    static func exerciseWaiting(_ d: AppDelegate) async throws {
        let original = d.waitPanel
        var sent: [Command] = []
        var cancelled = false
        d.waitPanel = SendWaitPanel(onCancel: { cancelled = true }, onStore: { sent.append($0) })
        defer { d.waitPanel.hide(); d.waitPanel = original }
        func update(_ count: Int, offer: String? = nil, expired: Bool = false) throws {
            var event: Command = ["event": "waiting", "id": count == 0 ? "" : "pending",
                                  "target": "test-456789", "total": count,
                                  "deadlineMs": Int64(Date().timeIntervalSince1970 * 1000) + (expired ? -1 : 15000)]
            if let offer = offer { event["storageOffer"] = offer }
            let data = try JSONSerialization.data(withJSONObject: event)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data))
        }
        let visible = { NSApp.windows.filter { $0.isVisible && $0.title == "AirClip · 等待设备响应" } }
        try update(1)
        try update(0)
        try await Task.sleep(nanoseconds: 350_000_000)
        precondition(visible().isEmpty)
        try update(1)
        try await wait("Native wait panel") { visible().count == 1 }
        try update(2)
        let labels = visible().first?.contentView?.subviews.compactMap { ($0 as? NSTextField)?.stringValue } ?? []
        precondition(labels.contains { $0.contains("456789") } && labels.contains { $0.contains("共 2 项") })
        func button(_ title: String) -> NSButton? {
            visible().first?.contentView?.subviews.compactMap { $0 as? NSButton }.first { $0.title == title }
        }
        let store = "改用公网暂存"
        precondition(button(store) == nil && button("取消等待") != nil)
        try update(2, offer: "")
        precondition(button(store) == nil)
        try update(2, offer: "offer-before-append")
        guard let old = button(store), let action = old.action else { preconditionFailure("Missing storage choice") }
        try update(3, offer: "offer-after-append")
        guard let current = button(store) else { preconditionFailure("Missing replacement choice") }
        let fields = visible().first?.contentView?.subviews.compactMap { ($0 as? NSTextField)?.stringValue } ?? []
        precondition(fields.contains { $0.contains("3 项") && $0.contains("上传到服务器") && $0.contains("在线优先中转，离线暂存") })
        let snapshot = try JSONSerialization.data(withJSONObject: d.snapshot())
        precondition(!String(decoding: snapshot, as: UTF8.self).contains("offer-after-append"))
        _ = NSApp.sendAction(action, to: old.target, from: old)
        precondition(sent.isEmpty && old !== current && !old.isEnabled)
        d.waitID = "another"
        d.waitTarget = "changed"
        current.performClick(nil)
        _ = NSApp.sendAction(action, to: current.target, from: current)
        precondition(sent.count == 1 && sent[0] as? [String: String] == [
            "op": "storeWait", "id": "pending", "target": "test-456789", "storageOffer": "offer-after-append"])
        try update(3, offer: "revoked")
        try update(3)
        precondition(button(store) == nil)
        button("取消等待")?.performClick(nil)
        precondition(cancelled && sent.count == 1)
        try update(3, offer: "before-disconnect")
        guard let revoked = button(store) else { preconditionFailure("Missing choice before disconnect") }
        let withdrawn = Data(#"{"event":"waiting","id":"pending","target":"test-456789"}"#.utf8)
        d.handle(try JSONDecoder().decode(CoreEvent.self, from: withdrawn))
        _ = NSApp.sendAction(action, to: revoked.target, from: revoked)
        precondition(visible().isEmpty && d.waitID == "pending" && sent.count == 1)
        try update(3, offer: "expired", expired: true)
        precondition(visible().isEmpty && sent.count == 1)
        try update(0)
        precondition(visible().isEmpty && d.waitID.isEmpty)
    }

    // Use a private pasteboard and a disposable history. An absent text body
    // deterministically fails before changing the board, exercising the same
    // failure path as a rejected AppKit write, without changing permissions.
    static func exerciseDelivery(_ d: AppDelegate, board: NSPasteboard) async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let original = d.journal
        d.journal = Journal(folder: folder)
        defer {
            d.journal.flush()
            d.journal = original
            d.render()
            try? FileManager.default.removeItem(at: folder)
        }
        func feed(_ fields: Command) throws {
            let data = try JSONSerialization.data(withJSONObject: fields)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data), board: board)
        }
        for id in ["short", "large"] {
            let base: Command = ["event": "transfer", "id": id, "direction": "receive", "kind": "text", "route": "lan"]
            try feed(base.merging(["phase": "running"]) { _, new in new })
            try feed(["event": "publish", "kind": "text", "ids": [id]])
            try feed(["event": "status", "ids": [id], "auto": true, "message": "已收到"])
            var end = base
            end["phase"] = "success"
            end["awaitDelivery"] = true
            if id == "short" { end["text"] = "sample" }
            try feed(end)
            let count = d.journal.records.count
            let previous = board.changeCount
            try feed(["event": "publish", "kind": "text", "text": "replay", "ids": [id]])
            try feed(end)
            precondition(board.changeCount == previous && d.journal.records.count == count)
            precondition(d.isError && d.message.contains("写入失败") && !d.message.contains("重发"))
            precondition(d.message.contains("重新复制") == (id == "short"))
        }
        try await wait("Delivery outcomes") { !d.rendering }
        try await check(d, "document.querySelector('[data-action=nav1]').click(); document.querySelector('[data-action=tab2]').click(); document.querySelectorAll('.record [data-action=copy]').length === 1 && document.querySelector('.record').innerText.includes('写入失败')")
        let local = NSPasteboard.withUniqueName()
        defer { local.releaseGlobally() }
        func deliver(_ fields: Command) throws {
            let data = try JSONSerialization.data(withJSONObject: fields)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data), board: local)
        }
        try deliver(["event": "transfer", "id": "safe", "direction": "receive", "phase": "running", "kind": "text"])
        local.clearContents()
        precondition(local.setString("LOCAL-NEW", forType: .string))
        let changed = local.changeCount, notice = d.notice
        try deliver(["event": "transfer", "id": "safe", "direction": "receive", "phase": "success", "kind": "text",
                     "awaitDelivery": true, "text": "REMOTE"])
        for _ in 0..<2 {
            try deliver(["event": "publish", "kind": "text", "ids": ["safe"], "text": "REMOTE"])
            try deliver(["event": "status", "ids": ["safe"], "auto": true, "message": "已收到"])
        }
        precondition(local.changeCount == changed && local.string(forType: .string) == "LOCAL-NEW")
        precondition(d.notice == notice + 1 && !d.isError && d.message.contains("已收到，已保留本机剪贴板"))
        precondition(d.journal.records.count == 3 && d.journal.records[0].state == "success")
        try await wait("Preserved delivery") { !d.rendering }
        try await check(d, "document.querySelector('.record').innerText.includes('已保留本机剪贴板') && !document.querySelector('.record').innerText.includes('失败') && !!document.querySelector('.record [data-action=copy]')")
        d.recordAction("copy", d.journal.records[0].id, board: local)
        precondition(local.string(forType: .string) == "REMOTE" && d.journal.records.count == 3)
        try await wait("Manual copy") { !d.rendering }
        try await check(d, "document.querySelector('[data-action=clear]').click(); true")
        try await wait("History confirmation") { d.window?.attachedSheet != nil }
        guard let window = d.window, let sheet = window.attachedSheet else { preconditionFailure("Missing history sheet") }
        try feed(["event": "transfer", "phase": "failed", "id": "late", "direction": "send", "name": "late.bin"])
        window.endSheet(sheet, returnCode: .alertSecondButtonReturn)
        try await wait("Stale clear refused") { window.attachedSheet == nil && d.message.contains("未清除") && !d.rendering }
        d.journal.flush()
        let restored = Journal(folder: folder)
        precondition(restored.records.count == 4 && restored.records[1].clipboardPreserved == true)
        precondition(restored.text(restored.records[1].id) == nil)
        try await check(d, "document.querySelector('[data-action=nav0]').click(); true")

        // Simulate the helper's partial timeout on a separate board, preserving the caller's marker.
        let partialBoard = NSPasteboard.withUniqueName()
        defer { partialBoard.releaseGlobally() }
        let file = folder.appendingPathComponent("partial.bin")
        try Data([1]).write(to: file)
        // The real helper always announces a receive before completion.
        let start: Command = ["event": "transfer", "phase": "running", "id": "partial", "direction": "receive",
                              "batch": "gap", "index": 0, "total": 2, "kind": "file"]
        d.handle(try JSONDecoder().decode(CoreEvent.self, from: JSONSerialization.data(withJSONObject: start)), board: partialBoard)
        try feed(["event": "transfer", "phase": "success", "id": "partial", "direction": "receive",
                  "batch": "gap", "index": 0, "total": 2, "kind": "file", "path": file.path, "awaitDelivery": true])
        let cleared = try d.journal.clear(d.journal.review(.all)!, retrying: [])
        precondition(cleared)
        let fields: Command = ["event": "publish", "ids": ["partial"], "kind": "files", "paths": [file.path], "partial": true]
        let publish = try JSONDecoder().decode(CoreEvent.self, from: JSONSerialization.data(withJSONObject: fields))
        d.handle(publish, board: partialBoard)
        precondition(Clipboard.read(allowFiles: true, board: partialBoard).payload["paths"] as? [String] == [file.path])
        let written = partialBoard.changeCount, notices = d.notice
        try feed(["event": "error", "ids": ["partial"], "partial": true, "auto": true, "message": "仅收到 1 项，批次不完整"])
        precondition(d.notice == notices && d.message.contains("批次不完整"))
        d.handle(publish, board: partialBoard)
        precondition(partialBoard.changeCount == written && d.journal.records.isEmpty)
        d.journal.flush()
        precondition(Journal(folder: folder).records.isEmpty)
        for automatic in [true, false] {
            let id = automatic ? "publish-failed" : "save-failed"
            try deliver(["event": "transfer", "phase": "running", "direction": "receive", "kind": "text", "id": id])
            let before = local.changeCount, notice = d.notice
            try deliver(["event": "error", "auto": automatic, "ids": [id]])
            try deliver(["event": "transfer", "phase": "success", "direction": "receive", "kind": "text",
                         "id": id, "awaitDelivery": true, "auto": automatic])
            try deliver(["event": "publish", "ids": [id], "kind": "text", "text": "late"])
            precondition(d.isError && d.message.contains(automatic ? "写入失败" : "保存失败"))
            precondition(d.notice == notice + 1 && local.changeCount == before && !d.journal.canPublish(ids: [id]))
        }
    }

    static func verifyLaunchAndCommands() {
        let open = NSAppleEventDescriptor(eventClass: AEEventClass(kCoreEventClass), eventID: AEEventID(kAEOpenApplication),
                                          targetDescriptor: nil, returnID: AEReturnID(kAutoGenerateReturnID),
                                          transactionID: AETransactionID(kAnyTransactionID))
        precondition(!AppDelegate.isLoginLaunch(nil) && !AppDelegate.isLoginLaunch(open))
        open.setParam(NSAppleEventDescriptor(enumCode: OSType(keyAELaunchedAsLogInItem)), forKeyword: AEKeyword(keyAEPropData))
        precondition(AppDelegate.isLoginLaunch(open))

        func command(_ op: String, _ value: String) -> Command? {
            NetworkRequest(op: op, requestID: "web", groupEpoch: 7, session: 9)
                .command(id: "wire", target: "full-device-id", value: value)
        }
        precondition(command("storeWait", #"{"storageOffer":"fake"}"#) == nil)
        let alias = command("alias", "  别名  ")
        precondition(alias?["id"] as? String == "wire" && alias?["target"] as? String == "full-device-id")
        precondition(alias?["text"] as? String == "别名" && command("rename", " ") == nil)
        precondition(command("limits", #"{"lanPort":18443,"cacheDays":7,"cacheMB":2048}"#)?["cacheMB"] as? Int == 2048)
        let save = command("server", #"{"serverURL":"","disconnected":false}"#)
        precondition(save?["token"] as? String == "" && save?["sendLANOnly"] == nil)
        precondition(save?["disconnected"] as? Bool == false && save?["session"] as? UInt64 == 9)
        precondition(command("lanOnly", "false")?["sendLANOnly"] as? Bool == false)
        for mask in 0...8 {
            let route = command("route", "{\"mask\":\(mask)}")
            if (1...7).contains(mask) {
                precondition(route?["target"] as? String == "full-device-id" && route?["address"] == nil)
                precondition(route?["mask"] as? Int == mask && route?["id"] as? String == "wire")
            } else { precondition(route == nil) }
        }
        precondition(command("address", #"{"address":""}"#)?["address"] as? String == "")
        precondition(command("address", "{}") == nil && command("resolve", #"{"mask":0}"#) == nil)
        precondition(command("vpsSet", #"{"mb":50,"hours":1}"#) != nil)
        precondition(command("vpsSet", #"{"mb":50,"hours":1.5}"#) == nil)
        precondition(command("vpsSet", #"{"mb":50,"hours":2562048}"#) == nil)
        precondition(command("threads", "0") == nil && command("threads", "13") == nil)
    }

    static func waitForPage(_ d: AppDelegate, _ label: String, _ condition: String) async throws {
        for _ in 0..<100 {
            if let value = try await d.web?.evaluateJavaScript(condition) as? Bool, value { return }
            try await Task.sleep(nanoseconds: 50_000_000)
        }
        throw NSError(domain: "Desktop", code: 4, userInfo: [NSLocalizedDescriptionKey: label])
    }

    static func exerciseInvites(_ d: AppDelegate, network: CoreEvent, epoch: UInt64, session: UInt64) throws {
        defer { d.networkInfo = network; d.relayInvites.removeAll(); d.render() }
        func event(_ fields: Command) throws -> CoreEvent {
            let data = try JSONSerialization.data(withJSONObject: fields)
            return try JSONDecoder().decode(CoreEvent.self, from: data)
        }
        d.networkInfo = try event(["event": "network", "connected": true, "session": session, "groupEpoch": epoch])
        let request: Command = ["groupEpoch": String(epoch), "session": String(session)]
        func snapshot(_ rows: [Command]) throws -> CoreEvent {
            try event(["event": "relayInvites", "items": rows, "session": session, "groupEpoch": epoch])
        }
        let batch: [Command] = [["id": "first", "index": 0, "target": "a", "batch": "set", "total": 3, "route": "stream"],
                                ["id": "second", "index": 1, "target": "a", "batch": "set", "total": 3, "route": "stream"],
                                ["id": "other", "index": 0, "target": "b", "batch": "separate", "total": 1, "route": "stream"]]
        let incoming = try snapshot(batch)
        d.handle(incoming)
        precondition((d.snapshot()["relayInvites"] as? [Command])?.count == 3)
        precondition(d.relayDecision("receiveRelay", id: "first", request: [:]) == nil)
        precondition(d.relayDecision("receiveRelay", id: "second", request: request) == nil)
        precondition(d.relayDecision("ignoreRelay", id: "stale", request: request) == nil)
        let accepted = d.relayDecision("receiveRelay", id: "first", request: request)
        precondition(accepted as? [String:String] == ["op": "receiveRelay", "id": "first"])
        precondition(d.relayInvites.map(\.id) == ["other"])
        precondition(d.relayDecision("ignoreRelay", id: "first", request: request) == nil)
        precondition(d.relayDecision("ignoreRelay", id: "other", request: request)?["id"] as? String == "other")
        // Expiring the first member rotates both the remaining member and an unrelated singleton.
        d.handle(incoming)
        var survivors = Array(batch.dropFirst())
        survivors[0]["id"] = "second-new"
        survivors[1]["id"] = "other-new"
        let rotated = try snapshot(survivors)
        precondition(!d.hasNewOnlineInvite(in: rotated.items!))
        d.handle(rotated)
        precondition(d.relayInvites.map(\.id) == ["second-new", "other-new"])
        var addition: Command = ["id": "third", "target": "a", "batch": "set", "index": 2, "total": 3, "route": "offline"]
        let offline = try snapshot(survivors + [addition])
        precondition(!d.hasNewOnlineInvite(in: offline.items!))
        addition["route"] = "stream"
        let online = try snapshot(survivors + [addition])
        precondition(d.hasNewOnlineInvite(in: online.items!))
        let nextSingle = try snapshot([["id": "new", "index": 0, "target": "b", "batch": "next", "total": 1, "route": "stream"]])
        precondition(d.hasNewOnlineInvite(in: nextSingle.items!))
        precondition(d.relayDecision("receiveRelay", id: "second", request: request) == nil)
        precondition(d.relayDecision("ignoreRelay", id: "other", request: request) == nil)
        precondition(d.relayDecision("receiveRelay", id: "second-new", request: request)?["id"] as? String == "second-new")
        precondition(d.relayDecision("ignoreRelay", id: "other-new", request: request)?["id"] as? String == "other-new")
        d.handle(try event(["event": "relayInvites", "items": batch, "session": session + 1, "groupEpoch": epoch]))
        precondition(d.relayInvites.isEmpty)
        d.handle(incoming)
        d.handle(network)
        d.handle(incoming)
        precondition(d.relayInvites.isEmpty)
    }

    static func exerciseRevocation(_ app: AppDelegate) async throws {
        // Use a disconnected helper and a command sink. A real network snapshot
        // from the running app must not race the synthetic confirmation sheet.
        guard let window = app.window else { preconditionFailure("Missing window") }
        let d = AppDelegate()
        d.window = window
        d.state = app.state
        defer { d.setOutgoing(nil); d.window = nil }
        let request: Command = ["session": "42", "groupEpoch": "0"]
        var submitted: [Command] = []
        func feed(_ fields: Command) throws {
            let data = try JSONSerialization.data(withJSONObject: fields)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data))
        }
        func show(_ id: String) {
            d.confirmRevocation(id: id, request: request) { submitted.append($0) }
        }
        let network: Command = ["event": "network", "session": 42, "groupEpoch": 0, "connected": true]
        let item: Command = ["target": "peer-123456", "name": "sample.pdf", "device": "Phone", "size": 2300,
                             "id": "first", "index": 0, "batch": "local", "total": 2, "expiresAtMs": Int64(Date().timeIntervalSince1970 * 1000) + 60000]
        var second = item
        second["id"] = "second"
        second["index"] = 1
        second["inFlight"] = true
        let outgoing: Command = ["event": "relayOutgoing", "session": 42, "groupEpoch": 0, "outgoing": [item, second]]
        try feed(network)
        try feed(outgoing)
        precondition(d.relayOutgoing?.count == 2 && submitted.isEmpty && d.relaySession([:]) == nil)
        show("second")
        show("stale")
        precondition(d.revoking == nil && window.attachedSheet == nil)
        show("first")
        guard let cancel = d.revoking?.sheet else { preconditionFailure("Revocation not confirmed") }
        window.endSheet(cancel, returnCode: .alertFirstButtonReturn)
        try await wait("Revocation cancelled") { d.revoking == nil && window.attachedSheet == nil }
        show("first")
        var claimed = item
        claimed["inFlight"] = true
        try feed(outgoing.merging(["outgoing": [claimed, second]]) { _, new in new })
        try await wait("Claim invalidates confirmation") { d.revoking == nil && window.attachedSheet == nil }
        precondition(submitted.isEmpty)
        try feed(outgoing)
        show("first")
        guard let confirm = d.revoking?.sheet else { preconditionFailure("Missing confirmation sheet") }
        window.endSheet(confirm, returnCode: .alertSecondButtonReturn)
        try await wait("Revocation submitted") { submitted.count == 1 && window.attachedSheet == nil }
        precondition(submitted[0]["op"] as? String == "revokeRelay" && submitted[0]["id"] as? String == "first" &&
                     submitted[0]["session"] as? UInt64 == 42 && submitted[0]["batch"] == nil)
        show("first")
        try feed(network.merging(["connected": false]) { _, new in new })
        try await wait("Disconnect dismisses sheet") { d.revoking == nil && window.attachedSheet == nil }
        try feed(outgoing)
        precondition(d.relayOutgoing == nil && submitted.count == 1)
    }

    static func exerciseNetwork(_ d: AppDelegate, board: NSPasteboard) async throws {
        verifyLaunchAndCommands()
        try await wait("Network snapshot") { d.networkInfo?.session != nil && !d.rendering }
        guard let info = d.networkInfo, let id = info.deviceID, !id.isEmpty,
              let session = info.session, let epoch = info.groupEpoch else { preconditionFailure("Missing network identity") }
        precondition(info.serverURL == "" && info.sendLANOnly == true && info.connected == false)
        try exerciseInvites(d, network: info, epoch: epoch, session: session)
        d.copyDeviceID(id, board: board)
        precondition(board.string(forType: .string) == id)
        d.copyDeviceID(id + "-invalid", board: board)
        precondition(board.string(forType: .string) == id)
        d.networkRequests["pending"] = NetworkRequest(op: "showToken", requestID: "unused", groupEpoch: epoch, session: session)
        for (group, connection) in [(epoch, session + 1), (epoch + 1, session)] {
            let late: Command = ["event": "secret", "op": "showToken", "id": "pending", "token": "expired",
                                 "session": connection, "groupEpoch": group, "generated": false]
            let data = try JSONSerialization.data(withJSONObject: late)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data))
            precondition(d.networkRequests["pending"] != nil)
        }
        d.clearSecrets()
        precondition(d.networkRequests.isEmpty)
        try await wait("Copy notices") { !d.rendering }
        try await check(d, "document.querySelector('[data-action=nav3]').click(); document.querySelector('[data-action=editServer]').click(); document.querySelector('#secret').type === 'password'")
        try await check(d, "document.querySelector('[data-action=showToken]').click(); true")
        try await waitForPage(d, "Show current secret", "document.querySelector('#secret').value.length > 0")
        // Return only Booleans to Swift. Never include a secret in diagnostics.
        try await check(d, "!JSON.stringify(s).includes(document.querySelector('#secret').value) && !s.qr && !s.uri && !s.network.token")
        try await check(d, "document.querySelector('[data-action=showToken]').click(); document.querySelector('#secret').type === 'password'")
        try await check(d, "document.querySelector('[data-action=generateToken]').click(); true")
        try await waitForPage(d, "Generate without saving", "document.querySelector('#secret').dataset.edited === '1' && document.querySelector('#secret').value.length > 0")
        d.applicationDidHide(Notification(name: NSApplication.didHideNotification))
        try await waitForPage(d, "Hide secret", "document.querySelector('#secret').value === '' && document.querySelector('#secret').type === 'password'")
        try await check(d, "document.querySelector('#serverURL').value = 'https://example.invalid/airclip'; document.querySelector('#serverURL').focus(); true")
        d.render()
        try await wait("Network form refresh") { !d.rendering }
        try await check(d, "document.activeElement.id === 'serverURL' && document.activeElement.value === 'https://example.invalid/airclip'")
        precondition(d.networkInfo?.session == session && d.networkInfo?.serverURL == "")
        // This endpoint must stay disconnected even when the helper restarts.
        try await check(d, "document.querySelector('#disconnected').checked = true; document.querySelector('[data-action=saveServer]').click(); true")
        try await wait("Save disconnected endpoint") {
            d.networkInfo?.disconnected == true && d.networkInfo?.serverURL == "https://example.invalid/airclip" &&
                d.networkInfo?.session != session && d.networkInfo?.groupEpoch == epoch && !d.rendering && d.web?.modal == false
        }
        try await check(d, "!document.querySelector('dialog').open && !!document.querySelector('[data-action=reconnect]')")
        try await check(d, "document.querySelector('[data-action=threads]').click(); document.querySelector('#threads').value = '9'; document.querySelector('[data-action=saveThreads]').click(); true")
        try await wait("Threads setting persisted") { d.networkInfo?.relayMaxThreads == 9 && !d.rendering && d.web?.modal == false }
        try await check(d, "document.querySelector('[data-action=nav0]').click(); true")
        print("Verified login source, network settings, private responses, stale replies and field focus")
    }

    static func exercisePhonePull(_ d: AppDelegate, board: NSPasteboard) throws {
        let saved = d.devices
        defer { d.devices = saved; d.phonePull = nil; d.render() }
        let session = d.networkInfo!.session!, epoch = d.core.groupEpoch
        let request: Command = ["session": String(session), "groupEpoch": String(epoch), "pullKey": "chosen", "useDefault": false]
        let phone = Device(id: "and-chosen", name: "同名", platform: "android", online: true, canPull: true, pullKey: "chosen")
        let pc = Device(id: "and-pc", name: "同名", platform: "windows", online: true, canPull: true)
        d.devices.update([phone, pc], preferred: pc.id)
        precondition(d.phoneCommand("", request: request, board: board) == nil)
        precondition(d.phoneCommand(pc.id, request: request, board: board) == nil)
        precondition(d.phoneCommand(phone.id, request: [:], board: board) == nil)
        func begin() -> String {
            let command = d.phoneCommand(phone.id, request: request, board: board)!
            precondition(command["target"] as? String == phone.id && command["op"] as? String == "pullPhone")
            return command["id"] as! String
        }
        let text = "synthetic-phone-private-片段\n "
        func deliver(_ id: String, kind: String = "text", body: Data? = nil, stale: Bool = false) throws {
            let message: Command = ["event": "phoneClipboard", "target": phone.id, "id": id, "session": stale ? session + 1 : session,
                                    "groupEpoch": epoch, "kind": kind, "body": (body ?? Data(text.utf8)).base64EncodedString()]
            let data = try JSONSerialization.data(withJSONObject: message)
            d.handle(try JSONDecoder().decode(CoreEvent.self, from: data), board: board)
        }
        let before = board.changeCount
        let cancelled = begin()
        d.invalidatePhonePull(silently: true)
        try deliver(cancelled)
        precondition(board.changeCount == before && d.phonePull == nil)
        let queued = begin()
        try deliver(queued, kind: "queued")
        precondition(board.changeCount == before && d.message.contains("单独发送"))
        var automatic = request
        automatic["useDefault"] = true
        precondition(d.phoneCommand(phone.id, request: automatic, board: board) == nil)
        d.devices.update([phone, pc], preferred: pc.id, defaultPull: phone.id)
        let savedRequest = d.phoneCommand(phone.id, request: automatic, board: board)!
        precondition(savedRequest["useDefault"] as? Bool == true && d.devices.selected == pc.id)
        var replaced = phone
        replaced.pullKey = "new-identity"
        d.devices.update([replaced, pc], preferred: pc.id, defaultPull: phone.id)
        try deliver(savedRequest["id"] as! String)
        precondition(board.changeCount == before && d.phoneCommand(phone.id, request: request, board: board) == nil)
        d.devices.update([phone, pc], preferred: pc.id, defaultPull: phone.id)
        let first = begin(), next = begin()
        try deliver(first)
        precondition(board.changeCount == before)
        try deliver(next)
        precondition(board.string(forType: .string) == text && !d.isError)
        let revision = board.changeCount
        try deliver(next)
        try deliver(begin(), stale: true)
        try deliver(begin(), kind: "image", body: Data([1, 2]))
        try deliver(begin(), kind: "files")
        let hidden = begin()
        d.devices.update([pc], preferred: pc.id)
        try deliver(hidden)
        precondition(board.changeCount == revision)
        d.devices.update([phone], preferred: "")
        let late = begin()
        board.clearContents()
        board.setString("local", forType: .string)
        try deliver(late)
        precondition(board.string(forType: .string) == "local")
        let png = Data(base64Encoded: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")!
        try deliver(begin(), kind: "image", body: png)
        precondition(board.data(forType: .png) == png && board.data(forType: .fileURL) == nil)
        let snapshot = try JSONSerialization.data(withJSONObject: d.snapshot())
        let model = String(decoding: snapshot, as: UTF8.self)
        precondition(!model.contains("synthetic-phone-private") && !model.contains("iVBORw0KGgo"))
    }

    static func exercise(_ d: AppDelegate) async throws {
        try await wait("Waiting for native state and JS ready") { d.loaded && d.state != nil && !d.rendering }
        try await wait("Pairing available") { d.qrReady }
        precondition(d.window?.isVisible == true && d.state?.qr == nil && d.state?.uri == nil)
        d.displayQR()
        try await wait("Explicit QR response") { d.pairingSheet?.sheetParent === d.window && d.pairingSheet != nil }
        d.clearPairing()
        try await wait("QR dismissed") { d.window?.attachedSheet == nil }
        try await exerciseWaiting(d)
        try await exerciseRevocation(d)
        let menu = NSMenu()
        d.menuNeedsUpdate(menu)
        precondition(menu.items.count >= 10)
        let snapshot = d.snapshot()
        precondition(snapshot["qr"] == nil && snapshot["text"] == nil && snapshot["paths"] == nil && snapshot["uri"] == nil)
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        try await exerciseNetwork(d, board: board)
        try exercisePhonePull(d, board: board)
        let marker = "airclip://pair?dummy=private-smoke-check"
        let beforeCopy = d.journal.records.count
        d.copyPairURI(marker, board: board)
        precondition(board.string(forType: .string) == marker)
        precondition(board.types?.contains(.init("org.nspasteboard.ConcealedType")) == true)
        for allowFiles in [false, true] {
            precondition(Clipboard.read(allowFiles: allowFiles, board: board).payload["kind"] as? String == "empty")
        }
        d.copyPairURI("invalid", board: board)
        precondition(board.string(forType: .string) == marker && d.journal.records.count == beforeCopy)
        precondition(snapshot["allowFilePull"] == nil)
        try await exerciseDelivery(d, board: board)
        precondition(board.string(forType: .string) == marker)
        let afterCopy = try JSONSerialization.data(withJSONObject: d.snapshot())
        precondition(!String(decoding: afterCopy, as: UTF8.self).contains("private-smoke-check"))
        try await wait("Clipboard notice rendered") { !d.rendering }
        try await check(d, "document.querySelectorAll('nav button').length === 4 && document.querySelector('#drop') !== null && document.images[0].naturalWidth > 0")
        try await check(d, "document.querySelectorAll('.home > div')[1].offsetLeft > document.querySelectorAll('.home > div')[0].offsetLeft")
        let previous = d.notice
        try await check(d, "document.querySelector('[data-action=refresh]').click(); true")
        try await wait("Refresh message") { d.notice > previous && !d.rendering }
        for width in [680, 1040, 1250] {
            d.window?.setContentSize(NSSize(width: CGFloat(width), height: width == 680 ? 510 : 700))
            try await Task.sleep(nanoseconds: 300_000_000)
            for index in [1, 2, 3, 0] {
                try await check(d, "document.querySelector('[data-action=nav\(index)]').click(); true")
                try await Task.sleep(nanoseconds: 180_000_000)
                try await check(d, "document.querySelector('section').innerText.trim().length > 5 && document.querySelector('main').scrollWidth <= document.querySelector('main').clientWidth + 1")
            }
        }
        try await check(d, "window.webkit.messageHandlers.airclip.postMessage({op:'theme',value:'dark'}); true")
        try await wait("Theme bridge") { d.theme == "dark" && !d.rendering }
        try await check(d, "document.documentElement.classList.contains('dark')")
        try await check(d, "window.webkit.messageHandlers.airclip.postMessage({op:'auto',value:'false'}); true")
        try await wait("Swift -> Go settings round trip") { d.state?.auto == false && !d.rendering }
        try await check(d, "post('singleImageMode','','file'); post('batchMode','','immediate'); document.querySelector('[data-action=nav3]').click(); const swatch = document.querySelector('[data-action=accent][data-value=teal]'); swatch.click(); swatch.getAttribute('aria-pressed') === 'true'")
        try await wait("Clipboard delivery preferences") {
            d.state?.singleImageMode == "file" && d.state?.batchMode == "immediate" && d.defaults.string(forKey: "accent") == "teal" && !d.rendering
        }
        try await check(d, "document.querySelector('[data-action=nav3]').click(); !!document.querySelector('.reception [data-action=directory]') && !!document.querySelector('.reception [data-action=open]') && !!document.querySelector('[data-action=accent][data-value=teal][aria-pressed=true]')")
        try await check(d, "!document.querySelector('[data-toggle=pullPermission]') && document.querySelector('main').innerText.includes('普通文件')")
        try await check(d, "document.querySelector('[data-action=nav0]').click(); true")
        let oldCore = d.core
        weak var previousView = d.web
        d.window?.close()
        try await wait("Web view should be deallocated") { previousView == nil && d.window == nil }
        d.saveSettings(auto: true)
        try await wait("Background Go response") { d.state?.auto == true && d.core === oldCore }
        print("Instrumented application after window release, parent + helper RSS (KiB) and CPU sample:")
        fflush(stdout)
        let sample = Process()
        sample.executableURL = URL(fileURLWithPath: "/bin/ps")
        sample.arguments = ["-axo", "ppid=,pid=,rss=,pcpu=,comm="]
        let pipe = Pipe()
        sample.standardOutput = pipe
        try sample.run()
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        sample.waitUntilExit()
        let own = String(getpid())
        var child: pid_t?
        for row in String(decoding: data, as: UTF8.self).split(separator: "\n") {
            let fields = row.split(separator: " ", maxSplits: 4)
            if fields.count == 5 && (fields[1] == own || (fields[0] == own && fields[4].hasSuffix("airclip-core"))) {
                if fields[0] == own { child = Int32(fields[1]) }
                print(fields[1] == own ? "AppKit" : "Go", fields[2], fields[3])
            }
        }
        // Exit only this test app's own Go child while the main window is closed.
        guard let pid = child, pid > 1, Darwin.kill(pid, SIGTERM) == 0 else {
            throw NSError(domain: "Desktop", code: 3, userInfo: [NSLocalizedDescriptionKey: "Missing test helper"])
        }
        print("Stopped test helper, waiting for automatic recovery")
        try await wait("Recover from helper exit without reopening the window") {
            d.core !== oldCore && d.state?.auto == true && d.window == nil && d.networkInfo?.relayMaxThreads == 9
        }
        precondition(!oldCore.running && d.state?.singleImageMode == "file" && d.state?.batchMode == "immediate")
        precondition(d.networkInfo?.serverURL == "https://example.invalid/airclip" && d.networkInfo?.disconnected == true)
        print("Verified background recovery after helper exit and disconnected network preferences")
        precondition(d.applicationShouldHandleReopen(NSApp, hasVisibleWindows: false))
        try await wait("Reopen") { d.loaded && !d.rendering }
        try await check(d, "!!document.querySelector('#drop') && s.network.disconnected && s.network.relayMaxThreads === 9")
        let recovered = d.core
        for cycle in 1...30 {
            weak var view = d.web
            d.window?.close()
            try await wait("Release prior page") { view == nil && d.window == nil }
            d.showWindow()
            try await wait("Reopen page without restarting service") { d.loaded && !d.rendering }
            precondition(d.core === recovered && recovered.running)
            if cycle % 5 == 0 { print("Verified window cycles", cycle) }
        }
    }
}
