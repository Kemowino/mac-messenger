import AppKit
import CoreImage

/// Native CoreImage QR pairing view (zero webviews, zero third-party deps).
final class QRViewController: NSViewController {
    private let imageView = NSImageView()
    private let statusLabel = NSTextField(labelWithString: "Waiting for WhatsApp QR code...")

    override func loadView() {
        let container = NSView(frame: NSRect(x: 0, y: 0, width: 380, height: 430))

        let titleLabel = NSTextField(labelWithString: "Link WhatsApp")
        titleLabel.font = NSFont.systemFont(ofSize: 20, weight: .semibold)
        titleLabel.alignment = .center

        let instructions = NSTextField(wrappingLabelWithString: "Open WhatsApp on your phone → Settings → Linked Devices → Link a Device, then scan this code.")
        instructions.font = NSFont.systemFont(ofSize: 13)
        instructions.textColor = .secondaryLabelColor
        instructions.alignment = .center

        imageView.imageScaling = .scaleProportionallyUpOrDown
        imageView.wantsLayer = true
        imageView.layer?.backgroundColor = NSColor.white.cgColor
        imageView.layer?.cornerRadius = 10

        statusLabel.font = NSFont.systemFont(ofSize: 12)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.alignment = .center

        for v in [titleLabel, instructions, imageView, statusLabel] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            container.addSubview(v)
        }

        NSLayoutConstraint.activate([
            titleLabel.topAnchor.constraint(equalTo: container.topAnchor, constant: 24),
            titleLabel.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 20),
            titleLabel.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -20),

            instructions.topAnchor.constraint(equalTo: titleLabel.bottomAnchor, constant: 8),
            instructions.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 24),
            instructions.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -24),

            imageView.topAnchor.constraint(equalTo: instructions.bottomAnchor, constant: 18),
            imageView.centerXAnchor.constraint(equalTo: container.centerXAnchor),
            imageView.widthAnchor.constraint(equalToConstant: 250),
            imageView.heightAnchor.constraint(equalToConstant: 250),

            statusLabel.topAnchor.constraint(equalTo: imageView.bottomAnchor, constant: 14),
            statusLabel.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 20),
            statusLabel.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -20),
            statusLabel.bottomAnchor.constraint(lessThanOrEqualTo: container.bottomAnchor, constant: -20)
        ])

        self.view = container
    }

    func updateQRCode(_ code: String) {
        guard let data = code.data(using: .utf8),
              let filter = CIFilter(name: "CIQRCodeGenerator") else { return }
        filter.setValue(data, forKey: "inputMessage")
        filter.setValue("M", forKey: "inputCorrectionLevel")

        guard let output = filter.outputImage else { return }
        let scaled = output.transformed(by: CGAffineTransform(scaleX: 10, y: 10))
        let rep = NSCIImageRep(ciImage: scaled)
        let img = NSImage(size: rep.size)
        img.addRepresentation(rep)

        imageView.image = img
        statusLabel.stringValue = "Scan now with WhatsApp on your phone"
    }

    func setStatusText(_ text: String) {
        statusLabel.stringValue = text
    }
}
