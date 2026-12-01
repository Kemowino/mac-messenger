import AppKit
import AVFoundation
import AVKit

final class MediaManager: NSObject, AVAudioPlayerDelegate {
    static let shared = MediaManager()

    private let imageCache = NSCache<NSString, NSImage>()
    private let thumbQueue = DispatchQueue(label: "com.macmessenger.thumbs", qos: .utility)

    private var audioPlayer: AVAudioPlayer?
    private(set) var playingMsgID: String?
    var onAudioStateChanged: ((String?) -> Void)?

    private var viewerWindow: NSWindow?

    private override init() {
        super.init()
        imageCache.countLimit = 250
    }

    func cachedImage(atPath path: String?, maxDimension: CGFloat = 320) -> NSImage? {
        guard let path = path, !path.isEmpty else { return nil }
        let key = "\(path)#\(Int(maxDimension))" as NSString
        if let hit = imageCache.object(forKey: key) {
            return hit
        }
        guard let img = NSImage(contentsOfFile: path) else { return nil }
        let scaled = downscaleIfNeeded(img, maxDimension: maxDimension)
        imageCache.setObject(scaled, forKey: key)
        return scaled
    }

    func videoThumbnail(atPath path: String, completion: @escaping (NSImage?) -> Void) {
        let key = "vid#\(path)" as NSString
        if let hit = imageCache.object(forKey: key) {
            completion(hit)
            return
        }
        thumbQueue.async { [weak self] in
            let asset = AVURLAsset(url: URL(fileURLWithPath: path))
            let gen = AVAssetImageGenerator(asset: asset)
            gen.appliesPreferredTrackTransform = true
            gen.maximumSize = CGSize(width: 480, height: 480)
            var result: NSImage?
            if let cg = try? gen.copyCGImage(at: CMTime(seconds: 0.2, preferredTimescale: 600), actualTime: nil) {
                result = NSImage(cgImage: cg, size: NSSize(width: cg.width, height: cg.height))
            }
            if let img = result {
                self?.imageCache.setObject(img, forKey: key)
            }
            DispatchQueue.main.async {
                completion(result)
            }
        }
    }

    func toggleVoiceNote(msgID: String, path: String) {
        if playingMsgID == msgID, let player = audioPlayer, player.isPlaying {
            player.stop()
            playingMsgID = nil
            onAudioStateChanged?(nil)
            return
        }

        audioPlayer?.stop()
        audioPlayer = nil
        playingMsgID = nil

        let url = URL(fileURLWithPath: path)
        do {
            let player = try AVAudioPlayer(contentsOf: url)
            player.delegate = self
            player.prepareToPlay()
            if player.play() {
                audioPlayer = player
                playingMsgID = msgID
                onAudioStateChanged?(msgID)
                return
            }
        } catch {
            // Fallback to opening externally if an unusual codec fails AVAudioPlayer
            NSWorkspace.shared.open(url)
        }
        onAudioStateChanged?(nil)
    }

    func audioPlayerDidFinishPlaying(_ player: AVAudioPlayer, successfully flag: Bool) {
        playingMsgID = nil
        onAudioStateChanged?(nil)
    }

    func openImageViewer(path: String, title: String) {
        guard let img = NSImage(contentsOfFile: path) else {
            NSWorkspace.shared.open(URL(fileURLWithPath: path))
            return
        }
        let maxW: CGFloat = 900
        let maxH: CGFloat = 700
        let ratio = min(1.0, min(maxW / max(img.size.width, 1), maxH / max(img.size.height, 1)))
        let winSize = NSSize(width: max(320, img.size.width * ratio), height: max(240, img.size.height * ratio))

        let win = NSWindow(
            contentRect: NSRect(origin: .zero, size: winSize),
            styleMask: [.titled, .closable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.title = title.isEmpty ? "Photo" : title
        win.center()

        let iv = NSImageView(frame: NSRect(origin: .zero, size: winSize))
        iv.image = img
        iv.imageScaling = .scaleProportionallyUpOrDown
        iv.autoresizingMask = [.width, .height]
        win.contentView = iv

        viewerWindow?.close()
        viewerWindow = win
        win.makeKeyAndOrderFront(nil)
    }

    func openVideoPlayer(path: String, title: String) {
        let url = URL(fileURLWithPath: path)
        let win = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 720, height: 480),
            styleMask: [.titled, .closable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.title = title.isEmpty ? "Video" : title
        win.center()

        let playerView = AVPlayerView(frame: NSRect(x: 0, y: 0, width: 720, height: 480))
        playerView.autoresizingMask = [.width, .height]
        playerView.controlsStyle = .floating
        let player = AVPlayer(url: url)
        playerView.player = player
        win.contentView = playerView

        viewerWindow?.close()
        viewerWindow = win
        win.makeKeyAndOrderFront(nil)
        player.play()
    }

    func initialsAvatar(title: String, size: CGFloat = 36) -> NSImage {
        let key = "init#\(title)#\(Int(size))" as NSString
        if let hit = imageCache.object(forKey: key) {
            return hit
        }

        let img = NSImage(size: NSSize(width: size, height: size))
        img.lockFocus()
        let rect = NSRect(x: 0, y: 0, width: size, height: size)
        let palette: [NSColor] = [.systemBlue, .systemGreen, .systemTeal, .systemIndigo, .systemOrange, .systemPurple]
        let hash = abs(title.unicodeScalars.reduce(0) { ($0 &* 31) &+ Int($1.value) })
        let bg = palette[hash % palette.count].withAlphaComponent(0.85)
        bg.setFill()
        NSBezierPath(ovalIn: rect).fill()

        let initials = extractInitials(from: title)
        let attrs: [NSAttributedString.Key: Any] = [
            .font: NSFont.systemFont(ofSize: size * 0.38, weight: .semibold),
            .foregroundColor: NSColor.white
        ]
        let str = NSAttributedString(string: initials, attributes: attrs)
        let strSize = str.size()
        str.draw(at: NSPoint(x: (size - strSize.width) / 2, y: (size - strSize.height) / 2))
        img.unlockFocus()

        imageCache.setObject(img, forKey: key)
        return img
    }

    private func extractInitials(from title: String) -> String {
        let cleaned = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let parts = cleaned.split(separator: " ").filter { !$0.isEmpty }
        if parts.count >= 2 {
            return String(parts[0].prefix(1) + parts[1].prefix(1)).uppercased()
        }
        if let first = parts.first {
            return String(first.prefix(2)).uppercased()
        }
        return "?"
    }

    private func downscaleIfNeeded(_ img: NSImage, maxDimension: CGFloat) -> NSImage {
        let w = img.size.width
        let h = img.size.height
        guard w > maxDimension || h > maxDimension, w > 0, h > 0 else { return img }
        let scale = maxDimension / max(w, h)
        let newSize = NSSize(width: floor(w * scale), height: floor(h * scale))
        let out = NSImage(size: newSize)
        out.lockFocus()
        img.draw(in: NSRect(origin: .zero, size: newSize), from: .zero, operation: .copy, fraction: 1.0)
        out.unlockFocus()
        return out
    }
}
