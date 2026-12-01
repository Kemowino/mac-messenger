import AppKit
import UserNotifications

final class AppDelegate: NSObject, NSApplicationDelegate, IPCClientDelegate, UNUserNotificationCenterDelegate {
    private static let msgCategoryID = "MACMESSENGER_MSG"
    private static let replyActionID = "MACMESSENGER_QUICK_REPLY"

    private let ipc = IPCClient()
    private var mainWindowController: MainWindowController?
    private var powerManager: PowerManager?
    private var notificationsAvailable = false
    private var lastReportedVisible: Bool?
    private var lastReportedChatID: String?

    func applicationDidFinishLaunching(_ notification: Notification) {
        setupMenus()
        setupNotifications()

        ipc.delegate = self
        let wc = MainWindowController(ipc: ipc)
        wc.onVisibilityChanged = { [weak self] visible, activeChatID in
            self?.reportUIState(visible: visible, activeChatID: activeChatID)
        }
        mainWindowController = wc
        wc.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)

        let nc = NotificationCenter.default
        nc.addObserver(self, selector: #selector(appDidHide), name: NSApplication.didHideNotification, object: nil)
        nc.addObserver(self, selector: #selector(appDidUnhide), name: NSApplication.didUnhideNotification, object: nil)

        powerManager = PowerManager(
            onWillSleep: { [weak self] in
                self?.ipc.send(IPCRequest(cmd: "prepare_sleep"))
            },
            onWakeOrReconnect: { [weak self] in
                self?.ipc.send(IPCRequest(cmd: "wake_reconnect"))
            }
        )

        ipc.start()
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        false
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if !flag {
            mainWindowController?.showWindow(nil)
            NSApp.activate(ignoringOtherApps: true)
            reportUIState(visible: true, activeChatID: mainWindowController?.activeChatID, force: true)
        }
        return true
    }

    @objc private func appDidHide(_ note: Notification) {
        reportUIState(visible: false, activeChatID: nil)
    }

    @objc private func appDidUnhide(_ note: Notification) {
        let vis = mainWindowController?.isWindowActivelyVisible ?? false
        reportUIState(visible: vis, activeChatID: vis ? mainWindowController?.activeChatID : nil)
    }

    private func reportUIState(visible: Bool, activeChatID: String?, force: Bool = false) {
        if !force && lastReportedVisible == visible && lastReportedChatID == activeChatID {
            return
        }
        lastReportedVisible = visible
        lastReportedChatID = activeChatID
        ipc.send(IPCRequest(cmd: "set_ui_state", uiVisible: visible, activeChatID: activeChatID))
    }

    private func setupNotifications() {
        guard Bundle.main.bundleURL.pathExtension == "app" else { return }
        notificationsAvailable = true
        let center = UNUserNotificationCenter.current()
        center.delegate = self

        let replyAction = UNTextInputNotificationAction(
            identifier: Self.replyActionID,
            title: "Reply",
            options: [],
            textInputButtonTitle: "Send",
            textInputPlaceholder: "Write a reply..."
        )
        let category = UNNotificationCategory(
            identifier: Self.msgCategoryID,
            actions: [replyAction],
            intentIdentifiers: [],
            options: []
        )
        center.setNotificationCategories([category])
        center.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
    }

    private func setupMenus() {
        let mainMenu = NSMenu()

        let appMenuItem = NSMenuItem()
        mainMenu.addItem(appMenuItem)
        let appMenu = NSMenu(title: "MacMessenger")
        appMenu.addItem(withTitle: "Quick Switch Chat...", action: #selector(openQuickSwitcher), keyEquivalent: "k")
        appMenu.addItem(withTitle: "Connect Telegram...", action: #selector(connectTelegram), keyEquivalent: "t")
        appMenu.addItem(withTitle: "Sync All (WhatsApp + Telegram)", action: #selector(syncAllNow), keyEquivalent: "s")
        appMenu.addItem(withTitle: "Force Reconnect", action: #selector(forceReconnect), keyEquivalent: "r")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Copy Energy Benchmark Command", action: #selector(copyBenchmarkCommand), keyEquivalent: "")
        appMenu.addItem(withTitle: "Enable 24/7 Background Daemon (LaunchAgent)", action: #selector(installLaunchAgent), keyEquivalent: "")
        appMenu.addItem(withTitle: "Remove Background Daemon", action: #selector(removeLaunchAgent), keyEquivalent: "")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Log Out WhatsApp", action: #selector(logoutWhatsApp), keyEquivalent: "")
        appMenu.addItem(withTitle: "Log Out Telegram", action: #selector(logoutTelegram), keyEquivalent: "")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Hide MacMessenger", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(withTitle: "Quit MacMessenger", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        appMenuItem.submenu = appMenu

        let fileMenuItem = NSMenuItem()
        mainMenu.addItem(fileMenuItem)
        let fileMenu = NSMenu(title: "File")
        fileMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        fileMenuItem.submenu = fileMenu

        let editMenuItem = NSMenuItem()
        mainMenu.addItem(editMenuItem)
        let editMenu = NSMenu(title: "Edit")
        editMenu.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        editMenu.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        editMenu.addItem(NSMenuItem.separator())
        editMenu.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        editMenu.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        editMenu.addItem(withTitle: "Paste", action: #selector(smartPaste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editMenuItem.submenu = editMenu

        NSApp.mainMenu = mainMenu
    }

    @objc private func openQuickSwitcher() {
        mainWindowController?.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)
        mainWindowController?.openQuickSwitcher()
    }

    @objc private func smartPaste(_ sender: Any?) {
        if mainWindowController?.handleClipboardPasteIfImage() == true {
            return
        }
        NSApp.sendAction(#selector(NSText.paste(_:)), to: nil, from: sender)
    }

    @objc private func connectTelegram() {
        mainWindowController?.openTelegramSetupSheet()
    }

    @objc private func syncAllNow() {
        ipc.send(IPCRequest(cmd: "sync_all"))
    }

    @objc private func copyBenchmarkCommand() {
        let scriptPath = Bundle.main.resourceURL?.appendingPathComponent("measure-energy.sh").path
            ?? "/Applications/MacMessenger.app/Contents/Resources/measure-energy.sh"
        let cmd = "sudo \"\(scriptPath)\" 30 v1"
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(cmd, forType: .string)
        showAlert(
            title: "Energy Benchmark Command Copied",
            message: "Paste this in Terminal to measure CPU, Idle Wakeups (IDLEW), Pkg Idle Exits, GPU, and RAM for 30s:\n\n\(cmd)"
        )
    }

    @objc private func installLaunchAgent() {
        do {
            try LaunchAgentManager.install()
            showAlert(title: "Background Daemon Enabled", message: "chatd is now registered as a low-power LaunchAgent (GOMEMLIMIT=64MiB, GOGC=200, GOMAXPROCS=2).")
        } catch {
            showAlert(title: "Could Not Enable Daemon", message: error.localizedDescription)
        }
    }

    @objc private func removeLaunchAgent() {
        do {
            try LaunchAgentManager.remove()
            showAlert(title: "Background Daemon Removed", message: "The LaunchAgent was unloaded and removed.")
        } catch {
            showAlert(title: "Could Not Remove Daemon", message: error.localizedDescription)
        }
    }

    @objc private func forceReconnect() {
        ipc.send(IPCRequest(cmd: "wake_reconnect"))
    }

    @objc private func logoutWhatsApp() {
        let alert = NSAlert()
        alert.messageText = "Log out of WhatsApp?"
        alert.informativeText = "This will unlink this Mac from WhatsApp and show a new QR code."
        alert.addButton(withTitle: "Log Out")
        alert.addButton(withTitle: "Cancel")
        if alert.runModal() == .alertFirstButtonReturn {
            ipc.send(IPCRequest(cmd: "logout"))
        }
    }

    @objc private func logoutTelegram() {
        let alert = NSAlert()
        alert.messageText = "Log out of Telegram?"
        alert.informativeText = "This will log out your Telegram session on this Mac and prompt for QR login again."
        alert.addButton(withTitle: "Log Out")
        alert.addButton(withTitle: "Cancel")
        if alert.runModal() == .alertFirstButtonReturn {
            ipc.send(IPCRequest(cmd: "tg_logout"))
        }
    }

    private func showAlert(title: String, message: String) {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.runModal()
    }

    // MARK: - IPCClientDelegate

    func ipcDidChangeConnection(connected: Bool) {
        if connected {
            let vis = mainWindowController?.isWindowActivelyVisible ?? false
            reportUIState(visible: vis, activeChatID: vis ? mainWindowController?.activeChatID : nil, force: true)
            if vis {
                ipc.send(IPCRequest(cmd: "list_chats", limit: 400))
                ipc.send(IPCRequest(cmd: "list_contacts", limit: 1000))
            }
        } else {
            mainWindowController?.updateStatus("reconnecting daemon")
        }
    }

    func ipcDidReceive(event: IPCEvent) {
        switch event.type {
        case "notify":
            if let chatID = event.chatID, let body = event.body {
                postNativeNotification(
                    id: event.msgID ?? UUID().uuidString,
                    network: event.network ?? "whatsapp",
                    chatID: chatID,
                    title: event.chatName ?? event.senderName ?? "New Message",
                    body: body
                )
            }
        case "status":
            if let st = event.status {
                mainWindowController?.updateStatus(st)
            }
        case "qr":
            if let code = event.code {
                mainWindowController?.updateStatus("qr_required")
                mainWindowController?.showQRCode(code)
            }
        case "tg_status":
            if let st = event.status {
                mainWindowController?.updateTelegramStatus(st, apiID: event.apiID, apiHash: event.apiHash)
            }
        case "tg_qr":
            if let code = event.code {
                mainWindowController?.updateTelegramStatus("qr_required")
                mainWindowController?.showTelegramQRCode(code)
            }
        case "tg_error":
            if let err = event.error {
                mainWindowController?.showTelegramError(err)
            }
        case "chat_updated":
            if let chat = event.chat {
                mainWindowController?.applyChatDelta(chat)
            }
        case "chats":
            if let chats = event.chats {
                mainWindowController?.updateChats(chats)
            }
        case "contacts":
            if let contacts = event.contacts {
                mainWindowController?.updateContacts(contacts)
            }
        case "search_results":
            mainWindowController?.updateSearchResults(event.searchResults ?? [])
        case "messages":
            if let chatID = event.chatID, let msgs = event.messages {
                mainWindowController?.updateMessages(for: chatID, items: msgs, hasMore: event.hasMore ?? false)
            }
        case "older_messages":
            if let chatID = event.chatID, let msgs = event.messages {
                mainWindowController?.prependOlderMessages(for: chatID, items: msgs, hasMore: event.hasMore ?? false)
            }
        case "new_message":
            if let msg = event.message {
                mainWindowController?.appendMessage(msg)
            }
        case "message_updated":
            if let msg = event.message {
                mainWindowController?.updateSingleMessage(msg)
            }
        case "media_ready":
            if let chatID = event.chatID, let msgID = event.msgID, let path = event.mediaPath {
                mainWindowController?.updateMediaReady(chatID: chatID, msgID: msgID, mediaPath: path)
            }
        case "avatar_ready":
            if let jid = event.chatID, let path = event.avatarPath {
                mainWindowController?.updateAvatar(jid: jid, path: path)
            }
        case "error":
            if let err = event.error {
                mainWindowController?.updateStatus(err)
            }
        default:
            break
        }
    }

    private func postNativeNotification(id: String, network: String, chatID: String, title: String, body: String) {
        guard notificationsAvailable else { return }
        let content = UNMutableNotificationContent()
        content.title = title
        content.subtitle = network == "telegram" ? "Telegram" : "WhatsApp"
        content.body = body
        content.sound = .default
        content.categoryIdentifier = Self.msgCategoryID
        content.userInfo = ["chat_id": chatID]

        let req = UNNotificationRequest(identifier: "\(network)-\(id)", content: content, trigger: nil)
        UNUserNotificationCenter.current().add(req, withCompletionHandler: nil)
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([.banner, .sound])
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let chatID = response.notification.request.content.userInfo["chat_id"] as? String

        // Inline Quick-Reply from Notification Center without waking or opening the UI window!
        if response.actionIdentifier == Self.replyActionID,
           let textResp = response as? UNTextInputNotificationResponse,
           let chatID = chatID {
            let replyText = textResp.userText.trimmingCharacters(in: .whitespacesAndNewlines)
            if !replyText.isEmpty {
                ipc.send(IPCRequest(cmd: "send_message", chatID: chatID, text: replyText))
                ipc.send(IPCRequest(cmd: "mark_read", chatID: chatID))
            }
            completionHandler()
            return
        }

        if let chatID = chatID {
            mainWindowController?.showWindow(nil)
            NSApp.activate(ignoringOtherApps: true)
            reportUIState(visible: true, activeChatID: chatID, force: true)
            mainWindowController?.selectChat(id: chatID)
        }
        completionHandler()
    }
}
