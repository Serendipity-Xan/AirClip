import Foundation

// Only local metadata survives a restart. Clipboard bodies, links and QR data
// never enter the journal. File operations resolve an opaque record ID here.
struct Record: Codable {
    let id, name, peer, target, kind, path, group, at: String
    let sending: Bool
    let size: Int64
    var state, note: String

    init(_ e: CoreEvent, group: String) {
        id = UUID().uuidString
        name = e.name ?? "未命名文件"
        peer = e.device ?? "未知设备"
        target = e.target ?? ""
        kind = e.kind ?? "file"
        path = e.path ?? ""
        self.group = group
        at = ISO8601DateFormatter().string(from: Date())
        sending = e.direction == "send"
        size = e.size ?? 0
        state = e.phase ?? "failed"
        note = e.message ?? ""
    }

    func row(group: String, canCopyText: Bool) -> Command {
        let file = !path.isEmpty && (sending || state == "success")
        return ["ID": id, "Name": name, "Peer": peer, "At": at, "Route": "lan", "Sending": sending,
                "Size": size, "State": state, "Note": note, "Kind": kind, "CanOpen": file,
                "CanCopy": file || canCopyText,
                "CanRetry": file && sending && state != "success" && group == self.group && !target.isEmpty]
    }
}

struct Journal {
    private(set) var records: [Record] = []
    private(set) var active: [String: CoreEvent] = [:]
    private var recentText: [String: String] = [:]
    private let file: URL?
    private let queue = DispatchQueue(label: "AirClip.history")
    var onFailure: (() -> Void)?

    init(folder: URL?) {
        file = folder?.appendingPathComponent("history.json")
        if let url = file, let data = try? Data(contentsOf: url),
           let saved = try? JSONDecoder().decode([Record].self, from: data) {
            records = Array(saved.prefix(200))
        }
    }

    mutating func update(_ event: CoreEvent, group: String) {
        guard let id = event.id, let phase = event.phase else { return }
        if phase == "running" || phase == "paused" {
            active[id] = event
        } else {
            active.removeValue(forKey: id)
            let record = Record(event, group: group)
            if record.kind == "text", let value = event.text, value.utf8.count <= 65536 {
                recentText[record.id] = value
            }
            records.insert(record, at: 0)
            if records.count > 200 { recentText.removeValue(forKey: records.removeLast().id) }
            save()
        }
    }

    mutating func interrupt(group: String) {
        guard !active.isEmpty else { return }
        for task in active.values {
            var record = Record(task, group: group)
            record.state = "failed"
            record.note = "服务中断，请先检查对方是否已收到"
            records.insert(record, at: 0)
        }
        active.removeAll()
        records = Array(records.prefix(200))
        let retained = Set(records.map(\.id))
        recentText = recentText.filter { retained.contains($0.key) }
        save()
    }

    mutating func forgetText() { recentText.removeAll() }

    mutating func clear() {
        records.removeAll()
        recentText.removeAll()
        save()
    }

    func text(_ id: String) -> String? { recentText[id] }

    private func save() {
        queue.async { [records, file, onFailure] in
            do {
                guard let file = file else { throw CocoaError(.fileNoSuchFile) }
                try JSONEncoder().encode(records).write(to: file, options: .atomic)
                try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
            } catch {
                DispatchQueue.main.async { onFailure?() }
            }
        }
    }

    func flush() { queue.sync {} }

    func rows(group: String) -> [Command] {
        records.map { $0.row(group: group, canCopyText: recentText[$0.id] != nil) }
    }

    var tasks: [Command] {
        active.keys.sorted().compactMap { id -> Command? in
            guard let e = active[id] else { return nil }
            return ["ID": id, "Name": e.name ?? "文件", "Peer": e.device ?? "", "State": e.phase ?? "running",
                    "Sending": e.direction == "send", "Route": "lan", "Size": e.size ?? 0, "Bytes": e.done ?? 0,
                    "Speed": e.speed ?? 0, "Note": e.message ?? "", "Cancellable": e.cancellable == true,
                    "Pausable": e.pausable == true, "RemotePaused": e.remotePaused == true]
        }
    }
}

struct Devices {
    private(set) var online: [Device] = []
    private(set) var known: [Device] = []
    private(set) var selected: String
    private(set) var preferred: String
    private(set) var group: String
    private let defaults: UserDefaults

    init(_ defaults: UserDefaults = .standard) {
        self.defaults = defaults
        preferred = defaults.string(forKey: "defaultTarget") ?? ""
        selected = preferred.isEmpty ? defaults.string(forKey: "lastTarget") ?? "" : preferred
        group = defaults.string(forKey: "group") ?? "initial"
        if let data = defaults.data(forKey: "known"), let list = try? JSONDecoder().decode([Device].self, from: data) {
            known = list
        }
    }

    var destination: Device? { online.first { $0.id == selected } }

    mutating func update(_ list: [Device]) {
        online = list
        let merged = list + known.filter { old in !list.contains { $0.id == old.id } }
        if merged != known {
            known = Array(merged.prefix(max(64, list.count)))
            defaults.set(try? JSONEncoder().encode(known), forKey: "known")
        }
        if selected.isEmpty && known.count == 1 && list.count == 1 { select(list[0].id) }
    }

    mutating func select(_ id: String, persist: Bool = false) {
        guard (persist && id.isEmpty) || known.contains(where: { $0.id == id }) else { return }
        if persist {
            preferred = id
            defaults.set(id, forKey: "defaultTarget")
        }
        if !id.isEmpty {
            selected = id
            defaults.set(id, forKey: "lastTarget")
        }
    }

    mutating func reset() {
        for key in ["known", "defaultTarget", "lastTarget"] { defaults.removeObject(forKey: key) }
        defaults.set(UUID().uuidString, forKey: "group")
        self = Devices(defaults)
    }

    var rows: [Command] {
        known.map { device in
            let live = online.contains { $0.id == device.id }
            return ["id": device.id, "name": device.name, "platform": device.platform, "lan": live,
                    "online": live, "available": live, "presence": live ? "局域网在线" : "离线"]
        }
    }
}
