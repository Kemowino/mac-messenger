import AppKit

/// Pure AppKit two-pane messenger window (no SwiftUI overhead, no blurs, no timers, dGPU stays off).
final class MainWindowController: NSWindowController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private let ipc: IPCClient

    private let splitView = NSSplitView()
    private let searchField = NSSearchField()
    private let statusDot = NSView()
    private let statusLabel = NSTextField(labelWithString: "Starting daemon...")

    private let chatTable = NSTableView()
    private let chatScroll = NSScrollView()

    private let threadHeaderLabel = NSTextField(labelWithString: "Select a conversation")
    private let messageTable = NSTableView()
    private let messageScroll = NSScrollView()
    private let composeField = NSTextField()
    private let sendButton = NSButton(title: "Send", target: nil, action: nil)

    private var allChats: [Chat] = []
    private var filteredChats: [Chat] = []
    private var selectedChatID: String?
    private var messages: [ChatMessage] = []

    private var qrSheetWindow: NSWindow?
    private var qrViewController: QRViewController?

    private static let timeFormatter: DateFormatter = {
        let df = DateFormatter()
        df.dateStyle = .none
        df.timeStyle = .short
        return df
    }()

    private static let dayFormatter: DateFormatter = {
        let df = DateFormatter()
        df.dateFormat = "MMM d"
        return df
    }()

    var activeChatID: String? {
        selectedChatID
    }

    init(ipc: IPCClient) {
        self.ipc = ipc
        let win = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 920, height: 640),
            styleMask: [.titled, .closable, .miniaturizable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.title = "MacMessenger"
        win.minSize = NSSize(width: 680, height: 440)
        win.center()
        win.isReleasedWhenClosed = false
        super.init(window: win)
        buildUI()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    private func buildUI() {
        guard let contentView = window?.contentView else { return }

        splitView.isVertical = true
        splitView.dividerStyle = .thin
        splitView.translatesAutoresizingMaskIntoConstraints = false
        contentView.addSubview(splitView)

        NSLayoutConstraint.activate([
            splitView.topAnchor.constraint(equalTo: contentView.topAnchor),
            splitView.bottomAnchor.constraint(equalTo: contentView.bottomAnchor),
            splitView.leadingAnchor.constraint(equalTo: contentView.leadingAnchor),
            splitView.trailingAnchor.constraint(equalTo: contentView.trailingAnchor)
        ])

        // LEFT PANE: Status + Search + Chat List
        let leftPane = NSView()
        leftPane.translatesAutoresizingMaskIntoConstraints = false

        statusDot.wantsLayer = true
        statusDot.layer?.cornerRadius = 4
        statusDot.layer?.backgroundColor = NSColor.systemOrange.cgColor
        statusDot.translatesAutoresizingMaskIntoConstraints = false

        statusLabel.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.translatesAutoresizingMaskIntoConstraints = false

        searchField.placeholderString = "Search chats..."
        searchField.delegate = self
        searchField.translatesAutoresizingMaskIntoConstraints = false

        let chatCol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("ChatCol"))
        chatCol.resizingMask = .autoresizingMask
        chatTable.addTableColumn(chatCol)
        chatTable.headerView = nil
        chatTable.rowHeight = 58
        chatTable.selectionHighlightStyle = .regular
        chatTable.dataSource = self
        chatTable.delegate = self

        chatScroll.documentView = chatTable
        chatScroll.hasVerticalScroller = true
        chatScroll.drawsBackground = false
        chatScroll.translatesAutoresizingMaskIntoConstraints = false

        leftPane.addSubview(statusDot)
        leftPane.addSubview(statusLabel)
        leftPane.addSubview(searchField)
        leftPane.addSubview(chatScroll)

        NSLayoutConstraint.activate([
            leftPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 240),
            leftPane.widthAnchor.constraint(lessThanOrEqualToConstant: 360),

            statusDot.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 12),
            statusDot.topAnchor.constraint(equalTo: leftPane.topAnchor, constant: 13),
            statusDot.widthAnchor.constraint(equalToConstant: 8),
            statusDot.heightAnchor.constraint(equalToConstant: 8),

            statusLabel.leadingAnchor.constraint(equalTo: statusDot.trailingAnchor, constant: 6),
            statusLabel.centerYAnchor.constraint(equalTo: statusDot.centerYAnchor),
            statusLabel.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),

            searchField.topAnchor.constraint(equalTo: statusLabel.bottomAnchor, constant: 8),
            searchField.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 10),
            searchField.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),

            chatScroll.topAnchor.constraint(equalTo: searchField.bottomAnchor, constant: 8),
            chatScroll.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor),
            chatScroll.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor),
            chatScroll.bottomAnchor.constraint(equalTo: leftPane.bottomAnchor)
        ])

        // RIGHT PANE: Thread Header + Message Table + Compose Bar
        let rightPane = NSView()
        rightPane.translatesAutoresizingMaskIntoConstraints = false

        let headerBar = NSView()
        headerBar.translatesAutoresizingMaskIntoConstraints = false

        threadHeaderLabel.font = NSFont.systemFont(ofSize: 15, weight: .semibold)
        threadHeaderLabel.lineBreakMode = .byTruncatingTail
        threadHeaderLabel.translatesAutoresizingMaskIntoConstraints = false
        headerBar.addSubview(threadHeaderLabel)

        let headerSep = NSBox()
        headerSep.boxType = .separator
        headerSep.translatesAutoresizingMaskIntoConstraints = false

        let msgCol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("MsgCol"))
        msgCol.resizingMask = .autoresizingMask
        messageTable.addTableColumn(msgCol)
        messageTable.headerView = nil
        messageTable.usesAutomaticRowHeights = true
        messageTable.selectionHighlightStyle = .none
        messageTable.intercellSpacing = NSSize(width: 0, height: 6)
        messageTable.dataSource = self
        messageTable.delegate = self

        messageScroll.documentView = messageTable
        messageScroll.hasVerticalScroller = true
        messageScroll.translatesAutoresizingMaskIntoConstraints = false

        let composeSep = NSBox()
        composeSep.boxType = .separator
        composeSep.translatesAutoresizingMaskIntoConstraints = false

        composeField.placeholderString = "Write a message..."
        composeField.font = NSFont.systemFont(ofSize: 13)
        composeField.isBezeled = true
        composeField.bezelStyle = .roundedBezel
        composeField.delegate = self
        composeField.isEnabled = false
        composeField.translatesAutoresizingMaskIntoConstraints = false

        sendButton.bezelStyle = .rounded
        sendButton.target = self
        sendButton.action = #selector(sendCurrentMessage)
        sendButton.isEnabled = false
        sendButton.translatesAutoresizingMaskIntoConstraints = false

        rightPane.addSubview(headerBar)
        rightPane.addSubview(headerSep)
        rightPane.addSubview(messageScroll)
        rightPane.addSubview(composeSep)
        rightPane.addSubview(composeField)
        rightPane.addSubview(sendButton)

        NSLayoutConstraint.activate([
            rightPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 400),

            headerBar.topAnchor.constraint(equalTo: rightPane.topAnchor),
            headerBar.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            headerBar.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            headerBar.heightAnchor.constraint(equalToConstant: 44),

            threadHeaderLabel.leadingAnchor.constraint(equalTo: headerBar.leadingAnchor, constant: 16),
            threadHeaderLabel.trailingAnchor.constraint(equalTo: headerBar.trailingAnchor, constant: -16),
            threadHeaderLabel.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

            headerSep.topAnchor.constraint(equalTo: headerBar.bottomAnchor),
            headerSep.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            headerSep.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),

            messageScroll.topAnchor.constraint(equalTo: headerSep.bottomAnchor),
            messageScroll.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            messageScroll.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            messageScroll.bottomAnchor.constraint(equalTo: composeSep.topAnchor),

            composeSep.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            composeSep.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            composeSep.bottomAnchor.constraint(equalTo: composeField.topAnchor, constant: -10),

            composeField.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor, constant: 12),
            composeField.trailingAnchor.constraint(equalTo: sendButton.leadingAnchor, constant: -8),
            composeField.bottomAnchor.constraint(equalTo: rightPane.bottomAnchor, constant: -10),

            sendButton.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor, constant: -12),
            sendButton.centerYAnchor.constraint(equalTo: composeField.centerYAnchor),
            sendButton.widthAnchor.constraint(equalToConstant: 68)
        ])

        splitView.addArrangedSubview(leftPane)
        splitView.addArrangedSubview(rightPane)
        splitView.setPosition(280, ofDividerAt: 0)
    }

    // MARK: - State updates from IPC

    func updateStatus(_ status: String) {
        switch status {
        case "connected":
            statusDot.layer?.backgroundColor = NSColor.systemGreen.cgColor
            statusLabel.stringValue = "WhatsApp Connected"
            dismissQRSheet()
        case "connecting", "starting":
            statusDot.layer?.backgroundColor = NSColor.systemOrange.cgColor
            statusLabel.stringValue = "Connecting..."
        case "qr_required":
            statusDot.layer?.backgroundColor = NSColor.systemBlue.cgColor
            statusLabel.stringValue = "Scan QR to Link WhatsApp"
        case "sleeping":
            statusDot.layer?.backgroundColor = NSColor.systemGray.cgColor
            statusLabel.stringValue = "Paused for Sleep"
        default:
            statusDot.layer?.backgroundColor = NSColor.systemRed.cgColor
            statusLabel.stringValue = "Disconnected (\(status))"
        }
    }

    func showQRCode(_ code: String) {
        guard let parentWin = window else { return }
        if qrViewController == nil {
            let vc = QRViewController()
            let sheet = NSWindow(contentViewController: vc)
            sheet.styleMask = [.titled]
            sheet.title = "Link WhatsApp"
            qrViewController = vc
            qrSheetWindow = sheet
            parentWin.beginSheet(sheet, completionHandler: nil)
        }
        qrViewController?.updateQRCode(code)
    }

    func dismissQRSheet() {
        guard let parentWin = window, let sheet = qrSheetWindow else { return }
        parentWin.endSheet(sheet)
        qrSheetWindow = nil
        qrViewController = nil
    }

    func updateChats(_ chats: [Chat]) {
        allChats = chats
        applyChatFilter()
    }

    func updateMessages(for chatID: String, items: [ChatMessage]) {
        guard chatID == selectedChatID else { return }
        messages = items
        messageTable.reloadData()
        scrollToBottom()
    }

    func appendMessage(_ msg: ChatMessage) {
        guard msg.chatID == selectedChatID else { return }
        if !messages.contains(where: { $0.id == msg.id }) {
            messages.append(msg)
            messageTable.reloadData()
            scrollToBottom()
        }
    }

    func selectChat(id chatID: String) {
        selectedChatID = chatID
        if let idx = filteredChats.firstIndex(where: { $0.id == chatID }) {
            chatTable.selectRowIndexes(IndexSet(integer: idx), byExtendingSelection: false)
            chatTable.scrollRowToVisible(idx)
            threadHeaderLabel.stringValue = filteredChats[idx].title
        }
        composeField.isEnabled = true
        sendButton.isEnabled = true
        ipc.send(IPCRequest(cmd: "get_messages", chatID: chatID, limit: 150))
        ipc.send(IPCRequest(cmd: "mark_read", chatID: chatID))
    }

    private func applyChatFilter() {
        let query = searchField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if query.isEmpty {
            filteredChats = allChats
        } else {
            filteredChats = allChats.filter {
                $0.title.lowercased().contains(query) || $0.lastMessage.lowercased().contains(query)
            }
        }
        chatTable.reloadData()
        if let sel = selectedChatID, let idx = filteredChats.firstIndex(where: { $0.id == sel }) {
            chatTable.selectRowIndexes(IndexSet(integer: idx), byExtendingSelection: false)
        }
    }

    private func scrollToBottom() {
        guard !messages.isEmpty else { return }
        messageTable.scrollRowToVisible(messages.count - 1)
    }

    @objc private func sendCurrentMessage() {
        guard let chatID = selectedChatID else { return }
        let text = composeField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return }
        composeField.stringValue = ""
        ipc.send(IPCRequest(cmd: "send_message", chatID: chatID, text: text))
    }

    // MARK: - NSTextFieldDelegate

    func controlTextDidChange(_ obj: Notification) {
        if let field = obj.object as? NSSearchField, field === searchField {
            applyChatFilter()
        }
    }

    func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
        if control === composeField && commandSelector == #selector(NSResponder.insertNewline(_:)) {
            sendCurrentMessage()
            return true
        }
        return false
    }

    // MARK: - NSTableViewDataSource & Delegate

    func numberOfRows(in tableView: NSTableView) -> Int {
        if tableView === chatTable {
            return filteredChats.count
        }
        return messages.count
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        if tableView === chatTable {
            return makeChatCell(chat: filteredChats[row])
        }
        return makeMessageCell(msg: messages[row])
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        guard let tv = notification.object as? NSTableView, tv === chatTable else { return }
        let row = chatTable.selectedRow
        guard row >= 0 && row < filteredChats.count else { return }
        let chat = filteredChats[row]
        if chat.id != selectedChatID {
            selectChat(id: chat.id)
        }
    }

    private func makeChatCell(chat: Chat) -> NSView {
        let cell = NSTableCellView()

        let badge = NSTextField(labelWithString: "WA")
        badge.font = NSFont.systemFont(ofSize: 9, weight: .bold)
        badge.textColor = .white
        badge.alignment = .center
        badge.wantsLayer = true
        badge.layer?.backgroundColor = NSColor.systemGreen.cgColor
        badge.layer?.cornerRadius = 4

        let title = NSTextField(labelWithString: chat.title)
        title.font = NSFont.systemFont(ofSize: 13, weight: chat.unreadCount > 0 ? .bold : .medium)
        title.lineBreakMode = .byTruncatingTail

        let time = NSTextField(labelWithString: formatTimestamp(chat.lastTimestamp))
        time.font = NSFont.systemFont(ofSize: 10)
        time.textColor = .tertiaryLabelColor
        time.setContentHuggingPriority(.required, for: .horizontal)

        let preview = NSTextField(labelWithString: chat.lastMessage)
        preview.font = NSFont.systemFont(ofSize: 12)
        preview.textColor = .secondaryLabelColor
        preview.lineBreakMode = .byTruncatingTail

        for v in [badge, title, time, preview] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            cell.addSubview(v)
        }

        NSLayoutConstraint.activate([
            badge.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 10),
            badge.topAnchor.constraint(equalTo: cell.topAnchor, constant: 11),
            badge.widthAnchor.constraint(equalToConstant: 24),
            badge.heightAnchor.constraint(equalToConstant: 16),

            title.leadingAnchor.constraint(equalTo: badge.trailingAnchor, constant: 8),
            title.centerYAnchor.constraint(equalTo: badge.centerYAnchor),
            title.trailingAnchor.constraint(lessThanOrEqualTo: time.leadingAnchor, constant: -6),

            time.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -10),
            time.centerYAnchor.constraint(equalTo: badge.centerYAnchor),

            preview.topAnchor.constraint(equalTo: badge.bottomAnchor, constant: 4),
            preview.leadingAnchor.constraint(equalTo: title.leadingAnchor),
            preview.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -12)
        ])

        if chat.unreadCount > 0 {
            let unread = NSTextField(labelWithString: "\(chat.unreadCount)")
            unread.font = NSFont.systemFont(ofSize: 10, weight: .bold)
            unread.textColor = .white
            unread.alignment = .center
            unread.wantsLayer = true
            unread.layer?.backgroundColor = NSColor.controlAccentColor.cgColor
            unread.layer?.cornerRadius = 8
            unread.translatesAutoresizingMaskIntoConstraints = false
            cell.addSubview(unread)

            NSLayoutConstraint.activate([
                unread.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -10),
                unread.centerYAnchor.constraint(equalTo: preview.centerYAnchor),
                unread.widthAnchor.constraint(greaterThanOrEqualToConstant: 18),
                unread.heightAnchor.constraint(equalToConstant: 16)
            ])
        }

        return cell
    }

    private func makeMessageCell(msg: ChatMessage) -> NSView {
        let cell = NSTableCellView()

        let bubble = NSView()
        bubble.wantsLayer = true
        bubble.layer?.cornerRadius = 10
        bubble.layer?.backgroundColor = msg.isFromMe
            ? NSColor.controlAccentColor.withAlphaComponent(0.18).cgColor
            : NSColor.quaternaryLabelColor.withAlphaComponent(0.18).cgColor
        bubble.translatesAutoresizingMaskIntoConstraints = false
        cell.addSubview(bubble)

        let headerText = "\(msg.senderName)  •  \(formatTimestamp(msg.timestamp))"
        let meta = NSTextField(labelWithString: headerText)
        meta.font = NSFont.systemFont(ofSize: 10, weight: .medium)
        meta.textColor = .secondaryLabelColor
        meta.translatesAutoresizingMaskIntoConstraints = false

        let body = NSTextField(wrappingLabelWithString: msg.body)
        body.font = NSFont.systemFont(ofSize: 13)
        body.isSelectable = true
        body.lineBreakMode = .byWordWrapping
        body.maximumNumberOfLines = 0
        body.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        body.translatesAutoresizingMaskIntoConstraints = false

        bubble.addSubview(meta)
        bubble.addSubview(body)

        var constraints: [NSLayoutConstraint] = [
            bubble.topAnchor.constraint(equalTo: cell.topAnchor, constant: 4),
            bubble.bottomAnchor.constraint(equalTo: cell.bottomAnchor, constant: -4),
            bubble.widthAnchor.constraint(lessThanOrEqualTo: cell.widthAnchor, multiplier: 0.78),

            meta.topAnchor.constraint(equalTo: bubble.topAnchor, constant: 6),
            meta.leadingAnchor.constraint(equalTo: bubble.leadingAnchor, constant: 10),
            meta.trailingAnchor.constraint(equalTo: bubble.trailingAnchor, constant: -10),

            body.topAnchor.constraint(equalTo: meta.bottomAnchor, constant: 3),
            body.leadingAnchor.constraint(equalTo: bubble.leadingAnchor, constant: 10),
            body.trailingAnchor.constraint(equalTo: bubble.trailingAnchor, constant: -10),
            body.bottomAnchor.constraint(equalTo: bubble.bottomAnchor, constant: -7)
        ]

        if msg.isFromMe {
            constraints.append(bubble.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -14))
        } else {
            constraints.append(bubble.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 14))
        }

        NSLayoutConstraint.activate(constraints)
        return cell
    }

    private func formatTimestamp(_ unix: Int64) -> String {
        guard unix > 0 else { return "" }
        let date = Date(timeIntervalSince1970: TimeInterval(unix))
        if Calendar.current.isDateInToday(date) {
            return Self.timeFormatter.string(from: date)
        }
        return Self.dayFormatter.string(from: date)
    }
}
