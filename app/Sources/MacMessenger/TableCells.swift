import AppKit

final class ChatRowCell: NSTableCellView {
    static let reuseID = NSUserInterfaceItemIdentifier("ChatRowCell")

    private let avatarView = NSImageView()
    private let badge = NSTextField(labelWithString: "")
    private let titleLabel = NSTextField(labelWithString: "")
    private let timeLabel = NSTextField(labelWithString: "")
    private let previewLabel = NSTextField(labelWithString: "")
    private let unreadBadge = NSTextField(labelWithString: "")
    private var previewTrailingConstraint: NSLayoutConstraint!

    private var boundAvatarKey: String = ""

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        identifier = Self.reuseID
        setupViews()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    private func setupViews() {
        avatarView.imageScaling = .scaleProportionallyUpOrDown
        avatarView.wantsLayer = true
        avatarView.layer?.cornerRadius = 19
        avatarView.layer?.masksToBounds = true

        badge.font = NSFont.systemFont(ofSize: 8, weight: .bold)
        badge.textColor = .white
        badge.alignment = .center
        badge.wantsLayer = true
        badge.layer?.cornerRadius = 4

        titleLabel.lineBreakMode = .byTruncatingTail
        timeLabel.font = NSFont.systemFont(ofSize: 10)
        timeLabel.textColor = .tertiaryLabelColor
        timeLabel.setContentHuggingPriority(.required, for: .horizontal)

        previewLabel.font = NSFont.systemFont(ofSize: 12)
        previewLabel.textColor = .secondaryLabelColor
        previewLabel.lineBreakMode = .byTruncatingTail

        unreadBadge.font = NSFont.systemFont(ofSize: 10, weight: .bold)
        unreadBadge.textColor = .white
        unreadBadge.alignment = .center
        unreadBadge.wantsLayer = true
        unreadBadge.layer?.backgroundColor = NSColor.controlAccentColor.cgColor
        unreadBadge.layer?.cornerRadius = 8

        for v in [avatarView, badge, titleLabel, timeLabel, previewLabel, unreadBadge] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            addSubview(v)
        }

        previewTrailingConstraint = previewLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10)

        NSLayoutConstraint.activate([
            avatarView.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 10),
            avatarView.centerYAnchor.constraint(equalTo: centerYAnchor),
            avatarView.widthAnchor.constraint(equalToConstant: 38),
            avatarView.heightAnchor.constraint(equalToConstant: 38),

            badge.leadingAnchor.constraint(equalTo: avatarView.trailingAnchor, constant: 8),
            badge.topAnchor.constraint(equalTo: topAnchor, constant: 13),
            badge.widthAnchor.constraint(equalToConstant: 20),
            badge.heightAnchor.constraint(equalToConstant: 14),

            titleLabel.leadingAnchor.constraint(equalTo: badge.trailingAnchor, constant: 5),
            titleLabel.centerYAnchor.constraint(equalTo: badge.centerYAnchor),
            titleLabel.trailingAnchor.constraint(lessThanOrEqualTo: timeLabel.leadingAnchor, constant: -6),

            timeLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10),
            timeLabel.centerYAnchor.constraint(equalTo: titleLabel.centerYAnchor),

            previewLabel.topAnchor.constraint(equalTo: titleLabel.bottomAnchor, constant: 4),
            previewLabel.leadingAnchor.constraint(equalTo: badge.leadingAnchor),
            previewTrailingConstraint,

            unreadBadge.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10),
            unreadBadge.centerYAnchor.constraint(equalTo: previewLabel.centerYAnchor),
            unreadBadge.widthAnchor.constraint(greaterThanOrEqualToConstant: 18),
            unreadBadge.heightAnchor.constraint(equalToConstant: 16)
        ])
    }

    func configure(chat: Chat, formattedTime: String) {
        if chat.network == "telegram" {
            badge.stringValue = "TG"
            badge.layer?.backgroundColor = NSColor.systemBlue.cgColor
        } else {
            badge.stringValue = "WA"
            badge.layer?.backgroundColor = NSColor.systemGreen.cgColor
        }

        titleLabel.stringValue = chat.muted ? "\(chat.title) 🔇" : chat.title
        titleLabel.font = NSFont.systemFont(ofSize: 13, weight: chat.unreadCount > 0 ? .bold : .medium)
        timeLabel.stringValue = formattedTime
        previewLabel.stringValue = chat.lastMessage.isEmpty ? " " : chat.lastMessage

        if chat.unreadCount > 0 {
            unreadBadge.stringValue = "\(chat.unreadCount)"
            unreadBadge.isHidden = false
            previewTrailingConstraint.constant = -34
        } else {
            unreadBadge.isHidden = true
            previewTrailingConstraint.constant = -10
        }

        // Non-blocking ImageIO avatar loading with reuse cancellation token.
        let key = chat.avatarPath ?? ""
        boundAvatarKey = key
        if let cached = MediaManager.shared.cachedImageIfReady(atPath: chat.avatarPath, maxDimension: 48) {
            avatarView.image = cached
        } else {
            avatarView.image = MediaManager.shared.initialsAvatar(title: chat.title, size: 38)
            if !key.isEmpty {
                MediaManager.shared.loadImage(atPath: key, maxDimension: 48) { [weak self] img in
                    guard let self = self, self.boundAvatarKey == key, let img = img else { return }
                    self.avatarView.image = img
                }
            }
        }
    }
}

final class ContactRowCell: NSTableCellView {
    static let reuseID = NSUserInterfaceItemIdentifier("ContactRowCell")

    private let avatarView = NSImageView()
    private let badge = NSTextField(labelWithString: "")
    private let nameLabel = NSTextField(labelWithString: "")
    private let subLabel = NSTextField(labelWithString: "")
    private var boundAvatarKey: String = ""

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        identifier = Self.reuseID
        setupViews()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    private func setupViews() {
        avatarView.imageScaling = .scaleProportionallyUpOrDown
        avatarView.wantsLayer = true
        avatarView.layer?.cornerRadius = 18
        avatarView.layer?.masksToBounds = true

        badge.font = NSFont.systemFont(ofSize: 8, weight: .bold)
        badge.textColor = .white
        badge.alignment = .center
        badge.wantsLayer = true
        badge.layer?.cornerRadius = 4

        nameLabel.font = NSFont.systemFont(ofSize: 13, weight: .medium)
        nameLabel.lineBreakMode = .byTruncatingTail

        subLabel.font = NSFont.systemFont(ofSize: 11)
        subLabel.textColor = .secondaryLabelColor
        subLabel.lineBreakMode = .byTruncatingTail

        for v in [avatarView, badge, nameLabel, subLabel] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            addSubview(v)
        }

        NSLayoutConstraint.activate([
            avatarView.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 10),
            avatarView.centerYAnchor.constraint(equalTo: centerYAnchor),
            avatarView.widthAnchor.constraint(equalToConstant: 36),
            avatarView.heightAnchor.constraint(equalToConstant: 36),

            badge.leadingAnchor.constraint(equalTo: avatarView.trailingAnchor, constant: 8),
            badge.topAnchor.constraint(equalTo: topAnchor, constant: 14),
            badge.widthAnchor.constraint(equalToConstant: 20),
            badge.heightAnchor.constraint(equalToConstant: 14),

            nameLabel.leadingAnchor.constraint(equalTo: badge.trailingAnchor, constant: 5),
            nameLabel.centerYAnchor.constraint(equalTo: badge.centerYAnchor),
            nameLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10),

            subLabel.topAnchor.constraint(equalTo: nameLabel.bottomAnchor, constant: 3),
            subLabel.leadingAnchor.constraint(equalTo: badge.leadingAnchor),
            subLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10)
        ])
    }

    func configure(contact: ContactItem) {
        if contact.network == "telegram" {
            badge.stringValue = "TG"
            badge.layer?.backgroundColor = NSColor.systemBlue.cgColor
        } else {
            badge.stringValue = "WA"
            badge.layer?.backgroundColor = NSColor.systemGreen.cgColor
        }
        nameLabel.stringValue = contact.displayName
        subLabel.stringValue = (contact.phone?.isEmpty == false ? contact.phone! : nil) ?? contact.pushName ?? ""

        let key = contact.avatarPath ?? ""
        boundAvatarKey = key
        if let cached = MediaManager.shared.cachedImageIfReady(atPath: contact.avatarPath, maxDimension: 48) {
            avatarView.image = cached
        } else {
            avatarView.image = MediaManager.shared.initialsAvatar(title: contact.displayName, size: 36)
            if !key.isEmpty {
                MediaManager.shared.loadImage(atPath: key, maxDimension: 48) { [weak self] img in
                    guard let self = self, self.boundAvatarKey == key, let img = img else { return }
                    self.avatarView.image = img
                }
            }
        }
    }
}

final class SearchResultRowCell: NSTableCellView {
    static let reuseID = NSUserInterfaceItemIdentifier("SearchResultRowCell")

    private let badge = NSTextField(labelWithString: "")
    private let titleLabel = NSTextField(labelWithString: "")
    private let timeLabel = NSTextField(labelWithString: "")
    private let snippetLabel = NSTextField(labelWithString: "")

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        identifier = Self.reuseID
        setupViews()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    private func setupViews() {
        badge.font = NSFont.systemFont(ofSize: 8, weight: .bold)
        badge.textColor = .white
        badge.alignment = .center
        badge.wantsLayer = true
        badge.layer?.cornerRadius = 4

        titleLabel.font = NSFont.systemFont(ofSize: 12, weight: .semibold)
        titleLabel.lineBreakMode = .byTruncatingTail

        timeLabel.font = NSFont.systemFont(ofSize: 10)
        timeLabel.textColor = .tertiaryLabelColor
        timeLabel.setContentHuggingPriority(.required, for: .horizontal)

        snippetLabel.font = NSFont.systemFont(ofSize: 12)
        snippetLabel.textColor = .secondaryLabelColor
        snippetLabel.lineBreakMode = .byTruncatingTail

        for v in [badge, titleLabel, timeLabel, snippetLabel] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            addSubview(v)
        }

        NSLayoutConstraint.activate([
            badge.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 10),
            badge.topAnchor.constraint(equalTo: topAnchor, constant: 12),
            badge.widthAnchor.constraint(equalToConstant: 20),
            badge.heightAnchor.constraint(equalToConstant: 14),

            titleLabel.leadingAnchor.constraint(equalTo: badge.trailingAnchor, constant: 6),
            titleLabel.centerYAnchor.constraint(equalTo: badge.centerYAnchor),
            titleLabel.trailingAnchor.constraint(lessThanOrEqualTo: timeLabel.leadingAnchor, constant: -6),

            timeLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10),
            timeLabel.centerYAnchor.constraint(equalTo: titleLabel.centerYAnchor),

            snippetLabel.topAnchor.constraint(equalTo: badge.bottomAnchor, constant: 5),
            snippetLabel.leadingAnchor.constraint(equalTo: badge.leadingAnchor),
            snippetLabel.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -10)
        ])
    }

    func configure(item: SearchResultItem, formattedTime: String) {
        if item.network == "telegram" {
            badge.stringValue = "TG"
            badge.layer?.backgroundColor = NSColor.systemBlue.cgColor
        } else {
            badge.stringValue = "WA"
            badge.layer?.backgroundColor = NSColor.systemGreen.cgColor
        }
        titleLabel.stringValue = "\(item.chatTitle)  (\(item.senderName))"
        timeLabel.stringValue = formattedTime
        snippetLabel.stringValue = item.body
    }
}
