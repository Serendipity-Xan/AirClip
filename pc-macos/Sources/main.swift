import AppKit
import Darwin

@main
struct AirClip {
    @MainActor static func main() {
        let application = NSApplication.shared
        // Launch Services normally reuses the running app. Also serialize direct
        // executable launches before either instance can start a network helper.
        guard let folder = try? Core.supportFolder() else {
            let alert = NSAlert()
            alert.messageText = "无法创建 AirClip 数据目录，请检查本机权限。"
            alert.runModal()
            return
        }
        let lock = open(folder.appendingPathComponent("instance.lock").path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        guard lock >= 0, flock(lock, LOCK_EX | LOCK_NB) == 0 else {
            if let id = Bundle.main.bundleIdentifier {
                // Activation alone cannot restore a released window in a menu bar app.
                DistributedNotificationCenter.default().postNotificationName(AppDelegate.reopen,
                    object: id, userInfo: nil, deliverImmediately: true)
            }
            return
        }
        defer { close(lock) }
        let delegate = AppDelegate()
        application.delegate = delegate
        withExtendedLifetime(delegate) { application.run() }
    }
}
