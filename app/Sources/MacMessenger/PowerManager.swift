import AppKit
import Network

/// Hooks macOS sleep/wake and Wi-Fi transitions so chatd never gets stuck on
/// half-open zombie TCP sockets after opening the MacBook lid.
final class PowerManager {
    private let onWillSleep: () -> Void
    private let onWakeOrReconnect: () -> Void
    private let pathMonitor = NWPathMonitor()
    private let monitorQueue = DispatchQueue(label: "com.macmessenger.netmon", qos: .utility)
    private var wasUnsatisfied = false

    init(onWillSleep: @escaping () -> Void, onWakeOrReconnect: @escaping () -> Void) {
        self.onWillSleep = onWillSleep
        self.onWakeOrReconnect = onWakeOrReconnect

        let nc = NSWorkspace.shared.notificationCenter
        nc.addObserver(self, selector: #selector(handleWillSleep), name: NSWorkspace.willSleepNotification, object: nil)
        nc.addObserver(self, selector: #selector(handleDidWake), name: NSWorkspace.didWakeNotification, object: nil)

        pathMonitor.pathUpdateHandler = { [weak self] path in
            guard let self = self else { return }
            if path.status == .satisfied {
                if self.wasUnsatisfied {
                    self.wasUnsatisfied = false
                    DispatchQueue.main.async {
                        self.onWakeOrReconnect()
                    }
                }
            } else {
                self.wasUnsatisfied = true
            }
        }
        pathMonitor.start(queue: monitorQueue)
    }

    deinit {
        NSWorkspace.shared.notificationCenter.removeObserver(self)
        pathMonitor.cancel()
    }

    @objc private func handleWillSleep(_ note: Notification) {
        onWillSleep()
    }

    @objc private func handleDidWake(_ note: Notification) {
        onWakeOrReconnect()
    }
}
