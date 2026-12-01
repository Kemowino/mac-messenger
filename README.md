# MacMessenger (v0.4.0 — Phase 1 Efficiency: App Nap + Delta IPC + Mute Filtering)

Native Intel macOS (`x86_64`) unified WhatsApp + Telegram messenger engineered for minimal battery impact.

## What's New in v0.4.0 (Phase 1)
- **Energy Telemetry Runner (`scripts/measure-energy.sh`):** Bundled inside `MacMessenger.app/Contents/Resources/measure-energy.sh` (plus one-click copy from the **MacMessenger** menu bar) to measure CPU %, Idle Wakeups (`IDLEW`), Package Idle Exits, GPU usage, and RSS before & after each phase.
- **True App Nap UI Hibernation:** Closing (`Cmd+W`), hiding (`Cmd+H`), or minimizing the window notifies `chatd` (`set_ui_state`) to pause all UI event streams so macOS keeps the AppKit process frozen in App Nap at ~0 wakeups/s.
- **Delta-Only IPC Protocol:** Eliminates 400-chat full-list SQLite scans and JSON broadcast storms on every message. Incoming messages, sends, reads, archives, and mutes emit a single `chat_updated` row delta only to visible UI windows.
- **Mute Filtering (WhatsApp + Telegram):** Syncs muted chats from WhatsApp AppState/HistorySync and Telegram `PeerNotifySettings`, adds an in-app **Mute / Unmute** toggle, and suppresses notifications, UI wakeups, and background media downloads for muted groups and channels.
