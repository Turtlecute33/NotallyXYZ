import AppKit
import Observation

/// Clipboard recording of one text note: each text that the user copies in another app goes to a
/// new line at the end of the note. The pasteboard sends no change notification, so a timer compares
/// `changeCount`, which reads no content. A copy that a password manager marks as concealed or
/// transient (nspasteboard.org) is not taken.
@MainActor @Observable
final class ClipboardRecorder {
    static let shared = ClipboardRecorder()

    /// The note that records, or nil.
    private(set) var noteID: String?
    @ObservationIgnored private var onText: ((String) -> Void)?
    @ObservationIgnored private var timer: Timer?
    @ObservationIgnored private var activity: NSObjectProtocol?
    @ObservationIgnored private var changeCount = 0
    @ObservationIgnored private var wasActive = false

    private static let privateTypes: Set<NSPasteboard.PasteboardType> = [
        .init("org.nspasteboard.ConcealedType"), .init("org.nspasteboard.TransientType"),
    ]

    func start(_ id: String, onText: @escaping (String) -> Void) {
        stop()
        noteID = id
        self.onText = onText
        changeCount = NSPasteboard.general.changeCount
        wasActive = NSApp.isActive
        // App Nap slows the timer down while the app is in the background, and copies get lost.
        activity = ProcessInfo.processInfo.beginActivity(options: .userInitiatedAllowingIdleSystemSleep,
                                                         reason: "Clipboard recording")
        let timer = Timer(timeInterval: 0.3, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.poll() }
        }
        RunLoop.main.add(timer, forMode: .common)
        self.timer = timer
    }

    /// Stops the recording. With `id`, only when that note records.
    func stop(_ id: String? = nil) {
        guard noteID != nil, id == nil || id == noteID else { return }
        timer?.invalidate()
        timer = nil
        if let activity { ProcessInfo.processInfo.endActivity(activity) }
        activity = nil
        onText = nil
        noteID = nil
    }

    private func poll() {
        let pasteboard = NSPasteboard.general
        let active = NSApp.isActive
        // A copy in this app (for example inside the note) does not go into the note.
        let copiedHere = wasActive && active
        wasActive = active
        guard pasteboard.changeCount != changeCount else { return }
        changeCount = pasteboard.changeCount
        guard !copiedHere, Self.privateTypes.isDisjoint(with: pasteboard.types ?? []),
              let text = pasteboard.string(forType: .string)?.trimmingCharacters(in: .whitespacesAndNewlines),
              !text.isEmpty else { return }
        onText?(text)
    }
}
