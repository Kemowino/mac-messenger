# MacMessenger (v1.0.0 — Full Efficiency + Daily-Driver Release)

Ultra-efficient native Intel macOS (`x86_64`) unified WhatsApp + Telegram messenger.

## Complete Feature & Optimization Summary (Phases 1–4)
- **Phase 1 (App Nap & Delta IPC):** True App Nap hibernation on `Cmd+W`/`Cmd+H`, single-row `chat_updated` deltas, mute sync & filtering, and bundled `measure-energy.sh` telemetry.
- **Phase 2 (Daemon Hardening):** `GOMAXPROCS(2)`, `GOGC=200` + `64 MiB` soft limit + post-sync `FreeOSMemory()`, transactional SQLite batch sync (`UpsertContactsBatch`, `InsertMessagesBatch`), 7-day negative avatar caching + 2-worker pool, pooled IPC JSON buffers, and debounced MacBook wake reconnects.
- **Phase 3 (Zero-Stutter UI & Search):** Pooled reusable `NSTableCellView` subclasses (`ChatRowCell`, `ContactRowCell`, `MessageRowCell`), targeted row inserts/updates, off-main-thread `ImageIO` thumbnail decoding, scroll-up infinite history pagination, and SQLite **FTS5** instant full-text message search.
- **Phase 4 (Daily-Driver Messaging):**
  - Two-way read receipt sync to WhatsApp (`MarkRead`) and Telegram (`MessagesReadHistory` / `ChannelsReadHistory`).
  - Send photos, videos, and files via attachment picker (`📎`), drag-and-drop onto any conversation, or `Cmd+V` clipboard image paste.
  - Native macOS Voice Note recorder (`🎤`) via `AVAudioRecorder` (AAC/M4A).
  - Quote-replies, emoji reactions (`👍 ❤️ 😂 😮 😢 🙏 🔥`), message editing, and message deletion via right-click context menu.
  - Inline Quick-Reply directly from macOS Notification Center banners + `Cmd+K` Quick Chat Switcher.
