import Foundation
import Darwin

/// Installs or removes a low-priority macOS LaunchAgent for chatd so messages arrive
/// 24/7 with ProcessType=Background and LowPriorityBackgroundIO even when the UI is quit.
enum LaunchAgentManager {
    static let label = "com.macmessenger.chatd"

    static var plistURL: URL {
        FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/LaunchAgents/\(label).plist")
    }

    static var isInstalled: Bool {
        FileManager.default.fileExists(atPath: plistURL.path)
    }

    static func install() throws {
        guard let execURL = Bundle.main.executableURL else {
            throw NSError(domain: "LaunchAgent", code: 1, userInfo: [NSLocalizedDescriptionKey: "Cannot locate app bundle."])
        }
        let daemonPath = execURL.deletingLastPathComponent().appendingPathComponent("chatd").path
        guard FileManager.default.isExecutableFile(atPath: daemonPath) else {
            throw NSError(domain: "LaunchAgent", code: 2, userInfo: [NSLocalizedDescriptionKey: "Bundled chatd binary missing."])
        }

        let dir = plistURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)

        let plist: [String: Any] = [
            "Label": label,
            "ProgramArguments": [daemonPath],
            "RunAtLoad": true,
            "KeepAlive": ["SuccessfulExit": false],
            "ProcessType": "Background",
            "LowPriorityIO": true,
            "LowPriorityBackgroundIO": true,
            "EnvironmentVariables": [
                "GOMEMLIMIT": "64MiB"
            ]
        ]

        let data = try PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0)
        try data.write(to: plistURL, options: .atomic)

        let uid = getuid()
        _ = runLaunchctl(["bootout", "gui/\(uid)/\(label)"])
        _ = runLaunchctl(["bootstrap", "gui/\(uid)", plistURL.path])
    }

    static func remove() throws {
        let uid = getuid()
        _ = runLaunchctl(["bootout", "gui/\(uid)/\(label)"])
        if FileManager.default.fileExists(atPath: plistURL.path) {
            try FileManager.default.removeItem(at: plistURL)
        }
    }

    @discardableResult
    private static func runLaunchctl(_ args: [String]) -> Int32 {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        proc.arguments = args
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice
        do {
            try proc.run()
            proc.waitUntilExit()
            return proc.terminationStatus
        } catch {
            return -1
        }
    }
}
