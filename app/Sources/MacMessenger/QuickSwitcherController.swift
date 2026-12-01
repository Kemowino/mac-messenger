import AppKit

struct SwitcherEntry {
    let id: String
    let network: String
    let title: String
    let subtitle: String
}

final class QuickSwitcherController: NSWindowController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    var onSelect: ((SwitcherEntry) -> Void)?

    private let searchField = NSSearchField()
    private let tableView = NSTableView()
    private let scrollView = NSScrollView()

    private var allEntries: [SwitcherEntry] = []
    private var filtered: [SwitcherEntry] = []

    init() {
        let panel = NSPanel(
            contentRect: NSRect(x: 0, y: 0, width: 460, height: 340),
            styleMask: [.titled, .closable, .utilityWindow],
            backing: .buffered,
            defer: false
        )
        panel.title = "Quick Switch (Cmd+K)"
        panel.isFloatingPanel = true
        panel.hidesOnDeactivate = true
        panel.center()
        super.init(window: panel)
        buildUI()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    private func buildUI() {
        guard let content = window?.contentView else { return }

        searchField.placeholderString = "Jump to chat or contact..."
        searchField.font = NSFont.systemFont(ofSize: 14)
        searchField.delegate = self
        searchField.translatesAutoresizingMaskIntoConstraints = false

        let col = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("QuickCol"))
        col.resizingMask = .autoresizingMask
        tableView.addTableColumn(col)
        tableView.headerView = nil
        tableView.rowHeight = 36
        tableView.dataSource = self
        tableView.delegate = self
        tableView.doubleAction = #selector(confirmSelection)
        tableView.target = self

        scrollView.documentView = tableView
        scrollView.hasVerticalScroller = true
        scrollView.translatesAutoresizingMaskIntoConstraints = false

        content.addSubview(searchField)
        content.addSubview(scrollView)

        NSLayoutConstraint.activate([
            searchField.topAnchor.constraint(equalTo: content.topAnchor, constant: 12),
            searchField.leadingAnchor.constraint(equalTo: content.leadingAnchor, constant: 12),
            searchField.trailingAnchor.constraint(equalTo: content.trailingAnchor, constant: -12),

            scrollView.topAnchor.constraint(equalTo: searchField.bottomAnchor, constant: 10),
            scrollView.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            scrollView.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            scrollView.bottomAnchor.constraint(equalTo: content.bottomAnchor)
        ])
    }

    func present(chats: [Chat], contacts: [ContactItem], relativeTo parentWindow: NSWindow?) {
        var seen = Set<String>()
        var list: [SwitcherEntry] = []
        for c in chats {
            seen.insert(c.id)
            list.append(SwitcherEntry(id: c.id, network: c.network, title: c.title, subtitle: c.lastMessage))
        }
        for ct in contacts where !seen.contains(ct.jid) {
            list.append(SwitcherEntry(id: ct.jid, network: ct.network, title: ct.displayName, subtitle: ct.phone ?? ct.pushName ?? ""))
        }
        allEntries = list
        searchField.stringValue = ""
        applyFilter()

        if let p = parentWindow {
            let x = p.frame.midX - 230
            let y = p.frame.midY - 120
            window?.setFrameOrigin(NSPoint(x: x, y: y))
        }
        showWindow(nil)
        window?.makeKeyAndOrderFront(nil)
        window?.makeFirstResponder(searchField)
    }

    private func applyFilter() {
        let q = searchField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if q.isEmpty {
            filtered = Array(allEntries.prefix(40))
        } else {
            filtered = allEntries.filter {
                $0.title.lowercased().contains(q) || $0.subtitle.lowercased().contains(q)
            }.prefix(40).map { $0 }
        }
        tableView.reloadData()
        if !filtered.isEmpty {
            tableView.selectRowIndexes(IndexSet(integer: 0), byExtendingSelection: false)
        }
    }

    @objc private func confirmSelection() {
        let row = tableView.selectedRow
        guard row >= 0 && row < filtered.count else { return }
        let entry = filtered[row]
        window?.orderOut(nil)
        onSelect?(entry)
    }

    func controlTextDidChange(_ obj: Notification) {
        applyFilter()
    }

    func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
        if commandSelector == #selector(NSResponder.insertNewline(_:)) {
            confirmSelection()
            return true
        }
        if commandSelector == #selector(NSResponder.cancelOperation(_:)) {
            window?.orderOut(nil)
            return true
        }
        if commandSelector == #selector(NSResponder.moveDown(_:)) {
            let next = min(filtered.count - 1, tableView.selectedRow + 1)
            if next >= 0 {
                tableView.selectRowIndexes(IndexSet(integer: next), byExtendingSelection: false)
                tableView.scrollRowToVisible(next)
            }
            return true
        }
        if commandSelector == #selector(NSResponder.moveUp(_:)) {
            let prev = max(0, tableView.selectedRow - 1)
            if !filtered.isEmpty {
                tableView.selectRowIndexes(IndexSet(integer: prev), byExtendingSelection: false)
                tableView.scrollRowToVisible(prev)
            }
            return true
        }
        return false
    }

    func numberOfRows(in tableView: NSTableView) -> Int {
        filtered.count
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let item = filtered[row]
        let id = NSUserInterfaceItemIdentifier("QuickRow")
        let cell: NSTableCellView
        if let reused = tableView.makeView(withIdentifier: id, owner: self) as? NSTableCellView {
            cell = reused
        } else {
            cell = NSTableCellView()
            cell.identifier = id
            let tf = NSTextField(labelWithString: "")
            tf.font = NSFont.systemFont(ofSize: 13)
            tf.lineBreakMode = .byTruncatingTail
            tf.translatesAutoresizingMaskIntoConstraints = false
            cell.textField = tf
            cell.addSubview(tf)
            NSLayoutConstraint.activate([
                tf.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 12),
                tf.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -12),
                tf.centerYAnchor.constraint(equalTo: cell.centerYAnchor)
            ])
        }
        let tag = item.network == "telegram" ? "[TG]" : "[WA]"
        cell.textField?.stringValue = "\(tag)  \(item.title)"
        return cell
    }
}
