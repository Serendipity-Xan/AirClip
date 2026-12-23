import Foundation
import UserNotifications

@MainActor
private final class MockNotifications: NotificationDelivery {
    var checks = 0
    var result: ((Bool) -> Void)?
    var posts: [UNNotificationRequest] = []
    weak var delegate: UNUserNotificationCenterDelegate?

    func install(_ delegate: UNUserNotificationCenterDelegate) { self.delegate = delegate }
    func authorize(_ finish: @escaping (Bool) -> Void) {
        precondition(result == nil)
        checks += 1
        result = finish
    }
    func respond(_ allowed: Bool) {
        let finish = result!
        result = nil
        finish(allowed)
    }
    func submit(_ request: UNNotificationRequest) { posts.append(request) }
}

@main
struct NotificationTests {
    @MainActor static func main() {
        let center = MockNotifications()
        var time: TimeInterval = 0
        let service = TransferNotifications(delivery: center, now: { time })
        var clicks: [String?] = []
        service.install { clicks.append($0) }
        precondition(center.delegate === service && center.checks == 0)
        let a = UUID().uuidString, b = UUID().uuidString
        let privateData = "private-text /Users/test/sample airclip://pair?key=test"
        func transfer(_ phase: String, _ direction: String, _ id: String, _ hidden: Bool = true,
                      _ message: String? = nil) {
            service.transfer(phase: phase, direction: direction, message: message ?? privateData,
                             recordID: id, background: hidden)
        }
        transfer("success", "receive", a, false)
        transfer("success", "send", a)
        for phase in ["running", "paused", "cancelled", "unknown"] { transfer(phase, "receive", a) }
        service.failure(privateData, background: false)
        precondition(center.checks == 0)

        transfer("success", "receive", a)
        transfer("success", "receive", b)
        transfer("failed", "send", b)
        service.failure(privateData, background: true)
        service.failure("等待目标设备上线超时（15 秒），未发送", background: true)
        precondition(center.checks == 1 && center.posts.isEmpty)
        center.respond(true)
        precondition(center.posts.count == 3)
        let titles = center.posts.map { $0.content.title }
        precondition(titles == ["已收到新内容", "操作失败", "操作超时"])
        for request in center.posts {
            let content = request.content
            precondition(request.trigger == nil && content.userInfo.isEmpty && content.attachments.isEmpty)
            precondition(content.subtitle.isEmpty && content.body == "打开 AirClip 查看详情。")
            precondition(!request.identifier.contains("private") && !request.identifier.contains("pair"))
        }
        for request in center.posts {
            service.open(identifier: request.identifier, action: UNNotificationDefaultActionIdentifier)
        }
        precondition(clicks == [a, b, nil])
        service.open(identifier: center.posts[0].identifier, action: UNNotificationDismissActionIdentifier)
        service.open(identifier: "unknown." + a, action: UNNotificationDefaultActionIdentifier)
        service.open(identifier: "airclip.record." + privateData, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks.count == 3)

        time = 1
        transfer("success", "receive", b)
        precondition(center.checks == 1)
        time = 10
        transfer("failed", "send", b, true, "等待目标设备上线超时（15 秒），未发送")
        service.failure("超时", background: true)
        center.respond(true)
        precondition(center.posts.count == 4 && center.posts.last?.content.title == "操作超时")
        service.open(identifier: center.posts.last!.identifier, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks == [a, b, nil, b])

        transfer("success", "receive", a)
        center.respond(false)
        precondition(center.posts.count == 4)
        time = 20
        transfer("success", "receive", b)
        center.respond(true)
        precondition(center.posts.count == 5)
        service.open(identifier: center.posts.last!.identifier, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks == [a, b, nil, b, b])
        transfer("failed", "receive", privateData)
        center.respond(true)
        service.open(identifier: center.posts.last!.identifier, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks == [a, b, nil, b, b, nil])
        for hidden in [false, true] {
            service.transfer(phase: "success", direction: "receive", message: privateData,
                             recordID: a, background: hidden, clipboardFailed: true)
            precondition((center.result != nil) == hidden)
        }
        center.respond(true)
        precondition(center.posts.count == 7)
        let copy = center.posts.last!
        precondition(copy.identifier == "airclip.record." + a && copy.content.title == "剪贴板写入失败")
        precondition(copy.content.body == "打开 AirClip 查看详情。" && copy.content.userInfo.isEmpty)
        service.open(identifier: copy.identifier, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks == [a, b, nil, b, b, nil, a])
        service.invitation(background: false)
        precondition(center.result == nil)
        service.invitation(background: true)
        service.invitation(background: true)
        center.respond(true)
        let invitation = center.posts.last!
        precondition(center.posts.count == 8 && invitation.content.title == "有在线收件邀请，请尽快查看")
        precondition(invitation.content.userInfo.isEmpty && invitation.identifier.hasPrefix("airclip.status."))
        service.open(identifier: invitation.identifier, action: UNNotificationDefaultActionIdentifier)
        precondition(clicks == [a, b, nil, b, b, nil, a, nil])
        for _ in 0..<2 {
            service.transfer(phase: "success", direction: "receive", message: privateData,
                             recordID: a, background: true, clipboardPreserved: true)
        }
        center.respond(true)
        precondition(center.posts.count == 9 && center.posts.last?.content.title == "已收到，已保留本机剪贴板")
        print("Verified background notifications, private payloads, throttle, permission changes and click routing")
    }
}
