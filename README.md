# MacMessenger (v0.2.0 — Full Usable WhatsApp)

Native Intel macOS (`x86_64`) messenger powered by a single zero-cgo Go daemon (`chatd`) and pure AppKit UI.

## What's New in v0.2.0
- **Contacts & Names Sync:** Syncs WhatsApp AppState contacts, push names, LID-to-phone mappings, and joined group subjects automatically.
- **Archived Chats Sync:** Dedicated `Chats | Archived | Contacts` tabs in the sidebar, synced from WhatsApp HistorySync + live AppState archive events.
- **Profile Pictures:** Cached locally with circular avatars in chat list, contact list, and conversation header (with initials fallback).
- **Rich Media Support:** Inline Photos, WebP Stickers, Native Voice Note playback (pure-Go Ogg-Opus to macOS CAF remuxer + `AVAudioPlayer`), inline Video thumbnails + native `AVPlayerView` playback, and clickable Document attachments.
