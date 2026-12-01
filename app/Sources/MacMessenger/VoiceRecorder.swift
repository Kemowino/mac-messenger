import Foundation
import AVFoundation

final class VoiceRecorder {
    private var recorder: AVAudioRecorder?
    private(set) var currentURL: URL?

    var isRecording: Bool {
        recorder?.isRecording ?? false
    }

    func start() throws {
        stopAndDiscard()
        let tempDir = FileManager.default.temporaryDirectory
        let url = tempDir.appendingPathComponent("macmsg_voice_\(UUID().uuidString).m4a")
        let settings: [String: Any] = [
            AVFormatIDKey: Int(kAudioFormatMPEG4AAC),
            AVSampleRateKey: 22050.0,
            AVNumberOfChannelsKey: 1,
            AVEncoderAudioQualityKey: AVAudioQuality.medium.rawValue,
            AVEncoderBitRateKey: 32000
        ]
        let rec = try AVAudioRecorder(url: url, settings: settings)
        guard rec.prepareToRecord(), rec.record() else {
            throw NSError(domain: "VoiceRecorder", code: 1, userInfo: [NSLocalizedDescriptionKey: "Microphone unavailable or permission denied."])
        }
        recorder = rec
        currentURL = url
    }

    func stopAndReturnFile() -> URL? {
        guard let rec = recorder, let url = currentURL else { return nil }
        rec.stop()
        recorder = nil
        currentURL = nil
        if FileManager.default.fileExists(atPath: url.path) {
            return url
        }
        return nil
    }

    func stopAndDiscard() {
        recorder?.stop()
        recorder = nil
        if let url = currentURL {
            try? FileManager.default.removeItem(at: url)
            currentURL = nil
        }
    }
}
