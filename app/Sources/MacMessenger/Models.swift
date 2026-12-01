import Foundation

struct Chat: Codable, Equatable {
    let id: String
    let network: String
    var title: String
    let isGroup: Bool
    var isArchived: Bool
    var avatarPath: String?
    let lastMessage: String
    let lastTimestamp: Int64
    let unreadCount: Int

    enum CodingKeys: String, CodingKey {
        case id, network, title
        case isGroup = "is_group"
        case isArchived = "is_archived"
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

struct ChatMessage: Codable, Equatable {
    let id: String
    let chatID: String
    let network: String
    let senderID: String
    let senderName: String
    let body: String
    let timestamp: Int64
    let isFromMe: Bool
    let mediaType: String?
    let mediaMime: String?
    var mediaPath: String?
    let mediaDuration: Int?
    let mediaFilename: String?
    let hasMediaProto: Bool?

    enum CodingKeys: String, CodingKey {
        case id, network, body, timestamp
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
    }
}

struct IPCRequest: Codable {
    let cmd: String
    let network: String?
    let chatID: String?
    let msgID: String?
    let text: String?
    let limit: Int?
    let archived: Bool?
    let apiID: Int?
    let apiHash: String?
    let password: String?

    enum CodingKeys: String, CodingKey {
        case cmd, network, text, limit, archived, password
        case chatID = "chat_id"
        case msgID = "msg_id"
        case apiID = "api_id"
        case apiHash = "api_hash"
    }

    init(
        cmd: String,
        network: String? = nil,
        chatID: String? = nil,
        msgID: String? = nil,
        text: String? = nil,
        limit: Int? = nil,
        archived: Bool? = nil,
        apiID: Int? = nil,
        apiHash: String? = nil,
        password: String? = nil
    ) {
        self.cmd = cmd
        self.network = network
        self.chatID = chatID
        self.msgID = msgID
        self.text = text
        self.limit = limit
        self.archived = archived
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
    let msgID: String?
    let mediaPath: String?
    let mediaType: String?
    let avatarPath: String?
    let apiID: Int?
    let apiHash: String?
    let chats: [Chat]?
    let contacts: [ContactItem]?
    let messages: [ChatMessage]?
    let message: ChatMessage?

    enum CodingKeys: String, CodingKey {
        case type, network, status, code, error, chats, contacts, messages, message
        case chatID = "chat_id"
        case chatName = "chat_name"
        case msgID = "msg_id"
        case mediaPath = "media_path"
        case mediaType = "media_type"
        case avatarPath = "avatar_path"
        case apiID = "api_id"
        case apiHash = "api_hash"
    }
}
