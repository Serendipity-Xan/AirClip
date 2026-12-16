import AppKit

// Exercise the real macOS pasteboard encodings on a private pasteboard.
// Never replace the user's clipboard, including when running tests locally.
@main
struct PasteboardTests {
    @MainActor static func main() throws {
        _ = NSApplication.shared
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        func message(_ fields: [String: Any]) throws -> CoreEvent {
            let data = try JSONSerialization.data(withJSONObject: fields)
            return try JSONDecoder().decode(CoreEvent.self, from: data)
        }
        let text = try message(["event": "publish", "kind": "text", "text": "Mac 互传\n第二行"])
        precondition(Clipboard.publish(text, board: board))
        let read = Clipboard.read(allowFiles: false, board: board)
        precondition(read.payload["text"] as? String == text.text)
        let icon = CommandLine.arguments[1]
        let image = try message(["event": "publish", "kind": "image", "paths": [icon]])
        precondition(Clipboard.publish(image, board: board))
        let data = Clipboard.read(allowFiles: false, board: board).payload["png"] as? String
        precondition(data?.hasPrefix("iVBORw0KGgo") == true)
        let paths = Array(CommandLine.arguments.dropFirst())
        let files = try message(["event": "publish", "kind": "files", "paths": paths])
        precondition(Clipboard.publish(files, board: board))
        precondition(Clipboard.read(allowFiles: true, board: board).payload["paths"] as? [String] == paths)
        precondition(Clipboard.read(allowFiles: false, board: board).payload["kind"] as? String == "empty")
        print("Passed AppKit text, image, and file list round trips")
    }
}
