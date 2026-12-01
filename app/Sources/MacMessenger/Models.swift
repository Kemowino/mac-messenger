import Foundation

struct Chat: Codable, Equatable {
    let id: String
    let network: String
    let title: String
    let isGroup: Bool
    let lastMessage: String
    let lastTimestamp: Int64
    let unreadCount: Int

    enum CodingKeys: String, CodingKey {
        case id, network, title
        case isGroup = "is_group"
        case lastMessage = "last_message"
        case lastTimestamp = "last_timestamp"
        case unreadCount = "unread_count"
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

    enum CodingKeys: String, CodingKey {
        case id, network, body, timestamp
        case chatID = "chat_id"
        case senderID = "sender_id"
        case senderName = "sender_name"
        case isFromMe = "is_from_me"
    }
}

struct IPCRequest: Codable {
    let cmd: String
    let chatID: String?
    let text: String?
    let limit: Int?

    enum CodingKeys: String, CodingKey {
        case cmd, text, limit
        case chatID = "chat_id"
    }

    init(cmd: String, chatID: String? = nil, text: String? = nil, limit: Int? = nil) {
        self.cmd = cmd
        self.chatID = chatID
        self.text = text
        self.limit = limit
    }
}

struct IPCEvent: Codable {
    let type: String
    let status: String?
    let code: String?
    let error: String?
    let chatID: String?
    let chatName: String?
    let chats: [Chat]?
    let messages: [ChatMessage]?
    let message: ChatMessage?

    enum CodingKeys: String, CodingKey {
        case type, status, code, error, chats, messages, message
        case chatID = "chat_id"
        case chatName = "chat_name"
    }
}
