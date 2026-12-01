import AppKit
import UserNotifications

final class AppDelegate: NSObject, NSApplicationDelegate, IPCClientDelegate, UNUserNotificationCenterDelegate {
    private let ipc = IPCClient()
    private var mainWindowController: MainWindowController?
    private var powerManager: PowerManager?
    private var notificationsAvailable = false

    func applicationDidFinishLaunching(_ notification: Notification) {
        setupMenus()
        setupNotifications()

        ipc.delegate = self
        let wc = MainWindowController(ipc: ipc)
        mainWindowController = wc
        wc.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)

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
            ipc.send(IPCRequest(cmd: "list_chats", limit: 400))
            ipc.send(IPCRequest(cmd: "list_contacts", limit: 1000))
        }
        return true
    }

    private func setupNotifications() {
        guard Bundle.main.bundleURL.pathExtension == "app" else { return }
        notificationsAvailable = true
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        center.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
    }

    private func setupMenus() {
        let mainMenu = NSMenu()

        let appMenuItem = NSMenuItem()
        mainMenu.addItem(appMenuItem)
        let appMenu = NSMenu(title: "MacMessenger")
        appMenu.addItem(withTitle: "Connect Telegram...", action: #selector(connectTelegram), keyEquivalent: "t")
        appMenu.addItem(withTitle: "Sync All (WhatsApp + Telegram)", action: #selector(syncAllNow), keyEquivalent: "s")
        appMenu.addItem(withTitle: "Force Reconnect", action: #selector(forceReconnect), keyEquivalent: "r")
        appMenu.addItem(NSMenuItem.separator())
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
        editMenu.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editMenuItem.submenu = editMenu

        NSApp.mainMenu = mainMenu
    }

    @objc private func connectTelegram() {
        mainWindowController?.openTelegramSetupSheet()
    }

    @objc private func syncAllNow() {
        ipc.send(IPCRequest(cmd: "sync_all"))
    }

    @objc private func installLaunchAgent() {
        do {
            try LaunchAgentManager.install()
            showAlert(title: "Background Daemon Enabled", message: "chatd is now registered as a low-power LaunchAgent. You will receive instant WhatsApp and Telegram notifications even when MacMessenger is quit.")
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
            ipc.send(IPCRequest(cmd: "list_chats", limit: 400))
            ipc.send(IPCRequest(cmd: "list_contacts", limit: 1000))
        } else {
            mainWindowController?.updateStatus("reconnecting daemon")
        }
    }

    func ipcDidReceive(event: IPCEvent) {
        switch event.type {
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
        case "chats":
            if let chats = event.chats {
                mainWindowController?.updateChats(chats)
            }
        case "contacts":
            if let contacts = event.contacts {
                mainWindowController?.updateContacts(contacts)
            }
        case "messages":
            if let chatID = event.chatID, let msgs = event.messages {
                mainWindowController?.updateMessages(for: chatID, items: msgs)
            }
        case "new_message":
            if let msg = event.message {
                mainWindowController?.appendMessage(msg)
                maybePostNotification(msg: msg, chatName: event.chatName)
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

    private func maybePostNotification(msg: ChatMessage, chatName: String?) {
        guard notificationsAvailable, !msg.isFromMe else { return }
        let isViewingSameChat = NSApp.isActive
            && (mainWindowController?.window?.isVisible ?? false)
            && mainWindowController?.activeChatID == msg.chatID
        if isViewingSameChat { return }

        let content = UNMutableNotificationContent()
        content.title = chatName ?? msg.senderName
        content.subtitle = msg.network == "telegram" ? "Telegram" : "WhatsApp"
        content.body = msg.body
        content.sound = .default
        content.userInfo = ["chat_id": msg.chatID]

        let req = UNNotificationRequest(identifier: "\(msg.network)-\(msg.id)", content: content, trigger: nil)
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
        if let chatID = response.notification.request.content.userInfo["chat_id"] as? String {
            mainWindowController?.showWindow(nil)
            NSApp.activate(ignoringOtherApps: true)
            mainWindowController?.selectChat(id: chatID)
        }
        completionHandler()
    }
}
