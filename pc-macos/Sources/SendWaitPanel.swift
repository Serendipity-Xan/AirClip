import AppKit

// Keep Finder active and allow another drop while the helper probes the peer.
@MainActor
final class SendWaitPanel: NSObject {
    private let panel = NSPanel(contentRect: NSRect(x: 0, y: 0, width: 384, height: 110),
                                styleMask: [.titled, .nonactivatingPanel], backing: .buffered, defer: false)
    private let destination = NSTextField(labelWithString: "")
    private let detail = NSTextField(labelWithString: "")
    private let countdown = NSTextField(labelWithString: "")
    private let cancel = NSButton(title: "取消等待", target: nil, action: nil)
    private let onCancel: () -> Void
    private let onStore: (Command) -> Void
    private let warning = NSTextField(wrappingLabelWithString: "")
    private var storage: (button: NSButton, command: Command)?
    private var checkCancel: NSButton?
    private var timer: Timer?
    var isWaiting: Bool { timer != nil }
    private var revealAt = Date.distantPast
    private var deadline = Date.distantPast
    private var busyUntil = Date.distantPast
    private var summary = ""

    init(onCancel: @escaping () -> Void, onStore: @escaping (Command) -> Void) {
        self.onCancel = onCancel
        self.onStore = onStore
        super.init()
        panel.title = "AirClip · 等待设备响应"
        panel.level = .floating
        panel.hidesOnDeactivate = false
        panel.isReleasedWhenClosed = false
        panel.collectionBehavior = [.moveToActiveSpace, .fullScreenAuxiliary]
        destination.frame = NSRect(x: 18, y: 69, width: 260, height: 23)
        destination.font = .systemFont(ofSize: 16, weight: .semibold)
        destination.lineBreakMode = .byTruncatingMiddle
        detail.frame = NSRect(x: 18, y: 25, width: 250, height: 20)
        detail.textColor = .secondaryLabelColor
        countdown.frame = NSRect(x: 282, y: 66, width: 80, height: 28)
        countdown.alignment = .right
        countdown.font = .monospacedDigitSystemFont(ofSize: 20, weight: .semibold)
        cancel.frame = NSRect(x: 268, y: 17, width: 102, height: 32)
        cancel.target = self
        cancel.action = #selector(cancelPressed)
        warning.frame = NSRect(x: 18, y: 51, width: 350, height: 38)
        for view in [destination, detail, countdown, cancel, warning] as [NSView] { panel.contentView?.addSubview(view) }
        NotificationCenter.default.addObserver(self, selector: #selector(refreshAccent(_:)), name: .airClipAccentChanged, object: nil)
        countdown.textColor = airClipAccent()
    }

    @objc private func refreshAccent(_ notification: Notification) { countdown.textColor = airClipAccent() }
    @objc private func cancelPressed() { onCancel() }
    func showBusy() {
        guard isWaiting else { return }
        busyUntil = Date().addingTimeInterval(2)
        tick()
    }
    @objc private func storePressed(_ sender: NSButton) {
        guard let choice = storage, sender === choice.button, panel.isVisible,
              deadline.timeIntervalSinceNow > 0 else { return }
        clearStorage()
        onStore(choice.command)
    }
    private func clearStorage() {
        storage?.button.isEnabled = false
        storage?.button.removeFromSuperview()
        storage = nil
        warning.isHidden = true
        warning.stringValue = ""
    }
    func showCheck(_ check: DropCheck, onCancel: @escaping (String) -> Void) {
        hide()
        deadline = check.deadline
        panel.title = "AirClip · 正在检查文件"
        destination.stringValue = "正在检查文件"
        destination.toolTip = nil
        summary = "检查通过后才会尝试发送"
        // Never retarget an outstanding mouse-down to a later wait/check.
        cancel.isHidden = true
        let button = NSButton(title: "取消检查", target: self, action: #selector(checkPressed(_:)))
        button.frame = cancel.frame
        checkCancel = button
        cancelCheck = { onCancel(check.id) }
        panel.contentView?.addSubview(button)
        present(delay: 0)
    }
    private var cancelCheck: (() -> Void)?
    @objc private func checkPressed(_ sender: NSButton) {
        if sender === checkCancel { cancelCheck?() }
    }
    func show(_ event: CoreEvent, name: String) {
        guard event.event == "waiting", let id = event.id, !id.isEmpty,
              let target = event.target, !target.isEmpty, let deadlineMs = event.deadlineMs else { hide(); return }
        if checkCancel != nil { hide() }
        panel.title = "AirClip · 等待设备响应"
        deadline = Date(timeIntervalSince1970: Double(deadlineMs) / 1000)
        let count = event.total ?? 0
        destination.stringValue = "\(name) · \(target.suffix(6))"
        destination.toolTip = target
        clearStorage()
        if let offer = event.storageOffer, !offer.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, count > 0 {
            // A drop can append items while the mouse is down. Replace the button
            // so a delayed click on the old one cannot approve the new batch.
            let button = NSButton(title: "改用公网暂存", target: self, action: #selector(storePressed(_:)))
            button.frame = NSRect(x: 12, y: 17, width: 136, height: 32)
            storage = (button, ["op": "storeWait", "id": id, "target": target, "storageOffer": offer])
            panel.contentView?.addSubview(button)
            warning.stringValue = "选择后将把本次 \(count) 项上传到服务器。\n对端在线优先中转，离线暂存。"
            warning.isHidden = false
        }
        summary = storage != nil ? "共 \(count) 项 · 超时不会自动暂存" :
            count > 0 ? "共 \(count) 项 · 设备响应后自动发送" : "设备响应后自动发送"
        present(delay: 0.15) // Avoid flashing a window for fast probes.
    }
    private func present(delay: TimeInterval) {
        let extra: CGFloat = storage == nil ? 0 : 68
        panel.setContentSize(NSSize(width: 384, height: 110 + extra))
        destination.frame.origin.y = 69 + extra
        countdown.frame.origin.y = 66 + extra
        detail.frame.origin.y = 25 + extra
        if timer == nil {
            revealAt = Date().addingTimeInterval(delay)
            panel.center()
            let clock = Timer(timeInterval: 0.2, target: self, selector: #selector(timerFired(_:)), userInfo: nil, repeats: true)
            RunLoop.main.add(clock, forMode: .common)
            timer = clock
        }
        tick()
    }
    @objc private func timerFired(_ timer: Timer) { tick() }
    private func tick() {
        let remaining = deadline.timeIntervalSinceNow
        guard remaining > 0 else { hide(); return }
        if !panel.isVisible && Date() >= revealAt { panel.orderFrontRegardless() }
        countdown.stringValue = "\(Int(ceil(remaining))) 秒"
        detail.stringValue = busyUntil > Date() ? "忙碌中，请先完成或取消当前等待" : summary
    }
    func hide() {
        checkCancel?.isEnabled = false
        checkCancel?.removeFromSuperview()
        checkCancel = nil
        cancelCheck = nil
        cancel.isHidden = false
        clearStorage()
        timer?.invalidate()
        timer = nil
        busyUntil = .distantPast
        panel.orderOut(nil)
    }
}
