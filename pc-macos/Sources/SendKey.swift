import AppKit
import Carbon.HIToolbox

struct SendKey: Hashable {
    let name: String
    let code, mask: UInt32

    // Carbon takes physical key codes. Use the ANSI positions shown in settings.
    private static let codes: [String: Int] = [
        "A": kVK_ANSI_A, "B": kVK_ANSI_B, "C": kVK_ANSI_C, "D": kVK_ANSI_D,
        "E": kVK_ANSI_E, "F": kVK_ANSI_F, "G": kVK_ANSI_G, "H": kVK_ANSI_H,
        "I": kVK_ANSI_I, "J": kVK_ANSI_J, "K": kVK_ANSI_K, "L": kVK_ANSI_L,
        "M": kVK_ANSI_M, "N": kVK_ANSI_N, "O": kVK_ANSI_O, "P": kVK_ANSI_P,
        "Q": kVK_ANSI_Q, "R": kVK_ANSI_R, "S": kVK_ANSI_S, "T": kVK_ANSI_T,
        "U": kVK_ANSI_U, "V": kVK_ANSI_V, "W": kVK_ANSI_W, "X": kVK_ANSI_X,
        "Y": kVK_ANSI_Y, "Z": kVK_ANSI_Z, "0": kVK_ANSI_0, "1": kVK_ANSI_1,
        "2": kVK_ANSI_2, "3": kVK_ANSI_3, "4": kVK_ANSI_4, "5": kVK_ANSI_5,
        "6": kVK_ANSI_6, "7": kVK_ANSI_7, "8": kVK_ANSI_8, "9": kVK_ANSI_9,
        "F1": kVK_F1, "F2": kVK_F2, "F3": kVK_F3, "F4": kVK_F4, "F5": kVK_F5,
        "F6": kVK_F6, "F7": kVK_F7, "F8": kVK_F8, "F9": kVK_F9, "F10": kVK_F10,
        "F11": kVK_F11, "F12": kVK_F12
    ]

    @MainActor init?(_ raw: String) {
        var parts = raw.components(separatedBy: "+")
        guard let key = parts.popLast()?.trimmingCharacters(in: .whitespaces).uppercased(),
              let value = Self.codes[key], let flags = DropZone.modifiers(parts.joined(separator: "+")),
              flags != .shift else { return nil }
        // These application shortcuts are not necessarily reserved by Carbon.
        if flags == .command && ["A", "C", "V", "X", "Z", "W", "Q", "H", "M", "S", "N", "O", "P"].contains(key) { return nil }
        var tokens: [String] = []
        var bits = 0
        if flags.contains(.control) { tokens.append("Ctrl"); bits |= controlKey }
        if flags.contains(.shift) { tokens.append("Shift"); bits |= shiftKey }
        if flags.contains(.option) { tokens.append("Option"); bits |= optionKey }
        if flags.contains(.command) { tokens.append("Cmd"); bits |= cmdKey }
        name = (tokens + [key]).joined(separator: "+")
        mask = UInt32(bits)
        code = UInt32(value)
    }
}

@MainActor protocol KeyRegistry: AnyObject {
    func start(_ press: @escaping (UInt32, Bool) -> Void) -> Bool
    func register(_ key: SendKey, id: UInt32) -> Bool
    func unregister(_ id: UInt32)
    func stop()
}

// Register only the requested chords. No global key stream or Accessibility access.
@MainActor final class SystemKeys: KeyRegistry {
    private var handler: EventHandlerRef?
    private var refs: [UInt32: EventHotKeyRef] = [:]
    private var press: ((UInt32, Bool) -> Void)?

    func start(_ press: @escaping (UInt32, Bool) -> Void) -> Bool {
        self.press = press
        guard handler == nil else { return true }
        var events = [kEventHotKeyPressed, kEventHotKeyReleased].map {
            EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32($0))
        }
        return InstallEventHandler(GetApplicationEventTarget(), { _, event, context in
            var token = EventHotKeyID()
            guard let context = context, let event = event,
                  GetEventParameter(event, EventParamName(kEventParamDirectObject), EventParamType(typeEventHotKeyID),
                                    nil, numericCast(MemoryLayout<EventHotKeyID>.size), nil, &token) == noErr,
                  token.signature == 0x4169436C else { return OSStatus(eventNotHandledErr) }
            let owner = Unmanaged<SystemKeys>.fromOpaque(context).takeUnretainedValue()
            let id = token.id, down = GetEventKind(event) == UInt32(kEventHotKeyPressed)
            DispatchQueue.main.async { [weak owner] in owner?.press?(id, down) }
            return noErr
        }, 2, &events, Unmanaged.passUnretained(self).toOpaque(), &handler) == noErr
    }

    func register(_ key: SendKey, id: UInt32) -> Bool {
        var ref: EventHotKeyRef?
        let token = EventHotKeyID(signature: 0x4169436C, id: id)
        guard RegisterEventHotKey(key.code, key.mask, token, GetApplicationEventTarget(), 0, &ref) == noErr,
              let registered = ref else { return false }
        refs[id] = registered
        return true
    }

    func unregister(_ id: UInt32) {
        if let ref = refs.removeValue(forKey: id) { UnregisterEventHotKey(ref) }
    }

    func stop() {
        for id in Array(refs.keys) { unregister(id) }
        if let handler = handler { RemoveEventHandler(handler) }
        handler = nil
        press = nil
    }
}
