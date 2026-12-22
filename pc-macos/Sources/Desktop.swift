import AppKit
import WebKit
import ServiceManagement

@MainActor
final class DesktopView: WKWebView {
    weak var owner: AppDelegate?
    private var target: String?
    private var targetGroup: String?
    var modal = false
    private var highlighted = false
    private func highlight(_ flag: Bool) {
        guard flag != highlighted else { return }
        highlighted = flag
        evaluateJavaScript("window.airclipDrag?.(\(flag))", completionHandler: nil)
    }

    override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
        target = owner?.devices.destination?.id
        targetGroup = owner?.devices.group
        if target == nil && !modal { owner?.offline() }
        return draggingUpdated(sender)
    }

    override func draggingUpdated(_ sender: NSDraggingInfo) -> NSDragOperation {
        guard !modal, let owner, owner.state != nil, let target,
              owner.devices.group == targetGroup, owner.devices.destination?.id == target else {
            draggingExited(sender)
            return []
        }
        let allowed = sender.draggingSourceOperationMask.contains(.copy) &&
            FileDropView.hasFileType(sender.draggingPasteboard)
        highlight(allowed)
        return allowed ? .copy : []
    }

    override func draggingExited(_ sender: NSDraggingInfo?) {
        target = nil
        targetGroup = nil
        highlight(false)
    }

    override func draggingEnded(_ sender: NSDraggingInfo) { draggingExited(sender) }

    override func prepareForDragOperation(_ sender: NSDraggingInfo) -> Bool { !draggingUpdated(sender).isEmpty }
    override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
        let startedAtMs = Int64(Date().timeIntervalSince1970 * 1000)
        defer { draggingExited(sender) }
        guard let id = target, let group = targetGroup, prepareForDragOperation(sender) else { return false }
        let paths = FileDropView.paths(from: sender.draggingPasteboard)
        guard !paths.isEmpty, let owner, id == target, group == targetGroup, prepareForDragOperation(sender) else { return false }
        target = nil
        owner.send(.init(target: .init(group: group, id: id), paths: paths, startedAtMs: startedAtMs))
        return true
    }
}

extension AppDelegate: NSWindowDelegate, WKNavigationDelegate, WKScriptMessageHandler {
    private var entry: URL? { Bundle.main.url(forResource: "mac", withExtension: "html", subdirectory: "Web") }

    private func isEntry(_ url: URL?) -> Bool {
        guard let url = url, url.isFileURL, let expected = entry else { return false }
        return url.standardizedFileURL.path == expected.standardizedFileURL.path
    }

    @objc func showWindow() {
        if window == nil {
            guard let url = entry else { report("缺少界面资源，请重新安装 AirClip。", error: true); return }
            let frame = NSRect(x: 0, y: 0, width: 1040, height: 700)
            let panel = NSWindow(contentRect: frame, styleMask: [.titled, .closable, .miniaturizable, .resizable],
                                 backing: .buffered, defer: false)
            panel.title = "AirClip"
            panel.isReleasedWhenClosed = false
            panel.contentMinSize = NSSize(width: 680, height: 510)
            panel.delegate = self
            panel.center()
            panel.setFrameAutosaveName("AirClipDesktop")
            let config = WKWebViewConfiguration()
            config.websiteDataStore = .nonPersistent()
            config.userContentController.add(self, name: "airclip")
            let view = DesktopView(frame: frame, configuration: config)
            view.owner = self
            view.navigationDelegate = self
            view.allowsBackForwardNavigationGestures = false
            view.registerForDraggedTypes([.fileURL])
            window = panel
            web = view
            panel.contentView = view
            view.loadFileURL(url, allowingReadAccessTo: url.deletingLastPathComponent())
        }
        NSApp.activate(ignoringOtherApps: true)
        if window?.isMiniaturized == true { window?.deminiaturize(nil) }
        window?.makeKeyAndOrderFront(nil)
        render()
    }

    func windowDidMiniaturize(_ notification: Notification) { clearSecrets() }

    func windowWillClose(_ notification: Notification) {
        guard let closing = notification.object as? NSWindow, closing === window else { return }
        clearSecrets()
        dismissRevocation()
        resetNetworkRequests()
        web?.configuration.userContentController.removeScriptMessageHandler(forName: "airclip")
        web?.navigationDelegate = nil
        web?.stopLoading()
        web?.owner = nil
        web = nil
        closing.contentView = nil
        closing.delegate = nil
        window = nil
        loaded = false
        rendering = false
        dirty = false
        page = ""
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard webView === web else { return }
        resetNetworkRequests()
        loaded = false
        rendering = false
        webView.reload()
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let allowed = webView === web && action.targetFrame?.isMainFrame == true &&
            isEntry(action.request.url)
        decisionHandler(allowed ? .allow : .cancel)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        guard webView === web, isEntry(webView.url), !loaded else { return }
        // WebKit may deliver the first message before committing the file URL.
        webView.evaluateJavaScript("typeof window.airclipUpdate === 'function' && (post('ready'), true)", completionHandler: nil)
    }

    func snapshot() -> Command {
        let login = SMAppService.mainApp.status
        let folder = state?.dir.map { path -> String in
            let home = FileManager.default.homeDirectoryForCurrentUser.path
            if path == home { return "~" }
            if path.hasPrefix(home + "/") { return "~" + String(path.dropFirst(home.count)) }
            return URL(fileURLWithPath: path).lastPathComponent
        } ?? ""
        let lan = state?.lanReady == true
        let version = state?.version ?? (Bundle.main.object(forInfoDictionaryKey: "AirClipPreviewVersion") as? String)
            ?? (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String) ?? ""
        return ["name": state?.name ?? "AirClip", "version": version,
                "platform": "macOS", "server": networkInfo?.connected == true, "network": networkSnapshot(),
                "ready": state != nil, "online": lan, "lanReady": lan, "qrReady": qrReady,
                "joined": state?.joined == true, "auto": state?.auto == true, "dir": folder,
                "theme": theme, "accent": airClipAccentKey(),
                "devices": devices.rows, "defaultTarget": devices.preferred,
                "defaultPull": devices.defaultPull, "phonePullBusy": phonePull != nil,
                "pullRequest": phonePull?.id ?? "",
                "relayInvites": relayInvites.map(\.row),
                "relayOutgoing": (relayOutgoing ?? []).map(\.row), "outgoingLoaded": relayOutgoing != nil,
                "filesKey": quickSend.filesKey, "clipboardKey": quickSend.clipboardKey, "keysError": quickSend.keysError,
                "waitID": waitID, "waitingFor": devices.peer(waitTarget)?.name ?? String(waitTarget.suffix(6)),
                "lanPort": state?.lanPort ?? 0, "activePort": state?.activePort ?? 0,
                "cacheDays": state?.cacheDays ?? 7, "cacheMB": state?.cacheMB ?? 2048,
                "singleImageMode": state?.singleImageMode ?? "bitmap", "batchMode": state?.batchMode ?? "atomic",
                "target": devices.selected, "tasks": journal.tasks, "records": journal.rows(group: devices.group),
                "historyRevision": String(journal.revision),
                "dragEnabled": dragEnabled, "dragKey": dragKey, "permission": DropZone.hasPermission,
                "dragListening": zone.listening, "dragDetected": zone.detectedShortcut, "dragAccepted": zone.acceptedFiles,
                "autostart": login == .enabled, "approval": login == .requiresApproval,
                "message": message, "error": isError, "notice": notice, "page": page]
    }

    // Push on change only. Coalesce progress bursts while WebKit is processing a snapshot.
    func render() {
        guard loaded, let view = web else { return }
        guard !rendering else { dirty = true; return }
        rendering = true
        dirty = false
        let data = snapshot()
        // A save can change the session. Publish the new snapshot before its
        // acknowledgement, even when multiple renders were coalesced.
        let receipts = networkReceipts
        networkReceipts.removeAll()
        page = ""
        view.callAsyncJavaScript("window.airclipUpdate(data); for (const result of receipts) window.airclipNetworkResult(result)",
                                 arguments: ["data": data, "receipts": receipts], in: nil, in: .page) {
            [weak self, weak view] result in
            guard let self = self, let view = view, self.web === view else { return }
            self.rendering = false
            if case .failure = result {
                self.loaded = false
                self.report("界面更新失败，请关闭并重新打开窗口。", error: true)
            } else if self.dirty { self.render() }
        }
    }

    func relaySession(_ request: Command) -> UInt64? {
        guard state != nil, let network = networkInfo, network.connected == true, network.disconnected != true,
              let session = network.session, network.groupEpoch == core.groupEpoch,
              request["session"] as? String == String(session),
              request["groupEpoch"] as? String == String(core.groupEpoch) else { return nil }
        return session
    }

    func setOutgoing(_ items: [RelayItem]?) {
        relayOutgoing = items
        if let pending = revoking, items?.contains(pending.item) != true { dismissRevocation() }
    }

    private func dismissRevocation() {
        guard let sheet = revoking?.sheet else { return }
        revoking = nil
        sheet.sheetParent?.endSheet(sheet, returnCode: .cancel)
    }

    func confirmRevocation(id: String, request: Command, submit: @escaping (Command) -> Void) {
        guard let window = window, window.attachedSheet == nil, revoking == nil,
              let session = relaySession(request),
              let item = relayOutgoing?.first(where: { $0.id == id && !$0.expired && $0.inFlight != true }) else { return }
        let epoch = core.groupEpoch
        let destination = devices.peer(item.target)?.name ?? item.device ?? "设备"
        let size = item.size.flatMap { $0 >= 0 ? ByteCountFormatter.string(fromByteCount: $0, countStyle: .file) : nil }
        let panel = NSAlert()
        panel.alertStyle = .warning
        panel.messageText = "撤回这一项服务器暂存？"
        panel.informativeText = "发往 \(destination) · \(item.target.suffix(6))\n\(item.name ?? "暂存内容") · \(size ?? "大小未知")\n\n将请求删除服务器上的这一项。不会删除本机原件，也无法收回对方已接收的内容。"
        panel.addButton(withTitle: "取消")
        panel.addButton(withTitle: "确认撤回")
        let sheet = panel.window
        revoking = (item, sheet)
        panel.beginSheetModal(for: window) { [weak self, weak sheet] response in
            guard let self = self, let sheet = sheet, self.revoking?.sheet === sheet else { return }
            self.revoking = nil
            guard response == .alertSecondButtonReturn else { return }
            guard self.core.groupEpoch == epoch, self.networkInfo?.session == session,
                  self.networkInfo?.connected == true, self.networkInfo?.disconnected != true,
                  self.relayOutgoing?.contains(item) == true, !item.expired else {
                self.report("暂存已变化或过期，未撤回。请刷新后重试。", error: true, notify: false)
                return
            }
            submit(["op": "revokeRelay", "id": item.id, "session": session])
        }
    }

    // Go rotates handles when the visible membership changes. Do not resolve
    // an old click via a sender name, selection or a replacement batch.
    func relayDecision(_ op: String, id: String, request: Command) -> Command? {
        guard op == "receiveRelay" || op == "ignoreRelay", relaySession(request) != nil,
              let item = relayInvites.first(where: { $0.id == id }) else { return nil }
        let batch = item.batch ?? ""
        let members = relayInvites.filter {
            batch.isEmpty ? $0.id == id : $0.batch == batch && $0.target == item.target
        }
        guard members.min(by: { ($0.index ?? 0) < ($1.index ?? 0) })?.id == id else { return nil }
        let ids = Set(members.map(\.id))
        relayInvites.removeAll { ids.contains($0.id) }
        return ["op": op, "id": id]
    }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard let view = web, view === message.webView, message.frameInfo.isMainFrame,
              isEntry(view.url), message.name == "airclip",
              let request = message.body as? Command, let op = request["op"] as? String else { return }
        let id = request["id"] as? String ?? ""
        let value = request["value"] as? String ?? ""
        // An older page may still have actions queued while the helper changes
        // groups. Don't retag these actions with the newly active epoch.
        if let epoch = request["groupEpoch"] as? String, epoch != String(core.groupEpoch) { return }
        if state == nil && ["refresh", "import", "open", "directory", "picker", "push", "auto", "pair"].contains(op) { return }
        switch op {
        case "ready": view.modal = false; loaded = true; render()
        case "modal": view.modal = value == "true"
        case "refresh": refreshDevices(); report("正在探测局域网设备…")
        case "restart": restart()
        case "about": showAbout()
        case "quit": quit()
        case "copyID": copyDeviceID(id)
        case "server", "disconnect", "reconnect", "lanOnly", "threads", "route", "resolve", "address", "limits", "rename", "alias",
             "showToken", "generateToken", "vpsGet", "vpsSet":
            networkAction(op, id, value, request)
        case "defaultPull":
            guard loaded, state != nil, phonePull == nil, let info = networkInfo,
                  let session = info.session, info.groupEpoch == core.groupEpoch,
                  request["session"] as? String == String(session),
                  request["groupEpoch"] as? String == String(core.groupEpoch),
                  let command = devices.defaultPullCommand(id, request: request, session: session) else {
                report("设备或连接已变化，请重新选择拉取来源。", error: true, notify: false)
                return
            }
            core.send(command)
        case "cancelPhone":
            guard let pending = phonePull, pending.id == id,
                  request["session"] as? String == String(pending.session),
                  request["groupEpoch"] as? String == String(pending.epoch) else { return }
            invalidatePhonePull(silently: true)
            report("已取消拉取，未写入剪贴板。")
        case "pullPhone":
            guard loaded, phonePull == nil else { return }
            guard let command = phoneCommand(id, request: request, board: .general) else {
                report("设备或连接已变化，请重新选择。", error: true, notify: false)
                return
            }
            core.send(command)
            report(devices.peer(id)?.platform.lowercased() == "android"
                ? "正在请求手机剪贴板，请在手机上确认。" : "正在通过局域网拉取剪贴板…")
        case "picker", "push":
            guard id == devices.destination?.id else { offline(); return }
            if op == "picker" { sendFiles() } else { sendClipboard() }
        case "pair": displayQR()
        case "import": importPair()
        case "open": openFolder()
        case "directory": chooseFolder()
        case "select": devices.select(id); render()
        case "default", "pin", "unpin", "hide", "restore", "remove", "pairURI": deviceAction(op, id)
        case "refreshRelay":
            guard let session = relaySession(request) else { return }
            core.send(["op": "refreshRelay", "session": session])
        case "revokeRelay":
            confirmRevocation(id: id, request: request) { [weak core] command in core?.send(command) }
        case "receiveRelay", "ignoreRelay":
            guard let command = relayDecision(op, id: id, request: request) else { return }
            core.send(command)
            render()
        case "cancelWait" where id == waitID: cancelWait()
        case "pause", "resume", "cancel": controlTransfers(op, id, value)
        case "copy", "openFile", "reveal", "retry": recordAction(op, id)
        case "accent": setAirClipAccent(value); render()
        case "sendKey":
            guard let binding = QuickSend.Binding(rawValue: id), let key = request["value"] as? String else { return }
            let error = quickSend.save(binding, key)
            view.callAsyncJavaScript("window.airclipKeyResult(id, error)", arguments: ["id": id, "error": error],
                                     in: nil, in: .page, completionHandler: nil)
            render()
        case "batchMode", "singleImageMode":
            if state != nil { core.send(["op": "clipboardSettings", op: value]) }
        case "clean" where state != nil: core.send(["op": op])
        case "configuration":
            guard let folder = try? Core.supportFolder(), NSWorkspace.shared.open(folder) else {
                report("无法打开配置目录。", error: true); return
            }
        case "clear":
            guard let scope = Journal.Scope(rawValue: value), let anchor = request["id"] as? String,
                  let revision = request["historyRevision"] as? String else { return }
            clearHistory(scope, id: anchor, revision: revision)
        case "theme" where ["system", "light", "dark"].contains(value):
            defaults.set(value, forKey: op); applyTheme(); render()
        case "auto": saveSettings(auto: value == "true")
        case "autostart": login(value == "true")
        case "loginSettings": SMAppService.openSystemSettingsLoginItems()
        case "dropzone": zone.show()
        case "dragEnabled": defaults.set(value == "true", forKey: op); configureZone(); render()
        case "dragKey" where DropZone.modifiers(value) != nil:
            defaults.set(value, forKey: op); configureZone(); render()
        case "permission":
            if !DropZone.requestPermission(), let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_ListenEvent") {
                NSWorkspace.shared.open(url)
            }
            configureZone(); render()
        default: break
        }
    }
}
