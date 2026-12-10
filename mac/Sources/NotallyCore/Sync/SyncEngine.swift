import Foundation
import Observation

/// Pull, push, blobs and live updates (PROTOCOL.md §6–7). Runs on the main actor; only the
/// network waits are asynchronous, so local edits and remote changes never race.
@MainActor @Observable
public final class SyncEngine {
    public private(set) var isSyncing = false
    public private(set) var lastSync: Date?
    public private(set) var lastError: String?

    @ObservationIgnored public let api: APIClient
    @ObservationIgnored let store: NoteStore
    @ObservationIgnored private var again = false
    @ObservationIgnored private var scheduled: Task<Void, Never>?
    @ObservationIgnored private var live: Task<Void, Never>?
    /// Cancels the running sync or clean-up.
    @ObservationIgnored private var cancelRunning: (() -> Void)?
    @ObservationIgnored private var stopped = false
    /// Set by 401 and by 409 cursor_ahead (PROTOCOL.md §6–7). Another try does not help, and each 401
    /// counts as a failed login on the server. Automatic syncs and the live poll stop until the user
    /// syncs manually or connects again.
    @ObservationIgnored private(set) var halted = false
    /// Blobs that the server does not have, that are too large or that do not open: not downloaded
    /// again until the app becomes active again.
    @ObservationIgnored private var unavailableBlobs: Set<String> = []
    /// Blobs that the server refused as too large (413): not uploaded again until the next app start.
    @ObservationIgnored private(set) var refusedBlobs: Set<String> = []
    /// A push skipped a record that is too large for the server.
    @ObservationIgnored private var skippedTooLarge = false
    /// Time of the last check of all blobs (PROTOCOL.md §6, Blobs). Nil until the first one after an app start.
    @ObservationIgnored private var lastBlobCheck: Date?

    static let maxBatchBytes = 16 << 20
    static let maxBatchCount = 200
    /// Largest sealed record that the server accepts (PROTOCOL.md §6). It refuses the whole request
    /// for one larger record.
    static let maxRecordBytes = 8 << 20

    public init(store: NoteStore, api: APIClient) {
        self.store = store
        self.api = api
    }

    /// Debounced sync after local edits. A later call cancels only the wait, not a running sync.
    public func schedule(after seconds: Double = 2) {
        guard !halted else { return }
        scheduled?.cancel()
        scheduled = Task { [weak self] in
            try? await Task.sleep(for: .seconds(seconds))
            guard !Task.isCancelled, let self else { return }
            self.scheduled = nil
            await self.sync()
        }
    }

    /// `manual`: the user asked for it. A manual sync also tries once after a 401 or 409 (`halted`).
    public func sync(manual: Bool = false) async {
        if manual { halted = false }
        if isSyncing { again = true; return }
        guard !stopped, !halted else { return }
        isSyncing = true
        defer {
            isSyncing = false
            cancelRunning = nil
            // A sync asked for after the loop below ended, while this call still waited to resume.
            if again { schedule(after: 0) }
        }
        let task = Task {
            repeat {
                again = false
                do {
                    try await runOnce()
                    lastSync = Date()
                    lastError = nil
                } catch {
                    if Task.isCancelled { return }
                    lastError = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
                    if Self.halts(error) { halt(); return }
                }
            } while again
        }
        cancelRunning = task.cancel
        await task.value
    }

    /// 401 (the server does not know the key) and 409 cursor_ahead stop the sync (PROTOCOL.md §6–7).
    static func halts(_ error: Error) -> Bool {
        guard let error = error as? APIError else { return false }
        return error == .unauthorized || error == .http(409, "cursor_ahead")
    }

    private func halt() {
        halted = true
        stopLive()
    }

    /// For disconnect: cancels the running sync and every later one.
    public func stop() {
        stopped = true
        stopLive()
        scheduled?.cancel()
        scheduled = nil
        cancelRunning?()
    }

    func runOnce() async throws {
        skippedTooLarge = false
        try await pull()
        for _ in 0..<3 {
            guard try await push() else { break }
            try await pull()  // conflicts: merge, then push again
        }
        await downloadMissingBlobs()
        try store.local.pruneBlobs(keeping: store.referencedBlobIDs)
        // Blobs that the server lost are uploaded again: once after an app start, then once a day.
        if lastBlobCheck.map({ Date().timeIntervalSince($0) > 24 * 3600 }) ?? true, try !store.local.hasDirty() {
            try await uploadBlobs(ids: Array(store.referencedBlobIDs))
            lastBlobCheck = Date()
        }
        // Only now, so that the other records, downloads and clean-up are done.
        if skippedTooLarge { throw SyncError.noteTooLarge }
    }

    func pull() async throws {
        while true {
            let page = try await api.changes(since: store.local.cursor)
            try store.applyRemote(page.changes, cursor: page.seq)
            if !page.more { break }
        }
    }

    /// Returns true if the server reported conflicts.
    func push() async throws -> Bool {
        var dirty = try store.local.dirtyRecords().filter { !store.isHeldBack($0) }
        // Caches of older versions can hold a deletion of a record that the server never had: drop it.
        for record in dirty where record.deleted && record.seq == 0 {
            try store.local.deleteRow(kind: record.kind, id: record.id)
        }
        dirty.removeAll { $0.deleted && $0.seq == 0 }
        guard !dirty.isEmpty else { return false }
        // Deletions go first, before the blob uploads: they make the account smaller, so they also
        // go through when it is full (507) and the user deletes notes to make room.
        var conflict = try await send(dirty.filter(\.deleted))
        let updates = dirty.filter { !$0.deleted }
        try await uploadBlobs(of: updates)
        if try await send(updates) { conflict = true }
        return conflict
    }

    /// Sends `records` in batches. Returns true if the server reported conflicts.
    private func send(_ records: [LocalStore.Record]) async throws -> Bool {
        var conflict = false
        var batch: [LocalStore.Record] = []
        var changes: [OutgoingChange] = []
        var bytes = 0
        func flush() async throws {
            guard !batch.isEmpty else { return }
            let sent = batch
            let results = try await api.push(changes)
            batch = []
            changes = []
            bytes = 0
            try store.local.transaction {
                for result in results {
                    guard let record = sent.first(where: { $0.kind == result.kind && $0.id == result.id }) else { continue }
                    if result.conflict == true {
                        conflict = true
                    } else {
                        try store.local.markPushed(kind: record.kind, id: record.id, seq: result.seq, dirty: record.dirty,
                                                   pushed: record.deleted ? nil : record.sealed)
                    }
                }
                // The server gave these changes the next numbers after the cursor: no other device wrote
                // in between, and a pull would only return our own versions. The cursor skips them, so
                // that the live poll does not start a second sync for them.
                let cursor = store.local.cursor
                let ours = results.count == sent.count && zip(sent, results).enumerated().allSatisfy { i, pair in
                    pair.1.conflict != true && pair.1.kind == pair.0.kind && pair.1.id == pair.0.id
                        && pair.1.seq == cursor + Int64(i) + 1
                }
                if ours { try store.local.setCursor(cursor + Int64(results.count)) }
            }
        }
        for record in records {
            if !record.deleted && record.sealed == nil { continue }
            let data = record.deleted ? try store.sealTombstone(kind: record.kind, id: record.id) : record.sealed ?? Data()
            // The other records still sync. runOnce reports the error at the end.
            if data.count > Self.maxRecordBytes {
                skippedTooLarge = true
                continue
            }
            if !batch.isEmpty && (bytes + data.count > Self.maxBatchBytes || batch.count >= Self.maxBatchCount) {
                try await flush()
            }
            batch.append(record)
            changes.append(OutgoingChange(kind: record.kind, id: record.id, base: record.seq, data: data))
            bytes += data.count
        }
        try await flush()
        return conflict
    }

    /// Blobs are uploaded before the notes that reference them. Blobs of the pushed notes that the
    /// server lost (clean-up of another device) are uploaded again from the local cache. A new import
    /// that no note uses yet waits for its note.
    func uploadBlobs(of records: [LocalStore.Record]) async throws {
        let used = records.filter { $0.kind == "note" }.flatMap { store.notes[$0.id]?.allAttachmentNames ?? [] }
        try await uploadBlobs(ids: used.map(store.keys.blobID))
    }

    /// Uploads the blobs of `ids` that are on this Mac and that the server does not have.
    func uploadBlobs(ids: [String]) async throws {
        let ids = Array(Set(ids)).filter { store.local.hasBlob($0) && !refusedBlobs.contains($0) }
        var missing = Set<String>()
        for start in stride(from: 0, to: ids.count, by: 1000) {
            missing.formUnion(try await api.missingBlobs(Array(ids[start..<min(start + 1000, ids.count)])))
        }
        for id in ids {
            if missing.contains(id) {
                do {
                    try await api.putBlob(id: id, file: store.local.blobURL(id))
                } catch APIError.http(413, _) {
                    // Larger than the server allows: stays on this device only, and pending. It is tried
                    // again after the next app start, in case the server limit changed. When no note
                    // uses it for an hour, prune removes it.
                    refusedBlobs.insert(id)
                    continue
                }
            }
            try store.local.markUploaded(id)
        }
    }

    func downloadMissingBlobs() async {
        for id in store.referencedBlobIDs where !store.local.hasBlob(id) && !unavailableBlobs.contains(id) {
            let key = store.keys.encKey, ad = Seal.ad("blob", id)
            do {
                // Only a blob that opens is kept.
                try await api.getBlob(id: id, to: store.local.blobURL(id)) { try Seal.checkFile($0, key: key, ad: ad) }
                try store.local.addBlob(id, uploaded: true)
            } catch APIError.http(404, _), APIError.badResponse, is SealError {
                unavailableBlobs.insert(id)
            } catch {
                continue  // network error: retried on the next sync
            }
        }
    }

    // MARK: Live updates

    /// Long poll while the app is active. Backs off on errors.
    public func startLive() {
        guard live == nil, !stopped, !halted else { return }
        unavailableBlobs = []
        live = Task { [weak self] in
            var delay: Double = 5
            while !Task.isCancelled {
                guard let self else { return }
                // While a sync runs, the cursor does not move and the server answers each poll at once.
                if self.isSyncing { try? await Task.sleep(for: .seconds(1)); continue }
                do {
                    let page = try await self.api.changes(since: self.store.local.cursor, limit: 1, wait: 25)
                    // Our own push comes back too. Its sync moved the cursor past it, or a running sync
                    // does: then poll again after that sync, with the new cursor.
                    if page.changes.isEmpty || self.isSyncing
                        || page.changes.allSatisfy({ $0.seq <= self.store.local.cursor }) { delay = 5; continue }
                    // A separate task, so that stopLive() stops the poll but not a running sync.
                    await Task { await self.sync() }.value
                    if self.lastError != nil && !self.isSyncing {
                        // A failed sync does not move the cursor. Wait as after a failed poll.
                        try? await Task.sleep(for: .seconds(delay))
                        delay = min(delay * 2, 60)
                    } else {
                        delay = 5
                    }
                } catch {
                    if Task.isCancelled { return }
                    if Self.halts(error) {
                        self.lastError = (error as? LocalizedError)?.errorDescription
                        self.halt()
                        return
                    }
                    try? await Task.sleep(for: .seconds(delay))
                    delay = min(delay * 2, 60)
                }
            }
        }
    }

    public func stopLive() {
        live?.cancel()
        live = nil
    }

    // MARK: Server clean-up

    /// Deletes server blobs that no note references and that are older than `minAge` seconds (24 hours).
    /// Only after a full sync with nothing pending (PROTOCOL.md §6, Blobs). Never at the same time as a sync.
    public func removeUnusedServerBlobs(minAge: Int64 = 24 * 3600) async throws -> Int {
        while isSyncing { try await Task.sleep(for: .milliseconds(200)) }
        guard !stopped else { throw CancellationError() }
        isSyncing = true
        defer {
            isSyncing = false
            cancelRunning = nil
            if again { schedule(after: 0) }
        }
        let task = Task {
            try await runOnce()
            // A remote version held back for an editor can use blobs that no note in memory uses yet.
            guard try !store.local.hasDirty(), try store.local.pendingIDs().isEmpty else { return 0 }
            let referenced = store.referencedBlobIDs
            let (blobs, serverTime) = try await api.listBlobs()
            // `created` is server time. With the server clock, a wrong clock on this Mac cannot make a
            // new blob of another device look old.
            let cutoff = Int64((serverTime ?? Date()).timeIntervalSince1970) - minAge
            var removed = 0
            for blob in blobs where !referenced.contains(blob.id) && blob.created < cutoff {
                try await api.deleteBlob(id: blob.id)
                removed += 1
            }
            return removed
        }
        cancelRunning = task.cancel
        return try await task.value
    }
}

public enum SyncError: Error, LocalizedError {
    case noteTooLarge

    public var errorDescription: String? {
        "A note is larger than 8 MB and cannot sync. Make it shorter."
    }
}
