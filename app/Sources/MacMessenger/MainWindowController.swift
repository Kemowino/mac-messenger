import AppKit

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

/// Drag-and-drop container for sending files directly into the active conversation.
final class DropTargetView: NSView {
    var onFilesDropped: (([URL]) -> Void)?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        registerForDraggedTypes([.fileURL])
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
        guard sender.draggingPasteboard.canReadObject(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) else {
            return []
        }
        return .copy
    }

    override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
        guard let urls = sender.draggingPasteboard.readObjects(
            forClasses: [NSURL.self],
            options: [.urlReadingFileURLsOnly: true]
        ) as? [URL], !urls.isEmpty else {
            return false
        }
        onFilesDropped?(urls)
        return true
    }
}

enum SidebarTab: Int {
    case chats = 0
    case archived = 1
    case contacts = 2
    case search = 3
}

enum NetworkFilter: Int {
    case all = 0
    case whatsapp = 1
    case telegram = 2
}

private enum ComposeMode {
    case normal
    case replying(ChatMessage)
    case editing(ChatMessage)
}

final class MainWindowController: NSWindowController, NSWindowDelegate, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate, NSMenuDelegate {
    private let ipc: IPCClient
    private let voiceRecorder = VoiceRecorder()
    private let quickSwitcher = QuickSwitcherController()

    private let splitView = NSSplitView()
    private let waDot = NSView()
    private let tgDot = NSView()
    private let statusLabel = NSTextField(labelWithString: "Starting daemon...")
    private let connectTGButton = NSButton(title: "+ TG", target: nil, action: nil)
    private let syncButton = NSButton(title: "Sync", target: nil, action: nil)

    private let networkControl = NSSegmentedControl(labels: ["All", "WhatsApp", "Telegram"], trackingMode: .selectOne, target: nil, action: nil)
    private let tabControl = NSSegmentedControl(labels: ["Chats", "Archived", "Contacts", "Search"], trackingMode: .selectOne, target: nil, action: nil)
    private let searchField = NSSearchField()

    private let sidebarTable = NSTableView()
    private let sidebarScroll = NSScrollView()

    private let rightPane = DropTargetView()
    private let threadAvatar = NSImageView()
    private let threadNetworkBadge = NSTextField(labelWithString: "")
    private let threadHeaderLabel = NSTextField(labelWithString: "Select a conversation")
    private let muteToggleButton = NSButton(title: "Mute", target: nil, action: nil)
    private let archiveToggleButton = NSButton(title: "Archive", target: nil, action: nil)
    private let messageTable = NSTableView()
    private let messageScroll = NSScrollView()

    // Reply / Edit Banner above compose bar
    private let modeBanner = NSView()
    private let modeBannerLabel = NSTextField(labelWithString: "")
    private let modeCancelButton = NSButton(title: "✕", target: nil, action: nil)
    private var modeBannerHeightConstraint: NSLayoutConstraint!

    private let attachButton = NSButton(title: "📎", target: nil, action: nil)
    private let recordButton = NSButton(title: "🎤", target: nil, action: nil)
    private let composeField = NSTextField()
    private let sendButton = NSButton(title: "Send", target: nil, action: nil)

    private var currentNetworkFilter: NetworkFilter = .all
    private var currentTab: SidebarTab = .chats
    private var waStatus = "starting"
    private var tgStatus = "unconfigured"
    private var savedTGAPIID: Int = 0
    private var savedTGAPIHash: String = ""

    private var allChats: [Chat] = []
    private var filteredChats: [Chat] = []
    private var allContacts: [ContactItem] = []
    private var filteredContacts: [ContactItem] = []
    private var searchResults: [SearchResultItem] = []
    private var searchDebounce: DispatchWorkItem?

    private var selectedChatID: String?
    private var messages: [ChatMessage] = []
    private var hasMoreMessages = false
    private var isLoadingOlder = false
    private var composeMode: ComposeMode = .normal
    private var contextMenuMessage: ChatMessage?

    private var qrSheetWindow: NSWindow?
    private var qrViewController: QRViewController?
    private var tgSheetWindow: NSWindow?
    private var tgAuthController: TelegramAuthViewController?

    private static let quickEmojis = ["👍", "❤️", "😂", "😮", "😢", "🙏", "🔥"]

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

    var onVisibilityChanged: ((Bool, String?) -> Void)?

    var activeChatID: String? {
        selectedChatID
    }

    var isWindowActivelyVisible: Bool {
        guard let w = window else { return false }
        return w.isVisible && !w.isMiniaturized && !NSApp.isHidden
    }

    init(ipc: IPCClient) {
        self.ipc = ipc
        let win = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 1040, height: 720),
            styleMask: [.titled, .closable, .miniaturizable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.title = "MacMessenger"
        win.minSize = NSSize(width: 760, height: 500)
        win.center()
        win.isReleasedWhenClosed = false
        super.init(window: win)
        win.delegate = self

        MediaManager.shared.onAudioStateChanged = { [weak self] _ in
            DispatchQueue.main.async {
                self?.messageTable.reloadData()
            }
        }

        quickSwitcher.onSelect = { [weak self] entry in
            guard let self = self else { return }
            self.ipc.send(IPCRequest(cmd: "open_contact", chatID: entry.id, text: entry.title))
            self.selectChat(id: entry.id, fallbackTitle: entry.title)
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

        // LEFT PANE
        let leftPane = NSView()
        leftPane.translatesAutoresizingMaskIntoConstraints = false

        waDot.wantsLayer = true
        waDot.layer?.cornerRadius = 4
        waDot.layer?.backgroundColor = NSColor.systemOrange.cgColor
        waDot.toolTip = "WhatsApp status"
        waDot.translatesAutoresizingMaskIntoConstraints = false

        tgDot.wantsLayer = true
        tgDot.layer?.cornerRadius = 4
        tgDot.layer?.backgroundColor = NSColor.systemGray.cgColor
        tgDot.toolTip = "Telegram status"
        tgDot.translatesAutoresizingMaskIntoConstraints = false

        statusLabel.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.lineBreakMode = .byTruncatingTail
        statusLabel.translatesAutoresizingMaskIntoConstraints = false

        connectTGButton.bezelStyle = .rounded
        connectTGButton.controlSize = .small
        connectTGButton.font = NSFont.systemFont(ofSize: 11)
        connectTGButton.target = self
        connectTGButton.action = #selector(openTelegramSetupSheet)
        connectTGButton.translatesAutoresizingMaskIntoConstraints = false

        syncButton.bezelStyle = .rounded
        syncButton.controlSize = .small
        syncButton.font = NSFont.systemFont(ofSize: 11)
        syncButton.target = self
        syncButton.action = #selector(triggerFullSync)
        syncButton.translatesAutoresizingMaskIntoConstraints = false

        networkControl.selectedSegment = 0
        networkControl.segmentDistribution = .fillEqually
        networkControl.controlSize = .small
        networkControl.target = self
        networkControl.action = #selector(networkFilterChanged)
        networkControl.translatesAutoresizingMaskIntoConstraints = false

        tabControl.selectedSegment = 0
        tabControl.segmentDistribution = .fillEqually
        tabControl.controlSize = .small
        tabControl.target = self
        tabControl.action = #selector(tabChanged)
        tabControl.translatesAutoresizingMaskIntoConstraints = false

        searchField.placeholderString = "Filter chats or switch to Search tab..."
        searchField.delegate = self
        searchField.translatesAutoresizingMaskIntoConstraints = false

        let sidebarCol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("SidebarCol"))
        sidebarCol.resizingMask = .autoresizingMask
        sidebarTable.addTableColumn(sidebarCol)
        sidebarTable.headerView = nil
        sidebarTable.rowHeight = 62
        sidebarTable.selectionHighlightStyle = .regular
        sidebarTable.dataSource = self
        sidebarTable.delegate = self

        sidebarScroll.documentView = sidebarTable
        sidebarScroll.hasVerticalScroller = true
        sidebarScroll.drawsBackground = false
        sidebarScroll.translatesAutoresizingMaskIntoConstraints = false

        for v in [waDot, tgDot, statusLabel, connectTGButton, syncButton, networkControl, tabControl, searchField, sidebarScroll] as [NSView] {
            leftPane.addSubview(v)
        }

        NSLayoutConstraint.activate([
            leftPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 295),
            leftPane.widthAnchor.constraint(lessThanOrEqualToConstant: 420),

            waDot.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 12),
            waDot.topAnchor.constraint(equalTo: leftPane.topAnchor, constant: 14),
            waDot.widthAnchor.constraint(equalToConstant: 8),
            waDot.heightAnchor.constraint(equalToConstant: 8),

            tgDot.leadingAnchor.constraint(equalTo: waDot.trailingAnchor, constant: 4),
            tgDot.centerYAnchor.constraint(equalTo: waDot.centerYAnchor),
            tgDot.widthAnchor.constraint(equalToConstant: 8),
            tgDot.heightAnchor.constraint(equalToConstant: 8),

            statusLabel.leadingAnchor.constraint(equalTo: tgDot.trailingAnchor, constant: 6),
            statusLabel.centerYAnchor.constraint(equalTo: waDot.centerYAnchor),
            statusLabel.trailingAnchor.constraint(lessThanOrEqualTo: connectTGButton.leadingAnchor, constant: -4),

            syncButton.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),
            syncButton.centerYAnchor.constraint(equalTo: waDot.centerYAnchor),

            connectTGButton.trailingAnchor.constraint(equalTo: syncButton.leadingAnchor, constant: -4),
            connectTGButton.centerYAnchor.constraint(equalTo: waDot.centerYAnchor),

            networkControl.topAnchor.constraint(equalTo: waDot.bottomAnchor, constant: 10),
            networkControl.leadingAnchor.constraint(equalTo: leftPane.leadingAnchor, constant: 10),
            networkControl.trailingAnchor.constraint(equalTo: leftPane.trailingAnchor, constant: -10),

            tabControl.topAnchor.constraint(equalTo: networkControl.bottomAnchor, constant: 6),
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

        // RIGHT PANE (DropTargetView for drag-and-drop file sending)
        rightPane.translatesAutoresizingMaskIntoConstraints = false
        rightPane.onFilesDropped = { [weak self] urls in
            self?.sendDroppedFiles(urls)
        }

        let headerBar = NSView()
        headerBar.translatesAutoresizingMaskIntoConstraints = false

        threadAvatar.imageScaling = .scaleProportionallyUpOrDown
        threadAvatar.wantsLayer = true
        threadAvatar.layer?.cornerRadius = 16
        threadAvatar.layer?.masksToBounds = true
        threadAvatar.translatesAutoresizingMaskIntoConstraints = false

        threadNetworkBadge.font = NSFont.systemFont(ofSize: 9, weight: .bold)
        threadNetworkBadge.textColor = .white
        threadNetworkBadge.alignment = .center
        threadNetworkBadge.wantsLayer = true
        threadNetworkBadge.layer?.cornerRadius = 4
        threadNetworkBadge.isHidden = true
        threadNetworkBadge.translatesAutoresizingMaskIntoConstraints = false

        threadHeaderLabel.font = NSFont.systemFont(ofSize: 15, weight: .semibold)
        threadHeaderLabel.lineBreakMode = .byTruncatingTail
        threadHeaderLabel.translatesAutoresizingMaskIntoConstraints = false

        muteToggleButton.bezelStyle = .rounded
        muteToggleButton.controlSize = .small
        muteToggleButton.target = self
        muteToggleButton.action = #selector(toggleMuteSelectedChat)
        muteToggleButton.isHidden = true
        muteToggleButton.translatesAutoresizingMaskIntoConstraints = false

        archiveToggleButton.bezelStyle = .rounded
        archiveToggleButton.controlSize = .small
        archiveToggleButton.target = self
        archiveToggleButton.action = #selector(toggleArchiveSelectedChat)
        archiveToggleButton.isHidden = true
        archiveToggleButton.translatesAutoresizingMaskIntoConstraints = false

        for v in [threadAvatar, threadNetworkBadge, threadHeaderLabel, muteToggleButton, archiveToggleButton] as [NSView] {
            headerBar.addSubview(v)
        }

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

        let ctxMenu = NSMenu()
        ctxMenu.delegate = self
        messageTable.menu = ctxMenu

        messageScroll.documentView = messageTable
        messageScroll.hasVerticalScroller = true
        messageScroll.translatesAutoresizingMaskIntoConstraints = false
        messageScroll.contentView.postsBoundsChangedNotifications = true
        NotificationCenter.default.addObserver(
            self,
            selector: #selector(messageScrollDidScroll),
            name: NSView.boundsDidChangeNotification,
            object: messageScroll.contentView
        )

        // Reply / Edit mode banner
        modeBanner.wantsLayer = true
        modeBanner.layer?.backgroundColor = NSColor.controlAccentColor.withAlphaComponent(0.10).cgColor
        modeBanner.isHidden = true
        modeBanner.translatesAutoresizingMaskIntoConstraints = false

        modeBannerLabel.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        modeBannerLabel.textColor = .labelColor
        modeBannerLabel.lineBreakMode = .byTruncatingTail
        modeBannerLabel.translatesAutoresizingMaskIntoConstraints = false

        modeCancelButton.bezelStyle = .inline
        modeCancelButton.isBordered = false
        modeCancelButton.font = NSFont.systemFont(ofSize: 12, weight: .bold)
        modeCancelButton.target = self
        modeCancelButton.action = #selector(clearComposeMode)
        modeCancelButton.translatesAutoresizingMaskIntoConstraints = false

        modeBanner.addSubview(modeBannerLabel)
        modeBanner.addSubview(modeCancelButton)
        modeBannerHeightConstraint = modeBanner.heightAnchor.constraint(equalToConstant: 0)

        let composeSep = NSBox()
        composeSep.boxType = .separator
        composeSep.translatesAutoresizingMaskIntoConstraints = false

        attachButton.bezelStyle = .rounded
        attachButton.toolTip = "Attach photo, video, or file"
        attachButton.target = self
        attachButton.action = #selector(pickAndSendAttachment)
        attachButton.isEnabled = false
        attachButton.translatesAutoresizingMaskIntoConstraints = false

        recordButton.bezelStyle = .rounded
        recordButton.toolTip = "Record & send voice note"
        recordButton.target = self
        recordButton.action = #selector(toggleVoiceRecording)
        recordButton.isEnabled = false
        recordButton.translatesAutoresizingMaskIntoConstraints = false

        composeField.placeholderString = "Write a message... (Cmd+V to paste image, drag files to send)"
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

        for v in [headerBar, headerSep, messageScroll, modeBanner, composeSep, attachButton, recordButton, composeField, sendButton] as [NSView] {
            rightPane.addSubview(v)
        }

        NSLayoutConstraint.activate([
            rightPane.widthAnchor.constraint(greaterThanOrEqualToConstant: 440),

            headerBar.topAnchor.constraint(equalTo: rightPane.topAnchor),
            headerBar.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            headerBar.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            headerBar.heightAnchor.constraint(equalToConstant: 48),

            threadAvatar.leadingAnchor.constraint(equalTo: headerBar.leadingAnchor, constant: 14),
            threadAvatar.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),
            threadAvatar.widthAnchor.constraint(equalToConstant: 32),
            threadAvatar.heightAnchor.constraint(equalToConstant: 32),

            threadNetworkBadge.leadingAnchor.constraint(equalTo: threadAvatar.trailingAnchor, constant: 10),
            threadNetworkBadge.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),
            threadNetworkBadge.widthAnchor.constraint(equalToConstant: 24),
            threadNetworkBadge.heightAnchor.constraint(equalToConstant: 16),

            threadHeaderLabel.leadingAnchor.constraint(equalTo: threadNetworkBadge.trailingAnchor, constant: 8),
            threadHeaderLabel.trailingAnchor.constraint(lessThanOrEqualTo: muteToggleButton.leadingAnchor, constant: -8),
            threadHeaderLabel.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

            muteToggleButton.trailingAnchor.constraint(equalTo: archiveToggleButton.leadingAnchor, constant: -6),
            muteToggleButton.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

            archiveToggleButton.trailingAnchor.constraint(equalTo: headerBar.trailingAnchor, constant: -14),
            archiveToggleButton.centerYAnchor.constraint(equalTo: headerBar.centerYAnchor),

            headerSep.topAnchor.constraint(equalTo: headerBar.bottomAnchor),
            headerSep.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            headerSep.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),

            messageScroll.topAnchor.constraint(equalTo: headerSep.bottomAnchor),
            messageScroll.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            messageScroll.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            messageScroll.bottomAnchor.constraint(equalTo: modeBanner.topAnchor),

            modeBanner.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            modeBanner.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            modeBanner.bottomAnchor.constraint(equalTo: composeSep.topAnchor),
            modeBannerHeightConstraint,

            modeBannerLabel.leadingAnchor.constraint(equalTo: modeBanner.leadingAnchor, constant: 14),
            modeBannerLabel.trailingAnchor.constraint(lessThanOrEqualTo: modeCancelButton.leadingAnchor, constant: -8),
            modeBannerLabel.centerYAnchor.constraint(equalTo: modeBanner.centerYAnchor),

            modeCancelButton.trailingAnchor.constraint(equalTo: modeBanner.trailingAnchor, constant: -12),
            modeCancelButton.centerYAnchor.constraint(equalTo: modeBanner.centerYAnchor),

            composeSep.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor),
            composeSep.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor),
            composeSep.bottomAnchor.constraint(equalTo: composeField.topAnchor, constant: -10),

            attachButton.leadingAnchor.constraint(equalTo: rightPane.leadingAnchor, constant: 10),
            attachButton.centerYAnchor.constraint(equalTo: composeField.centerYAnchor),
            attachButton.widthAnchor.constraint(equalToConstant: 34),

            recordButton.leadingAnchor.constraint(equalTo: attachButton.trailingAnchor, constant: 4),
            recordButton.centerYAnchor.constraint(equalTo: composeField.centerYAnchor),
            recordButton.widthAnchor.constraint(equalToConstant: 34),

            composeField.leadingAnchor.constraint(equalTo: recordButton.trailingAnchor, constant: 8),
            composeField.trailingAnchor.constraint(equalTo: sendButton.leadingAnchor, constant: -8),
            composeField.bottomAnchor.constraint(equalTo: rightPane.bottomAnchor, constant: -10),

            sendButton.trailingAnchor.constraint(equalTo: rightPane.trailingAnchor, constant: -12),
            sendButton.centerYAnchor.constraint(equalTo: composeField.centerYAnchor),
            sendButton.widthAnchor.constraint(equalToConstant: 66)
        ])

        splitView.addArrangedSubview(leftPane)
        splitView.addArrangedSubview(rightPane)
        splitView.setPosition(330, ofDividerAt: 0)
    }

    // MARK: - Quick Switcher & Clipboard Image Paste

    func openQuickSwitcher() {
        quickSwitcher.present(chats: allChats, contacts: allContacts, relativeTo: window)
    }

    /// Intercepts Cmd+V when clipboard contains an image (e.g., macOS screenshot) and sends it directly.
    func handleClipboardPasteIfImage() -> Bool {
        guard let chatID = selectedChatID, isWindowActivelyVisible else { return false }
        let pb = NSPasteboard.general
        // If plain text is on clipboard, let normal text pasting happen.
        if let str = pb.string(forType: .string), !str.isEmpty {
            return false
        }
        guard let img = NSImage(pasteboard: pb),
              let tiff = img.tiffRepresentation,
              let rep = NSBitmapImageRep(data: tiff),
              let pngData = rep.representation(using: .png, properties: [:]) else {
            return false
        }
        let tempURL = FileManager.default.temporaryDirectory.appendingPathComponent("macmsg_paste_\(UUID().uuidString).png")
        do {
            try pngData.write(to: tempURL)
            let caption = composeField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
            composeField.stringValue = ""
            let replyID = currentReplyID()
            clearComposeMode()
            ipc.send(IPCRequest(cmd: "send_media", chatID: chatID, text: caption, filePath: tempURL.path, replyToID: replyID))
            return true
        } catch {
            return false
        }
    }

    // MARK: - Actions

    @objc private func triggerFullSync() {
        statusLabel.stringValue = "Syncing all networks..."
        ipc.send(IPCRequest(cmd: "sync_all"))
    }

    @objc private func networkFilterChanged() {
        currentNetworkFilter = NetworkFilter(rawValue: networkControl.selectedSegment) ?? .all
        if currentTab == .search {
            triggerFTS5Search()
        } else {
            applySidebarFilter()
        }
    }

    @objc private func tabChanged() {
        currentTab = SidebarTab(rawValue: tabControl.selectedSegment) ?? .chats
        if currentTab == .search {
            searchField.placeholderString = "Full-text search across all messages..."
            window?.makeFirstResponder(searchField)
            triggerFTS5Search()
        } else {
            searchField.placeholderString = "Filter chats or switch to Search tab..."
            applySidebarFilter()
        }
    }

    @objc private func toggleArchiveSelectedChat() {
        guard let chatID = selectedChatID,
              let chat = allChats.first(where: { $0.id == chatID }) else { return }
        ipc.send(IPCRequest(cmd: "set_archived", chatID: chatID, archived: !chat.isArchived))
    }

    @objc private func toggleMuteSelectedChat() {
        guard let chatID = selectedChatID,
              let chat = allChats.first(where: { $0.id == chatID }) else { return }
        ipc.send(IPCRequest(cmd: "set_muted", chatID: chatID, muted: !chat.muted))
    }

    @objc private func pickAndSendAttachment() {
        guard let chatID = selectedChatID, let win = window else { return }
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = true
        panel.beginSheetModal(for: win) { [weak self] resp in
            guard resp == .OK, let self = self else { return }
            let caption = self.composeField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
            self.composeField.stringValue = ""
            let replyID = self.currentReplyID()
            self.clearComposeMode()
            for (idx, url) in panel.urls.enumerated() {
                self.ipc.send(IPCRequest(
                    cmd: "send_media",
                    chatID: chatID,
                    text: idx == 0 ? caption : nil,
                    filePath: url.path,
                    replyToID: idx == 0 ? replyID : nil
                ))
            }
        }
    }

    private func sendDroppedFiles(_ urls: [URL]) {
        guard let chatID = selectedChatID else { return }
        let replyID = currentReplyID()
        clearComposeMode()
        for (idx, url) in urls.enumerated() {
            ipc.send(IPCRequest(
                cmd: "send_media",
                chatID: chatID,
                filePath: url.path,
                replyToID: idx == 0 ? replyID : nil
            ))
        }
    }

    @objc private func toggleVoiceRecording() {
        guard let chatID = selectedChatID else { return }
        if voiceRecorder.isRecording {
            recordButton.title = "🎤"
            if let fileURL = voiceRecorder.stopAndReturnFile() {
                let replyID = currentReplyID()
                clearComposeMode()
                ipc.send(IPCRequest(
                    cmd: "send_media",
                    chatID: chatID,
                    filePath: fileURL.path,
                    replyToID: replyID,
                    isVoice: true
                ))
            }
        } else {
            do {
                try voiceRecorder.start()
                recordButton.title = "⏹"
            } catch {
                let alert = NSAlert()
                alert.messageText = "Voice Note Recording Failed"
                alert.informativeText = error.localizedDescription
                alert.runModal()
            }
        }
    }

    // MARK: - Compose Mode (Reply / Edit)

    private func currentReplyID() -> String? {
        if case .replying(let msg) = composeMode {
            return msg.id
        }
        return nil
    }

    private func setComposeMode(_ mode: ComposeMode) {
        composeMode = mode
        switch mode {
        case .normal:
            modeBanner.isHidden = true
            modeBannerHeightConstraint.constant = 0
            sendButton.title = "Send"
        case .replying(let msg):
            modeBannerLabel.stringValue = "↩ Replying to \(msg.senderName): \(msg.body)"
            modeBanner.isHidden = false
            modeBannerHeightConstraint.constant = 28
            sendButton.title = "Send"
            window?.makeFirstResponder(composeField)
        case .editing(let msg):
            modeBannerLabel.stringValue = "✎ Editing message"
            modeBanner.isHidden = false
            modeBannerHeightConstraint.constant = 28
            composeField.stringValue = msg.body
            sendButton.title = "Save"
            window?.makeFirstResponder(composeField)
        }
    }

    @objc private func clearComposeMode() {
        if case .editing = composeMode {
            composeField.stringValue = ""
        }
        setComposeMode(.normal)
    }

    // MARK: - Infinite Scroll Pagination

    @objc private func messageScrollDidScroll(_ note: Notification) {
        guard hasMoreMessages, !isLoadingOlder, let chatID = selectedChatID, let oldest = messages.first else {
            return
        }
        let visibleTop = messageScroll.contentView.bounds.origin.y
        if visibleTop <= 35 {
            isLoadingOlder = true
            ipc.send(IPCRequest(
                cmd: "load_older_messages",
                chatID: chatID,
                msgID: oldest.id,
                beforeTS: oldest.timestamp,
                limit: 50
            ))
        }
    }

    // MARK: - NSWindowDelegate (App Nap UI Hibernation)

    func windowWillClose(_ notification: Notification) {
        voiceRecorder.stopAndDiscard()
        recordButton.title = "🎤"
        onVisibilityChanged?(false, nil)
    }

    func windowDidMiniaturize(_ notification: Notification) {
        onVisibilityChanged?(false, nil)
    }

    func windowDidDeminiaturize(_ notification: Notification) {
        onVisibilityChanged?(true, selectedChatID)
    }

    func windowDidBecomeKey(_ notification: Notification) {
        onVisibilityChanged?(true, selectedChatID)
    }

    @objc func openTelegramSetupSheet() {
        guard let parentWin = window else { return }
        if tgSheetWindow != nil { return }
        let vc = TelegramAuthViewController(apiID: savedTGAPIID, apiHash: savedTGAPIHash)
        vc.onConnectCredentials = { [weak self] apiID, apiHash in
            self?.savedTGAPIID = apiID
            self?.savedTGAPIHash = apiHash
            self?.ipc.send(IPCRequest(cmd: "tg_configure", apiID: apiID, apiHash: apiHash))
        }
        vc.onSubmitPassword = { [weak self] pwd in
            self?.ipc.send(IPCRequest(cmd: "tg_password", password: pwd))
        }
        vc.onClose = { [weak self] in
            self?.dismissTGSheet()
        }
        let sheet = NSWindow(contentViewController: vc)
        sheet.styleMask = [.titled, .closable]
        sheet.title = "Connect Telegram"
        tgAuthController = vc
        tgSheetWindow = sheet
        parentWin.beginSheet(sheet, completionHandler: nil)
    }

    func dismissTGSheet() {
        guard let parentWin = window, let sheet = tgSheetWindow else { return }
        parentWin.endSheet(sheet)
        tgSheetWindow = nil
        tgAuthController = nil
    }

    // MARK: - State updates from IPC

    func updateStatus(_ status: String) {
        waStatus = status
        if status == "connected" {
            dismissQRSheet()
        }
        refreshStatusBar()
    }

    func updateTelegramStatus(_ status: String, apiID: Int? = nil, apiHash: String? = nil) {
        tgStatus = status
        if let id = apiID, id > 0 { savedTGAPIID = id }
        if let h = apiHash, !h.isEmpty { savedTGAPIHash = h }

        switch status {
        case "connected":
            dismissTGSheet()
        case "password_required":
            if tgSheetWindow == nil {
                openTelegramSetupSheet()
            }
            tgAuthController?.showPasswordPrompt()
        default:
            break
        }
        refreshStatusBar()
    }

    func showTelegramQRCode(_ code: String) {
        if tgSheetWindow == nil {
            openTelegramSetupSheet()
        }
        tgAuthController?.updateQRCode(code)
    }

    func showTelegramError(_ message: String) {
        if let vc = tgAuthController {
            vc.showError(message)
        } else {
            statusLabel.stringValue = message
        }
    }

    private func refreshStatusBar() {
        waDot.layer?.backgroundColor = colorForStatus(waStatus).cgColor
        tgDot.layer?.backgroundColor = colorForStatus(tgStatus).cgColor
        connectTGButton.isHidden = (tgStatus == "connected")

        let waShort = shortStatus(waStatus)
        let tgShort = shortStatus(tgStatus)
        if tgStatus == "unconfigured" {
            statusLabel.stringValue = "WA: \(waShort)"
        } else {
            statusLabel.stringValue = "WA: \(waShort) · TG: \(tgShort)"
        }
    }

    private func colorForStatus(_ st: String) -> NSColor {
        switch st {
        case "connected": return .systemGreen
        case "connecting", "starting": return .systemOrange
        case "qr_required", "password_required": return .systemBlue
        case "unconfigured", "sleeping": return .systemGray
        default: return .systemRed
        }
    }

    private func shortStatus(_ st: String) -> String {
        switch st {
        case "connected": return "On"
        case "connecting", "starting": return "..."
        case "qr_required": return "QR"
        case "password_required": return "2FA"
        case "sleeping": return "Sleep"
        case "unconfigured": return "Off"
        default: return "Off"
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
        applySidebarFilter()
        refreshThreadHeader()
    }

    /// Differential 1-row sidebar update when position did not change; avoids full table reload.
    func applyChatDelta(_ chat: Chat) {
        var needsReorder = false
        if let idx = allChats.firstIndex(where: { $0.id == chat.id }) {
            let old = allChats[idx]
            needsReorder = (old.lastTimestamp != chat.lastTimestamp) || (old.isArchived != chat.isArchived)
            allChats[idx] = chat
            if needsReorder {
                allChats.sort { $0.lastTimestamp > $1.lastTimestamp }
            }
        } else {
            allChats.append(chat)
            allChats.sort { $0.lastTimestamp > $1.lastTimestamp }
            needsReorder = true
        }

        guard isWindowActivelyVisible else { return }

        if !needsReorder && (currentTab == .chats || currentTab == .archived),
           let visibleIdx = filteredChats.firstIndex(where: { $0.id == chat.id }) {
            filteredChats[visibleIdx] = chat
            sidebarTable.reloadData(forRowIndexes: IndexSet(integer: visibleIdx), columnIndexes: IndexSet(integer: 0))
        } else if currentTab != .search {
            applySidebarFilter()
        }

        if selectedChatID == chat.id {
            refreshThreadHeader()
        }
    }

    func updateContacts(_ contacts: [ContactItem]) {
        allContacts = contacts
        if currentTab != .search {
            applySidebarFilter()
        }
    }

    func updateSearchResults(_ items: [SearchResultItem]) {
        searchResults = items
        if currentTab == .search {
            sidebarTable.reloadData()
        }
    }

    func updateAvatar(jid: String, path: String) {
        for i in allChats.indices where allChats[i].id == jid {
            allChats[i].avatarPath = path
        }
        for i in allContacts.indices where allContacts[i].jid == jid {
            allContacts[i].avatarPath = path
        }
        if currentTab == .chats || currentTab == .archived,
           let idx = filteredChats.firstIndex(where: { $0.id == jid }) {
            filteredChats[idx].avatarPath = path
            sidebarTable.reloadData(forRowIndexes: IndexSet(integer: idx), columnIndexes: IndexSet(integer: 0))
        } else if currentTab == .contacts,
                  let idx = filteredContacts.firstIndex(where: { $0.jid == jid }) {
            filteredContacts[idx].avatarPath = path
            sidebarTable.reloadData(forRowIndexes: IndexSet(integer: idx), columnIndexes: IndexSet(integer: 0))
        }
        if selectedChatID == jid {
            refreshThreadHeader()
        }
    }

    func updateMediaReady(chatID: String, msgID: String, mediaPath: String) {
        guard chatID == selectedChatID else { return }
        if let idx = messages.firstIndex(where: { $0.id == msgID }) {
            messages[idx].mediaPath = mediaPath
            messageTable.reloadData(forRowIndexes: IndexSet(integer: idx), columnIndexes: IndexSet(integer: 0))
            messageTable.noteHeightOfRows(withIndexesChanged: IndexSet(integer: idx))
        }
    }

    func updateMessages(for chatID: String, items: [ChatMessage], hasMore: Bool) {
        guard chatID == selectedChatID else { return }
        messages = items
        hasMoreMessages = hasMore
        isLoadingOlder = false
        messageTable.reloadData()
        scrollToBottom()
    }

    func prependOlderMessages(for chatID: String, items: [ChatMessage], hasMore: Bool) {
        guard chatID == selectedChatID else { return }
        isLoadingOlder = false
        hasMoreMessages = hasMore
        guard !items.isEmpty else { return }

        let existingIDs = Set(messages.map { $0.id })
        let unique = items.filter { !existingIDs.contains($0.id) }
        guard !unique.isEmpty else { return }

        let oldHeight = messageTable.bounds.height
        let oldOriginY = messageScroll.contentView.bounds.origin.y
        messages.insert(contentsOf: unique, at: 0)
        messageTable.reloadData()
        messageTable.layoutSubtreeIfNeeded()
        let deltaH = messageTable.bounds.height - oldHeight
        if deltaH > 0 {
            messageScroll.contentView.scroll(to: NSPoint(x: 0, y: oldOriginY + deltaH))
            messageScroll.reflectScrolledClipView(messageScroll.contentView)
        }
    }

    func appendMessage(_ msg: ChatMessage) {
        guard msg.chatID == selectedChatID else { return }
        if let idx = messages.firstIndex(where: { $0.id == msg.id }) {
            messages[idx] = msg
            messageTable.reloadData(forRowIndexes: IndexSet(integer: idx), columnIndexes: IndexSet(integer: 0))
            messageTable.noteHeightOfRows(withIndexesChanged: IndexSet(integer: idx))
        } else {
            let newIndex = messages.count
            messages.append(msg)
            messageTable.insertRows(at: IndexSet(integer: newIndex), withAnimation: [])
            scrollToBottom()
        }
    }

    func updateSingleMessage(_ msg: ChatMessage) {
        guard msg.chatID == selectedChatID else { return }
        if let idx = messages.firstIndex(where: { $0.id == msg.id }) {
            messages[idx] = msg
            messageTable.reloadData(forRowIndexes: IndexSet(integer: idx), columnIndexes: IndexSet(integer: 0))
            messageTable.noteHeightOfRows(withIndexesChanged: IndexSet(integer: idx))
        }
    }

    func selectChat(id chatID: String, fallbackTitle: String? = nil) {
        selectedChatID = chatID
        hasMoreMessages = false
        isLoadingOlder = false
        clearComposeMode()
        refreshThreadHeader(fallbackTitle: fallbackTitle)
        composeField.isEnabled = true
        sendButton.isEnabled = true
        attachButton.isEnabled = true
        recordButton.isEnabled = true
        onVisibilityChanged?(isWindowActivelyVisible, chatID)
        ipc.send(IPCRequest(cmd: "get_messages", chatID: chatID, limit: 50))
        ipc.send(IPCRequest(cmd: "mark_read", chatID: chatID))
    }

    private func refreshThreadHeader(fallbackTitle: String? = nil) {
        guard let chatID = selectedChatID else {
            threadAvatar.image = nil
            threadNetworkBadge.isHidden = true
            threadHeaderLabel.stringValue = "Select a conversation"
            muteToggleButton.isHidden = true
            archiveToggleButton.isHidden = true
            return
        }
        let isTG = chatID.hasPrefix("tg:")
        styleNetworkBadge(threadNetworkBadge, network: isTG ? "telegram" : "whatsapp")
        threadNetworkBadge.isHidden = false

        if let chat = allChats.first(where: { $0.id == chatID }) {
            threadHeaderLabel.stringValue = chat.muted ? "\(chat.title) 🔇" : chat.title
            if let cached = MediaManager.shared.cachedImageIfReady(atPath: chat.avatarPath, maxDimension: 48) {
                threadAvatar.image = cached
            } else {
                threadAvatar.image = MediaManager.shared.initialsAvatar(title: chat.title, size: 32)
                if let p = chat.avatarPath, !p.isEmpty {
                    MediaManager.shared.loadImage(atPath: p, maxDimension: 48) { [weak self] img in
                        guard let self = self, self.selectedChatID == chatID, let img = img else { return }
                        self.threadAvatar.image = img
                    }
                }
            }
            muteToggleButton.title = chat.muted ? "Unmute" : "Mute"
            muteToggleButton.isHidden = false
            archiveToggleButton.title = chat.isArchived ? "Unarchive" : "Archive"
            archiveToggleButton.isHidden = false
        } else if let fallback = fallbackTitle {
            threadHeaderLabel.stringValue = fallback
            threadAvatar.image = MediaManager.shared.initialsAvatar(title: fallback, size: 32)
            muteToggleButton.isHidden = true
            archiveToggleButton.isHidden = true
        }
    }

    private func matchesNetworkFilter(_ network: String) -> Bool {
        switch currentNetworkFilter {
        case .all: return true
        case .whatsapp: return network == "whatsapp"
        case .telegram: return network == "telegram"
        }
    }

    private func networkFilterString() -> String {
        switch currentNetworkFilter {
        case .all: return "all"
        case .whatsapp: return "whatsapp"
        case .telegram: return "telegram"
        }
    }

    private func triggerFTS5Search() {
        searchDebounce?.cancel()
        let q = searchField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else {
            searchResults = []
            sidebarTable.reloadData()
            return
        }
        let item = DispatchWorkItem { [weak self] in
            guard let self = self else { return }
            self.ipc.send(IPCRequest(cmd: "search_messages", network: self.networkFilterString(), query: q, limit: 50))
        }
        searchDebounce = item
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.22, execute: item)
    }

    private func applySidebarFilter() {
        let query = searchField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()

        let netChats = allChats.filter { matchesNetworkFilter($0.network) }
        let archivedCount = netChats.filter { $0.isArchived }.count
        tabControl.setLabel(archivedCount > 0 ? "Arch (\(archivedCount))" : "Archived", forSegment: 1)

        let netContacts = allContacts.filter { matchesNetworkFilter($0.network) }
        tabControl.setLabel(netContacts.isEmpty ? "Contacts" : "Contacts (\(netContacts.count))", forSegment: 2)

        switch currentTab {
        case .chats:
            let base = netChats.filter { !$0.isArchived }
            filteredChats = query.isEmpty ? base : base.filter {
                $0.title.lowercased().contains(query) || $0.lastMessage.lowercased().contains(query)
            }
        case .archived:
            let base = netChats.filter { $0.isArchived }
            filteredChats = query.isEmpty ? base : base.filter {
                $0.title.lowercased().contains(query) || $0.lastMessage.lowercased().contains(query)
            }
        case .contacts:
            filteredContacts = query.isEmpty ? netContacts : netContacts.filter {
                $0.displayName.lowercased().contains(query)
                    || ($0.phone?.lowercased().contains(query) ?? false)
                    || ($0.pushName?.lowercased().contains(query) ?? false)
            }
        case .search:
            break
        }

        sidebarTable.reloadData()
        if (currentTab == .chats || currentTab == .archived),
           let sel = selectedChatID,
           let idx = filteredChats.firstIndex(where: { $0.id == sel }) {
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

        switch composeMode {
        case .normal:
            ipc.send(IPCRequest(cmd: "send_message", chatID: chatID, text: text))
        case .replying(let target):
            ipc.send(IPCRequest(cmd: "send_message", chatID: chatID, text: text, replyToID: target.id))
            setComposeMode(.normal)
        case .editing(let target):
            ipc.send(IPCRequest(cmd: "edit_message", chatID: chatID, msgID: target.id, text: text))
            setComposeMode(.normal)
        }
    }

    // MARK: - NSMenuDelegate (Right-click Reply, React, Edit, Delete, Copy)

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        let row = messageTable.clickedRow
        guard row >= 0 && row < messages.count else { return }
        let msg = messages[row]
        contextMenuMessage = msg

        if !(msg.isDeleted ?? false) {
            let replyItem = NSMenuItem(title: "Reply", action: #selector(menuReplyToMessage), keyEquivalent: "")
            replyItem.target = self
            menu.addItem(replyItem)

            let reactParent = NSMenuItem(title: "React", action: nil, keyEquivalent: "")
            let reactMenu = NSMenu()
            for emoji in Self.quickEmojis {
                let item = NSMenuItem(title: emoji, action: #selector(menuReactMessage(_:)), keyEquivalent: "")
                item.target = self
                item.representedObject = emoji
                reactMenu.addItem(item)
            }
            reactMenu.addItem(NSMenuItem.separator())
            let clearItem = NSMenuItem(title: "Remove Reaction", action: #selector(menuReactMessage(_:)), keyEquivalent: "")
            clearItem.target = self
            clearItem.representedObject = ""
            reactMenu.addItem(clearItem)
            reactParent.submenu = reactMenu
            menu.addItem(reactParent)

            let copyItem = NSMenuItem(title: "Copy Text", action: #selector(menuCopyMessage), keyEquivalent: "")
            copyItem.target = self
            menu.addItem(copyItem)

            if msg.isFromMe {
                menu.addItem(NSMenuItem.separator())
                if (msg.mediaType ?? "").isEmpty {
                    let editItem = NSMenuItem(title: "Edit Message", action: #selector(menuEditMessage), keyEquivalent: "")
                    editItem.target = self
                    menu.addItem(editItem)
                }
                let delItem = NSMenuItem(title: "Delete for Everyone", action: #selector(menuDeleteMessage), keyEquivalent: "")
                delItem.target = self
                menu.addItem(delItem)
            }
        }
    }

    @objc private func menuReplyToMessage() {
        guard let msg = contextMenuMessage else { return }
        setComposeMode(.replying(msg))
    }

    @objc private func menuReactMessage(_ sender: NSMenuItem) {
        guard let msg = contextMenuMessage, let emoji = sender.representedObject as? String else { return }
        ipc.send(IPCRequest(cmd: "react_message", chatID: msg.chatID, msgID: msg.id, emoji: emoji))
    }

    @objc private func menuCopyMessage() {
        guard let msg = contextMenuMessage else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(msg.body, forType: .string)
    }

    @objc private func menuEditMessage() {
        guard let msg = contextMenuMessage else { return }
        setComposeMode(.editing(msg))
    }

    @objc private func menuDeleteMessage() {
        guard let msg = contextMenuMessage else { return }
        ipc.send(IPCRequest(cmd: "delete_message", chatID: msg.chatID, msgID: msg.id))
    }

    // MARK: - NSSearchFieldDelegate / NSTextFieldDelegate

    func controlTextDidChange(_ obj: Notification) {
        if let field = obj.object as? NSSearchField, field === searchField {
            if currentTab == .search {
                triggerFTS5Search()
            } else {
                applySidebarFilter()
            }
        }
    }

    func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
        if control === composeField {
            if commandSelector == #selector(NSResponder.insertNewline(_:)) {
                sendCurrentMessage()
                return true
            }
            if commandSelector == #selector(NSResponder.cancelOperation(_:)) {
                clearComposeMode()
                return true
            }
        }
        return false
    }

    // MARK: - NSTableViewDataSource & Delegate (True Pooled Cell Reuse!)

    func numberOfRows(in tableView: NSTableView) -> Int {
        if tableView === sidebarTable {
            switch currentTab {
            case .chats, .archived: return filteredChats.count
            case .contacts: return filteredContacts.count
            case .search: return searchResults.count
            }
        }
        return messages.count
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        if tableView === sidebarTable {
            switch currentTab {
            case .chats, .archived:
                let chat = filteredChats[row]
                let cell = (tableView.makeView(withIdentifier: ChatRowCell.reuseID, owner: self) as? ChatRowCell) ?? ChatRowCell()
                cell.configure(chat: chat, formattedTime: formatTimestamp(chat.lastTimestamp))
                return cell

            case .contacts:
                let contact = filteredContacts[row]
                let cell = (tableView.makeView(withIdentifier: ContactRowCell.reuseID, owner: self) as? ContactRowCell) ?? ContactRowCell()
                cell.configure(contact: contact)
                return cell

            case .search:
                let hit = searchResults[row]
                let cell = (tableView.makeView(withIdentifier: SearchResultRowCell.reuseID, owner: self) as? SearchResultRowCell) ?? SearchResultRowCell()
                cell.configure(item: hit, formattedTime: formatTimestamp(hit.timestamp))
                return cell
            }
        }
        return makeMessageCell(msg: messages[row])
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        guard let tv = notification.object as? NSTableView, tv === sidebarTable else { return }
        let row = sidebarTable.selectedRow
        guard row >= 0 else { return }

        switch currentTab {
        case .contacts:
            guard row < filteredContacts.count else { return }
            let contact = filteredContacts[row]
            ipc.send(IPCRequest(cmd: "open_contact", chatID: contact.jid, text: contact.displayName))
            selectChat(id: contact.jid, fallbackTitle: contact.displayName)

        case .search:
            guard row < searchResults.count else { return }
            let hit = searchResults[row]
            selectChat(id: hit.chatID, fallbackTitle: hit.chatTitle)

        case .chats, .archived:
            guard row < filteredChats.count else { return }
            let chat = filteredChats[row]
            if chat.id != selectedChatID {
                selectChat(id: chat.id, fallbackTitle: chat.title)
            }
        }
    }

    private func styleNetworkBadge(_ badge: NSTextField, network: String) {
        if network == "telegram" {
            badge.stringValue = "TG"
            badge.layer?.backgroundColor = NSColor.systemBlue.cgColor
        } else {
            badge.stringValue = "WA"
            badge.layer?.backgroundColor = NSColor.systemGreen.cgColor
        }
    }

    private func makeMessageCell(msg: ChatMessage) -> NSView {
        let cell = NSTableCellView()
        let isDeleted = msg.isDeleted ?? false
        let isSticker = !isDeleted && (msg.mediaType == "sticker")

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

        let editedTag = (msg.isEdited ?? false) && !isDeleted ? " (edited)" : ""
        let headerText = "\(msg.senderName)  •  \(formatTimestamp(msg.timestamp))\(editedTag)"
        let meta = NSTextField(labelWithString: headerText)
        meta.font = NSFont.systemFont(ofSize: 10, weight: .medium)
        meta.textColor = .secondaryLabelColor
        stack.addArrangedSubview(meta)

        // Inline quoted reply preview
        if !isDeleted, let rBody = msg.replyToBody, !rBody.isEmpty {
            let replyBox = NSView()
            replyBox.wantsLayer = true
            replyBox.layer?.cornerRadius = 5
            replyBox.layer?.backgroundColor = NSColor.labelColor.withAlphaComponent(0.06).cgColor
            replyBox.translatesAutoresizingMaskIntoConstraints = false

            let bar = NSView()
            bar.wantsLayer = true
            bar.layer?.backgroundColor = NSColor.controlAccentColor.cgColor
            bar.translatesAutoresizingMaskIntoConstraints = false

            let rTitle = (msg.replyToSender?.isEmpty == false ? msg.replyToSender! : "Reply")
            let rLabel = NSTextField(labelWithString: "\(rTitle): \(rBody)")
            rLabel.font = NSFont.systemFont(ofSize: 11)
            rLabel.textColor = .secondaryLabelColor
            rLabel.lineBreakMode = .byTruncatingTail
            rLabel.translatesAutoresizingMaskIntoConstraints = false

            replyBox.addSubview(bar)
            replyBox.addSubview(rLabel)
            NSLayoutConstraint.activate([
                bar.leadingAnchor.constraint(equalTo: replyBox.leadingAnchor),
                bar.topAnchor.constraint(equalTo: replyBox.topAnchor),
                bar.bottomAnchor.constraint(equalTo: replyBox.bottomAnchor),
                bar.widthAnchor.constraint(equalToConstant: 3),

                rLabel.leadingAnchor.constraint(equalTo: bar.trailingAnchor, constant: 6),
                rLabel.trailingAnchor.constraint(equalTo: replyBox.trailingAnchor, constant: -8),
                rLabel.topAnchor.constraint(equalTo: replyBox.topAnchor, constant: 4),
                rLabel.bottomAnchor.constraint(equalTo: replyBox.bottomAnchor, constant: -4)
            ])
            stack.addArrangedSubview(replyBox)
        }

        let mType = isDeleted ? "" : (msg.mediaType ?? "")
        let mPath = isDeleted ? "" : (msg.mediaPath ?? "")

        if !mType.isEmpty {
            if !mPath.isEmpty && FileManager.default.fileExists(atPath: mPath) {
                switch mType {
                case "sticker":
                    let iv = NSImageView()
                    iv.imageScaling = .scaleProportionallyUpOrDown
                    iv.translatesAutoresizingMaskIntoConstraints = false
                    NSLayoutConstraint.activate([
                        iv.widthAnchor.constraint(equalToConstant: 140),
                        iv.heightAnchor.constraint(equalToConstant: 140)
                    ])
                    if let cached = MediaManager.shared.cachedImageIfReady(atPath: mPath, maxDimension: 160) {
                        iv.image = cached
                    } else {
                        MediaManager.shared.loadImage(atPath: mPath, maxDimension: 160) { img in
                            iv.image = img
                        }
                    }
                    stack.addArrangedSubview(iv)

                case "image":
                    let iv = ClickableImageView()
                    iv.imageScaling = .scaleProportionallyUpOrDown
                    iv.wantsLayer = true
                    iv.layer?.cornerRadius = 8
                    iv.layer?.masksToBounds = true
                    iv.onClick = {
                        MediaManager.shared.openImageViewer(path: mPath, title: msg.senderName)
                    }
                    iv.translatesAutoresizingMaskIntoConstraints = false
                    let cached = MediaManager.shared.cachedImageIfReady(atPath: mPath, maxDimension: 300)
                    iv.image = cached
                    let sz = aspectFit(size: cached?.size ?? NSSize(width: 240, height: 180), maxW: 280, maxH: 250)
                    NSLayoutConstraint.activate([
                        iv.widthAnchor.constraint(equalToConstant: sz.width),
                        iv.heightAnchor.constraint(equalToConstant: sz.height)
                    ])
                    if cached == nil {
                        MediaManager.shared.loadImage(atPath: mPath, maxDimension: 300) { img in
                            iv.image = img
                        }
                    }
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

                default:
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

        let hideDefaultPlaceholder = !mType.isEmpty && (msg.body == "Photo" || msg.body == "Video" || msg.body == "Sticker" || msg.body == "Voice Note" || msg.body == "Audio" || msg.body == msg.mediaFilename)
        if !msg.body.isEmpty && (!hideDefaultPlaceholder || isDeleted) {
            let body = NSTextField(wrappingLabelWithString: msg.body)
            if isDeleted {
                body.font = NSFontManager.shared.convert(NSFont.systemFont(ofSize: 12), toHaveTrait: .italicFontMask)
                body.textColor = .secondaryLabelColor
            } else {
                body.font = NSFont.systemFont(ofSize: 13)
            }
            body.isSelectable = !isDeleted
            body.lineBreakMode = .byWordWrapping
            body.maximumNumberOfLines = 0
            body.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            stack.addArrangedSubview(body)
        }

        // Reaction pills row
        if !isDeleted, let reactions = msg.reactions, !reactions.isEmpty {
            var counts: [String: Int] = [:]
            for emoji in reactions.values where !emoji.isEmpty {
                counts[emoji, default: 0] += 1
            }
            if !counts.isEmpty {
                let pillText = counts.sorted { $0.key < $1.key }
                    .map { $0.value > 1 ? "\($0.key) \($0.value)" : $0.key }
                    .joined(separator: "  ")
                let pill = NSTextField(labelWithString: pillText)
                pill.font = NSFont.systemFont(ofSize: 11)
                pill.wantsLayer = true
                pill.layer?.backgroundColor = NSColor.controlBackgroundColor.withAlphaComponent(0.75).cgColor
                pill.layer?.cornerRadius = 8
                stack.addArrangedSubview(pill)
            }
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
