# MacMessenger (Milestone 1 — Native Intel macOS + WhatsApp)

Ultra-lightweight unified messenger engineered for Intel macOS (2017 MacBook Pro) with near-zero idle energy impact.

## Architecture
- `daemon/` (`chatd`): Pure Go (`CGO_ENABLED=0`, `GOMEMLIMIT=64MiB`) background daemon running `whatsmeow` + SQLite WAL (`modernc.org/sqlite`) over a `kqueue`-backed Unix domain socket. Drops typing, presence, receipt, and status broadcast noise before touching disk or waking the UI.
- `app/` (`MacMessenger.app`): Pure Swift AppKit (`NSTableView`) UI with zero Electron, zero WebViews, zero background timers, `NSSupportsAutomaticGraphicsSwitching = true` (discrete GPU locked off), App Nap enabled when closed, native CoreImage QR pairing, and `NSWorkspace` + `NWPathMonitor` sleep/wake socket recovery.

## First Run on macOS
1. Download `MacMessenger-x86_64.zip` from GitHub Releases and unzip it.
2. Move `MacMessenger.app` into `/Applications`.
3. On first launch (ad-hoc signed), right-click `MacMessenger.app` -> **Open** (or run `xattr -cr /Applications/MacMessenger.app` in Terminal).
4. Scan the WhatsApp QR code with your phone (**WhatsApp -> Settings -> Linked Devices -> Link a Device**).
5. Optional: Click **MacMessenger -> Enable 24/7 Background Daemon** in the top menu bar so `chatd` runs silently at login via LaunchAgent even when the UI is quit.
