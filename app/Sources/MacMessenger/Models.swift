import Foundation

struct Chat: Codable, Equatable {
    let id: String
    let network: String
    var title: String
    let isGroup: Bool
    var isArchived: Bool
    var isMuted: Bool?
    var muteUntil: Int64?
    var avatarPath: String?
    let lastMessage: String
    let lastTimestamp: Int64
    let unreadCount: Int

    var muted: Bool {
        isMuted ?? false
    }

    enum CodingKeys: String, CodingKey {
        case id, network, title
        case isGroup = "is_group"
        case isArchived = "is_archived"
        case isMuted = "is_muted"
        case muteUntil = "mute_until"
        case avatarPath = "avatar_path"
        case lastMessage = "last_message"
        case lastTimestamp = "last_timestamp"
        case unreadCount = "unread_count"
    }
}

struct ContactItem: Codable, Equatable {
    let jid: String
    let network: String
    let phone: String?
    let fullName: String?
    let pushName: String?
    let displayName: String
    var avatarPath: String?

    enum CodingKeys: String, CodingKey {
        case jid, network, phone
        case fullName = "full_name"
        case pushName = "push_name"
        case displayName = "display_name"
        case avatarPath = "avatar_path"
    }
}

struct SearchResultItem: Codable, Equatable {
    let chatID: String
    let chatTitle: String
    let network: String
    let msgID: String
    let senderName: String
    let body: String
    let timestamp: Int64

    enum CodingKeys: String, CodingKey {
        case network, body, timestamp
        case chatID = "chat_id"
        case chatTitle = "chat_title"
        case msgID = "msg_id"
        case senderName = "sender_name"
    }
}

struct ChatMessage: Codable, Equatable {
    let id: String
    let chatID: String
    let network: String
    let senderID: String
    let senderName: String
    var body: String
    let timestamp: Int64
    let isFromMe: Bool
    var mediaType: String?
    let mediaMime: String?
    var mediaPath: String?
    let mediaDuration: Int?
    let mediaFilename: String?
    let hasMediaProto: Bool?
    let replyToID: String?
    let replyToSender: String?
    let replyToBody: String?
    var reactions: [String: String]?
    var isEdited: Bool?
    var isDeleted: Bool?

    enum CodingKeys: String, CodingKey {
        case id, network, body, timestamp, reactions
        case chatID = "chat_id"
        case senderID = "sender_id"
        case senderName = "sender_name"
        case isFromMe = "is_from_me"
        case mediaType = "media_type"
        case mediaMime = "media_mime"
        case mediaPath = "media_path"
        case mediaDuration = "media_duration"
        case mediaFilename = "media_filename"
        case hasMediaProto = "has_media_proto"
        case replyToID = "reply_to_id"
        case replyToSender = "reply_to_sender"
        case replyToBody = "reply_to_body"
        case isEdited = "is_edited"
        case isDeleted = "is_deleted"
    }
}

struct IPCRequest: Codable {
    let cmd: String
    let network: String?
    let chatID: String?
    let msgID: String?
    let text: String?
    let query: String?
    let filePath: String?
    let replyToID: String?
    let emoji: String?
    let isVoice: Bool?
    let beforeTS: Int64?
    let limit: Int?
    let archived: Bool?
    let muted: Bool?
    let uiVisible: Bool?
    let activeChatID: String?
    let apiID: Int?
    let apiHash: String?
    let password: String?

    enum CodingKeys: String, CodingKey {
        case cmd, network, text, query, emoji, limit, archived, muted, password
        case chatID = "chat_id"
        case msgID = "msg_id"
        case filePath = "file_path"
        case replyToID = "reply_to_id"
        case isVoice = "is_voice"
        case beforeTS = "before_ts"
        case uiVisible = "ui_visible"
        case activeChatID = "active_chat_id"
        case apiID = "api_id"
        case apiHash = "api_hash"
    }

    init(
        cmd: String,
        network: String? = nil,
        chatID: String? = nil,
        msgID: String? = nil,
        text: String? = nil,
        query: String? = nil,
        filePath: String? = nil,
        replyToID: String? = nil,
        emoji: String? = nil,
        isVoice: Bool? = nil,
        beforeTS: Int64? = nil,
        limit: Int? = nil,
        archived: Bool? = nil,
        muted: Bool? = nil,
        uiVisible: Bool? = nil,
        activeChatID: String? = nil,
        apiID: Int? = nil,
        apiHash: String? = nil,
        password: String? = nil
    ) {
        self.cmd = cmd
        self.network = network
        self.chatID = chatID
        self.msgID = msgID
        self.text = text
        self.query = query
        self.filePath = filePath
        self.replyToID = replyToID
        self.emoji = emoji
        self.isVoice = isVoice
        self.beforeTS = beforeTS
        self.limit = limit
        self.archived = archived
        self.muted = muted
        self.uiVisible = uiVisible
        self.activeChatID = activeChatID
        self.apiID = apiID
        self.apiHash = apiHash
        self.password = password
    }
}

struct IPCEvent: Codable {
    let type: String
    let network: String?
    let status: String?
    let code: String?
    let error: String?
    let chatID: String?
    let chatName: String?
    let senderName: String?
    let body: String?
    let msgID: String?
    let mediaPath: String?
    let mediaType: String?
    let avatarPath: String?
    let apiID: Int?
    let apiHash: String?
    let hasMore: Bool?
    let chat: Chat?
    let chats: [Chat]?
    let contacts: [ContactItem]?
    let messages: [ChatMessage]?
    let message: ChatMessage?
    let searchResults: [SearchResultItem]?

    enum CodingKeys: String, CodingKey {
        case type, network, status, code, error, body, chat, chats, contacts, messages, message
        case chatID = "chat_id"
        case chatName = "chat_name"
        case senderName = "sender_name"
        case msgID = "msg_id"
        case mediaPath = "media_path"
        case mediaType = "media_type"
        case avatarPath = "avatar_path"
        case apiID = "api_id"
        case apiHash = "api_hash"
        case hasMore = "has_more"
        case searchResults = "search_results"
    }
}
