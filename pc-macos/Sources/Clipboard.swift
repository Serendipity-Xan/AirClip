import AppKit
import ImageIO

enum Clipboard {
    case files([String]), text(String), image(Data), empty, refused(String)

    @MainActor static func read(allowFiles: Bool, allowFolders: Bool = false,
                                board: NSPasteboard = .general) -> Clipboard {
        // Inspect every item before choosing a representation. Finder also
        // advertises text paths and icons, and protected items can be mixed in.
        let revision = board.changeCount
        let value = readSelection(allowFiles: allowFiles, allowFolders: allowFolders, board: board)
        return revision == board.changeCount ? value : .refused("unavailable")
    }

    @MainActor private static func readSelection(allowFiles: Bool, allowFolders: Bool,
                                                 board: NSPasteboard) -> Clipboard {
        let types = board.types ?? []
        let protected: Set<NSPasteboard.PasteboardType> = [
            .init("org.nspasteboard.ConcealedType"), .init("org.nspasteboard.TransientType")
        ]
        guard protected.isDisjoint(with: types) else { return .refused("unsupported") }
        if types.contains(.fileURL) || types.contains(NSPasteboard.PasteboardType("NSFilenamesPboardType")) {
            guard allowFiles else { return .refused("requester") }
            guard let urls = board.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL],
                  !urls.isEmpty, urls.count == board.pasteboardItems?.count else { return .refused("unavailable") }
            guard urls.allSatisfy({ url in
                let host = url.host ?? ""
                return url.isFileURL && (allowFolders || !url.hasDirectoryPath) && (host.isEmpty || host == "localhost")
            }) else { return .refused("unsupported") }
            return .files(urls.map(\.path))
        }
        // Check the text flavor first, even when the same item offers a preview.
        let text = board.string(forType: .string)
        if let value = text {
            let start = value.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            guard !start.contains("airclip://pair"), !start.hasPrefix("file://") else { return .refused("unsupported") }
        }
        // AppKit may return nil without identifying the cause. Never guess
        // that permission was denied or fall back to unrelated content.
        if types.contains(.string) && text == nil { return .refused("unavailable") }
        if types.contains(.png) || types.contains(.tiff) {
            guard let image = board.data(forType: .png) ?? board.data(forType: .tiff) else { return .refused("unavailable") }
            return .image(image)
        }
        if let value = text, !value.isEmpty { return .text(value) }
        return .empty
    }

    // Encode on the helper's writer queue. Screenshots often arrive as TIFF.
    var pullPayload: Command {
        if case .refused(let reason) = self { return ["kind": "error", "reason": reason] }
        let result = payload
        if case .image = self, result["kind"] as? String == "empty" {
            return ["kind": "error", "reason": "unsupported"]
        }
        return result
    }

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
        case .empty, .refused: return ["kind": "empty"]
        }
    }

    @MainActor static func publish(_ event: CoreEvent, board: NSPasteboard = .general) -> Bool {
        publish(kind: event.kind ?? "", paths: event.paths ?? [], text: event.text, board: board)
    }

    @MainActor static func publish(kind: String, paths: [String], text: String? = nil,
                                   board: NSPasteboard = .general) -> Bool {
        let objects: [NSPasteboardWriting]
        switch kind {
        case "text":
            guard let text = text else { return false }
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
