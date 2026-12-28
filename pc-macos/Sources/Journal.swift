import Foundation
import Darwin

// Only local metadata survives a restart. Clipboard bodies, links and QR data
// never enter the journal. File operations resolve an opaque record ID here.
struct Record: Codable {
    let id, name, peer, target, kind, path, group, at: String
    let sending: Bool
    let size: Int64
    // Optional so history written by earlier previews still decodes.
    let bytes: Int64?
    let route: String?
    // The helper salts the local batch handle per process, peer, direction and
    // group generation. Never infer a batch from filenames, peers or dates.
    let batch: String?
    let index, total: Int?
    var lanResume: String?
    var clipboardFailed, clipboardPreserved, unconfirmed, partial, saveFailed: Bool?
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
        bytes = e.done
        if let key = e.batch, !key.isEmpty, let count = e.total, count > 1,
           let position = e.index, (0..<count).contains(position) {
            batch = key
            index = position
            total = count
        } else {
            batch = nil
            index = nil
            total = nil
        }
        unconfirmed = e.unconfirmed
        lanResume = e.lanResume
        route = e.route == "" ? nil : e.route
        state = e.phase ?? "failed"
        note = e.message ?? ""
    }

    struct BatchKey: Hashable {
        let handle, group, target: String
        let sending: Bool
        let total: Int
    }

    var batchKey: BatchKey? {
        guard let batch, !batch.isEmpty, let total, total > 1, let index, (0..<total).contains(index) else { return nil }
        return BatchKey(handle: batch, group: group, target: target, sending: sending, total: total)
    }

    func canRetry(group: String) -> Bool {
        guard sending, group == self.group, !target.isEmpty, !path.isEmpty else { return false }
        if lanResume != nil { return state == "failed" }
        return unconfirmed != true && (state == "failed" || state == "cancelled")
    }

    var hasFile: Bool {
        !path.isEmpty && (sending || state == "success") &&
            ((clipboardFailed != true && clipboardPreserved != true) || FileManager.default.isReadableFile(atPath: path))
    }

    mutating func apply(_ result: Clipboard.AutoCopy, partial: Bool) {
        self.partial = partial
        if result == .saveFailed {
            saveFailed = true
            note = "已收到，但保存失败，请检查接收文件夹。"
        }
        clipboardFailed = result == .failed
        clipboardPreserved = result == .preserved
    }

    func clipboardNotice(canCopy: Bool) -> String {
        let prefix = partial == true ? "批次不完整，仅收到部分内容" : "已收到"
        let status = prefix + (clipboardPreserved == true ? "，已保留本机剪贴板。" : "，但剪贴板写入失败。")
        if canCopy { return status + "可在传输记录中重新复制。" }
        // The helper omits bodies above 64 KiB from history. Do not ask for
        // another network transfer when a local copy or a saved file exists.
        if !sending, kind == "text", path.isEmpty, max(size, bytes ?? 0) > 65536 {
            return status + "本次文本未保存，如仍需要，请对方重发。"
        }
        return status
    }

    func row(group: String, canCopyText: Bool) -> Command {
        let file = hasFile
        let canCopy = file || canCopyText
        let showNotice = clipboardFailed == true || clipboardPreserved == true
        let detail = partial == true ? "批次不完整，仅收到部分内容。" : note
        return ["ID": id, "Name": name, "Peer": peer, "At": at, "Route": route ?? "", "Sending": sending,
                "Bytes": bytes ?? 0,
                "Size": size, "State": state, "Note": showNotice ? clipboardNotice(canCopy: canCopy) : detail,
                "ClipboardFailed": clipboardFailed == true, "ClipboardPreserved": clipboardPreserved == true,
                "Unconfirmed": unconfirmed == true, "Kind": kind, "CanOpen": file,
                "CanCopy": canCopy,
                "CanRetry": canRetry(group: group), "CanResume": lanResume != nil]
    }
}

struct Journal {
    private(set) var records: [Record] = []
    private(set) var active: [String: CoreEvent] = [:]
    private(set) var revision: UInt64 = 0
    // Disk-only shadows protect active, unconfirmed LAN sends across app death.
    // History clearing must not erase them. No progress writes or session IDs.
    private var lanPending: [String: Record] = [:]
    private var recentText: [String: String] = [:]
    // Publication may precede transfer completion (single item), or follow it
    // (atomic batch). Only local IDs and outcomes survive between these events.
    private struct CopyResult {
        let outcome: Clipboard.AutoCopy
        let notify, partial: Bool
    }
    // Local transfer IDs only. Never persist pasteboard revisions or read its contents.
    private var receiveRevisions: [String: Int] = [:]
    private var earlyCopies: [String: CopyResult] = [:]
    // The helper serializes pipe frames. A high-water mark rejects replay even
    // after history eviction; recent IDs also guard legacy unsequenced frames.
    private var sequence: UInt64 = 0
    private var settled = Set<String>()
    private var previous = Set<String>()
    private mutating func settle(_ id: String) {
        if settled.count == 256 { previous = settled; settled.removeAll() }
        settled.insert(id)
    }
    // A batch can outlive its history rows. Keep metadata, never file contents,
    // and reject replacement of an already received file during the wait.
    private struct FileStamp: Equatable {
        let device: dev_t, inode: ino_t, size: off_t
        let modifiedSeconds, modifiedNanos: Int

        init?(_ path: String) {
            var info = stat()
            guard path.hasPrefix("/"), !path.contains("\0"), lstat(path, &info) == 0,
                  info.st_mode & S_IFMT == S_IFREG else { return nil }
            device = info.st_dev
            inode = info.st_ino
            size = info.st_size
            modifiedSeconds = info.st_mtimespec.tv_sec
            modifiedNanos = info.st_mtimespec.tv_nsec
        }
    }

    private struct PendingCopy {
        let uuid: String
        let batch, kind, path: String?
        let index: Int?
        let stamp: FileStamp?
    }
    private var waitingForCopy: [String: PendingCopy] = [:]
    // The LAN receiver can see a gap between two files. Retain display-only
    // completions while the batch is active and briefly across those gaps.
    private var completed: [String: [Int: Command]] = [:]
    private var lastBatch: String?
    private let file: URL?
    private let queue = DispatchQueue(label: "AirClip.history")
    var onFailure: (() -> Void)?

    init(folder: URL?) {
        file = folder?.appendingPathComponent("history.json")
        if let url = file, let data = try? Data(contentsOf: url),
           let saved = try? JSONDecoder().decode([Record].self, from: data) {
            records = Self.limited(saved)
        }
    }

    // Return only records ready to notify. A receipt awaiting an automatic
    // clipboard write is already visible but must not announce success yet.
    @discardableResult
    mutating func update(_ event: CoreEvent, group: String, boardRevision: () -> Int? = { nil }) -> Record? {
        guard let id = event.id, !id.isEmpty, let phase = event.phase,
              !settled.contains(id), !previous.contains(id), waitingForCopy[id] == nil else { return nil }
        if let number = event.transferSequence {
            guard number > sequence else { return nil }
            sequence = number
        }
        if let current = active[id] {
            if current.phase == "stored" && !["success", "failed", "cancelled"].contains(phase) { return nil }
            if phase == "queued" && current.phase != "queued" { return nil }
            if let target = current.target, let next = event.target, target != next { return nil }
            if let direction = current.direction, let next = event.direction, direction != next { return nil }
            if current.batch != event.batch || current.index != event.index || current.total != event.total { return nil }
        }
        switch phase {
        case "queued", "stored", "running", "paused":
            if active[id] == nil, lastBatch != event.batch {
                let live = Set(active.values.compactMap(\.batch))
                completed = completed.filter { $0.key == event.batch || live.contains($0.key) }
                lastBatch = event.batch
            }
            // Do not re-arm on progress, resume or a late terminal event.
            if active[id] == nil, event.direction == "receive", phase == "running",
               (event.done ?? 0) == 0, let value = boardRevision() {
                receiveRevisions[id] = value
            }
            if active[id] == nil, event.direction == "send", event.lanResume != nil {
                var pending = Record(event, group: group)
                pending.state = "failed"
                if event.lanPreflight == true {
                    pending.lanResume = nil
                    pending.unconfirmed = nil
                    pending.note = "尚未开始上传，可重新发送"
                } else {
                    pending.unconfirmed = true
                    pending.note = "局域网传输中断，请核对回执并续传"
                }
                lanPending[id] = pending
            }
            active[id] = event
            // Keep the completed slot while a possible retry is being verified.
            // The active row shadows it until the receiver reports the result.
            return nil
        case "success", "failed", "cancelled", "duplicate", "responded":
            settle(id)
            lanPending.removeValue(forKey: id)
            let started = active.removeValue(forKey: id) != nil
            let copied = earlyCopies.removeValue(forKey: id)
            defer { if waitingForCopy[id] == nil { receiveRevisions.removeValue(forKey: id) } }
            if phase == "duplicate" { return nil }
            if phase == "success", let batch = event.batch, !batch.isEmpty, (event.total ?? 1) > 1 {
                completed[batch, default: [:]][event.index ?? 0] = Self.taskRow(event, id: id, done: true)
                if completed[batch]?.count == event.total { completed.removeValue(forKey: batch) }
            }
            var record = Record(event, group: group)
            if phase == "success", event.direction == "receive" {
                if let copied {
                    record.apply(copied.outcome, partial: copied.partial)
                } else if event.awaitDelivery ?? (event.auto == true) {
                    if !started && event.auto == true && (event.total ?? 1) == 1 {
                        // A publish may already have been discarded before this orphan success.
                        record.apply(.preserved, partial: false)
                    } else {
                        waitingForCopy[id] = PendingCopy(uuid: record.id, batch: event.batch, kind: event.kind,
                            path: event.path, index: event.index, stamp: event.path.flatMap(FileStamp.init))
                    }
                }
            }
            if phase == "success", record.kind == "text", let value = event.text,
               value.utf8.count <= 65536, !value.lowercased().contains("airclip://pair") {
                recentText[record.id] = value
            }
            records.insert(record, at: 0)
            records = Self.limited(records)
            save()
            if phase == "success", copied?.notify == false { return nil }
            return waitingForCopy[id] == nil ? record : nil
        default: return nil
        }
    }

    func canPublish(ids: [String]) -> Bool {
        !ids.isEmpty && Set(ids).count == ids.count && ids.allSatisfy {
            waitingForCopy[$0] != nil || (active[$0]?.direction == "receive" && earlyCopies[$0] == nil)
        }
    }

    // The helper emits local IDs in batch-index order, including partial batches.
    // A malformed frame must not consume IDs belonging to another publication.
    func acceptsPublication(_ event: CoreEvent) -> Bool {
        guard let ids = event.ids, canPublish(ids: ids), let first = ids.first else { return false }
        let batch = waitingForCopy[first]?.batch ?? active[first]?.batch
        if ids.count > 1 && (batch ?? "").isEmpty { return false }
        let paths = event.paths ?? []
        var lastIndex = -1
        for (offset, id) in ids.enumerated() {
            let pending = waitingForCopy[id], task = active[id]
            guard (pending?.batch ?? task?.batch) == batch else { return false }
            if ids.count > 1 {
                guard let index = pending?.index ?? task?.index, index > lastIndex else { return false }
                lastIndex = index
            }
            let kind = pending?.kind ?? task?.kind
            switch event.kind {
            case "text":
                guard ids.count == 1, kind == "text", paths.isEmpty else { return false }
                if let uuid = pending?.uuid, let text = recentText[uuid], event.text != text { return false }
            case "image", "files":
                guard paths.count == ids.count, paths[offset].hasPrefix("/"), !paths[offset].contains("\0"),
                      event.kind != "image" || (ids.count == 1 && kind == "image"),
                      kind != "text" || ids.count > 1 else { return false }
                if let path = pending?.path ?? task?.path, !path.isEmpty, path != paths[offset] { return false }
            default: return false
            }
        }
        return true
    }

    func unchangedFiles(ids: [String]) -> Bool {
        ids.allSatisfy { id in
            guard let item = waitingForCopy[id], let path = item.path, !path.isEmpty else { return true }
            guard let stamp = item.stamp else { return false }
            return FileStamp(path) == stamp
        }
    }

    // Every item must still be pending and agree on one revision. This also
    // protects a batch when the user copies between two separate arrivals.
    func publicationRevision(ids: [String]) -> Int? {
        guard canPublish(ids: ids), let first = ids.first, let value = receiveRevisions[first],
              ids.allSatisfy({ receiveRevisions[$0] == value }) else { return nil }
        return value
    }

    mutating func published(ids: [String], result: Clipboard.AutoCopy, partial: Bool = false) -> [Record] {
        guard canPublish(ids: ids) else { return [] }
        var finished: [Record] = []
        var pending: [String] = []
        for id in ids {
            receiveRevisions.removeValue(forKey: id)
            if active[id]?.direction == "receive" {
                if earlyCopies[id] == nil { pending.append(id) }
            } else if let uuid = waitingForCopy.removeValue(forKey: id)?.uuid,
                      let index = records.firstIndex(where: { $0.id == uuid }) {
                records[index].apply(result, partial: partial)
                finished.append(records[index])
            }
        }
        // One announcement per publication, including mixed early/late batches.
        for id in pending where earlyCopies[id] == nil {
            earlyCopies[id] = CopyResult(outcome: result, notify: finished.isEmpty && id == pending.first, partial: partial)
        }
        if (partial || (result != .copied && result != .saved)) && !finished.isEmpty { save() }
        return finished
    }

    mutating func interrupt(group: String) {
        sequence = 0
        earlyCopies.removeAll()
        waitingForCopy.removeAll()
        receiveRevisions.removeAll()
        completed.removeAll()
        guard !active.isEmpty else { return }
        for (id, task) in active {
            settle(id)
            // The checkpoint may have promoted the shadow before the next
            // progress frame. Never roll it back based on a stale preflight.
            if task.lanPreflight == true, let pending = lanPending[id] {
                records.insert(pending, at: 0)
                continue
            }
            var record = Record(task, group: group)
            // The last progress frame can predate the server commit. Losing the
            // helper is not evidence that the receiver or spool rejected it.
            // Even an empty route and zero bytes may be a stale snapshot.
            if record.sending || task.phase == "stored" {
                record.unconfirmed = true
                record.note = "服务中断，请先检查对方是否已收到"
            }
            if record.note.isEmpty { record.note = "服务中断，请先检查对方是否已收到" }
            record.state = "failed"
            records.insert(record, at: 0)
        }
        active.removeAll()
        lanPending.removeAll()
        records = Self.limited(records)
        let retained = Set(records.map(\.id))
        recentText = recentText.filter { retained.contains($0.key) }
        save()
    }

    mutating func forgetText() {
        recentText.removeAll()
        // A late event from the old group must not re-arm or expose its text.
        for (id, task) in active where task.direction == "receive" {
            settle(id)
            active.removeValue(forKey: id)
        }
        waitingForCopy.removeAll()
        receiveRevisions.removeAll()
        earlyCopies.removeAll()
        completed.removeAll()
        lastBatch = nil
    }

    mutating func removeFailure(_ id: String, retried: Bool = false) {
        guard let index = records.firstIndex(where: { $0.id == id }) else { return }
        let state = records[index].state
        guard state == "failed" || (retried && state == "cancelled") else { return }
        records.remove(at: index)
        recentText.removeValue(forKey: id)
        save()
    }

    enum Scope: String { case one, batch, sent, received, failed, all }

    struct Review {
        let revision: UInt64
        let ids: Set<String>
        let title: String
    }

    // Resolve an opaque anchor natively. An absent/stale anchor must never
    // broaden a row or batch operation to the current tab or entire history.
    func review(_ scope: Scope, id: String = "") -> Review? {
        let matches: [Record], title: String
        switch scope {
        case .one, .batch:
            guard !id.isEmpty, let anchor = records.first(where: { $0.id == id }) else { return nil }
            let direction = anchor.sending ? "发送" : "接收"
            if scope == .one {
                matches = [anchor]
                title = "单条\(direction)记录「\(anchor.name)」"
            } else {
                guard let key = anchor.batchKey else { return nil }
                matches = records.filter { $0.batchKey == key }
                title = "「\(anchor.name)」所在\(direction)批次的现有记录"
            }
        case .sent, .received, .failed, .all:
            guard id.isEmpty else { return nil }
            switch scope {
            case .sent: matches = records.filter(\.sending); title = "发送记录（含失败和取消）"
            case .received: matches = records.filter { !$0.sending }; title = "接收记录（含失败和取消）"
            case .failed: matches = records.filter { $0.state == "failed" }; title = "失败记录（收发双向）"
            default: matches = records; title = "全部收发记录"
            }
        }
        guard !matches.isEmpty, Set(records.map(\.id)).count == records.count else { return nil }
        return Review(revision: revision, ids: Set(matches.map(\.id)), title: title)
    }

    // Serialize the reviewed index after any pending saves. Don't surrender
    // retry/text data or report success if the local index cannot be replaced.
    mutating func clear(_ review: Review, retrying: Set<String>) throws -> Bool {
        guard revision == review.revision, review.ids.isDisjoint(with: retrying) else { return false }
        let kept = records.filter { !review.ids.contains($0.id) }
        guard records.count - kept.count == review.ids.count else { return false }
        let snapshot = Array(lanPending.values) + kept
        try queue.sync { try Self.write(snapshot, to: file) }
        records = kept
        for id in review.ids { recentText.removeValue(forKey: id) }
        // Live tasks, progress slots, replay guards and pending delivery survive.
        revision &+= 1
        return true
    }

    func text(_ id: String) -> String? { recentText[id] }

    private static func limited(_ input: [Record]) -> [Record] {
        guard input.count > 200 else { return input }
        let rescue = input.filter { $0.lanResume != nil && $0.unconfirmed == true }
        var result: [Record] = []
        var seen = Set<String>()
        for record in rescue + input {
            if result.count == 200 || !seen.insert(record.id).inserted { continue }
            result.append(record)
        }
        return result
    }

    private static func write(_ records: [Record], to file: URL?) throws {
        guard let file else { throw CocoaError(.fileNoSuchFile) }
        try JSONEncoder().encode(records).write(to: file, options: .atomic)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
    }

    mutating func checkpointLAN(_ id: String, completion: @escaping (Bool) -> Void) {
        guard var pending = lanPending[id], let task = active[id], let key = task.lanResume, !key.isEmpty else { completion(false); return }
        pending.lanResume = key
        pending.unconfirmed = true
        pending.note = "局域网传输中断，请核对回执并续传"
        lanPending[id] = pending
        save(completion: completion)
    }

    private mutating func save(completion: ((Bool) -> Void)? = nil) {
        revision &+= 1
        let snapshot = Array(lanPending.values) + records
        queue.async { [file, onFailure] in
            do {
                try Self.write(snapshot, to: file)
                if let completion { DispatchQueue.main.async { completion(true) } }
            } catch {
                DispatchQueue.main.async { onFailure?(); completion?(false) }
            }
        }
    }

    func flush() { queue.sync {} }

    func rows(group: String) -> [Command] {
        var anchors: [Record.BatchKey: String] = [:]
        return records.map { record in
            var row = record.row(group: group, canCopyText: recentText[record.id] != nil)
            if let key = record.batchKey {
                if anchors[key] == nil { anchors[key] = record.id }
                row["Batch"] = anchors[key]
                row["Index"] = record.index
                row["Total"] = record.total
            }
            return row
        }
    }

    private static func taskRow(_ e: CoreEvent, id: String, done: Bool) -> Command {
        let route = e.route ?? ""
        return ["ID": id, "Name": e.name ?? "文件", "Peer": e.device ?? "", "State": done ? "done" : (e.phase ?? "running"),
                "Batch": e.batch ?? id, "Index": e.index ?? 0, "Total": e.total ?? 1,
                "Sending": e.direction == "send", "Route": route, "Size": e.size ?? 0, "Bytes": e.done ?? 0,
                "Speed": done ? 0 : (e.speed ?? 0), "Note": e.message ?? "", "Cancellable": !done && e.cancellable == true,
                "Pausable": !done && e.pausable == true, "RemotePaused": !done && e.remotePaused == true,
                "LocalPaused": !done && Self.locallyPaused(e), "WholePaused": !done && e.wholePaused == true]
    }

    var tasks: [Command] {
        var batches: [String: [Int: Command]] = [:]
        for (id, event) in active {
            let key = event.batch ?? id
            if batches[key] == nil { batches[key] = completed[key] ?? [:] }
            batches[key]?[event.index ?? 0] = Self.taskRow(event, id: id, done: false)
        }
        var rows: [Command] = []
        for key in batches.keys.sorted() {
            guard let batch = batches[key] else { continue }
            rows += batch.keys.sorted().compactMap { batch[$0] }
        }
        return rows
    }

    private static func locallyPaused(_ e: CoreEvent) -> Bool {
        e.localPaused ?? (e.phase == "paused" && e.remotePaused != true)
    }

    func control(_ op: String, id: String, value: String) -> Command? {
        guard ["pause", "resume", "cancel"].contains(op) else { return nil }
        func allowed(_ id: String, whole: Bool = false) -> Bool {
            guard let e = active[id], e.phase != "stored" else { return false }
            if op == "cancel" { return e.cancellable == true }
            guard e.phase != "queued" else { return false }
            if op == "resume" {
                return (e.pausable == true && Self.locallyPaused(e)) || (whole && e.wholePaused == true)
            }
            return e.pausable == true && e.remotePaused != true && e.phase == "running"
        }
        if !id.isEmpty { return value.isEmpty && allowed(id) ? ["op": op, "id": id] : nil }
        struct Selection: Decodable {
            let ids: [String]
            let whole: Bool
        }
        guard let selection = try? JSONDecoder().decode(Selection.self, from: Data(value.utf8)) else { return nil }
        // A bulk command represents one batch, never a union of batches.
        let tasks = selection.ids.compactMap { active[$0] }
        guard let first = tasks.first, tasks.allSatisfy({
            ($0.batch ?? $0.id) == (first.batch ?? first.id) && $0.direction == first.direction && $0.target == first.target
        }) else { return nil }
        let ids = Set(selection.ids.filter { allowed($0, whole: selection.whole) })
        guard !ids.isEmpty else { return nil }
        return ["op": op, "ids": ids.sorted(), "whole": selection.whole]
    }
}

struct Devices {
    private(set) var known: [Device] = []
    private(set) var selected = ""
    private(set) var preferred = ""
    private(set) var defaultPull = ""
    private(set) var group: String
    private let defaults: UserDefaults

    init(_ defaults: UserDefaults = .standard) {
        self.defaults = defaults
        group = defaults.string(forKey: "group") ?? "initial"
    }

    // The helper owns persisted peers. Migrate preview.2 only once, and never
    // elevate its last one-off selection into a permanent default.
    static func legacySettings(_ defaults: UserDefaults = .standard) -> Command {
        guard let data = defaults.data(forKey: "known"),
              let list = try? JSONDecoder().decode([Device].self, from: data) else { return [:] }
        let target = defaults.string(forKey: "defaultTarget") ?? ""
        return ["legacyDevices": list.map { ["id": $0.id, "name": $0.name, "platform": $0.platform] },
                "legacyTarget": target]
    }

    private func clearLegacy() {
        for key in ["known", "defaultTarget", "lastTarget"] where defaults.object(forKey: key) != nil {
            defaults.removeObject(forKey: key)
        }
    }

    private func display(_ device: Device) -> Device {
        guard let alias = device.alias, !alias.isEmpty else { return device }
        var row = device
        row.name = alias
        return row
    }

    var online: [Device] { known.filter { $0.hidden != true && $0.online == true }.map(display) }
    var targets: [Device] {
        known.filter { $0.hidden != true && ($0.online == true || $0.keep == true) }.map(display)
    }

    // Keep the pending destination reachable for another drop, even if it just went offline.
    func dropTargets(waitingFor id: String) -> [Device] {
        guard let pending = peer(id) else { return targets }
        return [pending] + targets.filter { $0.id != id }
    }

    func peer(_ id: String) -> Device? {
        guard !id.isEmpty else { return nil }
        return known.first { $0.id == id && $0.hidden != true }.map(display)
    }

    // A selected device can wait for discovery. Never substitute a live peer.
    var destination: Device? { peer(selected) }

    mutating func update(_ list: [Device], preferred target: String? = nil, defaultPull source: String = "") {
        guard let target = target else {
            // The helper stopped. Keep the selection for its next snapshot,
            // but prevent sends and edits until the group has been verified.
            known = []
            defaultPull = ""
            return
        }
        clearLegacy()
        known = list
        defaultPull = source
        if target != preferred {
            preferred = target
            if !target.isEmpty { selected = target }
        }
        if peer(selected) == nil { selected = "" }
    }

    mutating func select(_ id: String) {
        guard peer(id) != nil else { return }
        selected = id
    }

    mutating func reset(groupChanged: Bool = true) {
        clearLegacy()
        // Re-importing this group clears selection without invalidating its retry records.
        if groupChanged { defaults.set(UUID().uuidString, forKey: "group") }
        self = Devices(defaults)
    }

    var rows: [Command] {
        known.map { device in
            let live = device.online == true
            let lan = device.lan
            let server = device.serverOnline == true
            return ["id": device.id, "name": device.name, "platform": device.platform, "lan": lan,
                    "lanOnline": lan, "serverOnline": server, "address": device.address ?? "",
                    "pending": device.pending == true, "policyMask": device.policyMask ?? 0, "conflict": device.conflict ?? 0,
                    "alias": device.alias ?? "", "keep": device.keep == true, "hidden": device.hidden == true,
                    "mask": device.mask ?? 1, "blockedReason": device.blockedReason ?? "",
                    "canStore": device.canStore == true, "canDirect": device.canDirect == true && server,
                    "online": live, "available": device.available, "presence": device.presence,
                    "lastSeen": device.lastSeen ?? 0, "pullChanged": device.pullChanged == true,
                    "canDefaultPull": device.phoneAvailable && device.canDefaultPull == true,
                    "pullKey": device.phoneAvailable ? device.pullKey ?? "" : "", "canPull": device.phoneAvailable]
        }
    }
}
