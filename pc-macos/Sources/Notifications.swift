import Foundation
import UserNotifications

@MainActor
protocol NotificationDelivery {
    func install(_ delegate: UNUserNotificationCenterDelegate)
    func authorize(_ finish: @escaping (Bool) -> Void)
    func submit(_ request: UNNotificationRequest)
}

@MainActor
private struct SystemNotifications: NotificationDelivery {
    func install(_ delegate: UNUserNotificationCenterDelegate) {
        UNUserNotificationCenter.current().delegate = delegate
    }

    // Check again after a settings change. Never prompt on launch or after denial.
    func authorize(_ finish: @escaping (Bool) -> Void) {
        let center = UNUserNotificationCenter.current()
        center.getNotificationSettings { settings in
            switch settings.authorizationStatus {
            case .notDetermined:
                UNUserNotificationCenter.current().requestAuthorization(options: [.alert]) { granted, _ in
                    DispatchQueue.main.async { finish(granted) }
                }
            case .authorized, .provisional:
                DispatchQueue.main.async { finish(true) }
            default:
                DispatchQueue.main.async { finish(false) }
            }
        }
    }

    func submit(_ request: UNNotificationRequest) {
        UNUserNotificationCenter.current().add(request, withCompletionHandler: nil)
    }
}

@MainActor
final class TransferNotifications: NSObject, UNUserNotificationCenterDelegate {
    private enum Kind: String {
        case invitation = "有在线收件邀请，请尽快查看"
        case received = "已收到新内容"
        case preserved = "已收到，已保留本机剪贴板"
        case clipboard = "剪贴板写入失败"
        case failure = "操作失败"
        case timeout = "操作超时"

        static func error(_ message: String?) -> Kind {
            message?.contains("超时") == true ? .timeout : .failure
        }
    }

    private let delivery: NotificationDelivery
    private let now: () -> TimeInterval
    private var onOpen: ((String?) -> Void)?
    private var last: [Kind: TimeInterval] = [:]
    private var pending: [(kind: Kind, record: UUID?)] = []

    init(delivery: NotificationDelivery? = nil,
         now: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }) {
        self.delivery = delivery ?? SystemNotifications()
        self.now = now
        super.init()
    }

    func install(_ onOpen: @escaping (String?) -> Void) {
        self.onOpen = onOpen
        delivery.install(self)
    }

    func transfer(phase: String?, direction: String?, message: String?, recordID: String?,
                  background: Bool, clipboardFailed: Bool = false, clipboardPreserved: Bool = false) {
        guard background else { return }
        if phase == "success", direction == "receive" {
            post(clipboardPreserved ? .preserved : clipboardFailed ? .clipboard : .received, recordID)
        } else if phase == "failed" {
            post(.error(message), recordID)
        }
    }

    func invitation(background: Bool) {
        if background { post(.invitation, nil) }
    }

    func failure(_ message: String, background: Bool) {
        if background { post(.error(message), nil) }
    }

    // One request per kind per burst, even while the permission sheet is open.
    // Keep the first journal UUID when the helper follows up with a generic error.
    private func post(_ kind: Kind, _ id: String?) {
        let t = now()
        if let previous = last[kind], t - previous < 3 { return }
        if pending.contains(where: { $0.kind == kind }) { return }
        pending.append((kind, id.flatMap { UUID(uuidString: $0) }))
        guard pending.count == 1 else { return }
        delivery.authorize { [weak self] granted in
            guard let self = self else { return }
            let batch = self.pending
            self.pending.removeAll()
            for notice in batch {
                self.last[notice.kind] = self.now()
                guard granted else { continue }
                // No file name, peer, path, clipboard body or helper error leaves the app.
                let identifier = notice.record.map { "airclip.record." + $0.uuidString }
                    ?? "airclip.status." + UUID().uuidString
                let content = UNMutableNotificationContent()
                content.title = notice.kind.rawValue
                content.body = "打开 AirClip 查看详情。"
                self.delivery.submit(UNNotificationRequest(identifier: identifier, content: content, trigger: nil))
            }
        }
    }

    func open(identifier: String, action: String) {
        guard action == UNNotificationDefaultActionIdentifier else { return }
        let parts = identifier.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3, parts[0] == "airclip", let id = UUID(uuidString: String(parts[2])) else { return }
        switch parts[1] {
        case "record": onOpen?(id.uuidString)
        case "status": onOpen?(nil)
        default: break
        }
    }

    // A menu-bar app may remain active after closing the last window.
    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
                                              willPresent notification: UNNotification,
                                              withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .list])
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
                                              didReceive response: UNNotificationResponse,
                                              withCompletionHandler completionHandler: @escaping () -> Void) {
        let identifier = response.notification.request.identifier
        let action = response.actionIdentifier
        DispatchQueue.main.async { [weak self] in
            self?.open(identifier: identifier, action: action)
            completionHandler()
        }
    }
}
