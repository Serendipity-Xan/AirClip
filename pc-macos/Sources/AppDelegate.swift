import AppKit

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let core = Core()
    let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 590, height: 510),
                          styleMask: [.titled, .closable, .miniaturizable], backing: .buffered, defer: false)
    private let tray = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let machine = NSTextField(labelWithString: "正在启动传输服务…")
    let status = NSTextField(labelWithString: "关闭窗口后，AirClip 会在菜单栏继续接收。")
    let pairing = NSSecureTextField()
    let picker = NSPopUpButton(frame: .zero, pullsDown: false)
    let directory = NSTextField(labelWithString: "正在读取接收位置…")
    let autoWrite = NSButton(checkboxWithTitle: "收到内容后自动写入 Mac 剪贴板", target: nil, action: nil)
    var qr: NSImage?
    let pairingTitle = NSTextField(labelWithString: "设备配对")
    var displayedDevices: [Device]?
    var selectedDeviceID: String?
    var lastError: String?
    lazy var showCode = button("显示二维码", #selector(displayQR), "qrcode")
    lazy var files = button("发送文件…", #selector(sendFiles), "folder")
    lazy var paste = button("发送剪贴板", #selector(sendClipboard), "doc.on.clipboard")
    private lazy var connect = button("导入", #selector(importPair))
    private lazy var refresh = button("刷新", #selector(refreshDevices), "arrow.clockwise")
    private lazy var choose = button("更改…", #selector(chooseFolder))
    private lazy var reveal = button("打开文件夹", #selector(openFolder))

    func applicationDidFinishLaunching(_ notification: Notification) {
        installMenus()
        buildWindow()
        setReady(false)
        showWindow()
        core.onEvent = { [weak self] event in self?.handle(event) }
        core.onWarning = { [weak self] message in self?.report(message, error: true) }
        core.onError = { [weak self] message in
            self?.setReady(false)
            self?.machine.stringValue = "传输服务已停止"
            self?.report(self?.lastError.map { $0 + " · " + message } ?? message, error: true)
        }
        do { try core.start() }
        catch {
            machine.stringValue = "启动失败"
            report("无法启动传输服务，请检查应用是否完整及本机目录权限。", error: true)
        }
    }

    func applicationWillTerminate(_ notification: Notification) { core.stop() }
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showWindow()
        return true
    }

    func setReady(_ ready: Bool) {
        for control: NSControl in [pairing, connect, refresh, choose, reveal, autoWrite] {
            control.isEnabled = ready
        }
        showCode.isEnabled = ready && qr != nil
        if !ready { updateDevices([]) }
    }

    private func installMenus() {
        let menu = NSMenu()
        menu.addItem(withTitle: "打开 AirClip", action: #selector(showWindow), keyEquivalent: "").target = self
        menu.addItem(.separator())
        menu.addItem(withTitle: "退出 AirClip", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q").target = NSApp
        tray.menu = menu
        if let icon = NSImage(systemSymbolName: "paperplane.fill", accessibilityDescription: "AirClip") {
            icon.isTemplate = true
            tray.button?.image = icon
        } else { tray.button?.title = "AC" }
        tray.button?.toolTip = "AirClip"

        // A programmatic AppKit application needs an Edit menu for ⌘V in the secure field.
        let bar = NSMenu()
        let appMenu = NSMenu(title: "AirClip")
        appMenu.addItem(withTitle: "关闭窗口", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        appMenu.addItem(withTitle: "退出 AirClip", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        bar.addItem(withTitle: "AirClip", action: nil, keyEquivalent: "").submenu = appMenu
        let edit = NSMenu(title: "编辑")
        edit.addItem(withTitle: "粘贴", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.addItem(withTitle: "全选", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        bar.addItem(withTitle: "编辑", action: nil, keyEquivalent: "").submenu = edit
        NSApp.mainMenu = bar
    }

    @objc func showWindow() {
        NSApp.activate(ignoringOtherApps: true)
        if window.isMiniaturized { window.deminiaturize(nil) }
        window.makeKeyAndOrderFront(nil)
    }

    private func button(_ title: String, _ action: Selector, _ symbol: String? = nil) -> NSButton {
        let item = NSButton(title: title, target: self, action: action)
        item.bezelStyle = .rounded
        if let symbol = symbol {
            item.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil)
            item.imagePosition = .imageLeading
        }
        return item
    }

    private func buildWindow() {
        window.title = "AirClip"
        window.isReleasedWhenClosed = false
        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 9
        stack.edgeInsets = NSEdgeInsets(top: 20, left: 24, bottom: 20, right: 24)
        func label(_ text: String, heading: Bool = false) -> NSTextField {
            let field = NSTextField(labelWithString: text)
            field.font = .systemFont(ofSize: heading ? 15 : 12, weight: heading ? .semibold : .regular)
            field.textColor = heading ? .labelColor : .secondaryLabelColor
            return field
        }
        func row(_ flexible: NSView, _ items: NSView...) {
            flexible.setContentHuggingPriority(.defaultLow, for: .horizontal)
            flexible.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            let line = NSStackView(views: [flexible] + items)
            line.alignment = .centerY
            line.spacing = 8
            line.detachesHiddenViews = false
            line.widthAnchor.constraint(equalToConstant: 542).isActive = true
            stack.addArrangedSubview(line)
        }
        func divider() {
            let separator = NSBox()
            separator.boxType = .separator
            separator.widthAnchor.constraint(equalToConstant: 542).isActive = true
            stack.addArrangedSubview(separator)
        }
        machine.font = .systemFont(ofSize: 18, weight: .semibold)
        machine.lineBreakMode = .byTruncatingTail
        row(machine, label("关闭窗口后仍可在菜单栏接收"))
        divider()
        pairingTitle.font = .systemFont(ofSize: 15, weight: .semibold)
        row(pairingTitle, showCode)
        stack.addArrangedSubview(label("首次使用可在同一局域网扫码。已配对的手机请勿重扫，否则会替换服务器和密钥。"))
        pairing.placeholderString = "粘贴 Windows 端复制的配对链接"
        pairing.target = self
        pairing.action = #selector(importPair)
        row(pairing, connect)
        stack.addArrangedSubview(label("配对信息含密钥，请勿分享。已配对手机可主动读取本机剪贴板中的文本和截图。"))
        divider()
        row(label("发送到在线设备", heading: true), label("发送前请打开手机上的 AirClip 首页"))
        picker.target = self
        picker.action = #selector(selectDevice)
        row(picker, refresh)
        files.bezelColor = .controlAccentColor
        row(NSView(), paste, files)
        divider()
        stack.addArrangedSubview(label("接收设置", heading: true))
        directory.lineBreakMode = .byTruncatingMiddle
        row(directory, choose, reveal)
        autoWrite.target = self
        autoWrite.action = #selector(changeAuto)
        row(autoWrite, label("关闭后，收到的文本也会存为文件"))
        divider()
        status.lineBreakMode = .byTruncatingTail
        row(status)
        window.setContentSize(stack.fittingSize)
        window.contentView = stack
        window.center()
    }
}
