import AppKit
import CoreGraphics

/// The same Finder destination works over a status item and on each device card.
@MainActor
final class FileDropView: NSView {
    // Epoch and session counters can both restart at the same values when
    // the helper is replaced. Keep the local pipe identity as well.
    struct Scope: Equatable {
        let helper: UUID
        let group: String
        let epoch, session: UInt64
    }
    struct Target: Equatable {
        let scope: Scope
        let id: String

        static func == (lhs: Target, rhs: Target) -> Bool {
            lhs.scope == rhs.scope && lhs.id.utf8.elementsEqual(rhs.id.utf8)
        }
    }
    struct Drop {
        let target: Target
        let paths: [String]
        let startedAtMs: Int64

        var command: Command {
            ["op": "send", "kind": "files", "target": target.id, "paths": paths,
             "session": target.scope.session, "startedAtMs": startedAtMs]
        }
    }
    var nowMs: () -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) }
    var destination: () -> Target? = { nil }
    var onUnavailable: (() -> Void)?
    var onDrop: ((Drop) -> Void)?
    var onHover: ((Bool) -> Void)?
    var onEnd: (() -> Void)?
    private var hovering = false
    private var target: Target?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        autoresizingMask = [.width, .height]
        registerForDraggedTypes([.fileURL])
    }

    required init?(coder: NSCoder) { fatalError("Programmatic views only") }

    static func isLocalFile(_ url: URL) -> Bool {
        url.isFileURL && ["", "localhost"].contains(url.host?.lowercased() ?? "") &&
            url.path.hasPrefix("/") && !url.path.contains("\0")
    }

    // Only snapshot pasteboard data on AppKit. The helper checks every
    // selected root for readability and identity before admitting the batch.
    static func paths(from pasteboard: NSPasteboard) -> [String] {
        guard hasFileType(pasteboard) else { return [] }
        let options: [NSPasteboard.ReadingOptionKey: Any] = [.urlReadingFileURLsOnly: true]
        guard let urls = pasteboard.readObjects(forClasses: [NSURL.self], options: options) as? [URL],
              urls.count == pasteboard.pasteboardItems?.count,
              urls.allSatisfy({ isLocalFile($0) }) else { return [] }
        return urls.map(\.path)
    }

    // Keep card labels from intercepting drops. The status button still owns its
    // normal click tracking and menu, including when another app has focus.
    override func hitTest(_ point: NSPoint) -> NSView? {
        super.hitTest(point) == nil ? nil : self
    }

    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    override func mouseDown(with event: NSEvent) { superview?.mouseDown(with: event) }
    override func rightMouseDown(with event: NSEvent) { superview?.rightMouseDown(with: event) }

    func enableCardAccent() {
        NotificationCenter.default.addObserver(self, selector: #selector(accentChanged(_:)),
                                               name: .airClipAccentChanged, object: nil)
        paintCard()
    }

    @objc private func accentChanged(_ notification: Notification) { paintCard() }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        if onHover != nil { paintCard() }
    }

    private func paintCard() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let color = airClipAccent()
            layer?.backgroundColor = color.withAlphaComponent(hovering ? 0.32 : 0.08).cgColor
            layer?.borderColor = color.withAlphaComponent(hovering ? 1 : 0.35).cgColor
        }
    }

    private func highlight(_ active: Bool) {
        guard active != hovering else { return }
        hovering = active
        (superview as? NSStatusBarButton)?.highlight(active)
        if onHover != nil { paintCard() }
        onHover?(active)
    }

    static func hasFileType(_ board: NSPasteboard) -> Bool {
        board.availableType(from: [.fileURL]) != nil
    }

    override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
        beginDrag(from: sender.draggingPasteboard, mask: sender.draggingSourceOperationMask)
    }

    func beginDrag(from board: NSPasteboard, mask: NSDragOperation) -> NSDragOperation {
        let file = Self.hasFileType(board)
        target = file ? destination() : nil
        if file && target == nil { onUnavailable?() }
        return updateDrag(mask: mask)
    }

    override func draggingUpdated(_ sender: NSDraggingInfo) -> NSDragOperation {
        updateDrag(mask: sender.draggingSourceOperationMask)
    }

    func updateDrag(mask: NSDragOperation) -> NSDragOperation {
        // Finder can change the operation as modifiers change. A different
        // destination requires a fresh drag entry, even if the file is unchanged.
        if target != nil && target != destination() { target = nil }
        let allowed = target != nil && onDrop != nil && mask.contains(.copy)
        highlight(allowed)
        return allowed ? .copy : []
    }

    override func draggingExited(_ sender: NSDraggingInfo?) {
        target = nil
        highlight(false)
    }

    override func draggingEnded(_ sender: NSDraggingInfo) {
        draggingExited(sender)
        onEnd?()
    }

    override func prepareForDragOperation(_ sender: NSDraggingInfo) -> Bool { !draggingUpdated(sender).isEmpty }

    override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
        performDrop(from: sender.draggingPasteboard, mask: sender.draggingSourceOperationMask,
                    at: convert(sender.draggingLocation, from: nil))
    }

    func performDrop(from board: NSPasteboard, mask: NSDragOperation, at point: NSPoint) -> Bool {
        let startedAtMs = nowMs()
        defer { draggingExited(nil) }
        guard let target = target, let onDrop = onDrop, bounds.contains(point),
              !updateDrag(mask: mask).isEmpty else { return false }
        let paths = Self.paths(from: board)
        guard !paths.isEmpty, self.target == target, target == destination() else { return false }
        // Consume before calling out: a handler can re-enter the drag run loop.
        self.target = nil
        onDrop(Drop(target: target, paths: paths, startedAtMs: startedAtMs))
        return true
    }
}

// The shortcut only reveals an empty destination. Finder need not expose its
// drag pasteboard to other processes until the pointer enters a destination.
// Files are accepted exclusively by FileDropView using NSDraggingInfo.
struct DragTrigger {
    private var origin: NSPoint?
    private var moved = false
    private var fired = false

    mutating func begin(at point: NSPoint) {
        self = DragTrigger()
        origin = point
    }

    mutating func end() { self = DragTrigger() }

    mutating func match(at point: NSPoint, dragged: Bool, modifiers: Bool) -> Bool {
        guard !fired else { return false }
        // Finder may deliver the first sample as a drag event, without a down.
        if let start = origin {
            if hypot(point.x - start.x, point.y - start.y) >= 5 { moved = true }
        } else {
            origin = point
            if dragged { moved = true }
        }
        // A held chord remains valid during a slow drag. Never reuse a released one.
        guard moved, modifiers else { return false }
        fired = true
        return true
    }
}

private final class DeliveryPanel: NSPanel {
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }
}

@MainActor
final class DropZone: NSObject {
    static var hasPermission: Bool { CGPreflightListenEventAccess() }

    @discardableResult
    static func requestPermission() -> Bool { CGRequestListenEventAccess() }

    struct Destinations {
        let scope: FileDropView.Scope?
        let peers: [Device]

        func resolve(_ id: String, in current: Destinations) -> FileDropView.Target? {
            guard let scope, scope == current.scope, !id.isEmpty,
                  peers.contains(where: { $0.id.utf8.elementsEqual(id.utf8) }),
                  current.peers.contains(where: { $0.id.utf8.elementsEqual(id.utf8) && $0.hidden != true }) else { return nil }
            return FileDropView.Target(scope: scope, id: id)
        }
    }

    private let devices: () -> Destinations
    private let onDrop: (FileDropView.Drop) -> Void
    private let panel = DeliveryPanel(contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel],
                                      backing: .buffered, defer: false)
    private var destinations: Destinations?
    private var monitors: [Any] = []
    private var timer: Timer?
    private var shortcut: NSEvent.ModifierFlags = [.control, .shift]
    private var trigger = DragTrigger()
    private var probe: Timer?
    private var permissionWatch: Timer?
    var listening: Bool { !monitors.isEmpty }
    var onStatusChange: (() -> Void)?
    private(set) var detectedShortcut = false
    private(set) var acceptedFiles = false
    private var dragging = false
    private var openedByShortcut = false
    private var cancelled = false
    private var hideAt: TimeInterval = 0
    private var workArea = NSRect.zero

    init(devices: @escaping () -> Destinations, onDrop: @escaping (FileDropView.Drop) -> Void) {
        self.devices = devices
        self.onDrop = onDrop
        super.init()
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.hidesOnDeactivate = false
        panel.isReleasedWhenClosed = false
        panel.level = .statusBar
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .ignoresCycle, .transient]
    }

    private static let supported: NSEvent.ModifierFlags = [.control, .shift, .option, .command]

    static func modifiers(_ shortcut: String) -> NSEvent.ModifierFlags? {
        var flags: NSEvent.ModifierFlags = []
        for key in shortcut.lowercased().components(separatedBy: "+") {
            let flag: NSEvent.ModifierFlags
            switch key.trimmingCharacters(in: .whitespacesAndNewlines) {
            case "ctrl", "control": flag = .control
            case "shift": flag = .shift
            case "alt", "option": flag = .option
            case "cmd", "command": flag = .command
            default: return nil
            }
            guard !flags.contains(flag) else { return nil }
            flags.insert(flag)
        }
        return flags.isEmpty ? nil : flags
    }

    func configure(enabled: Bool, shortcut: String = "ctrl+shift") {
        guard enabled, let flags = Self.modifiers(shortcut) else {
            if permissionWatch != nil { stop() }
            return
        }
        if self.shortcut != flags { stop() }
        self.shortcut = flags
        // A permission change in System Settings need not activate AirClip.
        if permissionWatch == nil {
            let watch = Timer(timeInterval: 2, target: self, selector: #selector(recheckAccess(_:)), userInfo: nil, repeats: true)
            watch.tolerance = 0.4
            RunLoop.main.add(watch, forMode: .common)
            permissionWatch = watch
        }
        refreshAccess()
    }

    @objc private func recheckAccess(_ sender: Timer) {
        if sender === permissionWatch { refreshAccess() }
    }

    private func refreshAccess() {
        guard Self.hasPermission else { revokeAccess(); return }
        guard !listening else { return }
        // Global monitors exclude events directed to AirClip. Neither handler
        // consumes events, reads typed characters, or changes Finder's shortcuts.
        let mask: NSEvent.EventTypeMask = [.leftMouseDown, .leftMouseDragged, .leftMouseUp, .flagsChanged]
        guard let global = NSEvent.addGlobalMonitorForEvents(matching: mask, handler: { [weak self] event in
            self?.observe(event)
        }) else { return }
        monitors.append(global)
        if let local = NSEvent.addLocalMonitorForEvents(matching: mask, handler: { [weak self] event in
            self?.observe(event)
            return event
        }) { monitors.append(local) }
        onStatusChange?()
    }

    // Only sample while the button is held. Finder can consume subsequent
    // motion or modifier events in its drag tracking loop.
    private func startProbe() {
        guard probe == nil else { return }
        let watch = Timer(timeInterval: 0.05, target: self, selector: #selector(probeDrag(_:)), userInfo: nil, repeats: true)
        RunLoop.main.add(watch, forMode: .common)
        probe = watch
    }

    private func endProbe() {
        probe?.invalidate()
        probe = nil
        trigger.end()
        cancelled = false
    }

    private func revokeAccess() {
        guard listening else { return }
        for monitor in monitors { NSEvent.removeMonitor(monitor) }
        monitors.removeAll()
        endProbe()
        detectedShortcut = false
        acceptedFiles = false
        if openedByShortcut { hide() }
        onStatusChange?()
    }

    func stop() {
        permissionWatch?.invalidate()
        permissionWatch = nil
        revokeAccess()
        hide()
    }

    private static var leftDown: Bool {
        CGEventSource.buttonState(.combinedSessionState, button: .left) || NSEvent.pressedMouseButtons & 1 != 0
    }

    private func checkDrag(_ flags: NSEvent.ModifierFlags, dragged: Bool = false) {
        guard !cancelled, !dragging else { return }
        startProbe()
        guard trigger.match(at: NSEvent.mouseLocation, dragged: dragged,
                            modifiers: flags.intersection(Self.supported) == shortcut) else { return }
        detectedShortcut = true
        acceptedFiles = false
        onStatusChange?()
        present(forDrag: true)
    }

    private func release() {
        endProbe()
        if dragging { finishDrag() }
    }

    private func observe(_ event: NSEvent) {
        guard listening, Self.hasPermission else { return }
        switch event.type {
        case .leftMouseDown:
            startProbe()
            cancelled = false
            trigger.begin(at: NSEvent.mouseLocation)
        case .leftMouseUp: release()
        case .leftMouseDragged, .flagsChanged:
            guard Self.leftDown else { return }
            checkDrag(event.modifierFlags, dragged: event.type == .leftMouseDragged)
        default: break
        }
    }

    @objc private func probeDrag(_ sender: Timer) {
        guard sender === probe else { return }
        guard Self.hasPermission else { revokeAccess(); return }
        guard Self.leftDown else { release(); return }
        guard !cancelled, !dragging else { return }
        let flags = CGEventSource.flagsState(.combinedSessionState)
        checkDrag(.init(rawValue: UInt(flags.rawValue)))
    }

    // An explicit menu action also works with Input Monitoring disabled.
    func show() { present(forDrag: false) }

    private func present(forDrag: Bool) {
        hide()
        dragging = forDrag
        openedByShortcut = forDrag
        hideAt = ProcessInfo.processInfo.systemUptime + 12
        // Freeze card identity until dismissal. A discovery refresh must never
        // silently retarget an in-progress drop, even for identically named peers.
        destinations = devices()
        positionPanel()
        panel.orderFrontRegardless()
        let watch = Timer(timeInterval: listening ? 0.05 : 0.5, target: self,
                          selector: #selector(tick(_:)), userInfo: nil, repeats: true)
        RunLoop.main.add(watch, forMode: .common)
        timer = watch
    }

    private func hide() {
        timer?.invalidate()
        timer = nil
        panel.orderOut(nil)
        workArea = .zero
        destinations = nil
        panel.contentView = nil
        dragging = false
    }

    private func finishDrag() {
        // A mouse-up monitor can run before performDragOperation. Leave the
        // destination in place until AppKit has delivered the drop.
        dragging = false
        cancelled = true
        hideAt = ProcessInfo.processInfo.systemUptime + 0.4
    }

    @objc private func tick(_ sender: Timer) {
        guard sender === timer else { return }
        // Without permission, the manual panel only responds to its own AppKit
        // drag destinations and timeout. Never poll global input in that mode.
        guard listening else {
            if !dragging && ProcessInfo.processInfo.systemUptime >= hideAt { hide() }
            return
        }
        guard Self.hasPermission else { revokeAccess(); return }
        if CGEventSource.keyState(.combinedSessionState, key: 53) { // Escape
            cancelled = true
            hide()
            return
        }
        if Self.leftDown {
            if dragging { positionPanel() }
        } else if dragging {
            finishDrag()
        }
        if !dragging && ProcessInfo.processInfo.systemUptime >= hideAt { hide() }
    }

    private func positionPanel() {
        guard let destinations else { return }
        let targets = destinations.peers
        let cursor = NSEvent.mouseLocation
        guard let screen = NSScreen.screens.first(where: { $0.frame.contains(cursor) }) ?? NSScreen.main else { return }
        let frame = screen.visibleFrame
        guard workArea != frame else { return }
        workArea = frame

        // All dimensions are AppKit points in the shared desktop coordinate space.
        let columns = min(max(1, targets.count), min(4, max(1, Int((frame.width - 32) / 180))))
        let maxRows = max(1, Int((frame.height - 80) / 88))
        let rows = min(maxRows, max(1, (targets.count + columns - 1) / columns))
        let width = min(max(268, CGFloat(columns) * 196 + 16), frame.width - 16)
        let height = CGFloat(rows) * 88 + 52
        let rect = NSRect(x: (frame.midX - width / 2).rounded(),
                          y: (frame.maxY - height - min(56, (frame.height - height) / 2)).rounded(),
                          width: width, height: height)
        panel.setFrame(rect, display: false)
        let root = NSVisualEffectView(frame: NSRect(origin: .zero, size: rect.size))
        root.material = .hudWindow
        root.blendingMode = .behindWindow
        root.state = .active
        root.wantsLayer = true
        root.layer?.cornerRadius = 18
        root.layer?.masksToBounds = true
        let count = min(targets.count, rows * columns)
        var title = openedByShortcut ? "松开快捷键，再拖到设备上释放" : "AirClip · 拖到设备上松手发送"
        if count < targets.count { title += " · 其余设备请在主窗口选择" }
        addLabel(title, in: root, y: height - 36, size: 14, bold: true)
        if targets.isEmpty {
            addLabel("暂无在线设备，请先打开接收端", in: root, y: 40, size: 13)
        }
        let cellWidth = (width - 16) / CGFloat(columns)
        for (index, peer) in targets.prefix(count).enumerated() {
            let card = FileDropView(frame: NSRect(x: 13 + CGFloat(index % columns) * cellWidth,
                                                  y: 14 + CGFloat(rows - 1 - index / columns) * 88,
                                                  width: cellWidth - 10, height: 78))
            card.autoresizingMask = []
            card.wantsLayer = true
            card.layer?.cornerRadius = 12
            card.layer?.borderWidth = 1
            card.onHover = { [weak self] active in
                if let self = self, !self.openedByShortcut {
                    self.dragging = active
                }
            }
            card.enableCardAccent()
            card.onEnd = { [weak self, weak card] in
                guard let self = self, let card = card, card.window === self.panel else { return }
                self.cancelled = true
                self.hide()
            }
            card.destination = { [weak self, weak card] in
                guard let self, let card, card.window === self.panel, self.panel.isVisible else { return nil }
                return destinations.resolve(peer.id, in: self.devices())
            }
            card.onDrop = { [weak self] drop in
                guard let self = self else { return }
                if self.openedByShortcut {
                    self.acceptedFiles = true
                    self.onStatusChange?()
                }
                self.hide()
                self.onDrop(drop)
            }
            addLabel(peer.name, in: card, y: 39, size: 15, bold: true)
            let label = peer.available ? peer.platform : peer.prefersP2P ? "可尝试 P2P 直连" :
                peer.canStore == true ? "等待时可选公网暂存" :
                peer.lan ? "无局域网通道" : peer.presence + " · 等待 15 秒"
            addLabel("\(label) · \(peer.id.suffix(6))", in: card, y: 15, size: 12)
            root.addSubview(card)
        }
        panel.contentView = root
    }

    private func addLabel(_ text: String, in view: NSView, y: CGFloat, size: CGFloat, bold: Bool = false) {
        let field = NSTextField(labelWithString: text)
        field.frame = NSRect(x: 8, y: y, width: view.bounds.width - 16, height: 21)
        field.font = .systemFont(ofSize: size, weight: bold ? .semibold : .regular)
        field.textColor = bold ? .labelColor : .secondaryLabelColor
        field.lineBreakMode = .byTruncatingTail
        field.alignment = .center
        view.addSubview(field)
    }
}
