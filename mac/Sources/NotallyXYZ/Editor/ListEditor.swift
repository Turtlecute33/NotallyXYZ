import NotallyCore
import SwiftUI

/// Task list rows: checkbox, subtasks, reorder, checked items at the bottom (auto sort).
struct ListEditor: View {
    @Binding var items: [ListItem]
    let editable: Bool
    let autoSort: Bool
    let fontSize: CGFloat
    @FocusState private var focus: UUID?

    /// Start of the checked section: after the last unchecked group. Another device can store a list
    /// that is not sorted: its unchecked items stay above, and the list is sorted on the next edit.
    private var firstChecked: Int {
        guard autoSort else { return items.count }
        let groups = ListOps.groups(items)
        guard let last = groups.lastIndex(where: { !$0[0].checked }) else { return 0 }
        return groups[...last].reduce(0) { $0 + $1.count }
    }

    var body: some View {
        let split = firstChecked
        Section {
            ForEach(Array(items.enumerated().prefix(split)), id: \.element.id) { row($0.offset, split: split) }
                .onMove { move($0, $1, offset: 0) }
                .moveDisabled(!editable)
            if editable {
                Button { add(after: split - 1) } label: { Label("Add item", systemImage: "plus") }
                    .buttonStyle(.plain)
                    .foregroundStyle(.secondary)
                    .padding(.vertical, 4)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
        }
        if split < items.count {
            Section("\(items.count - split) checked") {
                ForEach(Array(items.enumerated().dropFirst(split)), id: \.element.id) { row($0.offset, split: split) }
                    .onMove { move($0, $1, offset: split) }
                    .moveDisabled(!editable)
            }
        }
    }

    @ViewBuilder
    private func row(_ index: Int, split: Int) -> some View {
        if index < items.count {
            let item = items[index]
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Toggle(item.body, isOn: Binding(get: { item.checked }, set: { toggle(index, $0) }))
                    .toggleStyle(.checkbox)
                    .labelsHidden()
                    .disabled(!editable)
                TextField("", text: Binding(get: { items[safe: index]?.body ?? "" }, set: { setBody(index, $0) }), axis: .vertical)
                    .textFieldStyle(.plain)
                    .font(.system(size: fontSize))
                    .foregroundStyle(item.checked ? .secondary : .primary)
                    .disabled(!editable)
                    .focused($focus, equals: item.id)
                    .onSubmit { add(after: index) }
                    .onKeyPress(keys: [.tab, .delete, KeyEquivalent("\u{19}")]) { press in handleKey(press, index) }
                if editable && item.checked {
                    Button { remove(index) } label: { Image(systemName: "trash") }
                        .buttonStyle(.borderless)
                        .help("Delete item")
                        .accessibilityLabel("Delete item")
                }
            }
            .padding(.leading, item.isChild ? 28 : 0)
            .listRowBackground(Color.clear)
            .listRowSeparator(.hidden)
            .contextMenu {
                if editable {
                    Button(item.isChild ? "Outdent" : "Indent") { indent(index, !item.isChild) }
                        .disabled(!item.isChild && (index == 0 || (autoSort && index == split)))
                    Button("Delete Item", role: .destructive) { remove(index) }
                }
            }
        }
    }

    private func handleKey(_ press: KeyPress, _ index: Int) -> KeyPress.Result {
        guard editable, index < items.count else { return .ignored }
        switch press.key {
        case .tab:
            indent(index, !press.modifiers.contains(.shift))
            return .handled
        case KeyEquivalent("\u{19}"):
            indent(index, false)
            return .handled
        case .delete where items[index].body.isEmpty:
            let previous = index > 0 ? items[index - 1].id : nil
            remove(index)
            focus = previous
            return .handled
        default:
            return .ignored
        }
    }

    private func commit() {
        items = ListOps.normalized(items, autoSort: autoSort)
    }

    private func setBody(_ index: Int, _ text: String) {
        guard index < items.count else { return }
        // A pasted multi-line text becomes several items. "\r\n" is one line break, not "\r" in the text.
        let lines = text.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline).map(String.init)
        items[index].body = lines[0]
        if lines.count > 1 {
            let extra = lines.dropFirst().map { ListItem(body: $0, isChild: items[index].isChild) }
            // After the children of a parent, so that they stay its children.
            let position = index + 1 + (items[index].isChild ? 0 : ListOps.childIndices(items, ofParent: index).count)
            items.insert(contentsOf: extra, at: position)
            let last = extra.last?.id
            commit()
            focus = last
        }
    }

    private func toggle(_ index: Int, _ checked: Bool) {
        ListOps.setChecked(&items, at: index, checked)
        commit()
    }

    private func indent(_ index: Int, _ child: Bool) {
        // The first checked item would become a child in the unchecked section, like on Android it cannot.
        if child && autoSort && index == firstChecked { return }
        ListOps.setChild(&items, at: index, child)
        commit()
    }

    /// -1: at the start (the unchecked section is empty).
    private func add(after index: Int) {
        let position = ListOps.insert(&items, after: index)
        let id = items[position].id
        commit()
        focus = id
    }

    private func remove(_ index: Int) {
        ListOps.remove(&items, at: index)
        commit()
    }

    private func move(_ source: IndexSet, _ destination: Int, offset: Int) {
        ListOps.move(&items, from: IndexSet(source.map { $0 + offset }), to: destination + offset)
        commit()
    }
}

extension Array {
    subscript(safe index: Int) -> Element? { indices.contains(index) ? self[index] : nil }
}
