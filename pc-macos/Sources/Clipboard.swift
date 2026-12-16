import AppKit
import ImageIO

enum Clipboard {
    case files([String]), text(String), image(Data), empty

    @MainActor static func read(allowFiles: Bool, board: NSPasteboard = .general) -> Clipboard {
        // Finder copies can also advertise a text path and an icon. Never
        // disclose those to a remote clipboard request.
        if board.types?.contains(.fileURL) == true {
            guard allowFiles,
                  let urls = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL],
                  !urls.isEmpty, urls.allSatisfy({ $0.isFileURL && !$0.hasDirectoryPath }) else { return .empty }
            return .files(urls.map(\.path))
        }
        if let image = board.data(forType: .png) ?? board.data(forType: .tiff) {
            return .image(image)
        }
        if let text = board.string(forType: .string), !text.isEmpty { return .text(text) }
        return .empty
    }

    // Encode on the helper's writer queue. Screenshots often arrive as TIFF.
    var payload: Command {
        switch self {
        case .files(let paths): return ["kind": "files", "paths": paths]
        case .text(let value): return ["kind": "text", "text": value]
        case .image(let data):
            let limit = 60 * 1024 * 1024
            if data.starts(with: [137, 80, 78, 71, 13, 10, 26, 10]) {
                guard data.count <= limit else { return ["kind": "empty"] }
                return ["kind": "image", "png": data.base64EncodedString()]
            }
            let png = NSMutableData()
            if let source = CGImageSourceCreateWithData(data as CFData, nil),
               let image = CGImageSourceCreateImageAtIndex(source, 0, nil),
               let output = CGImageDestinationCreateWithData(png as CFMutableData, "public.png" as CFString, 1, nil) {
                CGImageDestinationAddImage(output, image, nil)
                if CGImageDestinationFinalize(output), png.length <= limit {
                    return ["kind": "image", "png": (png as Data).base64EncodedString()]
                }
            }
            return ["kind": "empty"]
        case .empty: return ["kind": "empty"]
        }
    }

    @MainActor static func publish(_ event: CoreEvent, board: NSPasteboard = .general) -> Bool {
        let paths = event.paths ?? []
        let objects: [NSPasteboardWriting]
        switch event.kind {
        case "text":
            guard let text = event.text else { return false }
            objects = [text as NSString]
        case "image":
            guard let path = paths.first else { return false }
            if let image = NSImage(contentsOfFile: path), image.isValid {
                board.clearContents()
                if board.writeObjects([image]) { return true }
            }
            objects = [URL(fileURLWithPath: path) as NSURL]
        case "files":
            guard !paths.isEmpty else { return false }
            objects = paths.map { URL(fileURLWithPath: $0) as NSURL }
        default: return false
        }
        board.clearContents()
        return board.writeObjects(objects)
    }
}
