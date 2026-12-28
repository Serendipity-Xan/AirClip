import Foundation

@main
struct DropCheckTests {
    static func main() throws {
        var check = DropCheck()
        let now = Date(timeIntervalSince1970: 8)
        func apply(_ json: String) throws -> Bool {
            let event = try JSONDecoder().decode(CoreEvent.self, from: Data(json.utf8))
            return check.update(event, now: now)
        }
        let expired = try apply(#"{"event":"dropCheck","phase":"checking","id":"expired","deadlineMs":8000}"#)
        precondition(!expired && check.cancellation("") == nil)
        let started = try apply(#"{"event":"dropCheck","phase":"checking","id":"first","deadlineMs":15000}"#)
        precondition(started && check.deadline.timeIntervalSince(now) == 7)
        precondition(check.cancellation("first") as? [String: String] == ["op": "cancelDropCheck", "id": "first"])
        let wait = try apply(#"{"event":"waiting","id":"wait","storageOffer":"private","deadlineMs":15000}"#)
        precondition(!wait && check.cancellation("wait") == nil)
        let ended = try apply(#"{"event":"dropCheck","phase":"ended","id":"first"}"#)
        precondition(ended && check.id.isEmpty && check.cancellation("first") == nil)
        let next = try apply(#"{"event":"dropCheck","phase":"checking","id":"second","deadlineMs":20000}"#)
        let stale = try apply(#"{"event":"dropCheck","phase":"ended","id":"first"}"#)
        precondition(next && !stale && check.id == "second" && check.cancellation("first") == nil)
        print("Drop check controls passed")
    }
}
