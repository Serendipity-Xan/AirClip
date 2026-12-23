import AppKit
import ServiceManagement

extension AppDelegate {
    func handle(_ event: CoreEvent, board: NSPasteboard? = nil) {
        switch event.event {
        case "error" where event.op == "defaultPull":
            guard event.groupEpoch == core.groupEpoch, event.session == networkInfo?.session else { return }
            report(event.message ?? "无法保存默认拉取来源。", error: true, notify: false)
            return
        case "error" where event.session != nil, "network", "secret", "vps":
            handleNetwork(event)
            return
        case "state":
            guard event.dir != nil, event.auto != nil else { return }
            let started = state == nil
            state = event
            if !qrReady { clearPairing() }
            if started {
                report("局域网接收服务已启动")
                DispatchQueue.main.asyncAfter(deadline: .now() + 60) { [weak self, weak core] in
                    if let self = self, self.core === core, self.state != nil { self.restarts = 0 }
                }
            }
        case "devices":
            let list = event.devices ?? []
            let first = !receivedDevices
            receivedDevices = true
            let source = event.defaultPull ?? ""
            let changed = first || devices.known != list || devices.preferred != event.target || devices.defaultPull != source
            devices.update(list, preferred: event.target, defaultPull: source)
            if let pull = phonePull, !pull.matches(devices) { invalidatePhonePull() }
            if message == "正在探测局域网设备…" { report("探测完成 · \(devices.online.count) 台在线") }
            if let paths = launchFiles {
                launchFiles = nil
                send(paths, to: devices.selected)
            }
            if !changed { return }
        case "relayInvites", "relayOutgoing":
            guard let network = networkInfo, network.connected == true, network.disconnected != true,
                  let session = network.session, event.session == session,
                  event.groupEpoch == core.groupEpoch, network.groupEpoch == core.groupEpoch else { return }
            if event.event == "relayOutgoing" {
                setOutgoing(event.outgoing?.filter { !$0.id.isEmpty && !$0.target.isEmpty && !$0.expired })
                break
            }
            let items = (event.items ?? []).filter { !$0.id.isEmpty && !$0.target.isEmpty }
            guard items != relayInvites else { return }
            let notify = hasNewOnlineInvite(in: items)
            relayInvites = items
            if notify {
                notifications.invitation(background: inBackground)
            }
        case "dropCheck":
            guard dropCheck.update(event) else { return }
            if dropCheck.id.isEmpty {
                waitPanel.hide()
            } else {
                waitPanel.showCheck(dropCheck) { [weak self] id in self?.cancelDropCheck(id) }
            }
        case "waiting":
            waitID = event.id ?? ""
            waitTarget = event.target ?? ""
            waitPanel.show(event, name: devices.peer(waitTarget)?.name ?? "设备")
        case "checkpointLAN":
            guard let id = event.id else { return }
            journal.checkpointLAN(id) { [weak core] saved in
                core?.send(["op": "checkpointLAN", "id": id, "saved": saved])
            }
            return
        case "retried", "retryRejected":
            if let id = event.id { finishRetry(id, accepted: event.event == "retried") }
        case "pairQR", "pairURI": handlePairing(event, board: board); return
        case "paired":
            dropCheck = DropCheck()
            waitPanel.hide()
            waitID = ""
            waitTarget = ""
            resetNetworkInfo(pairing: true)
            launchFiles = nil
            zone.stop()
            let changed = event.groupChanged != false
            devices.reset(groupChanged: changed)
            if changed { journal.forgetText() }
            configureZone()
            // The following network event supplies the new epoch and receipt.
            return
        case "status", "error":
            if let text = event.message, text.contains("忙碌") { waitPanel.showBusy() }
            // The helper's delivery status only confirms the IPC write. For a
            // publish request, the local pasteboard result owns the message.
            if let ids = event.ids, !ids.isEmpty {
                // Partial deliveries also carry an error frame after publish. Never
                // replace the local result or notify twice for a consumed batch.
                guard journal.canPublish(ids: ids) else { return }
                let failed = event.event == "error" && event.partial != true
                let result: Clipboard.AutoCopy
                if event.auto == false {
                    result = failed ? .saveFailed : .saved
                } else {
                    result = failed ? .failed : .preserved
                }
                let finished = journal.published(ids: ids, result: result, partial: event.partial == true)
                if let record = finished.first { announce(record) }
                if result != .saved { return }
                report(event.message ?? "已收到内容。", notify: false)
                return
            }
            report(event.message ?? "", error: event.event == "error")
            return
        case "transfer":
            if let record = journal.update(event, group: devices.group, boardRevision: {
                (board ?? .general).changeCount
            }) {
                announce(record)
            }
        case "phoneProgress":
            guard let pending = phonePull, pending.id == event.id, pending.target == event.target,
                  pending.session == event.session, pending.epoch == event.groupEpoch, pending.matches(devices),
                  let progress = event.message, !progress.isEmpty else { return }
            report(progress, notify: false)
            return
        case "phoneClipboard":
            handlePhoneClipboard(event, board: board)
            return
        case "read":
            guard let id = event.id else { return }
            let value = Clipboard.read(allowFiles: event.allowFiles == true, board: board ?? .general)
            core.enqueue {
                var reply = value.pullPayload
                reply["op"] = "clipboard"
                reply["id"] = id
                return reply
            }
            return
        case "publish":
            let ids = event.ids ?? []
            guard let result = Clipboard.publishReceived(event, journal: journal, board: board ?? .general) else { return }
            let finished = journal.published(ids: ids, result: result, partial: event.partial == true)
            // One notification for an atomic delivery. Live items are handled
            // when their terminal transfer events provide the actual paths/text.
            if let record = finished.first { announce(record) }
            if result == .copied {
                report(event.partial == true ? "批次不完整，已将收到的内容写入剪贴板。" : (event.message ?? "已收到内容并写入剪贴板。"))
            } else if finished.isEmpty && !ids.contains(where: { journal.active[$0]?.direction == "receive" }) {
                var notice = result == .preserved ? "已收到，已保留本机剪贴板。" : "已收到，但剪贴板写入失败。"
                if event.kind == "text" && (event.text?.utf8.count ?? 0) > 65536 {
                    notice += "本次文本未保存，如仍需要，请对方重发。"
                }
                report(notice, error: result == .failed)
            }
            return
        default: return
        }
        render()
    }

    // Expiry rotates action IDs across batches. Even a single item's local
    // batch stays fixed for its lifetime. Use this identity only for notices.
    func hasNewOnlineInvite(in items: [RelayItem]) -> Bool {
        struct Key: Hashable {
            let batch, target: String
            let index: Int
        }
        func key(_ item: RelayItem) -> Key? {
            guard item.route != "offline" else { return nil }
            let batch = item.batch ?? ""
            return Key(batch: batch.isEmpty ? item.id : batch, target: item.target, index: item.index ?? 0)
        }
        let previous = Set(relayInvites.compactMap(key))
        return items.lazy.compactMap(key).contains { !previous.contains($0) }
    }

    private func announce(_ record: Record) {
        if record.saveFailed == true {
            report(record.note, error: true)
            return
        }
        let failed = record.clipboardFailed == true
        notifications.transfer(phase: record.state, direction: record.sending ? "send" : "receive",
            message: record.note, recordID: record.id, background: inBackground,
            clipboardFailed: failed, clipboardPreserved: record.clipboardPreserved == true)
        if failed || record.clipboardPreserved == true {
            let canCopy = journal.text(record.id) != nil || record.hasFile
            report(record.clipboardNotice(canCopy: canCopy), error: failed, notify: false)
        }
    }

    @objc func displayQR() {
        showWindow()
        guard window?.attachedSheet == nil else { return }
        requestPairing("pairQR")
    }

    func presentQR(_ data: String?) {
        guard let window = window, window.attachedSheet == nil else { return }
        guard let encoded = data, let bytes = Data(base64Encoded: encoded), let qr = NSImage(data: bytes) else {
            report("无法生成配对二维码，请刷新后重试。", error: true)
            return
        }
        let panel = NSAlert()
        panel.messageText = "仅限新手机 · 扫码配对"
        panel.informativeText = "请在新手机的 AirClip 中选择扫码配对。Mac 优先通过局域网直连，策略允许时可尝试 P2P 直连。主动选择公网暂存将上传本批内容，在线优先中转，离线暂存。\n\n已配对的手机请勿重扫，否则会替换服务器、密钥和默认设备。请改在 Mac 导入已有设备的配对链接。\n\n二维码含密钥，请勿分享。通道策略允许且未隐藏的同组设备可按需获取剪贴板文本、截图和已复制的普通文件（含多选）。"
        let image = NSImageView(frame: NSRect(x: 0, y: 0, width: 300, height: 300))
        image.image = qr
        image.imageScaling = .scaleProportionallyUpOrDown
        panel.accessoryView = image
        panel.addButton(withTitle: "关闭")
        pairingSheet = panel.window
        panel.beginSheetModal(for: window) { [weak image] _ in image?.image = nil }
    }

    func importPair() {
        guard let window = window, window.attachedSheet == nil else { return }
        let panel = NSAlert()
        panel.messageText = "加入已有设备组"
        panel.informativeText = "请从自己的 AirClip 复制配对链接，经私密渠道粘贴到下方。导入后重置目标，切换设备组还会清除原服务器地址，需在设置中重新填写。手机无需重扫。同组设备可按通道策略获取剪贴板文本、截图和已复制的普通文件（含多选）。导入后请用普通文字替换剪贴板。"
        let field = NSSecureTextField(frame: NSRect(x: 0, y: 0, width: 360, height: 26))
        field.placeholderString = "粘贴 AirClip 配对链接"
        panel.accessoryView = field
        panel.window.initialFirstResponder = field
        panel.addButton(withTitle: "导入")
        panel.addButton(withTitle: "取消")
        panel.beginSheetModal(for: window) { [weak self] result in
            defer { field.stringValue = "" }
            guard result == .alertFirstButtonReturn, let self = self else { return }
            let uri = field.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
            guard uri.hasPrefix("airclip://pair?"), uri.utf8.count < 16384 else {
                self.report("请复制完整的 AirClip 配对链接。", error: true); return
            }
            self.invalidatePhonePull()
            self.core.send(["op": "pair", "uri": uri])
        }
    }

    @objc func refreshDevices() { core.send(["op": "refresh"]) }

    @objc func sendClipboard() {
        guard let target = devices.destination?.id else { offline(); return }
        let value = Clipboard.read(allowFiles: true, allowFolders: true)
        if case .files(let paths) = value { send(paths, to: target); return }
        report("正在准备剪贴板内容…")
        core.enqueue { [weak self] in
            var command = value.payload
            if command["kind"] as? String == "empty" {
                DispatchQueue.main.async { self?.report("剪贴板不可用或内容受保护。支持文本、文件或不超过 60 MiB 的 PNG 截图。", error: true) }
                return nil
            }
            command["op"] = "send"
            command["target"] = target
            return command
        }
    }

    @objc func sendFiles() {
        guard let target = devices.destination?.id else { offline(); return }
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = true
        panel.allowsMultipleSelection = true
        panel.prompt = "发送"
        panel.message = "发送至 " + (devices.destination?.name ?? "") + " · 文件夹会打包为 ZIP"
        let group = devices.group
        showWindow()
        guard let window = window else { return }
        panel.beginSheetModal(for: window) { [weak self] response in
            guard response == .OK, let self = self else { return }
            guard self.devices.group == group else { self.offline(); return }
            self.send(panel.urls.map(\.path), to: target)
        }
    }

    func offline() { report("请先在设备管理中选择目标设备。", error: true) }

    func send(_ drop: FileDropView.Drop) {
        guard dropScope == drop.target.scope, let peer = devices.peer(drop.target.id),
              peer.id.utf8.elementsEqual(drop.target.id.utf8) else {
            offline(); return
        }
        core.send(drop.command)
    }

    func send(_ paths: [String], to id: String, retryID: String = "", retryFolder: Bool = false, lanResume: String? = nil) {
        guard state != nil, devices.peer(id) != nil else { offline(); return }
        // File inspection and folder streaming run in the helper, off AppKit's main thread.
        guard !paths.isEmpty else { report("请选择文件或文件夹。", error: true); return }
        if !retryID.isEmpty && !retrying.insert(retryID).inserted { return }
        var command: Command = ["op": "send", "id": retryID, "retryFolder": retryFolder, "target": id, "kind": "files", "paths": paths]
        if let lanResume { command["lanResume"] = lanResume }
        core.send(command)
    }

    func saveSettings(dir: String? = nil, auto: Bool? = nil) {
        guard state != nil, dir != nil || auto != nil else { return }
        var command: Command = ["op": "settings"]
        if let dir = dir { command["dir"] = dir }
        if let auto = auto { command["auto"] = auto }
        core.send(command)
    }

    func chooseFolder() {
        guard let window = window, let dir = state?.dir else { return }
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.canCreateDirectories = true
        panel.directoryURL = URL(fileURLWithPath: dir, isDirectory: true)
        panel.prompt = "设为接收文件夹"
        panel.beginSheetModal(for: window) { [weak self] response in
            guard response == .OK, let path = panel.url?.path else { return }
            self?.saveSettings(dir: path)
        }
    }

    @objc func openFolder() {
        guard let dir = state?.dir else { return }
        let folder = URL(fileURLWithPath: dir, isDirectory: true)
        do {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            if NSWorkspace.shared.open(folder) { return }
        } catch { /* Avoid disclosing private paths in messages. */ }
        report("无法打开接收文件夹，请重新选择。", error: true)
    }

    func controlTransfers(_ op: String, _ id: String, _ value: String) {
        guard state != nil, let command = journal.control(op, id: id, value: value) else { return }
        core.send(command)
    }

    func finishRetry(_ id: String, accepted: Bool) {
        guard retrying.remove(id) != nil else { return }
        if accepted { journal.removeFailure(id, retried: true) }
    }

    func recordAction(_ op: String, _ id: String, board: NSPasteboard = .general) {
        guard let row = journal.records.first(where: { $0.id == id }) else { return }
        if op == "retry" && (state == nil || retrying.contains(id) || !row.canRetry(group: devices.group)) { return }
        if op == "copy", let text = journal.text(id) {
            let ok = Clipboard.publish(kind: "text", paths: [], text: text, board: board)
            report(ok ? "已复制文本" : "无法写入剪贴板", error: !ok)
            return
        }
        guard row.hasFile, FileManager.default.isReadableFile(atPath: row.path) else {
            report("文件已移动、删除或不可读取。", error: true); return
        }
        let url = URL(fileURLWithPath: row.path)
        switch op {
        case "retry":
            guard let window = window, window.attachedSheet == nil, let peer = devices.peer(row.target) else { offline(); return }
            let attributes = try? FileManager.default.attributesOfItem(atPath: row.path)
            guard let type = attributes?[.type] as? FileAttributeType, type == .typeDirectory || type == .typeRegular else {
                report("只允许重新发送普通文件或文件夹。", error: true); return
            }
            let panel = NSAlert()
            panel.messageText = "重新发送至 \(peer.name) · \(peer.id.suffix(6))？"
            panel.informativeText = type == .typeDirectory
                ? "将重新打包文件夹「\(url.lastPathComponent)」中的全部当前内容，包括上次发送后新增或修改的文件。请确认这些内容均可发送，且对方未收到完整文件。"
                : "将从头发送磁盘上当前版本的「\(url.lastPathComponent)」。请先确认文件未被替换，对方也未收到完整文件。"
            if row.lanResume != nil {
                guard type == .typeRegular else { report("请重新选择原文件。", error: true); return }
                panel.messageText = "核对并续传至 \(peer.name) · \(peer.id.suffix(6))？"
                panel.informativeText = "仅在局域网核对原文件、设备和回执。若已交付则不再发送；否则只补对方确认缺少的分片。若会话过期，请确认对方未收到后重新选择文件发送。"
            }
            panel.addButton(withTitle: "取消")
            panel.addButton(withTitle: row.lanResume == nil ? "重新发送" : "核对并续传")
            let epoch = core.groupEpoch
            panel.beginSheetModal(for: window) { [weak self] result in
                guard result == .alertSecondButtonReturn, let self = self, self.state != nil,
                      self.core.groupEpoch == epoch,
                      self.journal.records.contains(where: { $0.id == id && $0.canRetry(group: self.devices.group) }) else { return }
                let current = try? FileManager.default.attributesOfItem(atPath: row.path)
                guard current?[.type] as? FileAttributeType == type else {
                    self.report("源文件类型已变化，请重新选择。", error: true); return
                }
                self.send([row.path], to: row.target, retryID: id, retryFolder: type == .typeDirectory, lanResume: row.lanResume)
            }
        case "openFile":
            if !NSWorkspace.shared.open(url) { report("无法打开文件。", error: true) }
        case "reveal": NSWorkspace.shared.activateFileViewerSelecting([url])
        case "copy":
            let ok = Clipboard.publish(kind: row.kind == "image" ? "image" : "files", paths: [row.path], board: board)
            report(ok ? "已复制到剪贴板" : "无法写入剪贴板", error: !ok)
        default: break
        }
    }

    func clearHistory(_ scope: Journal.Scope, id: String, revision: String) {
        guard let window, window.attachedSheet == nil else { return }
        let stale = "传输记录或重试状态已变化，未清除。请查看最新记录后重新确认。"
        guard revision == String(journal.revision), let review = journal.review(scope, id: id),
              review.ids.isDisjoint(with: retrying) else {
            report(stale, error: true, notify: false)
            return
        }
        let panel = NSAlert()
        panel.messageText = "清除\(review.title)？"
        panel.informativeText = "仅清除本机已结束的 \(review.ids.count) 条记录，包括关联的临时文本和重试入口。不会删除发送原件或接收文件，不影响进行中、暂停、排队的任务及服务器暂存内容。"
        panel.addButton(withTitle: "取消")
        panel.addButton(withTitle: "清除 \(review.ids.count) 条记录")
        panel.beginSheetModal(for: window) { [weak self] result in
            guard result == .alertSecondButtonReturn, let self else { return }
            do {
                guard try self.journal.clear(review, retrying: self.retrying) else {
                    self.report(stale, error: true, notify: false)
                    return
                }
                self.report("已清除 \(review.ids.count) 条记录，文件已保留。")
            } catch {
                self.report("无法保存清理结果，请检查本机存储。", error: true, notify: false)
            }
        }
    }

    func login(_ enabled: Bool) {
        do {
            if enabled { try SMAppService.mainApp.register() }
            else { try SMAppService.mainApp.unregister() }
            render()
        } catch { report("无法更新登录项。请将应用移到「应用程序」，再检查系统设置中的登录项。", error: true) }
    }
}
