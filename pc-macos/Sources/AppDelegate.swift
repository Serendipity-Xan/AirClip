import AppKit
import Network
import WebKit
import ServiceManagement

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    var core = Core()
    var journal = Journal(folder: try? Core.supportFolder())
    var devices = Devices()
    let defaults = UserDefaults.standard
    var state: CoreEvent?
    var qr: NSImage?
    var window: NSWindow?
    var web: DesktopView?
    var loaded = false
    var rendering = false
    var dirty = false
    var page = ""
    var message = "正在启动传输服务…"
    var isError = false
    var clipboardFailure = false
    var notice = 0
    var restarts = 0
    var exiting = false
    private var restartWork: DispatchWorkItem?
    private let network = NWPathMonitor()
    private var refreshWork: DispatchWorkItem?
    private let tray = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    lazy var zone = DropZone(devices: { [weak self] in self?.devices.online ?? [] },
                             onDrop: { [weak self] id, paths in self?.send(paths, to: id) })
    var theme: String { defaults.string(forKey: "theme") ?? "system" }
    var dragKey: String { defaults.string(forKey: "dragKey") ?? "ctrl+shift" }
    var dragEnabled: Bool { defaults.object(forKey: "dragEnabled") as? Bool ?? true }

    func applicationDidFinishLaunching(_ notification: Notification) {
        journal.onFailure = { [weak self] in self?.report("无法保存传输记录，请检查本机存储。", error: true) }
        installMenus()
        configureZone()
        applyTheme()
        showWindow()
        startService()
        network.pathUpdateHandler = { [weak self] _ in DispatchQueue.main.async { self?.networkChanged() } }
        network.start(queue: DispatchQueue(label: "AirClip.network"))
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(networkChanged),
            name: NSWorkspace.didWakeNotification, object: nil)
    }

    func configureZone() { zone.configure(enabled: dragEnabled, shortcut: dragKey) }

    func applyTheme() {
        NSApp.appearance = theme == "system" ? nil : NSAppearance(named: theme == "dark" ? .darkAqua : .aqua)
    }

    func applicationDidBecomeActive(_ notification: Notification) {
        configureZone()
        render()
    }

    @objc private func networkChanged() {
        refreshWork?.cancel()
        let work = DispatchWorkItem { [weak self] in self?.refreshDevices() }
        refreshWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.8, execute: work)
    }

    func startService() {
        restartWork?.cancel()
        core.stop()
        core = Core()
        core.onEvent = { [weak self] event in self?.handle(event) }
        core.onWarning = { [weak self] message in self?.report(message, error: true) }
        core.onError = { [weak self] message in self?.disconnected(message) }
        do { try core.start() }
        catch { disconnected("启动失败，请检查应用完整性与目录权限。") }
    }

    private func disconnected(_ reason: String) {
        guard !exiting else { return }
        state = nil
        qr = nil
        devices.update([])
        journal.interrupt(group: devices.group)
        guard restarts < 3 else {
            report(reason + " 请从菜单栏重新启动服务。", error: true)
            return
        }
        restarts += 1
        report(reason + " 正在重启…")
        let work = DispatchWorkItem { [weak self] in self?.startService() }
        restartWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + .seconds(1 << restarts), execute: work)
    }

    @objc func restart() {
        guard state == nil else { return }
        restarts = 0
        report("正在启动传输服务…")
        startService()
    }

    func applicationWillTerminate(_ notification: Notification) {
        exiting = true
        restartWork?.cancel()
        refreshWork?.cancel()
        network.cancel()
        NSWorkspace.shared.notificationCenter.removeObserver(self)
        zone.stop()
        window?.close()
        core.stop()
        journal.interrupt(group: devices.group)
        journal.flush()
        NSStatusBar.system.removeStatusItem(tray)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showWindow()
        return true
    }

    private func installMenus() {
        let menu = NSMenu()
        menu.delegate = self
        tray.menu = menu
        if let button = tray.button {
            if let icon = NSImage(systemSymbolName: "paperplane.fill", accessibilityDescription: "AirClip") {
                icon.isTemplate = true
                button.image = icon
            } else { button.title = "AC" }
            let drop = FileDropView(frame: button.bounds)
            drop.onDrop = { [weak self] paths in
                guard let self = self else { return }
                self.send(paths, to: self.devices.selected)
            }
            button.addSubview(drop)
        }
        let bar = NSMenu()
        let appMenu = NSMenu(title: "AirClip")
        appMenu.addItem(withTitle: "设置…", action: #selector(showSettings), keyEquivalent: ",").target = self
        appMenu.addItem(withTitle: "关闭窗口", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        appMenu.addItem(withTitle: "退出 AirClip", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        bar.addItem(withTitle: "AirClip", action: nil, keyEquivalent: "").submenu = appMenu
        let edit = NSMenu(title: "编辑")
        edit.addItem(withTitle: "复制", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        edit.addItem(withTitle: "粘贴", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.addItem(withTitle: "全选", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        bar.addItem(withTitle: "编辑", action: nil, keyEquivalent: "").submenu = edit
        NSApp.mainMenu = bar
    }

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        menu.autoenablesItems = false
        func item(_ title: String, _ action: Selector? = nil, _ enabled: Bool = true) {
            let row = menu.addItem(withTitle: title, action: action, keyEquivalent: "")
            row.target = self
            row.isEnabled = enabled && action != nil
        }
        item("打开 AirClip", #selector(showWindow))
        item("\(devices.destination?.name ?? "未选择在线设备") · \(journal.active.count) 项传输中")
        if !message.isEmpty { item(String(message.prefix(55))) }
        if !devices.online.isEmpty {
            let sub = NSMenu()
            for device in devices.online {
                let row = sub.addItem(withTitle: "\(device.name) · \(device.id.suffix(6))", action: #selector(selectDevice(_:)), keyEquivalent: "")
                row.target = self
                row.representedObject = device.id
                row.state = devices.selected == device.id ? .on : .off
            }
            menu.addItem(withTitle: "切换设备", action: nil, keyEquivalent: "").submenu = sub
        }
        menu.addItem(.separator())
        item("发送文件…", #selector(sendFiles), devices.destination != nil)
        item("发送剪贴板", #selector(sendClipboard), devices.destination != nil)
        item("打开投递区", #selector(showZone))
        item("打开接收目录", #selector(openFolder), state != nil)
        item("显示配对二维码", #selector(displayQR), qr != nil)
        item("刷新设备", #selector(refreshDevices), state != nil)
        if state == nil { item("重新启动传输服务", #selector(restart)) }
        menu.addItem(.separator())
        item("设置…", #selector(showSettings))
        item("退出 AirClip", #selector(quit))
    }

    @objc private func quit() { NSApp.terminate(nil) }
    @objc private func showZone() { zone.show() }
    @objc private func showSettings() { page = "settings"; showWindow() }
    @objc private func selectDevice(_ sender: NSMenuItem) {
        if let id = sender.representedObject as? String { devices.select(id); render() }
    }

    func report(_ text: String, error: Bool = false) {
        message = text
        isError = error
        notice += 1
        tray.button?.toolTip = "AirClip · " + text
        tray.button?.image = NSImage(systemSymbolName: error ? "exclamationmark.triangle.fill" : "paperplane.fill",
                                     accessibilityDescription: "AirClip")
        tray.button?.image?.isTemplate = true
        render()
    }
}
