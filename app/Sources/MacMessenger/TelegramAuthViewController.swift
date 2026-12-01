import AppKit
import CoreImage

final class TelegramAuthViewController: NSViewController {
    var onConnectCredentials: ((Int, String) -> Void)?
    var onSubmitPassword: ((String) -> Void)?
    var onClose: (() -> Void)?

    private let apiIDField = NSTextField()
    private let apiHashField = NSTextField()
    private let connectButton = NSButton(title: "Connect & Show QR", target: nil, action: nil)
    private let openPortalButton = NSButton(title: "Get API Keys (my.telegram.org)", target: nil, action: nil)

    private let qrImageView = NSImageView()
    private let passwordField = NSSecureTextField()
    private let passwordButton = NSButton(title: "Submit 2FA Password", target: nil, action: nil)
    private let passwordRow = NSStackView()

    private let statusLabel = NSTextField(wrappingLabelWithString: "Enter your Telegram API ID and API Hash once, then scan the QR code from your phone.")
    private let closeButton = NSButton(title: "Close", target: nil, action: nil)

    private var savedAPIID: Int = 0
    private var savedAPIHash: String = ""

    convenience init(apiID: Int, apiHash: String) {
        self.init(nibName: nil, bundle: nil)
        self.savedAPIID = apiID
        self.savedAPIHash = apiHash
    }

    override func loadView() {
        let container = NSView(frame: NSRect(x: 0, y: 0, width: 430, height: 540))

        let title = NSTextField(labelWithString: "Connect Telegram")
        title.font = NSFont.systemFont(ofSize: 20, weight: .semibold)
        title.alignment = .center

        let subtitle = NSTextField(wrappingLabelWithString: "1. Get a free API ID & Hash at my.telegram.org → API development tools.\n2. On your phone: Telegram → Settings → Devices → Link Desktop Device.")
        subtitle.font = NSFont.systemFont(ofSize: 12)
        subtitle.textColor = .secondaryLabelColor
        subtitle.alignment = .center

        apiIDField.placeholderString = "API ID (numbers, e.g. 12345678)"
        if savedAPIID > 0 {
            apiIDField.stringValue = "\(savedAPIID)"
        }

        apiHashField.placeholderString = "API Hash (32-char hex string)"
        apiHashField.stringValue = savedAPIHash

        openPortalButton.bezelStyle = .rounded
        openPortalButton.controlSize = .small
        openPortalButton.target = self
        openPortalButton.action = #selector(openMyTelegram)

        connectButton.bezelStyle = .rounded
        connectButton.keyEquivalent = "\r"
        connectButton.target = self
        connectButton.action = #selector(handleConnect)

        let btnRow = NSStackView(views: [openPortalButton, connectButton])
        btnRow.orientation = .horizontal
        btnRow.spacing = 10
        btnRow.distribution = .equalCentering

        qrImageView.imageScaling = .scaleProportionallyUpOrDown
        qrImageView.wantsLayer = true
        qrImageView.layer?.backgroundColor = NSColor.white.cgColor
        qrImageView.layer?.cornerRadius = 10
        qrImageView.isHidden = true

        passwordField.placeholderString = "Telegram 2FA Cloud Password"
        passwordButton.bezelStyle = .rounded
        passwordButton.target = self
        passwordButton.action = #selector(handlePassword)

        passwordRow.orientation = .horizontal
        passwordRow.spacing = 8
        passwordRow.addArrangedSubview(passwordField)
        passwordRow.addArrangedSubview(passwordButton)
        passwordRow.isHidden = true

        statusLabel.font = NSFont.systemFont(ofSize: 12)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.alignment = .center

        closeButton.bezelStyle = .rounded
        closeButton.target = self
        closeButton.action = #selector(handleClose)

        for v in [title, subtitle, apiIDField, apiHashField, btnRow, qrImageView, passwordRow, statusLabel, closeButton] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            container.addSubview(v)
        }

        NSLayoutConstraint.activate([
            title.topAnchor.constraint(equalTo: container.topAnchor, constant: 20),
            title.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 20),
            title.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -20),

            subtitle.topAnchor.constraint(equalTo: title.bottomAnchor, constant: 6),
            subtitle.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 24),
            subtitle.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -24),

            apiIDField.topAnchor.constraint(equalTo: subtitle.bottomAnchor, constant: 14),
            apiIDField.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 28),
            apiIDField.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -28),

            apiHashField.topAnchor.constraint(equalTo: apiIDField.bottomAnchor, constant: 8),
            apiHashField.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 28),
            apiHashField.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -28),

            btnRow.topAnchor.constraint(equalTo: apiHashField.bottomAnchor, constant: 12),
            btnRow.centerXAnchor.constraint(equalTo: container.centerXAnchor),

            qrImageView.topAnchor.constraint(equalTo: btnRow.bottomAnchor, constant: 16),
            qrImageView.centerXAnchor.constraint(equalTo: container.centerXAnchor),
            qrImageView.widthAnchor.constraint(equalToConstant: 210),
            qrImageView.heightAnchor.constraint(equalToConstant: 210),

            passwordRow.topAnchor.constraint(equalTo: qrImageView.bottomAnchor, constant: 12),
            passwordRow.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 28),
            passwordRow.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -28),

            statusLabel.topAnchor.constraint(equalTo: passwordRow.bottomAnchor, constant: 10),
            statusLabel.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 24),
            statusLabel.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -24),

            closeButton.bottomAnchor.constraint(equalTo: container.bottomAnchor, constant: -16),
            closeButton.centerXAnchor.constraint(equalTo: container.centerXAnchor)
        ])

        self.view = container
    }

    @objc private func openMyTelegram() {
        if let url = URL(string: "https://my.telegram.org/apps") {
            NSWorkspace.shared.open(url)
        }
    }

    @objc private func handleConnect() {
        let idStr = apiIDField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        let hashStr = apiHashField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let apiID = Int(idStr), apiID > 0, hashStr.count >= 16 else {
            statusLabel.textColor = .systemRed
            statusLabel.stringValue = "Please enter a valid numeric API ID and 32-character API Hash."
            return
        }
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.stringValue = "Connecting to Telegram MTProto..."
        onConnectCredentials?(apiID, hashStr)
    }

    @objc private func handlePassword() {
        let pwd = passwordField.stringValue
        guard !pwd.isEmpty else { return }
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.stringValue = "Verifying 2FA password..."
        passwordField.stringValue = ""
        onSubmitPassword?(pwd)
    }

    @objc private func handleClose() {
        onClose?()
    }

    func updateQRCode(_ urlStr: String) {
        guard let data = urlStr.data(using: .utf8),
              let filter = CIFilter(name: "CIQRCodeGenerator") else { return }
        filter.setValue(data, forKey: "inputMessage")
        filter.setValue("M", forKey: "inputCorrectionLevel")
        guard let output = filter.outputImage else { return }
        let scaled = output.transformed(by: CGAffineTransform(scaleX: 10, y: 10))
        let rep = NSCIImageRep(ciImage: scaled)
        let img = NSImage(size: rep.size)
        img.addRepresentation(rep)

        qrImageView.image = img
        qrImageView.isHidden = false
        passwordRow.isHidden = true
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.stringValue = "Scan this QR code in Telegram on your phone"
    }

    func showPasswordPrompt() {
        passwordRow.isHidden = false
        statusLabel.textColor = .systemBlue
        statusLabel.stringValue = "QR accepted! Enter your Telegram 2FA cloud password to finish."
        view.window?.makeFirstResponder(passwordField)
    }

    func showError(_ message: String) {
        statusLabel.textColor = .systemRed
        statusLabel.stringValue = message
    }
}
