import AppKit

extension AppDelegate {
    func report(_ message: String, error: Bool = false) {
        status.stringValue = message
        status.toolTip = message
        status.textColor = error ? .systemRed : .secondaryLabelColor
    }

    func handle(_ event: CoreEvent) {
        switch event.event {
        case "state":
            guard let dir = event.dir, let auto = event.auto else { return }
            directory.stringValue = dir
            directory.toolTip = dir
            autoWrite.state = auto ? .on : .off
            pairingTitle.stringValue = event.joined == true ? "设备配对 · 已导入设备组" : "设备配对"
            machine.stringValue = event.name ?? "AirClip"
            window.title = "AirClip " + (event.version ?? "")
            qr = event.qr.flatMap { Data(base64Encoded: $0) }.flatMap { NSImage(data: $0) }
            setReady(true)
            showCode.toolTip = qr == nil ? "未获取到局域网地址，请检查网络后刷新。" : "仅限新手机扫码"
        case "devices": updateDevices(event.devices ?? [])
        case "status", "error":
            lastError = event.event == "error" ? event.message : nil
            report(event.message ?? "", error: event.event == "error")
        case "read":
            guard let id = event.id else { return }
            let value = Clipboard.read(allowFiles: false)
            core.enqueue {
                var reply = value.payload
                reply["op"] = "clipboard"
                reply["id"] = id
                return reply
            }
        case "publish":
            if !Clipboard.publish(event) { report("无法写入剪贴板，请检查接收文件夹。", error: true) }
        default: break
        }
    }

    private var destination: String? { picker.selectedItem?.representedObject as? String }

    func updateDevices(_ devices: [Device]) {
        guard displayedDevices != devices else { return }
        displayedDevices = devices
        let old = selectedDeviceID
        picker.removeAllItems()
        for device in devices {
            let title = "\(device.name) · \(device.platform)"
            let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            item.representedObject = device.id
            item.toolTip = device.id
            picker.menu?.addItem(item)
        }
        if devices.isEmpty { picker.addItem(withTitle: "暂无在线设备") }
        if devices.count > 1 || (old != nil && !devices.isEmpty && !devices.contains { $0.id == old }) {
            picker.insertItem(withTitle: "请选择目标设备", at: 0)
        }
        if let old = old, let index = picker.itemArray.firstIndex(where: { $0.representedObject as? String == old }) {
            picker.selectItem(at: index)
        } else { picker.selectItem(at: 0) }
        picker.isEnabled = !devices.isEmpty
        selectDevice()
    }

    @objc func selectDevice() {
        if let target = destination { selectedDeviceID = target }
        files.isEnabled = destination != nil
        paste.isEnabled = destination != nil
    }

    @objc func displayQR() {
        guard let qr = qr else { return }
        let panel = NSAlert()
        panel.messageText = "首次使用 · 局域网配对"
        panel.informativeText = "手机与 Mac 连接同一局域网，在手机 AirClip 中选择扫码配对。\n\n已配对的手机请勿扫码，扫码会替换服务器和密钥。二维码含密钥，请勿分享。"
        let image = NSImageView(frame: NSRect(x: 0, y: 0, width: 300, height: 300))
        image.image = qr
        image.imageScaling = .scaleProportionallyUpOrDown
        panel.accessoryView = image
        panel.addButton(withTitle: "关闭")
        panel.beginSheetModal(for: window, completionHandler: nil)
    }

    @objc func importPair() {
        let uri = pairing.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        guard uri.hasPrefix("airclip://pair?") else {
            report("配对链接格式错误，请在 Windows 端重新复制完整的配对链接。", error: true)
            return
        }
        pairing.stringValue = ""
        report("正在导入配对信息…")
        core.send(["op": "pair", "uri": uri])
    }

    @objc func refreshDevices() { core.send(["op": "refresh"]) }

    @objc func sendClipboard() {
        guard let target = destination else { return }
        let value = Clipboard.read(allowFiles: true)
        report("正在准备剪贴板内容，请保持手机 AirClip 首页打开。")
        core.enqueue {
            var command = value.payload
            if command["kind"] as? String == "empty" {
                DispatchQueue.main.async {
                    self.report("剪贴板无可发送内容。支持文本、文件或不超过 60 MiB 的 PNG 截图。", error: true)
                }
                return nil
            }
            command["op"] = "send"
            command["target"] = target
            return command
        }
    }

    @objc func sendFiles() {
        guard let target = destination else { return }
        let panel = NSOpenPanel()
        panel.canChooseDirectories = false
        panel.canChooseFiles = true
        panel.allowsMultipleSelection = true
        panel.prompt = "发送"
        panel.beginSheetModal(for: window) { response in
            guard response == .OK else { return }
            self.report("正在准备文件，请保持手机 AirClip 首页打开。")
            self.core.send(["op": "send", "target": target, "kind": "files", "paths": panel.urls.map(\.path)])
        }
    }

    private func saveSettings(_ dir: String) {
        core.send(["op": "settings", "dir": dir, "auto": autoWrite.state == .on])
    }

    @objc func changeAuto() { saveSettings(directory.stringValue) }

    @objc func chooseFolder() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.canCreateDirectories = true
        panel.directoryURL = URL(fileURLWithPath: directory.stringValue, isDirectory: true)
        panel.prompt = "设为接收文件夹"
        panel.beginSheetModal(for: window) { response in
            guard response == .OK, let path = panel.url?.path else { return }
            self.saveSettings(path)
        }
    }

    @objc func openFolder() {
        let folder = URL(fileURLWithPath: directory.stringValue, isDirectory: true)
        do {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            if NSWorkspace.shared.open(folder) { return }
        } catch { /* Report without exposing a private path. */ }
        report("无法打开接收文件夹，请重新选择。", error: true)
    }
}
