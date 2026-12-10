import Foundation
import Testing

@testable import NotallyCore

/// Rules agreed with the Android client (echo suppression, open editors, first-pull linking).
extension SyncTests {
    func withAccount(server environment: [String: String] = [:], _ body: (SyncKeys) async throws -> Void) async throws {
        let server = try TestServer(environment: environment)
        defer { server.stop() }
        try await server.waitUntilReady()
        let keys = SyncKeys.generate()
        #expect(try await APIClient(baseURL: TestServer.url, keys: keys).createAccount(invite: TestServer.invite))
        try await body(keys)
    }

    @Test func deletedNoteDoesNotComeBack() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Short-lived"
            a.store.save(note)
            try await sync(a)  // pushed; A's cursor is still behind its own push
            a.store.deleteForever(note.id)
            try await sync(a)  // the pull returns the old version first: it must not resurrect the note
            try await sync(a)
            #expect(a.store.notes[note.id] == nil)
            try await sync(b)
            #expect(b.store.notes[note.id] == nil)
        }
    }

    @Test func deletionThatDoesNotOpenIsRepaired() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            a.store.createLabel("Work")
            var note = a.store.create(.note)
            note.title = "Keep me"
            a.store.save(note)
            try await sync(a)

            // Someone with the bearer token writes deletions whose data does not open.
            let api = APIClient(baseURL: TestServer.url, keys: keys)
            let seqs = Dictionary(uniqueKeysWithValues: try await api.changes(since: 0).changes.map { ($0.id, $0.seq) })
            let labelID = keys.labelID("Work")
            let garbage = Data(repeating: 1, count: 400)
            _ = try await api.push([
                OutgoingChange(kind: "note", id: note.id, base: seqs[note.id]!, data: garbage),
                OutgoingChange(kind: "label", id: labelID, base: seqs[labelID]!, data: garbage),
            ])
            try await sync(a)
            #expect(a.store.notes[note.id]?.title == "Keep me")
            #expect(a.store.sortedLabels.map(\.value) == ["Work"])

            // A pushed both records again: a new device gets them.
            let c = try client(keys)
            defer { try? FileManager.default.removeItem(at: c.dir) }
            try await sync(c)
            #expect(c.store.notes[note.id]?.title == "Keep me")
            #expect(c.store.sortedLabels.map(\.value) == ["Work"])
        }
    }

    @Test func changeWithoutSealedDataIsNotADeletion() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            var note = a.store.create(.note)
            note.title = "Keep me"
            a.store.save(note)
            var gone = a.store.create(.note)
            gone.title = "Gone"
            a.store.save(gone)
            try await sync(a)
            let cursor = a.store.local.cursor

            // A malicious server sends changes without sealed data (the `deleted` flag is not read).
            try a.store.applyRemote([RemoteChange(kind: "note", id: note.id, seq: 1000, data: nil)], cursor: cursor)
            try a.store.applyRemote([RemoteChange(kind: "note", id: note.id, seq: 1001, data: nil)], cursor: cursor)
            #expect(a.store.notes[note.id]?.title == "Keep me")
            let row = try a.store.local.record(kind: "note", id: note.id)
            #expect(row?.seq == 1001 && (row?.dirty ?? 0) > 0)  // pushed again on top of the forged change

            // An authentic tombstone deletes.
            let tombstone = try a.store.sealTombstone(kind: "note", id: gone.id)
            try a.store.applyRemote([RemoteChange(kind: "note", id: gone.id, seq: 1002, data: tombstone)], cursor: cursor)
            #expect(a.store.notes[gone.id] == nil)
            #expect(a.store.notes[note.id] != nil)
        }
    }

    @Test func openEditorDefersRemoteChanges() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Shared"
            note.body = "v1"
            a.store.save(note)
            try await sync(a)
            try await sync(b)

            b.store.editorOpened(note.id)
            b.store.editorOpened(note.id)  // the same note in a second window
            var fromA = a.store.notes[note.id]!
            fromA.color = "#FFCC80"
            a.store.save(fromA)
            try await sync(a)
            try await sync(b)
            #expect(b.store.notes[note.id]?.color == NoteColor.defaultValue)  // held back

            var fromB = b.store.notes[note.id]!
            fromB.body = "v2 from B"
            b.store.save(fromB)
            try await sync(b)  // not pushed while a remote version waits
            try await sync(a)
            #expect(a.store.notes[note.id]?.body == "v1")

            b.store.editorClosed(note.id)  // the other window is still open
            #expect(b.store.notes[note.id]?.color == NoteColor.defaultValue)  // still held back
            b.store.editorClosed(note.id)  // three-way merge: A's color + B's body
            #expect(b.store.notes[note.id]?.color == "#FFCC80")
            #expect(b.store.notes[note.id]?.body == "v2 from B")
            try await sync(b)
            try await sync(a)
            for c in [a, b] {
                #expect(c.store.notes.count == 1)
                #expect(c.store.notes[note.id]?.color == "#FFCC80")
                #expect(c.store.notes[note.id]?.body == "v2 from B")
            }
        }
    }

    @Test func firstPullDoesNotLinkDifferentAttachments() async throws {
        try await withAccount { keys in
            let a = try client(keys), d = try client(keys)
            defer { [a.dir, d.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var memo = a.store.create(.note, labels: ["Voice"])  // an Android voice memo: no title, no text
            memo.audios = [Audio(name: "memo.m4a", duration: 3000, timestamp: 1)]
            memo.reminders = [Reminder(id: 0, dateTime: Note.now() + 3_600_000, repetition: nil)]
            a.store.save(memo)
            try await sync(a)

            var photo = d.store.create(.note)
            photo.images = [FileAttachment(localName: "p.jpg", originalName: "p.jpg", mimeType: "image/jpeg")]
            d.store.save(photo)
            try await sync(d)
            try await sync(a)
            for c in [a, d] {
                #expect(c.store.notes.count == 2)
                #expect(c.store.notes[memo.id]?.audios == memo.audios)
                #expect(c.store.notes[memo.id]?.labels == ["Voice"] && c.store.notes[memo.id]?.reminders == memo.reminders)
                #expect(c.store.notes[memo.id]?.images == [])
                #expect(c.store.notes[photo.id]?.images == photo.images)
            }
        }
    }

    @Test func deletionOfUnsyncedRecordIsNotSent() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            var note = a.store.create(.note)
            note.title = "Never synced"
            a.store.save(note)
            a.store.createLabel("Gone")
            a.store.deleteForever(note.id)
            a.store.deleteLabel("Gone")
            #expect(try a.store.local.record(kind: "note", id: note.id) == nil)
            #expect(try !a.store.local.hasDirty())
            try await sync(a)
            #expect(try await a.engine.api.changes(since: 0).changes.isEmpty)

            // Deleted while its first push was on the way: the deletion is pushed after it.
            try a.store.local.markPushed(kind: "note", id: note.id, seq: 7, dirty: 1, pushed: Data([1]))
            let row = try #require(try a.store.local.record(kind: "note", id: note.id))
            #expect(row.deleted && row.seq == 7 && row.dirty > 0)
        }
    }

    @Test func cleanEditorMergesWaitingVersion() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Shared"
            a.store.save(note)
            try await sync(a)
            try await sync(b)

            b.store.editorOpened(note.id)
            var fromA = a.store.notes[note.id]!
            fromA.color = "#FFCC80"
            a.store.save(fromA)
            try await sync(a)
            try await sync(b)
            #expect(b.store.waiting == [note.id])
            var fromB = b.store.notes[note.id]!
            fromB.body = "typed on B"
            b.store.save(fromB)  // the editor's autosave, then it has no unsaved changes
            b.store.mergeWaiting(note.id)
            #expect(b.store.waiting.isEmpty)
            #expect(b.store.notes[note.id]?.color == "#FFCC80" && b.store.notes[note.id]?.body == "typed on B")
            try await sync(b)  // pushed while the editor is still open
            try await sync(a)
            #expect(a.store.notes[note.id]?.body == "typed on B")
            b.store.editorClosed(note.id)
        }
    }

    @Test func cursorAheadStopsSyncAndCleanUp() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            try a.store.local.setCursor(1000)  // as after a restore of an older server backup
            await a.engine.sync()
            #expect(a.engine.lastError?.hasPrefix("The server has older data than this Mac.") == true)
            await #expect(throws: APIError.http(409, "cursor_ahead")) { _ = try await a.engine.removeUnusedServerBlobs() }

            // Stopped: no automatic sync and no live poll until the user syncs.
            #expect(a.engine.halted)
            try a.store.local.setCursor(0)  // as after the server got its data back
            a.engine.schedule(after: 0)
            await a.engine.sync()
            #expect(a.engine.lastSync == nil)
            await a.engine.sync(manual: true)
            #expect(!a.engine.halted && a.engine.lastError == nil && a.engine.lastSync != nil)
        }
    }

    @Test func unknownKeyStopsSync() async throws {
        try await withAccount { _ in
            let stranger = try client(.generate())  // as after another device deleted the account
            defer { try? FileManager.default.removeItem(at: stranger.dir) }
            await stranger.engine.sync()
            #expect(stranger.engine.lastError == APIError.unauthorized.errorDescription)
            #expect(stranger.engine.halted)
        }
    }

    @Test func ownPushMovesTheCursor() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Mine"
            a.store.save(note)
            try await sync(a)
            // The live poll does not start a second sync for the own push.
            #expect(a.store.local.cursor == (try a.store.local.record(kind: "note", id: note.id))?.seq)

            // Another device writes between the pull and the push: the cursor stays, the pull gets it.
            var other = b.store.create(.note)
            other.title = "Other"
            b.store.save(other)
            try await sync(b)
            var next = a.store.create(.note)
            next.title = "Next"
            a.store.save(next)
            let before = a.store.local.cursor
            _ = try await a.engine.push()
            #expect(a.store.local.cursor == before)
            try await sync(a)
            #expect(a.store.notes[other.id]?.title == "Other")
            #expect(a.store.local.cursor == (try a.store.local.record(kind: "note", id: next.id))?.seq)
        }
    }

    @Test func firstPullDoesNotLinkNoteOpenInEditor() async throws {
        try await withAccount { keys in
            let a = try client(keys), d = try client(keys)
            defer { [a.dir, d.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Same"
            a.store.save(note)
            try await sync(a)

            var twin = d.store.create(.note)
            twin.title = "Same"
            d.store.save(twin)
            d.store.editorOpened(twin.id)
            try await sync(d)
            #expect(d.store.notes.count == 2 && d.store.notes[twin.id]?.title == "Same")
            d.store.editorClosed(twin.id)
        }
    }

    @Test func cleanUpKeepsBlobOfHeldBackVersion() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note)
            note.title = "Photo"
            a.store.save(note)
            try await sync(a)
            try await sync(b)

            b.store.editorOpened(note.id)
            let file = a.dir.appendingPathComponent("p.jpg")
            try Data(repeating: 7, count: 1000).write(to: file)
            var withImage = try #require(a.store.notes[note.id])
            withImage.images = [try await a.store.importAttachment(from: file, mimeType: "image/jpeg")]
            a.store.save(withImage)
            try await sync(a)
            try await sync(b)
            #expect(b.store.waiting == [note.id])  // the notes of B do not use the image yet
            let id = keys.blobID(withImage.images[0].localName)
            #expect(try await b.engine.api.listBlobs().serverTime != nil)
            // minAge < 0: every blob counts as old.
            #expect(try await b.engine.removeUnusedServerBlobs(minAge: -60) == 0)
            #expect(try await b.engine.api.missingBlobs([id]).isEmpty)
            b.store.editorClosed(note.id)
            #expect(try await b.engine.removeUnusedServerBlobs(minAge: -60) == 0)  // used now
            #expect(try await b.engine.api.missingBlobs([id]).isEmpty)
        }
    }

    @Test func noteTooLargeForServerDoesNotBlockOthers() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var huge = a.store.create(.list)
            huge.title = "Huge"
            huge.items = (0..<60_000).map { ListItem(body: String(repeating: "x", count: 100), order: $0) }
            a.store.save(huge)
            var small = a.store.create(.note)
            small.title = "Small"
            a.store.save(small)
            await a.engine.sync()
            #expect(a.engine.lastError == SyncError.noteTooLarge.errorDescription)
            try await sync(b)
            #expect(b.store.notes[small.id]?.title == "Small" && b.store.notes[huge.id] == nil)
        }
    }

    @Test func deletionGetsThroughWhenAccountIsFull() async throws {
        try await withAccount(server: ["MAX_ACCOUNT_MB": "1"]) { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var old = a.store.create(.note)
            old.title = "Old"
            a.store.save(old)
            try await sync(a)
            try await sync(b)
            #expect(b.store.notes[old.id] != nil)

            // The user deletes a note to make room, while a new attachment does not fit.
            a.store.deleteForever(old.id)
            let file = a.dir.appendingPathComponent("big.bin")
            try Data(count: 3 << 19).write(to: file)
            var big = a.store.create(.note)
            big.files = [try await a.store.importAttachment(from: file, mimeType: "application/octet-stream")]
            a.store.save(big)
            await a.engine.sync()
            #expect(a.engine.lastError == APIError.http(507, "quota_exceeded").errorDescription)
            try await sync(b)
            #expect(b.store.notes[old.id] == nil)
        }
    }

    @Test func firstPullLinksIdenticalNote() async throws {
        try await withAccount { keys in
            let a = try client(keys), d = try client(keys)
            defer { [a.dir, d.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.list)
            note.title = "Groceries"
            note.items = ListOps.normalized([ListItem(body: "Milk")], autoSort: true)
            a.store.save(note)
            try await sync(a)

            var twin = d.store.create(.list, labels: ["Home"])
            twin.title = "Groceries"
            twin.items = ListOps.normalized([ListItem(body: "Milk")], autoSort: true)
            d.store.save(twin)
            try await sync(d)
            #expect(d.store.notes.count == 1)
            #expect(d.store.notes[note.id]?.labels == ["Home"])  // local metadata kept
            try await sync(a)
            #expect(a.store.notes.count == 1)
            #expect(a.store.notes[note.id]?.labels == ["Home"])
        }
    }

    @Test func firstPullKeepsLocalNoteAndLabelsOfBoth() async throws {
        try await withAccount { keys in
            let a = try client(keys), d = try client(keys)
            defer { [a.dir, d.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            var note = a.store.create(.note, color: "#FAAFA9", labels: ["Home"])
            note.title = "Same"
            note.body = "body text"
            a.store.save(note)
            try await sync(a)

            var twin = d.store.create(.note, color: "#AFCCDC", labels: ["Work"])
            twin.title = "Same"
            twin.body = "body text"
            twin.spans = [Span(start: 0, end: 4, bold: true)]
            twin.pinned = true
            d.store.save(twin)
            try await sync(d)
            #expect(try !d.store.local.hasDirty())
            try await sync(a)
            for c in [a, d] {
                #expect(c.store.notes.count == 1)
                let same = try #require(c.store.notes[note.id])
                #expect(same.labels == ["Work", "Home"])
                #expect(same.color == "#AFCCDC" && same.pinned && same.spans == twin.spans)
                #expect(try !c.store.local.hasDirty())
            }
        }
    }

    @Test func saveDoesNotBringBackLabelDeletedElsewhere() async throws {
        try await withAccount { keys in
            let a = try client(keys), b = try client(keys)
            defer { [a.dir, b.dir].forEach { try? FileManager.default.removeItem(at: $0) } }
            a.store.createLabel("Work")
            var note = a.store.create(.note, labels: ["Work"])
            note.title = "Plan"
            a.store.save(note)
            try await sync(a)
            try await sync(b)

            b.store.editorOpened(note.id)
            a.store.deleteLabel("Work")
            try await sync(a)
            try await sync(b)  // the label deletion applies; the note change waits for the editor
            var edited = try #require(b.store.notes[note.id])
            edited.body = "typed on B"
            b.store.save(edited)  // the editor still shows the label
            b.store.editorClosed(note.id)
            try await sync(b)
            try await sync(a)
            #expect(a.store.labels.isEmpty && b.store.labels.isEmpty)
            #expect(a.store.notes[note.id]?.body == "typed on B")

            // A label that the user adds to a note is created again.
            var other = b.store.create(.note, labels: ["Work"])
            other.title = "New"
            b.store.save(other)
            #expect(b.store.sortedLabels.map(\.value) == ["Work"])
        }
    }

    @Test func blobLostByServerIsUploadedAgain() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            let file = a.dir.appendingPathComponent("photo.jpg")
            let photo = Data((0..<20_000).map { UInt8(truncatingIfNeeded: $0 &* 7) })
            try photo.write(to: file)
            var note = a.store.create(.note)
            note.images = [try await a.store.importAttachment(from: file, mimeType: "image/jpeg")]
            a.store.save(note)
            try await sync(a)
            let id = keys.blobID(note.images[0].localName)
            try await a.engine.api.deleteBlob(id: id)

            // The note is clean, so the push does not look at its blob, and the check runs once a day.
            try await sync(a)
            #expect(try await a.engine.api.missingBlobs([id]) == [id])
            // After an app start, the first sync checks all blobs.
            try await sync(Client(dir: a.dir, store: a.store, engine: SyncEngine(store: a.store, api: a.engine.api)))
            #expect(try await a.engine.api.missingBlobs([id]) == [])
            let b = try client(keys)
            defer { try? FileManager.default.removeItem(at: b.dir) }
            try await sync(b)
            #expect(await b.store.attachmentData(note.images[0].localName) == photo)
        }
    }

    @Test func importNotUsedYetStaysOnThisMac() async throws {
        try await withAccount { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            let file = a.dir.appendingPathComponent("first.jpg")
            try Data(repeating: 3, count: 5000).write(to: file)
            // The first file of a multi-file import: the editor adds it when the last one is sealed.
            let first = try await a.store.importAttachment(from: file, mimeType: "image/jpeg")
            var other = a.store.create(.note)
            other.title = "Typed meanwhile"
            a.store.save(other)
            try await sync(a)
            #expect(a.store.hasAttachment(first.localName))
            var note = a.store.create(.note)
            note.images = [first]
            a.store.save(note)
            try await sync(a)
            #expect(try await a.engine.api.missingBlobs([keys.blobID(first.localName)]).isEmpty)
        }
    }

    @Test func blobTooLargeForServerIsKept() async throws {
        try await withAccount(server: ["MAX_BLOB_MB": "1"]) { keys in
            let a = try client(keys)
            defer { try? FileManager.default.removeItem(at: a.dir) }
            let file = a.dir.appendingPathComponent("big.bin")
            try Data(count: 2 << 20).write(to: file)
            // Imported, but no note uses it yet: the next file of the same import is still being sealed.
            let big = try await a.store.importAttachment(from: file, mimeType: "application/octet-stream")
            let id = keys.blobID(big.localName)
            var other = a.store.create(.note)
            other.title = "Typed meanwhile"
            a.store.save(other)
            try await sync(a)
            #expect(a.store.hasAttachment(big.localName))
            #expect(try a.store.local.pendingBlobs() == [id])

            var note = a.store.create(.note)
            note.files = [big]
            a.store.save(note)
            try await sync(a)
            #expect(a.store.hasAttachment(big.localName))  // stays on this Mac only, and pending
            #expect(try a.store.local.pendingBlobs() == [id])
            #expect(try await a.engine.api.missingBlobs([id]) == [id])
            #expect(a.engine.refusedBlobs == [id])  // not uploaded again on each push

            // When no note uses it any more, it is removed after one hour.
            a.store.deleteForever(note.id)
            try a.store.local.pruneBlobs(keeping: a.store.referencedBlobIDs)
            #expect(a.store.hasAttachment(big.localName))
            try a.store.local.pruneBlobs(keeping: a.store.referencedBlobIDs, now: Date() + 7200)
            #expect(!a.store.hasAttachment(big.localName))
        }
    }
}
