import AppKit

extension Notification.Name {
    static let airClipAccentChanged = Notification.Name("AirClipAccentChanged")
}

// Keep the light/dark pairs in sync with macAccents in mac.js.
private let palette: [String: (light: Int, dark: Int)] = [
    "indigo": (0x465aa9, 0xb9c3ff), "violet": (0x6648b9, 0xcebdff),
    "teal": (0x006b61, 0x80d5c9), "green": (0x116d48, 0x83d9aa),
    "rose": (0xa92a47, 0xffb2be), "amber": (0x8c5000, 0xffb86b)
]

func airClipAccentKey() -> String {
    let key = UserDefaults.standard.string(forKey: "accent") ?? "indigo"
    return palette[key] == nil ? "indigo" : key
}

func setAirClipAccent(_ key: String) {
    guard palette[key] != nil else { return }
    UserDefaults.standard.set(key, forKey: "accent")
    NotificationCenter.default.post(name: .airClipAccentChanged, object: nil)
}

func airClipAccent() -> NSColor {
    let pair = palette[airClipAccentKey()]!
    return NSColor(name: nil) { appearance in
        let rgb = appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? pair.dark : pair.light
        return NSColor(srgbRed: CGFloat(rgb >> 16) / 255, green: CGFloat((rgb >> 8) & 255) / 255,
                       blue: CGFloat(rgb & 255) / 255, alpha: 1)
    }
}
