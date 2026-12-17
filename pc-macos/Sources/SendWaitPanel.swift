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
    private var timer: Timer?
    var isWaiting: Bool { timer != nil }
    private var revealAt = Date.distantPast
    private var deadline = Date.distantPast
    private var busyUntil = Date.distantPast
    private var summary = ""

    init(onCancel: @escaping () -> Void) {
        self.onCancel = onCancel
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
        for view in [destination, detail, countdown, cancel] as [NSView] { panel.contentView?.addSubview(view) }
        NotificationCenter.default.addObserver(self, selector: #selector(refreshAccent(_:)), name: .airClipAccentChanged, object: nil)
        countdown.textColor = airClipAccent()
    }

    @objc private func refreshAccent(_ notification: Notification) { countdown.textColor = airClipAccent() }
    @objc private func cancelPressed() { onCancel() }
    func showBusy() {
        busyUntil = Date().addingTimeInterval(2)
        tick()
    }
    func show(target: String, count: Int, deadlineMs: Int64) {
        deadline = Date(timeIntervalSince1970: Double(deadlineMs) / 1000)
        destination.stringValue = target
        summary = count > 0 ? "共 \(count) 项 · 设备响应后自动发送" : "设备响应后自动发送"
        if timer == nil {
            // Fast probes should complete without flashing a window over Finder.
            revealAt = Date().addingTimeInterval(0.15)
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
        timer?.invalidate()
        timer = nil
        busyUntil = .distantPast
        panel.orderOut(nil)
    }
}
