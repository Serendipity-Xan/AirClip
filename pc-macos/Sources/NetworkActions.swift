import AppKit
import WebKit

// Keep only correlation metadata while a command is in flight. The form body
// (which can contain a token) goes straight to the helper's private pipe.
struct NetworkRequest {
    let op, requestID: String
    let groupEpoch, session: UInt64
    var secret: Bool { op == "showToken" || op == "generateToken" }
    var pairing: Bool { op == "pairURI" || op == "pairQR" }

    private struct Fields: Decodable {
        let serverURL, token, address: String?
        let sendLANOnly, disconnected: Bool?
        let mask, mb, hours: Int?
    }

    func command(id: String, target: String, value: String) -> Command? {
        var command: Command = ["op": op, "id": id, "groupEpoch": groupEpoch, "session": session]
        func fields() -> Fields? { try? JSONDecoder().decode(Fields.self, from: Data(value.utf8)) }
        switch op {
        case "rename", "alias":
            let name = value.trimmingCharacters(in: .whitespacesAndNewlines)
            guard (op == "alias" || !name.isEmpty), name.unicodeScalars.count <= 48,
                  name.rangeOfCharacter(from: .controlCharacters) == nil,
                  !name.lowercased().contains("airclip://pair") else { return nil }
            command["target"] = target
            command["text"] = name
        case "limits":
            guard let limits = try? JSONDecoder().decode([String: Int].self, from: Data(value.utf8)),
                  let port = limits["lanPort"], let days = limits["cacheDays"], let size = limits["cacheMB"] else { return nil }
            command["lanPort"] = port
            command["cacheDays"] = days
            command["cacheMB"] = size
        case "server":
            guard let input = fields(), let url = input.serverURL else { return nil }
            command["serverURL"] = url
            command["token"] = input.token ?? ""
            if let lan = input.sendLANOnly { command["sendLANOnly"] = lan }
            if let disconnected = input.disconnected { command["disconnected"] = disconnected }
        case "lanOnly":
            guard value == "true" || value == "false" else { return nil }
            command["sendLANOnly"] = value == "true"
        case "threads":
            guard let count = Int(value), (1...12).contains(count) else { return nil }
            command["relayMaxThreads"] = count
        case "route", "resolve", "address":
            guard !target.isEmpty, let input = fields() else { return nil }
            command["target"] = target
            if op != "address" {
                guard let mask = input.mask, (1...7).contains(mask) else { return nil }
                command["mask"] = mask
            }
            if op == "address" && input.address == nil { return nil }
            if op != "resolve", let address = input.address { command["address"] = address }
        case "vpsSet":
            guard let input = fields(), let mb = input.mb, let hours = input.hours,
                  mb >= 50, mb <= Int.max / (1024 * 1024),
                  hours >= 1, hours <= Int.max / 3_600_000_000_000 else { return nil }
            command["mb"] = mb
            command["hours"] = hours
        case "disconnect", "reconnect", "showToken", "generateToken", "vpsGet": break
        default: return nil
        }
        return command
    }

    func result(epoch: UInt64, session: UInt64, error: String = "") -> Command {
        ["requestID": requestID, "op": op, "groupEpoch": String(epoch), "session": String(session), "error": error]
    }
}

extension AppDelegate {
    func networkSnapshot() -> Command {
        let info = networkInfo
        // Explicit allowlist. Do not encode CoreEvent, even for a network update.
        return ["deviceID": info?.deviceID ?? "", "serverURL": info?.serverURL ?? "",
                "status": info?.status ?? "", "hasToken": info?.hasToken == true,
                "sendLANOnly": info?.sendLANOnly ?? true, "disconnected": info?.disconnected == true,
                "connected": info?.connected == true, "relayMaxThreads": info?.relayMaxThreads ?? 6,
                "session": info?.session.map { String($0) } ?? "",
                "groupEpoch": info?.groupEpoch.map { String($0) } ?? ""]
    }

    func resetNetworkRequests() {
        invalidatePhonePull(silently: true)
        networkRequests.removeAll()
        networkReceipts.removeAll()
    }

    func resetNetworkInfo(pairing: Bool = false) {
        // A token-changing save emits paired immediately before its receipt.
        networkRequests = networkRequests.filter { pairing && $0.value.op == "server" }
        networkReceipts.removeAll()
        phonePull = nil
        networkInfo = nil
        relayInvites.removeAll()
        setOutgoing(nil)
        clearSecrets()
    }

    func clearSecrets() {
        clearPairing()
        networkRequests = networkRequests.filter { !$0.value.secret }
        guard loaded else { return }
        web?.callAsyncJavaScript("window.airclipClearSecrets?.()", arguments: [:], in: nil, in: .page, completionHandler: nil)
    }

    private func reply(_ result: Command) {
        guard loaded else { return }
        web?.callAsyncJavaScript("window.airclipNetworkResult(result)", arguments: ["result": result],
                                 in: nil, in: .page, completionHandler: nil)
    }

    func networkAction(_ op: String, _ target: String, _ value: String, _ body: Command) {
        guard loaded, let requestID = body["requestID"] as? String, !requestID.isEmpty,
              let epoch = networkInfo?.groupEpoch, let session = networkInfo?.session else { return }
        let request = NetworkRequest(op: op, requestID: requestID, groupEpoch: epoch, session: session)
        guard state != nil, epoch == core.groupEpoch,
              body["groupEpoch"] as? String == String(epoch), body["session"] as? String == String(session) else {
            reply(request.result(epoch: epoch, session: session, error: "连接已变化，请重新打开设置。"))
            return
        }
        // The private ID cannot collide across page reloads, even when JS
        // restarts its request counter or an old helper response arrives late.
        let id = UUID().uuidString
        guard !["route", "resolve", "address", "alias"].contains(op) || devices.peer(target) != nil,
              let command = request.command(id: id, target: target, value: value) else {
            reply(request.result(epoch: epoch, session: session, error: "设备或设置无效，请检查后重试。"))
            return
        }
        if request.secret {
            guard !inBackground, !NSApp.isHidden else { return }
            networkRequests = networkRequests.filter { !$0.value.secret }
        }
        if ["server", "disconnect", "reconnect", "lanOnly"].contains(op) ||
            (phonePull?.target == target && ["route", "resolve", "address"].contains(op)) {
            invalidatePhonePull()
        }
        networkRequests[id] = request
        core.send(command)
    }

    func handleNetwork(_ event: CoreEvent) {
        guard let epoch = event.groupEpoch, epoch == core.groupEpoch, let session = event.session else { return }
        if event.event == "network" {
            guard session >= (networkInfo?.session ?? 0) else { return }
            if networkInfo?.session != session || event.connected != true || event.disconnected == true {
                relayInvites.removeAll()
                setOutgoing(nil)
            }
            if networkInfo?.session != session {
                invalidatePhonePull()
                clearSecrets()
                networkRequests = networkRequests.filter { $0.key == event.id || $0.value.session == session }
                networkReceipts.removeAll()
            }
            networkInfo = event
            if !qrReady { clearPairing() }
            if let id = event.id, let request = networkRequests[id], request.op == event.op {
                networkRequests.removeValue(forKey: id)
                networkReceipts.append(request.result(epoch: epoch, session: session))
            }
            render()
            return
        }
        guard let id = event.id, let request = networkRequests[id], request.op == event.op,
              request.groupEpoch == epoch, request.session == session, networkInfo?.session == session else { return }
        if request.pairing && event.event == "error" {
            networkRequests.removeValue(forKey: id)
            report("无法生成配对信息，请刷新后重试。", error: true)
            return
        }
        guard loaded else { return }
        var result = request.result(epoch: epoch, session: session)
        switch event.event {
        case "secret":
            guard request.secret, event.generated == (request.op == "generateToken"),
                  !inBackground, !NSApp.isHidden, let token = event.token else { return }
            result["token"] = token
            result["generated"] = event.generated
        case "vps":
            guard request.op == "vpsGet" || request.op == "vpsSet",
                  let mb = event.mb, let hours = event.hours else { return }
            result["mb"] = mb
            result["hours"] = hours
            result["totalBytes"] = event.totalBytes ?? 0
        case "error":
            result["error"] = event.message ?? "操作失败，请重试。"
        default: return
        }
        networkRequests.removeValue(forKey: id)
        reply(result)
    }

    func copyDeviceID(_ id: String, board: NSPasteboard = .general) {
        guard !id.isEmpty, id == networkInfo?.deviceID || devices.peer(id) != nil else {
            report("设备已变化，请重新选择。", error: true)
            return
        }
        board.clearContents()
        let copied = board.setString(id, forType: .string)
        report(copied ? "已复制设备 ID。" : "无法复制设备 ID。", error: !copied)
    }
}
