import AppKit
import NotallyCore
import SwiftUI

enum Destination: Hashable {
    case notes, reminders, unlabeled, archived, deleted
    case label(String)

    var title: String {
        switch self {
        case .notes: return "Notes"
        case .reminders: return "Reminders"
        case .unlabeled: return "Unlabeled"
        case .archived: return "Archived"
        case .deleted: return "Deleted"
        case .label(let name): return name
        }
    }
}

enum SortBy: String, CaseIterable, Identifiable {
    case modified = "Modified date", created = "Creation date", title = "Title", color = "Color"
    var id: String { rawValue }
}

enum AppTheme: String, CaseIterable, Identifiable {
    case system, light, dark
    var id: String { rawValue }
    var title: String { rawValue.capitalized }

    /// nil follows the system.
    var appearance: NSAppearance? {
        switch self {
        case .system: return nil
        case .light: return NSAppearance(named: .aqua)
        case .dark: return NSAppearance(named: .darkAqua)
        }
    }
}

enum TextSize: String, CaseIterable, Identifiable {
    case small, normal = "default", large, extraLarge
    var id: String { rawValue }

    var title: String {
        switch self {
        case .small: return "Small"
        case .normal: return "Default"
        case .large: return "Large"
        case .extraLarge: return "Extra large"
        }
    }

    var scale: CGFloat {
        switch self {
        case .small: return 0.9
        case .normal: return 1
        case .large: return 1.15
        case .extraLarge: return 1.3
        }
    }

    static let key = "appearance.textSize"
    /// Read outside the main actor too (editor fonts).
    static var current: TextSize { TextSize(rawValue: UserDefaults.standard.string(forKey: key) ?? "") ?? .normal }
}

/// Smallest height of a card in the overview, with or without preview.
enum CardSize: String, CaseIterable, Identifiable {
    case fit, small, medium, large
    var id: String { rawValue }

    var title: String {
        switch self {
        case .fit: return "Fit content"
        case .small: return "Small"
        case .medium: return "Medium"
        case .large: return "Large"
        }
    }

    /// Points at the default text size.
    var minHeight: CGFloat {
        switch self {
        case .fit: return 0
        case .small: return 90
        case .medium: return 140
        case .large: return 200
        }
    }
}

@MainActor @Observable
final class AppModel {
    private(set) var store: NoteStore?
    private(set) var engine: SyncEngine?
    var destination: Destination = .notes { didSet { if oldValue != destination { path = [] } } }
    var path: [String] = []
    var search = ""
    var searchFocusRequest = 0
    /// New notes that are not saved yet (saved on the first content).
    var drafts: [String: Note] = [:]
    /// Editor text that the store refused when the editor closed (too long, write error).
    /// The editor opens again with it (NoteEditor), so that the text is not lost.
    var unsaved: [String: Note] = [:]
    /// Why the notes on this Mac did not open at launch. A new setup deletes them.
    private(set) var startupError: String?

    @ObservationIgnored private let defaults = UserDefaults.standard

    var serverURL = "" { didSet { defaults.set(serverURL, forKey: "serverURL") } }
    var sortBy: SortBy = .modified { didSet { defaults.set(sortBy.rawValue, forKey: "sortBy") } }
    var sortAscending = false { didSet { defaults.set(sortAscending, forKey: "sortAscending") } }
    var gridView = true { didSet { defaults.set(gridView, forKey: "gridView") } }
    var autoSortChecked = true { didSet { defaults.set(autoSortChecked, forKey: "autoSortChecked") } }

    // Appearance
    var theme: AppTheme = .system { didSet { defaults.set(theme.rawValue, forKey: "appearance.theme"); applyTheme() } }
    var textSize: TextSize = .normal { didSet { defaults.set(textSize.rawValue, forKey: TextSize.key) } }
    var showPreview = true { didSet { defaults.set(showPreview, forKey: "appearance.showPreview") } }
    var previewLines = 8 { didSet { defaults.set(previewLines, forKey: "appearance.previewLines") } }
    var previewItems = 4 { didSet { defaults.set(previewItems, forKey: "appearance.previewItems") } }
    var cardSize: CardSize = .fit { didSet { defaults.set(cardSize.rawValue, forKey: "appearance.cardSize") } }
    var showLabels = true { didSet { defaults.set(showLabels, forKey: "appearance.showLabels") } }
    var showImages = true { didSet { defaults.set(showImages, forKey: "appearance.showImages") } }
    var showDate = true { didSet { defaults.set(showDate, forKey: "appearance.showDate") } }

    @ObservationIgnored private var reminderTask: Task<Void, Never>?

    static var dataDirectory: URL {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("NotallyXYZ", isDirectory: true)
    }

    init() {
        defaults.register(defaults: [
            "gridView": true, "autoSortChecked": true, "appearance.showPreview": true, "appearance.previewLines": 8,
            "appearance.previewItems": 4, "appearance.showLabels": true, "appearance.showImages": true,
            "appearance.showDate": true,
        ])
        serverURL = defaults.string(forKey: "serverURL") ?? ""
        sortBy = SortBy(rawValue: defaults.string(forKey: "sortBy") ?? "") ?? .modified
        sortAscending = defaults.bool(forKey: "sortAscending")
        gridView = defaults.bool(forKey: "gridView")
        autoSortChecked = defaults.bool(forKey: "autoSortChecked")
        theme = AppTheme(rawValue: defaults.string(forKey: "appearance.theme") ?? "") ?? .system
        textSize = TextSize.current
        showPreview = defaults.bool(forKey: "appearance.showPreview")
        previewLines = min(10, max(1, defaults.integer(forKey: "appearance.previewLines")))
        previewItems = min(10, max(1, defaults.integer(forKey: "appearance.previewItems")))
        cardSize = CardSize(rawValue: defaults.string(forKey: "appearance.cardSize") ?? "") ?? .fit
        showLabels = defaults.bool(forKey: "appearance.showLabels")
        showImages = defaults.bool(forKey: "appearance.showImages")
        showDate = defaults.bool(forKey: "appearance.showDate")
        #if DEBUG
        // Screenshots and manual tests only; compiled out of release builds. The demo account stays
        // in memory and a temporary folder: it never touches the Keychain or the real local cache.
        let env = ProcessInfo.processInfo.environment
        if let server = env["NXYZ_DEMO_SERVER"].flatMap(APIClient.validate),
           let keys = env["NXYZ_DEMO_KEY"].flatMap({ try? SyncKeys.parse($0) }) {
            let demo = FileManager.default.temporaryDirectory.appendingPathComponent("NotallyXYZ-demo", isDirectory: true)
            try? FileManager.default.removeItem(at: demo)
            try? open(url: server, keys: keys, directory: demo)
            return
        }
        #endif
        guard let url = APIClient.validate(serverURL) else { return }
        if let raw = Keychain.load() {
            do { try open(url: url, keys: SyncKeys(raw: raw)) } catch {
                startupError = "The app cannot open the notes on this Mac: \((error as? LocalizedError)?.errorDescription ?? error.localizedDescription)"
            }
        } else if FileManager.default.fileExists(atPath: Self.dataDirectory.appendingPathComponent("cache.sqlite").path) {
            // Only a setup makes the cache, so this is a Keychain error and not a first start.
            startupError = "The app cannot read the sync key from the Keychain. Allow access and open the app again."
        }
    }

    var isConnected: Bool { store != nil }

    /// All windows, Settings included. NSApp is nil before launch; the delegate applies it again then.
    func applyTheme() { NSApp?.appearance = theme.appearance }

    private func open(url: URL, keys: SyncKeys, directory: URL? = nil) throws {
        let store = try NoteStore(directory: directory ?? Self.dataDirectory, keys: keys)
        let engine = SyncEngine(store: store, api: APIClient(baseURL: url, keys: keys))
        store.onLocalChange = { [weak engine] in engine?.schedule() }
        store.onNotesChanged = { [weak self] in self?.scheduleReminders() }
        self.store = store
        self.engine = engine
        scheduleReminders()
        Task { await engine.sync() }
        if NSApp?.isActive ?? true { engine.startLive() }
    }

    // MARK: Setup

    /// Creates the account with a new key. The key is kept only after `finishSetup`.
    func createAccount(server: String, invite: String) async throws -> SyncKeys {
        guard let url = APIClient.validate(server) else { throw APIError.insecureURL }
        let keys = SyncKeys.generate()
        _ = try await APIClient(baseURL: url, keys: keys).createAccount(invite: invite)
        return keys
    }

    func connect(server: String, keyText: String) async throws {
        guard let url = APIClient.validate(server) else { throw APIError.insecureURL }
        let keys = try SyncKeys.parse(keyText)
        _ = try await APIClient(baseURL: url, keys: keys).accountInfo()
        try finishSetup(server: url, keys: keys)
    }

    func finishSetup(server url: URL, keys: SyncKeys) throws {
        wipeLocalData()
        startupError = nil
        guard Keychain.save(keys.raw) else { throw CocoaError(.fileWriteNoPermission) }
        serverURL = url.absoluteString
        try open(url: url, keys: keys)
    }

    /// Removes the local cache and the key. Notes stay on the server and other devices.
    func disconnect() {
        engine?.stop()
        engine = nil
        reminderTask?.cancel()
        store = nil
        drafts = [:]
        unsaved = [:]
        path = []
        Keychain.delete()
        wipeLocalData()
        ImageCache.clear()
        ReminderScheduler.removeAll()
    }

    /// Deletes the account on the server, then disconnects: the notes on this Mac are deleted too.
    func deleteServerData() async throws {
        try await engine?.api.deleteAccount()
        disconnect()
    }

    private func wipeLocalData() {
        try? FileManager.default.removeItem(at: Self.dataDirectory)
        TempFiles.cleanUp()
    }

    // MARK: Notes

    func note(_ id: String) -> Note? { store?.notes[id] ?? drafts[id] }

    func newNote(_ type: NoteType) {
        guard let store else { return }
        var labels: [String] = []
        if case .label(let name) = destination { labels = [name] }
        if ![.notes, .unlabeled].contains(destination), labels.isEmpty { destination = .notes }
        let note = store.create(type, labels: labels)
        drafts[note.id] = note
        path = [note.id]
    }

    func save(_ note: Note) {
        guard let store else { return }
        if drafts[note.id] != nil, note.isEmpty { drafts[note.id] = note; return }
        store.save(note)
        // A draft stays until the store has the note: the save can be refused (too long, write error).
        if store.notes[note.id] != nil { drafts[note.id] = nil }
    }

    /// Like NotallyX: a note left empty is removed when the editor closes.
    func closeEditor(_ id: String) {
        drafts[id] = nil
        if let note = store?.notes[id], note.isEmpty { store?.deleteForever(id) }
        store?.editorClosed(id)  // merges a remote version that arrived meanwhile
    }

    func openNote(_ id: String) {
        guard let note = store?.notes[id] else { return }
        switch note.folder {
        case .notes: if destination != .notes && destination != .reminders && destination != .unlabeled { destination = .notes }
        case .archived: destination = .archived
        case .deleted: destination = .deleted
        }
        path = [id]
    }

    /// Also after a 401 or 409 stopped the sync: one more try, and live updates again if it works.
    func syncNow() {
        guard let engine else { return }
        Task {
            await engine.sync(manual: true)
            if NSApp?.isActive ?? true { engine.startLive() }
        }
    }

    // MARK: Lifecycle

    func becameActive() {
        guard let engine else { return }
        engine.startLive()
        Task { await engine.sync() }
        scheduleReminders()
    }

    func resignedActive() { engine?.stopLive() }

    /// After changes, and again before the scheduled notifications run out (at most 1 hour).
    private func scheduleReminders() {
        reminderTask?.cancel()
        reminderTask = Task { [weak self] in
            try? await Task.sleep(for: .seconds(1))
            while !Task.isCancelled, let notes = self?.store?.notes.values {
                let last = ReminderScheduler.reschedule(Array(notes))
                let wait = min(max((last?.timeIntervalSinceNow ?? .infinity) - 60, 60), 3600)
                try? await Task.sleep(for: .seconds(wait))
            }
        }
    }
}
