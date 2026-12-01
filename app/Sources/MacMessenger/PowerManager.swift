import AppKit
import Network

/// Hooks macOS sleep/wake and Wi-Fi transitions with 1.5s debouncing so rapid lid-open
/// network flaps trigger one clean parallel reconnect instead of socket churn.
final class PowerManager {
    private let onWillSleep: () -> Void
    private let onWakeOrReconnect: () -> Void
    private let pathMonitor = NWPathMonitor()
    private let monitorQueue = DispatchQueue(label: "com.macmessenger.netmon", qos: .utility)
    private var wasUnsatisfied = false
    private var pendingReconnect: DispatchWorkItem?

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
                    self.scheduleDebouncedReconnect()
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
        pendingReconnect?.cancel()
    }

    private func scheduleDebouncedReconnect() {
        DispatchQueue.main.async { [weak self] in
            guard let self = self else { return }
            self.pendingReconnect?.cancel()
            let item = DispatchWorkItem { [weak self] in
                self?.onWakeOrReconnect()
            }
            self.pendingReconnect = item
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.5, execute: item)
        }
    }

    @objc private func handleWillSleep(_ note: Notification) {
        pendingReconnect?.cancel()
        pendingReconnect = nil
        onWillSleep()
    }

    @objc private func handleDidWake(_ note: Notification) {
        scheduleDebouncedReconnect()
    }
}
