# MacMessenger (v0.3.0 — Unified WhatsApp + Telegram)

Native Intel macOS (`x86_64`) unified messenger powered by a single zero-cgo Go daemon (`chatd`) and pure AppKit UI.

## What's New in v0.3.0
- **Native Telegram via `gotd/td` (Pure Go MTProto):** Runs inside the exact same `chatd` daemon alongside `whatsmeow` with minimal memory and zero polling.
- **Unified Inbox with Network Filters:** Switch effortlessly between `All | WA | TG` and `Chats | Archived | Contacts`.
- **In-App Telegram QR + 2FA Login:** Enter your personal `api_id` / `api_hash` from `my.telegram.org` once, scan the QR code with your phone (**Telegram -> Settings -> Devices -> Link Desktop Device**), and enter 2FA password if enabled.
- **Full Telegram Parity:** Syncs dialogs, archived chats (`FolderID=1`), contacts, avatars, inline photos, stickers, Ogg/Opus -> CAF voice notes, videos, documents, real-time messages, native macOS notifications, and sleep/wake reconnects.
