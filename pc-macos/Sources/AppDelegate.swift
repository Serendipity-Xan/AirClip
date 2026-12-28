import AppKit
import Network
import WebKit
import ServiceManagement
import Carbon

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    var core = Core()
    var journal = Journal(folder: try? Core.supportFolder())
    var devices = Devices()
    let defaults = UserDefaults.standard
    var state: CoreEvent?
    var networkInfo: CoreEvent?
    var phonePull: PhonePull?
    var relayInvites: [RelayItem] = []
    var relayOutgoing: [RelayItem]?
    var revoking: (item: RelayItem, sheet: NSWindow)?
    var networkRequests: [String: NetworkRequest] = [:]
    var networkReceipts: [Command] = []
    var launchedAtLogin = false

    static let reopen = Notification.Name("io.github.serendipity-xan.AirClip.reopen")

    // Registration status describes a future login, not why this process started.
    static func isLoginLaunch(_ event: NSAppleEventDescriptor?) -> Bool {
        event?.eventClass == AEEventClass(kCoreEventClass) && event?.eventID == AEEventID(kAEOpenApplication) &&
            event?.paramDescriptor(forKeyword: AEKeyword(keyAEPropData))?.enumCodeValue == OSType(keyAELaunchedAsLogInItem)
    }
    weak var pairingSheet: NSWindow?
    var qrReady: Bool {
        guard let info = networkInfo, state != nil else { return false }
        return state?.lanReady == true || (info.connected == true && info.disconnected != true)
    }
    var window: NSWindow?
    var web: DesktopView?
    var loaded = false
    var rendering = false
    var dirty = false
    var page = ""
    var message = "正在启动传输服务…"
    var isError = false
    var notice = 0
    var restarts = 0
    var exiting = false
    var retrying = Set<String>()
    lazy var waitPanel = SendWaitPanel(onCancel: { [weak self] in self?.cancelWait() },
                                      onStore: { [weak self] command in self?.core.send(command) })
    var dropCheck = DropCheck() {
        didSet { updateTrayTip() }
    }
    var waitID = ""
    var waitTarget = ""
    var receivedDevices = false
    private var initialPath = true
    private var awaitingExit = false
    private let startupDestination = UUID().uuidString
    var launchFiles: [String]?
    lazy var quickSend = QuickSend(defaults: defaults, destination: { [weak self] in
        guard let self = self else { return nil }
        return self.receivedDevices ? self.devices.destination?.id : self.startupDestination
    }, send: { [weak self] paths, id in
        guard let self = self else { return }
        if id == self.startupDestination && !self.receivedDevices {
            guard self.launchFiles == nil else { self.report("正在等待设备列表，请稍后重试。", error: true); return }
            self.launchFiles = paths
        } else { self.send(paths, to: id) }
    }, clipboard: { [weak self] in self?.sendClipboard() }, failure: { [weak self] text in self?.report(text, error: true) })
    private var restartWork: DispatchWorkItem?
    private let network = NWPathMonitor()
    private var refreshWork: DispatchWorkItem?
    private let tray = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    var dropScope: FileDropView.Scope? {
        guard !exiting, state != nil, let info = networkInfo, info.groupEpoch == core.groupEpoch,
              let session = info.session else { return nil }
        return .init(helper: core.instanceID, group: devices.group, epoch: core.groupEpoch, session: session)
    }
    var dropDestination: FileDropView.Target? {
        guard let scope = dropScope, let id = devices.destination?.id else { return nil }
        return .init(scope: scope, id: id)
    }
    lazy var zone = DropZone(devices: { [weak self] in
        guard let self, let scope = self.dropScope else { return .init(scope: nil, peers: []) }
        let peers = self.devices.dropTargets(waitingFor: self.waitPanel.isWaiting ? self.waitTarget : "")
        return .init(scope: scope, peers: peers)
    }, onDrop: { [weak self] drop in self?.send(drop) })
    var theme: String { defaults.string(forKey: "theme") ?? "system" }
    var dragKey: String { defaults.string(forKey: "dragKey") ?? "ctrl+shift" }
    var dragEnabled: Bool { defaults.object(forKey: "dragEnabled") as? Bool ?? true }

    let notifications = TransferNotifications()
    var inBackground: Bool { window?.isVisible != true || window?.isMiniaturized == true }
    func applicationWillFinishLaunching(_ notification: Notification) {
        launchedAtLogin = Self.isLoginLaunch(NSAppleEventManager.shared().currentAppleEvent)
        notifications.install { [weak self] id in
            guard let self = self else { return }
            self.page = "transfers"
            if let id = id, self.journal.records.contains(where: { $0.id == id }) { self.page = "record:" + id }
            self.showWindow()
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        journal.onFailure = { [weak self] in self?.report("无法保存传输记录，请检查本机存储。", error: true) }
        installMenus()
        DistributedNotificationCenter.default().addObserver(self, selector: #selector(reopenWindow(_:)),
            name: Self.reopen, object: Bundle.main.bundleIdentifier)
        quickSend.start()
        configureZone()
        applyTheme()
        if !launchedAtLogin && !Self.isLoginLaunch(NSAppleEventManager.shared().currentAppleEvent) { showWindow() }
        startService()
        // The first path is the startup snapshot. Keep the first discovery result.
        network.pathUpdateHandler = { [weak self] _ in
            DispatchQueue.main.async {
                guard let self = self else { return }
                if self.initialPath { self.initialPath = false; return }
                self.networkChanged()
            }
        }
        network.start(queue: DispatchQueue(label: "AirClip.network"))
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(networkChanged),
            name: NSWorkspace.didWakeNotification, object: nil)
    }

    func configureZone() {
        zone.onStatusChange = { [weak self] in self?.render() }
        zone.configure(enabled: dragEnabled, shortcut: dragKey)
    }

    func applyTheme() {
        NSApp.appearance = theme == "system" ? nil : NSAppearance(named: theme == "dark" ? .darkAqua : .aqua)
    }

    func applicationDidBecomeActive(_ notification: Notification) {
        configureZone()
        render()
    }

    @objc private func networkChanged() {
        invalidatePhonePull()
        refreshWork?.cancel()
        let work = DispatchWorkItem { [weak self] in self?.core.send(["op": "networkChanged"]) }
        refreshWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.8, execute: work)
    }

    func startService() {
        guard !exiting else { return }
        restartWork?.cancel()
        let previous = core
        previous.stop()
        if previous.running {
            previous.whenExited { [weak self, weak previous] in
                guard let self = self, self.core === previous else { return }
                self.startService()
            }
            return
        }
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
        resetNetworkInfo()
        dropCheck = DropCheck()
        waitID = ""
        waitTarget = ""
        waitPanel.hide()
        launchFiles = nil
        retrying.removeAll()
        devices.update([])
        journal.interrupt(group: devices.group)
        guard restarts < 3 else {
            restartWork = nil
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

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if awaitingExit { return .terminateLater }
        exiting = true
        restartWork?.cancel()
        refreshWork?.cancel()
        core.stop()
        guard core.running else { return .terminateNow }
        awaitingExit = true
        // terminateLater runs AppKit's nested modal loop. A main-queue block
        // cannot run if terminate() itself was called from the main queue.
        let timer = Timer(timeInterval: 0.05, target: self, selector: #selector(checkHelperExit(_:)),
                          userInfo: ProcessInfo.processInfo.systemUptime + 4, repeats: true)
        RunLoop.main.add(timer, forMode: .modalPanel)
        RunLoop.main.add(timer, forMode: .default)
        return .terminateLater
    }

    @objc private func checkHelperExit(_ timer: Timer) {
        let deadline = timer.userInfo as? TimeInterval ?? 0
        guard !core.running || ProcessInfo.processInfo.systemUptime >= deadline else { return }
        timer.invalidate()
        guard awaitingExit else { return }
        awaitingExit = false
        NSApp.reply(toApplicationShouldTerminate: true)
    }

    func applicationWillTerminate(_ notification: Notification) {
        exiting = true
        restartWork?.cancel()
        refreshWork?.cancel()
        network.cancel()
        quickSend.stop()
        DistributedNotificationCenter.default().removeObserver(self)
        NSWorkspace.shared.notificationCenter.removeObserver(self)
        zone.stop()
        window?.close()
        core.stop()
        journal.interrupt(group: devices.group)
        journal.flush()
        NSStatusBar.system.removeStatusItem(tray)
    }

    @objc private func reopenWindow(_ notification: Notification) {
        if !exiting { showWindow() }
    }

    func applicationDidHide(_ notification: Notification) { clearSecrets() }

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
            drop.destination = { [weak self] in self?.dropDestination }
            drop.onUnavailable = { [weak self] in self?.offline() }
            drop.onDrop = { [weak self] drop in self?.send(drop) }
            button.addSubview(drop)
        }
        let bar = NSMenu()
        let appMenu = NSMenu(title: "AirClip")
        appMenu.addItem(withTitle: "关于 AirClip", action: #selector(showAbout), keyEquivalent: "").target = self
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
        if !relayInvites.isEmpty { item("查看待收内容", #selector(showInvites)) }
        item("\(devices.destination?.name ?? "请选择目标设备") · \(journal.active.count) 项传输中")
        if let reason = devices.destination?.blockedReason, !reason.isEmpty { item(reason) }
        if !message.isEmpty && message != devices.destination?.blockedReason { item(String(message.prefix(55))) }
        if !dropCheck.id.isEmpty {
            item("正在检查文件 · 取消检查", #selector(cancelCheckFromMenu(_:)))
            menu.items.last?.representedObject = dropCheck.id
        }
        if !waitID.isEmpty { item("取消等待设备响应", #selector(cancelWait)) }
        if !devices.targets.isEmpty {
            let sub = NSMenu()
            for device in devices.targets {
                let status = device.prefersP2P ? device.presence + "，可尝试 P2P 直连" :
                    !device.available && device.canStore == true ? device.presence + "，等待时可选公网暂存" :
                    device.lan && !device.available ? "在线，无可用局域网通道" : device.presence
                let row = sub.addItem(withTitle: "\(device.name) · \(device.id.suffix(6)) · \(status)", action: #selector(selectDevice(_:)), keyEquivalent: "")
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
        item("显示配对二维码", #selector(displayQR), qrReady)
        item("刷新设备", #selector(refreshDevices), state != nil)
        if state == nil { item("重新启动传输服务", #selector(restart)) }
        menu.addItem(.separator())
        item("设置…", #selector(showSettings))
        item("关于 AirClip", #selector(showAbout))
        item("退出 AirClip", #selector(quit))
    }

    @objc private func cancelCheckFromMenu(_ sender: NSMenuItem) {
        if let id = sender.representedObject as? String { cancelDropCheck(id) }
    }
    func cancelDropCheck(_ id: String) {
        if let command = dropCheck.cancellation(id) { core.send(command) }
    }
    private func updateTrayTip() {
        tray.button?.toolTip = "AirClip · " + (dropCheck.id.isEmpty ? message : "正在检查文件")
    }
    @objc func cancelWait() {
        waitPanel.hide()
        if !waitID.isEmpty { core.send(["op": "cancelWait", "id": waitID]) }
    }
    @objc func showAbout() {
        NSApp.activate(ignoringOtherApps: true)
        if let version = Bundle.main.object(forInfoDictionaryKey: "AirClipPreviewVersion") as? String {
            NSApp.orderFrontStandardAboutPanel(options: [.applicationVersion: version])
        } else {
            NSApp.orderFrontStandardAboutPanel(nil)
        }
    }
    @objc func quit() { NSApp.terminate(nil) }
    @objc private func showZone() { zone.show() }
    @objc private func showInvites() { page = "transfers"; showWindow() }
    @objc private func showSettings() { page = "settings"; showWindow() }
    @objc private func selectDevice(_ sender: NSMenuItem) {
        if let id = sender.representedObject as? String { devices.select(id); render() }
    }

    func report(_ text: String, error: Bool = false, notify: Bool = true) {
        message = text
        isError = error
        if error && notify && (state != nil || restarts >= 3 && restartWork == nil) {
            notifications.failure(text, background: inBackground)
        }
        notice += 1
        updateTrayTip()
        tray.button?.image = NSImage(systemSymbolName: error && state == nil ? "exclamationmark.triangle.fill" : "paperplane.fill",
                                     accessibilityDescription: "AirClip")
        tray.button?.image?.isTemplate = true
        render()
    }
}
