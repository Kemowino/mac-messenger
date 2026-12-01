import Foundation
import Darwin

protocol IPCClientDelegate: AnyObject {
    func ipcDidReceive(event: IPCEvent)
    func ipcDidChangeConnection(connected: Bool)
}

/// Pure kqueue-backed AF_UNIX client (zero polling timers, 0.0% idle CPU).
final class IPCClient {
    weak var delegate: IPCClientDelegate?

    private let ioQueue = DispatchQueue(label: "com.macmessenger.ipc", qos: .utility)
    private var fd: Int32 = -1
    private var readSource: DispatchSourceRead?
    private var readBuffer = Data()
    private var isStopped = false
    private var launchedDaemon = false
    private let decoder = JSONDecoder()
    private let encoder = JSONEncoder()

    var socketPath: String {
        "/tmp/macmessenger-\(getuid()).sock"
    }

    func start() {
        ioQueue.async { [weak self] in
            self?.isStopped = false
            self?.connectOrSpawn()
        }
    }

    func stop() {
        ioQueue.async { [weak self] in
            self?.isStopped = true
            self?.closeSocketLocked()
        }
    }

    func send(_ request: IPCRequest) {
        ioQueue.async { [weak self] in
            guard let self = self, self.fd >= 0 else { return }
            guard var payload = try? self.encoder.encode(request) else { return }
            payload.append(0x0A) // newline delimiter
            payload.withUnsafeBytes { rawBuf in
                guard let base = rawBuf.baseAddress else { return }
                var total = 0
                while total < payload.count {
                    let written = Darwin.write(self.fd, base.advanced(by: total), payload.count - total)
                    if written <= 0 {
                        self.handleDisconnectLocked()
                        return
                    }
                    total += written
                }
            }
        }
    }

    private func connectOrSpawn() {
        if isStopped { return }
        if tryConnectLocked() {
            DispatchQueue.main.async { [weak self] in
                self?.delegate?.ipcDidChangeConnection(connected: true)
            }
            return
        }

        if !launchedDaemon {
            launchedDaemon = true
            spawnBundledDaemon()
        }

        ioQueue.asyncAfter(deadline: .now() + 0.6) { [weak self] in
            self?.connectOrSpawn()
        }
    }

    private func spawnBundledDaemon() {
        guard let execURL = Bundle.main.executableURL else { return }
        let daemonURL = execURL.deletingLastPathComponent().appendingPathComponent("chatd")
        guard FileManager.default.isExecutableFile(atPath: daemonURL.path) else { return }

        let proc = Process()
        proc.executableURL = daemonURL
        var env = ProcessInfo.processInfo.environment
        env["GOMEMLIMIT"] = "64MiB"
        proc.environment = env
        proc.standardInput = FileHandle.nullDevice
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice
        try? proc.run()
    }

    private func tryConnectLocked() -> Bool {
        closeSocketLocked()

        let sock = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard sock >= 0 else { return false }

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let pathCString = Array(socketPath.utf8CString)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path)
        guard pathCString.count <= maxLen else {
            Darwin.close(sock)
            return false
        }

        withUnsafeMutablePointer(to: &addr.sun_path) { ptr in
            ptr.withMemoryRebound(to: CChar.self, capacity: maxLen) { dest in
                for i in 0..<pathCString.count {
                    dest[i] = pathCString[i]
                }
            }
        }

        let addrLen = socklen_t(MemoryLayout<sockaddr_un>.size)
        let rc = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                Darwin.connect(sock, sockPtr, addrLen)
            }
        }
        guard rc == 0 else {
            Darwin.close(sock)
            return false
        }

        // Prevent SIGPIPE crashes if daemon restarts.
        var noSigPipe: Int32 = 1
        Darwin.setsockopt(sock, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))

        // Non-blocking read driven strictly by kernel kqueue.
        let flags = Darwin.fcntl(sock, F_GETFL, 0)
        _ = Darwin.fcntl(sock, F_SETFL, flags | O_NONBLOCK)

        self.fd = sock
        self.readBuffer.removeAll(keepingCapacity: true)

        let source = DispatchSource.makeReadSource(fileDescriptor: sock, queue: ioQueue)
        source.setEventHandler { [weak self] in
            self?.drainSocketLocked()
        }
        source.setCancelHandler {
            Darwin.close(sock)
        }
        self.readSource = source
        source.resume()
        return true
    }

    private func drainSocketLocked() {
        var temp = [UInt8](repeating: 0, count: 16384)
        while fd >= 0 {
            let n = Darwin.read(fd, &temp, temp.count)
            if n > 0 {
                readBuffer.append(contentsOf: temp[0..<n])
                parseLinesLocked()
            } else if n == 0 {
                handleDisconnectLocked()
                return
            } else {
                if errno == EAGAIN || errno == EWOULDBLOCK {
                    return
                }
                handleDisconnectLocked()
                return
            }
        }
    }

    private func parseLinesLocked() {
        while let nl = readBuffer.firstIndex(of: 0x0A) {
            let lineData = readBuffer.subdata(in: readBuffer.startIndex..<nl)
            readBuffer.removeSubrange(readBuffer.startIndex...nl)
            guard !lineData.isEmpty else { continue }
            if let event = try? decoder.decode(IPCEvent.self, from: lineData) {
                DispatchQueue.main.async { [weak self] in
                    self?.delegate?.ipcDidReceive(event: event)
                }
            }
        }
    }

    private func handleDisconnectLocked() {
        closeSocketLocked()
        DispatchQueue.main.async { [weak self] in
            self?.delegate?.ipcDidChangeConnection(connected: false)
        }
        guard !isStopped else { return }
        launchedDaemon = false
        ioQueue.asyncAfter(deadline: .now() + 1.0) { [weak self] in
            self?.connectOrSpawn()
        }
    }

    private func closeSocketLocked() {
        if let src = readSource {
            readSource = nil
            fd = -1
            src.cancel()
        } else if fd >= 0 {
            Darwin.close(fd)
            fd = -1
        }
    }
}
