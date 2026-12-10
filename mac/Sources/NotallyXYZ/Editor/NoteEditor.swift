import NotallyCore
import SwiftUI
import UniformTypeIdentifiers

/// Note editor, like NotallyX `EditActivity`: note color as background, title, dates, content,
/// attachments and labels. Changes are saved after a short pause and when the editor closes.
struct NoteEditor: View {
    let id: String
    let inWindow: Bool
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow
    @State private var note: Note?
    @State private var lastSaved: Note?
    @State private var saveError: String?
    @State private var saveTask: Task<Void, Never>?
    @State private var controller = EditorController()
    @State private var showLabels = false
    @State private var showColors = false
    @State private var showReminders = false
    // Two values: SwiftUI sets `importing` to false before it calls the completion.
    @State private var importing = false
    @State private var importKind = NoteStore.AttachmentKind.file
    @State private var linkText = ""
    @State private var editingLink = false
    @State private var confirmDeleteChecked = false
    @State private var confirmDeleteForever = false
    @FocusState private var titleFocused: Bool

    var body: some View {
        Group {
            if let note {
                content(note)
                    .scrollEdgeEffectStyle(.soft, for: .top)
                    .background { Theme.background(note.color).backgroundExtensionEffect().ignoresSafeArea() }
                    .noteColored(note.color)
                    .toolbar { toolbar(note) }
                    .navigationTitle(note.title.isEmpty ? (note.type == .list ? "List" : "Note") : note.title)
                    .toolbar(removing: .title)
                    .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
            } else {
                ContentUnavailableView("Note not found", systemImage: "questionmark.square.dashed")
            }
        }
        .onAppear {
            if let kept = model.unsaved.removeValue(forKey: id) {
                // Opened again by onDisappear. The store still counts this editor as open.
                note = kept
                lastSaved = model.note(id)
                flush()  // try again; shows the error if it fails again
            } else {
                model.store?.editorOpened(id)
                note = model.note(id)
                lastSaved = note
            }
            mergeRemote()
        }
        .onDisappear {
            ClipboardRecorder.shared.stop(id)
            flush()
            // The store refused the text (too long, write error). Do not lose it: open the editor again.
            if let note, !note.isEmpty, model.store != nil,
               ListOps.toSave(note, since: lastSaved, autoSort: model.autoSortChecked) != nil {
                model.unsaved[id] = note
                DispatchQueue.main.async { [model, openWindow, id, inWindow] in
                    if inWindow { openWindow(id: "note", value: id) } else if !model.path.contains(id) { model.path.append(id) }
                }
            } else {
                model.closeEditor(id)
            }
        }
        // Quit does not close the windows, so onDisappear does not run. Save the pending change here.
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.willTerminateNotification)) { _ in flush() }
        .onChange(of: model.note(id)) { _, remote in
            // Take remote changes while nothing local is pending.
            if saveTask == nil, let remote, remote != lastSaved {
                note = remote
                lastSaved = remote
            }
        }
        .onChange(of: model.store?.waiting.contains(id) == true) { _, waits in if waits { mergeRemote() } }
        // Without the formatting bar the user cannot see or stop the recording.
        .onChange(of: note.map { !$0.isReadOnly && $0.folder != .deleted } ?? false) { _, editable in
            if !editable { ClipboardRecorder.shared.stop(id) }
        }
        .sheet(isPresented: $showReminders) { RemindersSheet(note: binding(\.reminders, content: false, empty: [])) }
        .fileImporter(isPresented: $importing, allowedContentTypes: importKind == .image ? [.image] : [.item],
                      allowsMultipleSelection: true) { result in
            if case .success(let urls) = result { attach(urls, importKind) }
        }
        .alert("Link", isPresented: $editingLink) {
            TextField("https://…", text: $linkText)
            Button("Set") { controller.setLink(linkText.trimmingCharacters(in: .whitespaces)) }
            Button("Remove", role: .destructive) { controller.setLink(nil) }
            Button("Cancel", role: .cancel) {}
        }
        // There is no undo for list changes, so ask before the bulk delete.
        .confirmationDialog("Delete checked items?", isPresented: $confirmDeleteChecked) {
            Button("Delete", role: .destructive) { update(content: true) { ListOps.deleteChecked(&$0.items) } }
        }
        .confirmationDialog("Delete this note forever?", isPresented: $confirmDeleteForever) {
            Button("Delete Forever", role: .destructive) {
                model.store?.deleteForever(id)
                close()
            }
        } message: {
            Text("It is deleted on all devices. This cannot be undone.")
        }
    }

    // MARK: Content

    @ViewBuilder
    private func content(_ note: Note) -> some View {
        let editable = !note.isReadOnly && note.folder != .deleted
        switch note.type {
        case .note:
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    header(note, editable: editable)
                    RichTextEditor(body: note.body, spans: note.spans, editable: editable,
                                   fontSize: 14 * model.textSize.scale, controller: controller,
                                   onChange: { body, spans in update(content: true) { $0.body = body; $0.spans = spans } },
                                   onOpenLink: openLink)
                        .frame(minHeight: 240, alignment: .top)
                    footer(note)
                }
                .padding(.horizontal, 32).padding(.top, 12).padding(.bottom, 90)
                .frame(maxWidth: 820, alignment: .leading)
                .frame(maxWidth: .infinity)
            }
            .overlay(alignment: .bottom) {
                if editable {
                    FormattingBar(controller: controller, recording: ClipboardRecorder.shared.noteID == id,
                                  onRecord: toggleRecording) {
                        linkText = controller.selectedLink ?? ""
                        editingLink = true
                    }
                    .padding(.bottom, 20)
                }
            }
        case .list:
            List {
                Section { header(note, editable: editable) }
                ListEditor(items: Binding(get: { self.note?.items ?? [] }, set: { items in update(content: true) { $0.items = items } }),
                           editable: editable, autoSort: model.autoSortChecked,
                           fontSize: 14 * model.textSize.scale)
                Section { footer(note) }
            }
            .scrollContentBackground(.hidden)
            .listStyle(.plain)
            .contentMargins(.horizontal, 24, for: .scrollContent)
            .environment(\.defaultMinListRowHeight, 26)
        }
    }

    private func header(_ note: Note, editable: Bool) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            TextField("Title", text: binding(\.title, content: true, empty: ""), axis: .vertical)
                .textFieldStyle(.plain)
                .font(.system(size: 22 * model.textSize.scale, weight: .medium))
                .disabled(!editable)
                .focused($titleFocused)
                // A new note starts with the cursor in the title, so the user can type at once.
                .onAppear { if model.drafts[id] != nil { titleFocused = true } }
            Text("Created \(Format.full(Format.date(note.timestamp)))  ·  Modified \(Format.ago(note.modifiedTimestamp))")
                .font(.caption).foregroundStyle(.secondary)
            if let saveError {
                Label(saveError, systemImage: "exclamationmark.triangle")
                    .font(.caption).foregroundStyle(.orange)
            }
            Divider().padding(.top, 4)
        }
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
    }

    @ViewBuilder
    private func footer(_ note: Note) -> some View {
        AttachmentsView(note: note, onRemove: !note.isReadOnly && note.folder != .deleted ? removeAttachment : nil)
            .listRowBackground(Color.clear)
            .listRowSeparator(.hidden)
        if !note.labels.isEmpty {
            LabelChips(labels: note.labels)
                .onTapGesture { showLabels = true }
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
        }
    }

    // MARK: Toolbar

    @ToolbarContentBuilder
    private func toolbar(_ note: Note) -> some ToolbarContent {
        ToolbarItemGroup(placement: .primaryAction) {
            if note.folder == .deleted {
                Button("Restore", systemImage: "arrow.uturn.backward") { move(.notes) }
                Button("Delete Forever", systemImage: "trash.slash") { confirmDeleteForever = true }
            } else {
                Button(note.pinned ? "Unpin" : "Pin", systemImage: note.pinned ? "pin.fill" : "pin") {
                    update(content: false) { $0.pinned.toggle() }
                }
                .help(note.pinned ? "Unpin" : "Pin")
                Button("Reminders", systemImage: note.reminders.isEmpty ? "bell" : "bell.badge") { showReminders = true }
                    .help("Reminders")
                Button("Labels", systemImage: "tag") { showLabels = true }
                    .help("Labels")
                    .popover(isPresented: $showLabels) { LabelPicker(selected: binding(\.labels, content: false, empty: [])) }
                Button("Color", systemImage: "paintpalette") { showColors = true }
                    .help("Color")
                    .popover(isPresented: $showColors) {
                        ColorPickerView(color: binding(\.color, content: false, empty: NoteColor.defaultValue))
                    }
                Menu {
                    Button("Add Images…") { importKind = .image; importing = true }
                    Button("Add Files…") { importKind = .file; importing = true }
                } label: { Label("Attach", systemImage: "paperclip") }
                    .help("Attach images or files")
                Button(note.isReadOnly ? "Edit" : "Read only", systemImage: note.isReadOnly ? "pencil" : "book") {
                    update(content: false) { $0.viewMode = $0.isReadOnly ? "EDIT" : "READ_ONLY" }
                }
                .help(note.isReadOnly ? "Switch to edit mode" : "Switch to read-only mode")
                Menu {
                    if !inWindow { Button("Open in New Window") { openWindow(id: "note", value: id) } }
                    Button("Duplicate") {
                        flush()  // the copy gets the text typed in the last moment too
                        if let copy = model.store?.duplicate(id) { model.path = [copy.id] }
                    }
                    if note.type == .list && !note.isReadOnly {
                        Divider()
                        Button("Check All") { update(content: true) { n in setAll(&n, true) } }
                        Button("Uncheck All") { update(content: true) { n in setAll(&n, false) } }
                        Button("Delete Checked Items") { confirmDeleteChecked = true }
                    }
                    Divider()
                    if note.folder == .archived {
                        Button("Unarchive") { move(.notes) }
                    } else {
                        Button("Archive") { move(.archived) }
                    }
                    Button("Delete") { move(.deleted) }
                } label: { Label("More", systemImage: "ellipsis.circle") }
            }
        }
    }

    // MARK: Changes

    /// `empty`: the value while the note is gone (deleted on another device while a sheet is open).
    private func binding<T>(_ path: WritableKeyPath<Note, T>, content: Bool, empty: T) -> Binding<T> {
        Binding(get: { note?[keyPath: path] ?? empty }, set: { value in update(content: content) { $0[keyPath: path] = value } })
    }

    private func update(content: Bool, _ change: (inout Note) -> Void) {
        guard var n = note else { return }
        change(&n)
        guard n != note else { return }
        if content { n.modifiedTimestamp = Note.now() }
        note = n
        saveTask?.cancel()
        saveTask = Task {
            try? await Task.sleep(for: .milliseconds(content ? 700 : 0))
            guard !Task.isCancelled else { return }
            flush()
            mergeRemote()
        }
    }

    private func flush() {
        saveTask?.cancel()
        saveTask = nil
        guard let note, let n = ListOps.toSave(note, since: lastSaved, autoSort: model.autoSortChecked) else { return }
        model.save(n)
        // After a save that did not work, lastSaved stays, so the next flush tries again.
        if model.note(id) == n {
            lastSaved = n
            saveError = nil
        } else {
            saveError = model.store?.saveError
        }
    }

    /// A remote version of this note waits in the store while there are unsaved changes. Without any,
    /// merge it now and show the result, so that the edits of an open note sync within seconds.
    private func mergeRemote() {
        guard saveTask == nil, let store = model.store, store.waiting.contains(id), let note,
              ListOps.toSave(note, since: lastSaved, autoSort: model.autoSortChecked) == nil else { return }
        store.mergeWaiting(id)
        guard !store.waiting.contains(id) else { return }  // open in another window too, or failed
        self.note = model.note(id)
        lastSaved = self.note
    }

    /// Clipboard recording: each text that the user copies in another app goes to a new line at the end.
    private func toggleRecording() {
        let recorder = ClipboardRecorder.shared
        if recorder.noteID == id {
            recorder.stop()
        } else {
            recorder.start(id) { [controller] text in controller.appendLine(text) }
        }
    }

    private func setAll(_ n: inout Note, _ checked: Bool) {
        for i in n.items.indices where !n.items[i].isChild { ListOps.setChecked(&n.items, at: i, checked) }
        n.items = ListOps.normalized(n.items, autoSort: model.autoSortChecked)
    }

    private func move(_ folder: Folder) {
        update(content: false) { $0.folder = folder; $0.modifiedTimestamp = Note.now() }
        flush()
        close()
    }

    private func close() {
        if inWindow { NSApp.keyWindow?.close() } else if model.path.last == id { model.path.removeLast() }
    }

    private func openLink(_ value: String) {
        if value.hasPrefix("note://") {
            let target = value.dropFirst("note://".count).split(separator: "/").first.map(String.init) ?? ""
            if model.store?.notes[target] != nil { model.path.append(target) } else { NSSound.beep() }
            return
        }
        guard let url = URL(string: value), let scheme = url.scheme?.lowercased(),
              ["http", "https", "mailto", "tel"].contains(scheme) else { NSSound.beep(); return }
        NSWorkspace.shared.open(url)
    }

    private func attach(_ urls: [URL], _ kind: NoteStore.AttachmentKind) {
        guard let store = model.store else { return }
        Task {
            var added: [FileAttachment] = []
            var failed: [String] = []
            for url in urls {
                let access = url.startAccessingSecurityScopedResource()
                defer { if access { url.stopAccessingSecurityScopedResource() } }
                let mime = UTType(filenameExtension: url.pathExtension)?.preferredMIMEType ?? "application/octet-stream"
                do { added.append(try await store.importAttachment(from: url, mimeType: mime)) } catch { failed.append(url.lastPathComponent) }
            }
            update(content: false) { n in
                if kind == .image { n.images += added } else { n.files += added }
            }
            if !failed.isEmpty {
                flush()  // first: a save that works clears the message
                saveError = "Could not add \(failed.joined(separator: ", "))."
            }
        }
    }

    private func removeAttachment(_ name: String) {
        update(content: false) { n in
            n.images.removeAll { $0.localName == name }
            n.files.removeAll { $0.localName == name }
            n.audios.removeAll { $0.name == name }
        }
    }
}

extension NoteStore {
    enum AttachmentKind { case image, file }
}
