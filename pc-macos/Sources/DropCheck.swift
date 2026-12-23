import Foundation

// This is not a wait: no target, file metadata or storage choice is needed.
struct DropCheck {
    private(set) var id = ""
    private(set) var deadline = Date.distantPast

    mutating func update(_ event: CoreEvent, now: Date = Date()) -> Bool {
        guard event.event == "dropCheck", let key = event.id, !key.isEmpty else { return false }
        switch event.phase {
        case "checking":
            guard let ms = event.deadlineMs else { return false }
            let end = Date(timeIntervalSince1970: Double(ms) / 1000)
            guard end > now else { return false }
            id = key
            deadline = end
        case "ended" where key == id:
            self = DropCheck()
        default: return false
        }
        return true
    }

    func cancellation(_ key: String) -> Command? {
        guard !id.isEmpty, key == id else { return nil }
        return ["op": "cancelDropCheck", "id": key]
    }
}
