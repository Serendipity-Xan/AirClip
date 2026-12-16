import AppKit
import WebKit
import ServiceManagement

@MainActor
final class DesktopView: WKWebView {
    weak var owner: AppDelegate?
    private var target: String?
    var modal = false
    private var highlighted = false
    private func highlight(_ flag: Bool) {
        guard flag != highlighted else { return }
        highlighted = flag
        evaluateJavaScript("window.airclipDrag?.(\(flag))", completionHandler: nil)
    }

    override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
        target = owner?.devices.destination?.id
        if target == nil && !modal { owner?.offline() }
        return draggingUpdated(sender)
    }

    override func draggingUpdated(_ sender: NSDraggingInfo) -> NSDragOperation {
        let allowed = !modal && target != nil && owner?.devices.destination?.id == target &&
            sender.draggingSourceOperationMask.contains(.copy) &&
            sender.draggingPasteboard.availableType(from: [.fileURL]) != nil
        highlight(allowed)
        return allowed ? .copy : []
    }

    override func draggingExited(_ sender: NSDraggingInfo?) {
        target = nil
        highlight(false)
    }

    override func draggingEnded(_ sender: NSDraggingInfo) { draggingExited(sender) }

    override func prepareForDragOperation(_ sender: NSDraggingInfo) -> Bool { !draggingUpdated(sender).isEmpty }
    override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
        defer { draggingExited(sender) }
        guard let id = target, prepareForDragOperation(sender) else { return false }
        let paths = FileDropView.paths(from: sender.draggingPasteboard)
        guard !paths.isEmpty else { return false }
        owner?.send(paths, to: id)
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

    func windowWillClose(_ notification: Notification) {
        guard let closing = notification.object as? NSWindow, closing === window else { return }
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
        return ["name": state?.name ?? "AirClip", "version": state?.version ?? "", "server": false,
                "ready": state != nil, "online": lan, "lanReady": lan, "qrReady": qr != nil,
                "joined": state?.joined == true, "auto": state?.auto == true, "dir": folder,
                "theme": theme, "accent": defaults.string(forKey: "accent") ?? "indigo",
                "devices": devices.rows, "defaultTarget": devices.preferred,
                "filesKey": quickSend.filesKey, "clipboardKey": quickSend.clipboardKey, "keysError": quickSend.keysError,
                "waitID": waitID, "waitingFor": devices.peer(waitTarget)?.name ?? String(waitTarget.suffix(6)),
                "lanPort": state?.lanPort ?? 0, "activePort": state?.activePort ?? 0,
                "cacheDays": state?.cacheDays ?? 7, "cacheMB": state?.cacheMB ?? 2048,
                "singleImageMode": state?.singleImageMode ?? "bitmap", "batchMode": state?.batchMode ?? "atomic",
                "allowFilePull": state?.allowFilePull == true,
                "target": devices.selected, "tasks": journal.tasks, "records": journal.rows(group: devices.group),
                "dragEnabled": dragEnabled, "dragKey": dragKey, "permission": DropZone.hasPermission,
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
        page = ""
        view.callAsyncJavaScript("window.airclipUpdate(data)", arguments: ["data": data], in: nil, in: .page) {
            [weak self, weak view] result in
            guard let self = self, let view = view, self.web === view else { return }
            self.rendering = false
            if case .failure = result {
                self.loaded = false
                self.report("界面更新失败，请关闭并重新打开窗口。", error: true)
            } else if self.dirty { self.render() }
        }
    }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard let view = web, view === message.webView, message.frameInfo.isMainFrame,
              isEntry(view.url), message.name == "airclip",
              let request = message.body as? Command, let op = request["op"] as? String else { return }
        let id = request["id"] as? String ?? ""
        let value = request["value"] as? String ?? ""
        if state == nil && ["refresh", "import", "open", "directory", "picker", "push", "auto", "pair"].contains(op) { return }
        switch op {
        case "ready": view.modal = false; loaded = true; render()
        case "modal": view.modal = value == "true"
        case "refresh": refreshDevices(); report("正在探测局域网设备…")
        case "restart": restart()
        case "picker", "push":
            guard id == devices.destination?.id else { offline(); return }
            if op == "picker" { sendFiles() } else { sendClipboard() }
        case "pair": displayQR()
        case "import": importPair()
        case "open": openFolder()
        case "directory": chooseFolder()
        case "select": devices.select(id); render()
        case "default", "rename", "alias", "pin", "unpin", "hide", "restore", "remove", "pairURI": deviceAction(op, id, value)
        case "cancelWait" where id == waitID: cancelWait()
        case "pause", "resume", "cancel": controlTransfers(op, id, value)
        case "copy", "openFile", "reveal", "retry", "dismiss": recordAction(op, id)
        case "accent" where ["indigo", "violet", "teal", "green", "rose", "amber"].contains(value):
            defaults.set(value, forKey: op); render()
        case "keys":
            guard let drag = request["address"] as? String, DropZone.modifiers(drag) != nil,
                  let enabled = request["flag"] as? Bool, let clipboard = request["alias"] as? String,
                  quickSend.save(files: value, clipboard: clipboard) else { return }
            defaults.set(drag, forKey: "dragKey"); defaults.set(enabled, forKey: "dragEnabled")
            configureZone(); render()
        case "finderSettings": quickSend.openServiceSettings()
        case "allowFilePull" where state != nil:
            core.send(["op": "clipboardSettings", op: value == "true"])
        case "batchMode", "singleImageMode":
            if state != nil { core.send(["op": "clipboardSettings", op: value]) }
        case "limits":
            guard state != nil, let limits = try? JSONDecoder().decode([String: Int].self, from: Data(value.utf8)),
                  let port = limits["lanPort"], let days = limits["cacheDays"], let size = limits["cacheMB"] else { return }
            core.send(["op": op, "lanPort": port, "cacheDays": days, "cacheMB": size])
        case "clean" where state != nil: core.send(["op": op])
        case "configuration":
            guard let folder = try? Core.supportFolder(), NSWorkspace.shared.open(folder) else {
                report("无法打开配置目录。", error: true); return
            }
        case "clear": clearHistory()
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
