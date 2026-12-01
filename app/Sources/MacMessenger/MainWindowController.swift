import AppKit

/// Actionable button that stores a closure for clean media click handling inside NSTableView cells.
final class ActionButton: NSButton {
    var onClick: (() -> Void)?

    convenience init(title: String, onClick: @escaping () -> Void) {
        self.init(title: title, target: nil, action: nil)
        self.onClick = onClick
        self.target = self
        self.action = #selector(handleTap)
    }

    @objc private func handleTap() {
        onClick?()
    }
}

final class ClickableImageView: NSImageView {
    var onClick: (() -> Void)?

    override func mouseUp(with event: NSEvent) {
        super.mouseUp(with: event)
        onClick?()
    }
}

enum SidebarTab: Int {
    case chats = 0
    case archived = 1
    case contacts = 2
}

final class MainWindowController: NSWindowController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private let ipc: IPCClient

    private let splitView = NSSplitView()
    private let statusDot = NSView()
    private let statusLabel = NSTextField(labelWithString: "Starting daemon...")
    private let syncButton = NSButton(title: "Sync", target: nil, action: nil)
    private let tabControl = NSSegmentedControl(labels: ["Chats", "Archived", "Contacts"], trackingMode: .selectOne, target: nil, action: nil)
    private let searchField = NSSearchField()

    private let sidebarTable = NSTableView()
    private let sidebarScroll = NSScrollView()

    private let threadAvatar = NSImageView()
    private let threadHeaderLabel = NSTextField(labelWithString: "Select a conversation")
    private let archiveToggleButton = NSButton(title: "Archive", target: nil, action: nil)
    private let messageTable = NSTableView()
    private let messageScroll = NSScrollView()
    private let composeField = NSTextField()
    private let sendButton = NSButton(title: "Send", target: nil, action: nil)

    private var currentTab: SidebarTab = .chats
    private var allChats: [Chat] = []
    private var filteredChats: [Chat] = []
    private var allContacts: [ContactItem] = []
    private var filteredContacts: [ContactItem] = []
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
            contentRect: NSRect(x: 0, y: 0, width: 980, height: 680),
            styleMask: [.titled, .closable, .miniaturizable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.title = "MacMessenger"
        win.minSize = NSSize(width: 720, height: 460)
        win.center()
        win.isReleasedWhenClosed = false
        super.init(window: win)

        MediaManager.shared.onAudioStateChanged = { [weak self] _ in
            DispatchQueue.main.async {
                self?.messageTable.reloadData()
            }
        }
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

        // LEFT PANE: Status + Sync + Tabs + Search + List
        let leftPane = NSView()
        leftPane.translatesAutoresizingMaskIntoConstraints = false

        statusDot.wantsLayer = true
        statusDot.layer?.cornerRadius = 4
        statusDot.layer?.backgroundColor = NSColor.systemOrange.cgColor
        statusDot.translatesAutoresizingMaskIntoConstraints = false

        statusLabel.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.lineBreakMode = .byTruncatingTail
        statusLabel.translatesAutoresizingMaskIntoConstraints = false

        syncButton.bezelStyle = .rounded
        syncButton.controlSize = .small
        syncButton.font = NSFont.systemFont(ofSize: 11)
        syncButton.target = self
        syncButton.action = #selector(triggerFullSync)
        syncButton.translatesAutoresizingMaskIntoConstraints = false

        tabControl.selectedSegment = 0
        tabControl.segmentDistribution = .fillEqually
        tabControl.target = self
        tabControl.action = #selector(tabChanged)
        tabControl.translatesAutoresizingMaskIntoConstraints = false

        searchField.placeholderString = "Search..."
        searchField.delegate = self
        searchField.translatesAutoresizingMaskIntoConstraints = false

        let sidebarCol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("SidebarCol"))
        sidebarCol.resizingMask = .autoresizingMask
        sidebarTable.addTableColumn(sidebarCol)
        sidebarTable.headerView = nil
        sidebarTable.rowHeight = 60
        sidebarTable.selectionHighlightStyle = .regular
        sidebarTable.dataSource = self
        sidebarTable.delegate = self

        sidebarScroll.documentView = sidebarTable
        sidebarScroll.hasVerticalScroller = true
        sidebarScroll.drawsBackground = false
        sidebarScroll.translatesAutoresizingMaskIntoConstraints = false

        for v in [statusDot, statusLabel, syncButton, tabControl, searchField, sidebarScroll] as [NSView] {
            leftPane.addSubview(v)
        }

        NSLayoutConstraint.activate([
            leftPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 260),
            leftPane.widthAnchor.constraint(lessThanOrEqualToConstant: 380),

            statusDot.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 12),
            statusDot.topAnchor.constraint(equalTo: leftPane.topAnchor, constant: 14),
            statusDot.widthAnchor.constraint(equalToConstant: 8),
            statusDot.heightAnchor.constraint(equalToConstant: 8),

            statusLabel.leadingAnchor.constraint(equalTo: statusDot.trailingAnchor, constant: 6),
            statusLabel.centerYAnchor.constraint(equalTo: statusDot.centerYAnchor),
            statusLabel.trailingAnchor.constraint(lessThanOrEqualTo: syncButton.leadingAnchor, constant: -6),

            syncButton.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),
            syncButton.centerYAnchor.constraint(equalTo: statusDot.centerYAnchor),

            tabControl.topAnchor.constraint(equalTo: statusDot.bottomAnchor, constant: 10),
            tabControl.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 10),
            tabControl.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),

            searchField.topAnchor.constraint(equalTo: tabControl.bottomAnchor, constant: 8),
            searchField.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 10),
            searchField.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),

            sidebarScroll.topAnchor.constraint(equalTo: searchField.bottomAnchor, constant: 8),
            sidebarScroll.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor),
            sidebarScroll.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor),
            sidebarScroll.bottomAnchor.constraint(equalTo: leftPane.bottomAnchor)
        ])

        // RIGHT PANE: Thread Header + Message Table + Compose Bar
        let rightPane = NSView()
        rightPane.translatesAutoresizingMaskIntoConstraints = false

        let headerBar = NSView()
        headerBar.translatesAutoresizingMaskIntoConstraints = false

        threadAvatar.imageScaling = .scaleProportionallyUpOrDown
        threadAvatar.wantsLayer = true
        threadAvatar.layer?.cornerRadius = 16
        threadAvatar.layer?.masksToBounds = true
        threadAvatar.translatesAutoresizingMaskIntoConstraints = false

        threadHeaderLabel.font = NSFont.systemFont(ofSize: 15, weight: .semibold)
        threadHeaderLabel.lineBreakMode = .byTruncatingTail
        threadHeaderLabel.translatesAutoresizingMaskIntoConstraints = false

        archiveToggleButton.bezelStyle = .rounded
        archiveToggleButton.controlSize = .small
        archiveToggleButton.target = self
        archiveToggleButton.action = #selector(toggleArchiveSelectedChat)
        archiveToggleButton.isHidden = true
        archiveToggleButton.translatesAutoresizingMaskIntoConstraints = false

        headerBar.addSubview(threadAvatar)
        headerBar.addSubview(threadHeaderLabel)
        headerBar.addSubview(archiveToggleButton)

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

        for v in [headerBar, headerSep, messageScroll, composeSep, composeField, sendButton] as [NSView] {
            rightPane.addSubview(v)
        }

        NSLayoutConstraint.activate([
            rightPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 420),

            headerBar.topAnchor.constraint(equalTo: rightPane.topAnchor),
            headerBar.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            headerBar.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            headerBar.heightAnchor.constraint(equalToConstant: 48),

            threadAvatar.leadingAnchor.constraint(equalTo: headerBar.leadingAnchor, constant: 14),
            threadAvatar.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),
            threadAvatar.widthAnchor.constraint(equalToConstant: 32),
            threadAvatar.heightAnchor.constraint(equalToConstant: 32),

            threadHeaderLabel.leadingAnchor.constraint(equalTo: threadAvatar.trailingAnchor, constant: 10),
            threadHeaderLabel.trailingAnchor.constraint(lessThanOrEqualTo: archiveToggleButton.leadingAnchor, constant: -10),
            threadHeaderLabel.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

            archiveToggleButton.trailingAnchor.constraint(equalTo: headerBar.trailingAnchor, constant: -14),
            archiveToggleButton.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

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
        splitView.setPosition(300, ofDividerAt: 0)
    }

    // MARK: - Actions

    @objc private func triggerFullSync() {
        statusLabel.stringValue = "Syncing contacts & archives..."
        ipc.send(IPCRequest(cmd: "sync_all"))
    }

    @objc private func tabChanged() {
        currentTab = SidebarTab(rawValue: tabControl.selectedSegment) ?? .chats
        applySidebarFilter()
    }

    @objc private func toggleArchiveSelectedChat() {
        guard let chatID = selectedChatID,
              let chat = allChats.first(where: { $0.id == chatID }) else { return }
        ipc.send(IPCRequest(cmd: "set_archived", chatID: chatID, archived: !chat.isArchived))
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
        let archivedCount = chats.filter { $0.isArchived }.count
        tabControl.setLabel(archivedCount > 0 ? "Archived (\(archivedCount))" : "Archived", forSegment: 1)
        applySidebarFilter()
        refreshThreadHeader()
    }

    func updateContacts(_ contacts: [ContactItem]) {
        allContacts = contacts
        tabControl.setLabel(contacts.isEmpty ? "Contacts" : "Contacts (\(contacts.count))", forSegment: 2)
        if currentTab == .contacts {
            applySidebarFilter()
        }
    }

    func updateAvatar(jid: String, path: String) {
        var changed = false
        for i in allChats.indices where allChats[i].id == jid {
            allChats[i].avatarPath = path
            changed = true
        }
        for i in allContacts.indices where allContacts[i].jid == jid {
            allContacts[i].avatarPath = path
            changed = true
        }
        if changed {
            applySidebarFilter()
            if selectedChatID == jid {
                refreshThreadHeader()
            }
        }
    }

    func updateMediaReady(chatID: String, msgID: String, mediaPath: String) {
        guard chatID == selectedChatID else { return }
        if let idx = messages.firstIndex(where: { $0.id == msgID }) {
            messages[idx].mediaPath = mediaPath
            messageTable.reloadData()
        }
    }

    func updateMessages(for chatID: String, items: [ChatMessage]) {
        guard chatID == selectedChatID else { return }
        messages = items
        messageTable.reloadData()
        scrollToBottom()
    }

    func appendMessage(_ msg: ChatMessage) {
        guard msg.chatID == selectedChatID else { return }
        if let idx = messages.firstIndex(where: { $0.id == msg.id }) {
            messages[idx] = msg
        } else {
            messages.append(msg)
        }
        messageTable.reloadData()
        scrollToBottom()
    }

    func selectChat(id chatID: String, fallbackTitle: String? = nil) {
        selectedChatID = chatID
        refreshThreadHeader(fallbackTitle: fallbackTitle)
        composeField.isEnabled = true
        sendButton.isEnabled = true
        ipc.send(IPCRequest(cmd: "get_messages", chatID: chatID, limit: 150))
        ipc.send(IPCRequest(cmd: "mark_read", chatID: chatID))
    }

    private func refreshThreadHeader(fallbackTitle: String? = nil) {
        guard let chatID = selectedChatID else {
            threadAvatar.image = nil
            threadHeaderLabel.stringValue = "Select a conversation"
            archiveToggleButton.isHidden = true
            return
        }
        if let chat = allChats.first(where: { $0.id == chatID }) {
            threadHeaderLabel.stringValue = chat.title
            threadAvatar.image = MediaManager.shared.cachedImage(atPath: chat.avatarPath, maxDimension: 64)
                ?? MediaManager.shared.initialsAvatar(title: chat.title, size: 32)
            archiveToggleButton.title = chat.isArchived ? "Unarchive" : "Archive"
            archiveToggleButton.isHidden = false
        } else if let fallback = fallbackTitle {
            threadHeaderLabel.stringValue = fallback
            threadAvatar.image = MediaManager.shared.initialsAvatar(title: fallback, size: 32)
            archiveToggleButton.isHidden = true
        }
    }

    private func applySidebarFilter() {
        let query = searchField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()

        switch currentTab {
        case .chats:
            let base = allChats.filter { !$0.isArchived }
            filteredChats = query.isEmpty ? base : base.filter {
                $0.title.lowercased().contains(query) || $0.lastMessage.lowercased().contains(query)
            }
        case .archived:
            let base = allChats.filter { $0.isArchived }
            filteredChats = query.isEmpty ? base : base.filter {
                $0.title.lowercased().contains(query) || $0.lastMessage.lowercased().contains(query)
            }
        case .contacts:
            filteredContacts = query.isEmpty ? allContacts : allContacts.filter {
                $0.displayName.lowercased().contains(query) || ($0.phone?.lowercased().contains(query) ?? false)
            }
        }

        sidebarTable.reloadData()
        if currentTab != .contacts, let sel = selectedChatID, let idx = filteredChats.firstIndex(where: { $0.id == sel }) {
            sidebarTable.selectRowIndexes(IndexSet(integer: idx), byExtendingSelection: false)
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

    // MARK: - NSSearchFieldDelegate / NSTextFieldDelegate

    func controlTextDidChange(_ obj: Notification) {
        if let field = obj.object as? NSSearchField, field === searchField {
            applySidebarFilter()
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
        if tableView === sidebarTable {
            return currentTab == .contacts ? filteredContacts.count : filteredChats.count
        }
        return messages.count
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        if tableView === sidebarTable {
            if currentTab == .contacts {
                return makeContactCell(contact: filteredContacts[row])
            }
            return makeChatCell(chat: filteredChats[row])
        }
        return makeMessageCell(msg: messages[row])
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        guard let tv = notification.object as? NSTableView, tv === sidebarTable else { return }
        let row = sidebarTable.selectedRow
        guard row >= 0 else { return }

        if currentTab == .contacts {
            guard row < filteredContacts.count else { return }
            let contact = filteredContacts[row]
            ipc.send(IPCRequest(cmd: "open_contact", chatID: contact.jid, text: contact.displayName))
            selectChat(id: contact.jid, fallbackTitle: contact.displayName)
            return
        }

        guard row < filteredChats.count else { return }
        let chat = filteredChats[row]
        if chat.id != selectedChatID {
            selectChat(id: chat.id, fallbackTitle: chat.title)
        }
    }

    private func makeAvatarView(path: String?, title: String, size: CGFloat) -> NSImageView {
        let iv = NSImageView()
        iv.image = MediaManager.shared.cachedImage(atPath: path, maxDimension: size * 2)
            ?? MediaManager.shared.initialsAvatar(title: title, size: size)
        iv.imageScaling = .scaleProportionallyUpOrDown
        iv.wantsLayer = true
        iv.layer?.cornerRadius = size / 2
        iv.layer?.masksToBounds = true
        iv.translatesAutoresizingMaskIntoConstraints = false
        return iv
    }

    private func makeChatCell(chat: Chat) -> NSView {
        let cell = NSTableCellView()

        let avatar = makeAvatarView(path: chat.avatarPath, title: chat.title, size: 38)

        let title = NSTextField(labelWithString: chat.title)
        title.font = NSFont.systemFont(ofSize: 13, weight: chat.unreadCount > 0 ? .bold : .medium)
        title.lineBreakMode = .byTruncatingTail

        let time = NSTextField(labelWithString: formatTimestamp(chat.lastTimestamp))
        time.font = NSFont.systemFont(ofSize: 10)
        time.textColor = .tertiaryLabelColor
        time.setContentHuggingPriority(.required, for: .horizontal)

        let preview = NSTextField(labelWithString: chat.lastMessage.isEmpty ? " " : chat.lastMessage)
        preview.font = NSFont.systemFont(ofSize: 12)
        preview.textColor = .secondaryLabelColor
        preview.lineBreakMode = .byTruncatingTail

        for v in [avatar, title, time, preview] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            cell.addSubview(v)
        }

        NSLayoutConstraint.activate([
            avatar.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 10),
            avatar.centerYAnchor.constraint(equalTo: cell.centerYAnchor),
            avatar.widthAnchor.constraint(equalToConstant: 38),
            avatar.heightAnchor.constraint(equalToConstant: 38),

            title.leadingAnchor.constraint(equalTo: avatar.trailingAnchor, constant: 10),
            title.topAnchor.constraint(equalTo: cell.topAnchor, constant: 11),
            title.trailingAnchor.constraint(lessThanOrEqualTo: time.leadingAnchor, constant: -6),

            time.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -10),
            time.centerYAnchor.constraint(equalTo: title.centerYAnchor),

            preview.topAnchor.constraint(equalTo: title.bottomAnchor, constant: 3),
            preview.leadingAnchor.constraint(equalTo: title.leadingAnchor),
            preview.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: chat.unreadCount > 0 ? -34 : -10)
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

    private func makeContactCell(contact: ContactItem) -> NSView {
        let cell = NSTableCellView()

        let avatar = makeAvatarView(path: contact.avatarPath, title: contact.displayName, size: 36)

        let name = NSTextField(labelWithString: contact.displayName)
        name.font = NSFont.systemFont(ofSize: 13, weight: .medium)
        name.lineBreakMode = .byTruncatingTail

        let subtitleText = contact.phone ?? contact.pushName ?? ""
        let sub = NSTextField(labelWithString: subtitleText)
        sub.font = NSFont.systemFont(ofSize: 11)
        sub.textColor = .secondaryLabelColor
        sub.lineBreakMode = .byTruncatingTail

        for v in [avatar, name, sub] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            cell.addSubview(v)
        }

        NSLayoutConstraint.activate([
            avatar.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 10),
            avatar.centerYAnchor.constraint(equalTo: cell.centerYAnchor),
            avatar.widthAnchor.constraint(equalToConstant: 36),
            avatar.heightAnchor.constraint(equalToConstant: 36),

            name.leadingAnchor.constraint(equalTo: avatar.trailingAnchor, constant: 10),
            name.topAnchor.constraint(equalTo: cell.topAnchor, constant: 12),
            name.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -10),

            sub.topAnchor.constraint(equalTo: name.bottomAnchor, constant: 2),
            sub.leadingAnchor.constraint(equalTo: name.leadingAnchor),
            sub.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -10)
        ])

        return cell
    }

    private func makeMessageCell(msg: ChatMessage) -> NSView {
        let cell = NSTableCellView()
        let isSticker = (msg.mediaType == "sticker")

        let bubble = NSView()
        bubble.wantsLayer = true
        bubble.layer?.cornerRadius = 11
        if isSticker {
            bubble.layer?.backgroundColor = NSColor.clear.cgColor
        } else {
            bubble.layer?.backgroundColor = msg.isFromMe
                ? NSColor.controlAccentColor.withAlphaComponent(0.18).cgColor
                : NSColor.quaternaryLabelColor.withAlphaComponent(0.18).cgColor
        }
        bubble.translatesAutoresizingMaskIntoConstraints = false
        cell.addSubview(bubble)

        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 5
        stack.translatesAutoresizingMaskIntoConstraints = false
        bubble.addSubview(stack)

        let headerText = "\(msg.senderName)  •  \(formatTimestamp(msg.timestamp))"
        let meta = NSTextField(labelWithString: headerText)
        meta.font = NSFont.systemFont(ofSize: 10, weight: .medium)
        meta.textColor = .secondaryLabelColor
        stack.addArrangedSubview(meta)

        let mType = msg.mediaType ?? ""
        let mPath = msg.mediaPath ?? ""

        if !mType.isEmpty {
            if !mPath.isEmpty && FileManager.default.fileExists(atPath: mPath) {
                switch mType {
                case "sticker":
                    let iv = NSImageView()
                    iv.image = MediaManager.shared.cachedImage(atPath: mPath, maxDimension: 180)
                    iv.imageScaling = .scaleProportionallyUpOrDown
                    iv.translatesAutoresizingMaskIntoConstraints = false
                    NSLayoutConstraint.activate([
                        iv.widthAnchor.constraint(equalToConstant: 140),
                        iv.heightAnchor.constraint(equalToConstant: 140)
                    ])
                    stack.addArrangedSubview(iv)

                case "image":
                    let iv = ClickableImageView()
                    iv.image = MediaManager.shared.cachedImage(atPath: mPath, maxDimension: 320)
                    iv.imageScaling = .scaleProportionallyUpOrDown
                    iv.wantsLayer = true
                    iv.layer?.cornerRadius = 8
                    iv.layer?.masksToBounds = true
                    iv.onClick = {
                        MediaManager.shared.openImageViewer(path: mPath, title: msg.senderName)
                    }
                    iv.translatesAutoresizingMaskIntoConstraints = false
                    let sz = aspectFit(size: iv.image?.size ?? NSSize(width: 240, height: 180), maxW: 280, maxH: 260)
                    NSLayoutConstraint.activate([
                        iv.widthAnchor.constraint(equalToConstant: sz.width),
                        iv.heightAnchor.constraint(equalToConstant: sz.height)
                    ])
                    stack.addArrangedSubview(iv)

                case "audio":
                    let isPlaying = (MediaManager.shared.playingMsgID == msg.id)
                    let dur = formatDuration(msg.mediaDuration ?? 0)
                    let btnTitle = isPlaying ? "⏸ Pause Voice Note (\(dur))" : "▶ Play Voice Note (\(dur))"
                    let btn = ActionButton(title: btnTitle) {
                        MediaManager.shared.toggleVoiceNote(msgID: msg.id, path: mPath)
                    }
                    btn.bezelStyle = .rounded
                    stack.addArrangedSubview(btn)

                case "video":
                    let container = NSView()
                    container.wantsLayer = true
                    container.layer?.cornerRadius = 8
                    container.layer?.masksToBounds = true
                    container.layer?.backgroundColor = NSColor.black.withAlphaComponent(0.75).cgColor
                    container.translatesAutoresizingMaskIntoConstraints = false

                    let thumbIV = ClickableImageView()
                    thumbIV.imageScaling = .scaleProportionallyUpOrDown
                    thumbIV.translatesAutoresizingMaskIntoConstraints = false
                    thumbIV.onClick = {
                        MediaManager.shared.openVideoPlayer(path: mPath, title: msg.senderName)
                    }
                    MediaManager.shared.videoThumbnail(atPath: mPath) { img in
                        thumbIV.image = img
                    }

                    let playLabel = NSTextField(labelWithString: "▶ Video  \(formatDuration(msg.mediaDuration ?? 0))")
                    playLabel.font = NSFont.systemFont(ofSize: 12, weight: .semibold)
                    playLabel.textColor = .white
                    playLabel.wantsLayer = true
                    playLabel.layer?.backgroundColor = NSColor.black.withAlphaComponent(0.6).cgColor
                    playLabel.layer?.cornerRadius = 6
                    playLabel.translatesAutoresizingMaskIntoConstraints = false

                    container.addSubview(thumbIV)
                    container.addSubview(playLabel)
                    NSLayoutConstraint.activate([
                        container.widthAnchor.constraint(equalToConstant: 250),
                        container.heightAnchor.constraint(equalToConstant: 155),
                        thumbIV.topAnchor.constraint(equalTo: container.topAnchor),
                        thumbIV.bottomAnchor.constraint(equalTo: container.bottomAnchor),
                        thumbIV.leadingAnchor.constraint(equalTo: container.leadingAnchor),
                        thumbIV.trailingAnchor.constraint(equalTo: container.trailingAnchor),
                        playLabel.centerXAnchor.constraint(equalTo: container.centerXAnchor),
                        playLabel.centerYAnchor.constraint(equalTo: container.centerYAnchor)
                    ])
                    stack.addArrangedSubview(container)

                default: // document
                    let fn = msg.mediaFilename ?? msg.body
                    let btn = ActionButton(title: "📄 Open \(fn)") {
                        NSWorkspace.shared.open(URL(fileURLWithPath: mPath))
                    }
                    btn.bezelStyle = .rounded
                    stack.addArrangedSubview(btn)
                }
            } else {
                let btn = ActionButton(title: "⬇ Download \(mType.capitalized)") { [weak self] in
                    self?.ipc.send(IPCRequest(cmd: "download_media", chatID: msg.chatID, msgID: msg.id))
                }
                btn.bezelStyle = .rounded
                btn.controlSize = .small
                stack.addArrangedSubview(btn)
            }
        }

        // Show text body if it's a text message or a photo/video caption (skip generic placeholders when media rendered)
        let hideDefaultPlaceholder = !mType.isEmpty && (msg.body == "Photo" || msg.body == "Video" || msg.body == "Sticker" || msg.body == "Voice Note" || msg.body == "Audio" || msg.body == msg.mediaFilename)
        if !msg.body.isEmpty && !hideDefaultPlaceholder {
            let body = NSTextField(wrappingLabelWithString: msg.body)
            body.font = NSFont.systemFont(ofSize: 13)
            body.isSelectable = true
            body.lineBreakMode = .byWordWrapping
            body.maximumNumberOfLines = 0
            body.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            stack.addArrangedSubview(body)
        }

        var constraints: [NSLayoutConstraint] = [
            bubble.topAnchor.constraint(equalTo: cell.topAnchor, constant: 4),
            bubble.bottomAnchor.constraint(equalTo: cell.bottomAnchor, constant: -4),
            bubble.widthAnchor.constraint(lessThanOrEqualTo: cell.widthAnchor, multiplier: 0.78),

            stack.topAnchor.constraint(equalTo: bubble.topAnchor, constant: 7),
            stack.bottomAnchor.constraint(equalTo: bubble.bottomAnchor, constant: -8),
            stack.leadingAnchor.constraint(equalTo: bubble.leadingAnchor, constant: 10),
            stack.trailingAnchor.constraint(equalTo: bubble.trailingAnchor, constant: -10)
        ]

        if msg.isFromMe {
            constraints.append(bubble.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -14))
        } else {
            constraints.append(bubble.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 14))
        }

        NSLayoutConstraint.activate(constraints)
        return cell
    }

    private func aspectFit(size: NSSize, maxW: CGFloat, maxH: CGFloat) -> NSSize {
        let w = max(size.width, 1)
        let h = max(size.height, 1)
        let scale = min(1.0, min(maxW / w, maxH / h))
        return NSSize(width: max(120, floor(w * scale)), height: max(90, floor(h * scale)))
    }

    private func formatDuration(_ secs: Int) -> String {
        guard secs > 0 else { return "0:00" }
        return String(format: "%d:%02d", secs / 60, secs % 60)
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
