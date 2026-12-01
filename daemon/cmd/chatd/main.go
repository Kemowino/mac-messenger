package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"macmessenger/daemon/internal/ipc"
	"macmessenger/daemon/internal/storage"
	"macmessenger/daemon/internal/telegram"
	"macmessenger/daemon/internal/whatsapp"
)

func dataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Library", "Application Support", "MacMessenger")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func socketPath() string {
	return fmt.Sprintf("/tmp/macmessenger-%d.sock", os.Getuid())
}

func isTelegramChat(chatID string) bool {
	return strings.HasPrefix(chatID, "tg:")
}

func main() {
	// Keep Go heap strictly bounded across both WhatsApp and Telegram engines.
	debug.SetMemoryLimit(128 << 20)

	dir, err := dataDir()
	if err != nil {
		log.Fatalf("chatd: dataDir error: %v", err)
	}

	logFile, err := os.OpenFile(filepath.Join(dir, "chatd.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err == nil {
		log.SetOutput(logFile)
		defer logFile.Close()
	}

	db, err := storage.Open(filepath.Join(dir, "messages.db"))
	if err != nil {
		log.Fatalf("chatd: open messages.db: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var server *ipc.Server
	var wa *whatsapp.Bridge
	var tgBridge *telegram.Bridge

	// Full snapshot broadcast (used ONLY on full syncs, and ONLY to visible windows).
	broadcastChatsSnapshot := func() {
		if server == nil || server.VisibleClientCount() == 0 {
			return
		}
		if chats, err := db.ListChats(400); err == nil {
			server.BroadcastToVisible(ipc.Event{Type: "chats", Chats: chats})
		}
	}

	// Single-row delta broadcast: O(1) SQLite PK lookup, zero work if UI is hidden in App Nap!
	broadcastChatDelta := func(chatID string) {
		if server == nil || chatID == "" || server.VisibleClientCount() == 0 {
			return
		}
		if chat, err := db.GetChat(chatID); err == nil && chat != nil {
			server.BroadcastToVisible(ipc.Event{
				Type:    "chat_updated",
				Network: chat.Network,
				ChatID:  chat.ID,
				Chat:    chat,
			})
		}
	}

	broadcastContactsSnapshot := func() {
		if server == nil || server.VisibleClientCount() == 0 {
			return
		}
		if contacts, err := db.ListContacts(1000); err == nil {
			server.BroadcastToVisible(ipc.Event{Type: "contacts", Contacts: contacts})
		}
	}

	// Unified incoming message router respecting App Nap hibernation & mute filtering.
	handleIncomingForIPC := func(network string, msg storage.Message, chatTitle string, muted bool) {
		if server == nil {
			return
		}
		// 1. If a visible UI window is open, send a 1-row chat delta + message only to the active thread.
		if server.VisibleClientCount() > 0 {
			broadcastChatDelta(msg.ChatID)
			server.BroadcastToChat(msg.ChatID, ipc.Event{
				Type:     "new_message",
				Network:  network,
				ChatID:   msg.ChatID,
				ChatName: chatTitle,
				Message:  msg,
			})
		}

		// 2. Notification path: NEVER wake a hidden UI for muted chats or own messages.
		if muted || msg.IsFromMe {
			return
		}
		// If the user is already staring at this exact chat in a visible window, skip notification.
		if server.IsChatOpenInVisibleUI(msg.ChatID) {
			return
		}
		// Send tiny notification-only packet so hidden AppKit posts a banner without touching NSTableView.
		server.Broadcast(ipc.Event{
			Type:       "notify",
			Network:    network,
			ChatID:     msg.ChatID,
			ChatName:   chatTitle,
			SenderName: msg.SenderName,
			Body:       msg.Body,
			MsgID:      msg.ID,
		})
	}

	waCB := whatsapp.Callbacks{
		OnStatus: func(status string) {
			if server != nil {
				server.BroadcastToVisible(ipc.Event{Type: "status", Network: "whatsapp", Status: status})
			}
		},
		OnQR: func(code string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "qr", Network: "whatsapp", Code: code})
			}
		},
		OnNewMessage: func(msg storage.Message, chatTitle string, muted bool) {
			handleIncomingForIPC("whatsapp", msg, chatTitle, muted)
		},
		OnChatDelta:       broadcastChatDelta,
		OnChatsUpdated:    broadcastChatsSnapshot,
		OnContactsUpdated: broadcastContactsSnapshot,
		OnMediaReady: func(chatID, msgID, mediaPath, mediaType string) {
			if server != nil {
				server.BroadcastToChat(chatID, ipc.Event{
					Type:      "media_ready",
					Network:   "whatsapp",
					ChatID:    chatID,
					MsgID:     msgID,
					MediaPath: mediaPath,
					MediaType: mediaType,
				})
			}
		},
		OnAvatarReady: func(jid, avatarPath string) {
			if server != nil {
				server.BroadcastToVisible(ipc.Event{
					Type:       "avatar_ready",
					Network:    "whatsapp",
					ChatID:     jid,
					AvatarPath: avatarPath,
				})
			}
		},
		HasActiveUI: func() bool {
			return server != nil && server.ClientCount() > 0
		},
		IsChatOpenInUI: func(chatID string) bool {
			return server != nil && server.IsChatOpenInVisibleUI(chatID)
		},
	}

	tgCB := telegram.Callbacks{
		OnStatus: func(status string) {
			if server != nil {
				if status == "password_required" || status == "qr_required" {
					server.Broadcast(ipc.Event{Type: "tg_status", Network: "telegram", Status: status})
				} else {
					server.BroadcastToVisible(ipc.Event{Type: "tg_status", Network: "telegram", Status: status})
				}
			}
		},
		OnQR: func(code string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "tg_qr", Network: "telegram", Code: code})
			}
		},
		OnError: func(errMsg string) {
			if server != nil {
				server.BroadcastToVisible(ipc.Event{Type: "tg_error", Network: "telegram", Error: errMsg})
			}
		},
		OnNewMessage: func(msg storage.Message, chatTitle string, muted bool) {
			handleIncomingForIPC("telegram", msg, chatTitle, muted)
		},
		OnChatDelta: broadcastChatDelta,
		OnMessagesSynced: func(chatID string) {
			if server != nil && server.IsChatOpenInVisibleUI(chatID) {
				if msgs, err := db.ListMessages(chatID, 150); err == nil {
					server.BroadcastToChat(chatID, ipc.Event{Type: "messages", Network: "telegram", ChatID: chatID, Messages: msgs})
				}
				broadcastChatDelta(chatID)
			}
		},
		OnChatsUpdated:    broadcastChatsSnapshot,
		OnContactsUpdated: broadcastContactsSnapshot,
		OnMediaReady: func(chatID, msgID, mediaPath, mediaType string) {
			if server != nil {
				server.BroadcastToChat(chatID, ipc.Event{
					Type:      "media_ready",
					Network:   "telegram",
					ChatID:    chatID,
					MsgID:     msgID,
					MediaPath: mediaPath,
					MediaType: mediaType,
				})
			}
		},
		OnAvatarReady: func(chatID, avatarPath string) {
			if server != nil {
				server.BroadcastToVisible(ipc.Event{
					Type:       "avatar_ready",
					Network:    "telegram",
					ChatID:     chatID,
					AvatarPath: avatarPath,
				})
			}
		},
		HasActiveUI: func() bool {
			return server != nil && server.ClientCount() > 0
		},
		IsChatOpenInUI: func(chatID string) bool {
			return server != nil && server.IsChatOpenInVisibleUI(chatID)
		},
	}

	wa, err = whatsapp.NewBridge(ctx, dir, db, waCB)
	if err != nil {
		log.Fatalf("chatd: whatsapp init: %v", err)
	}
	tgBridge = telegram.NewBridge(ctx, dir, db, tgCB)

	sendStatusSnapshot := func(c *ipc.ClientConn) {
		waStatus, waQR := wa.Status()
		_ = c.Send(ipc.Event{Type: "status", Network: "whatsapp", Status: waStatus})
		if waQR != "" {
			_ = c.Send(ipc.Event{Type: "qr", Network: "whatsapp", Code: waQR})
		}

		tgCfg := tgBridge.Config()
		tgStatus, tgQR := tgBridge.Status()
		_ = c.Send(ipc.Event{
			Type:    "tg_status",
			Network: "telegram",
			Status:  tgStatus,
			APIID:   tgCfg.APIID,
			APIHash: tgCfg.APIHash,
		})
		if tgQR != "" {
			_ = c.Send(ipc.Event{Type: "tg_qr", Network: "telegram", Code: tgQR})
		}
	}

	onConnect := func(c *ipc.ClientConn) {
		sendStatusSnapshot(c)
		if chats, err := db.ListChats(400); err == nil {
			_ = c.Send(ipc.Event{Type: "chats", Chats: chats})
		}
		if contacts, err := db.ListContacts(1000); err == nil {
			_ = c.Send(ipc.Event{Type: "contacts", Contacts: contacts})
		}
	}

	onRequest := func(c *ipc.ClientConn, req ipc.Request) {
		switch req.Cmd {
		case "set_ui_state":
			visible := true
			if req.UIVisible != nil {
				visible = *req.UIVisible
			}
			wasVisible := c.IsUIVisible()
			c.SetUIState(visible, req.ActiveChatID)

			// When waking back up from App Nap, push a fresh snapshot immediately.
			if visible && !wasVisible {
				sendStatusSnapshot(c)
				if chats, err := db.ListChats(400); err == nil {
					_ = c.Send(ipc.Event{Type: "chats", Chats: chats})
				}
				if req.ActiveChatID != "" {
					if msgs, err := db.ListMessages(req.ActiveChatID, 150); err == nil {
						_ = c.Send(ipc.Event{Type: "messages", ChatID: req.ActiveChatID, Messages: msgs})
					}
				}
			}

		case "list_chats":
			chats, err := db.ListChats(req.Limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{Type: "chats", Chats: chats})

		case "list_contacts":
			contacts, err := db.ListContacts(req.Limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{Type: "contacts", Contacts: contacts})

		case "get_messages":
			c.SetUIState(c.IsUIVisible(), req.ChatID)
			msgs, err := db.ListMessages(req.ChatID, req.Limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{Type: "messages", ChatID: req.ChatID, Messages: msgs})
			if isTelegramChat(req.ChatID) {
				go tgBridge.FetchHistory(req.ChatID, 60)
				go tgBridge.DownloadPendingMediaForChat(req.ChatID)
				go tgBridge.EnsureAvatar(req.ChatID)
			} else {
				go wa.DownloadPendingMediaForChat(req.ChatID)
				go wa.EnsureAvatar(req.ChatID)
			}

		case "download_media":
			if req.MsgID != "" {
				if isTelegramChat(req.ChatID) || isTelegramChat(req.MsgID) {
					go tgBridge.DownloadMediaByID(req.MsgID)
				} else {
					go wa.DownloadMediaByID(req.MsgID)
				}
			}

		case "open_contact":
			if req.ChatID != "" {
				netName := "whatsapp"
				if isTelegramChat(req.ChatID) {
					netName = "telegram"
				}
				_ = db.UpsertChat(storage.Chat{
					ID:      req.ChatID,
					Network: netName,
					Title:   req.Text,
				})
				if netName == "telegram" {
					go tgBridge.EnsureAvatar(req.ChatID)
				} else {
					go wa.EnsureAvatar(req.ChatID)
				}
				broadcastChatDelta(req.ChatID)
			}

		case "set_archived":
			if req.ChatID != "" {
				if isTelegramChat(req.ChatID) {
					go func() {
						tgBridge.SetArchived(req.ChatID, req.Archived)
						broadcastChatDelta(req.ChatID)
					}()
				} else {
					_ = db.SetChatArchived(req.ChatID, req.Archived)
					broadcastChatDelta(req.ChatID)
				}
			}

		case "set_muted":
			if req.ChatID != "" {
				if isTelegramChat(req.ChatID) {
					go func() {
						tgBridge.SetMuted(req.ChatID, req.Muted)
						broadcastChatDelta(req.ChatID)
					}()
				} else {
					muteUntil := int64(0)
					if req.Muted {
						muteUntil = -1
					}
					_ = db.SetChatMute(req.ChatID, req.Muted, muteUntil)
					broadcastChatDelta(req.ChatID)
				}
			}

		case "sync_all":
			go wa.SyncAll(true)
			go tgBridge.SyncAll()

		case "mark_read":
			_ = db.MarkChatRead(req.ChatID)
			broadcastChatDelta(req.ChatID)

		case "send_message":
			var (
				msg storage.Message
				err error
			)
			if isTelegramChat(req.ChatID) {
				msg, err = tgBridge.SendText(req.ChatID, req.Text)
			} else {
				msg, err = wa.SendText(req.ChatID, req.Text)
			}
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			server.BroadcastToChat(msg.ChatID, ipc.Event{
				Type:    "new_message",
				Network: msg.Network,
				ChatID:  msg.ChatID,
				Message: msg,
			})
			broadcastChatDelta(msg.ChatID)

		case "tg_configure":
			if err := tgBridge.Configure(req.APIID, req.APIHash); err != nil {
				_ = c.Send(ipc.Event{Type: "tg_error", Network: "telegram", Error: err.Error()})
			}

		case "tg_password":
			tgBridge.SubmitPassword(req.Password)

		case "tg_logout":
			if err := tgBridge.Logout(); err != nil {
				_ = c.Send(ipc.Event{Type: "tg_error", Network: "telegram", Error: err.Error()})
			}

		case "prepare_sleep":
			wa.PrepareSleep()
			tgBridge.PrepareSleep()

		case "wake_reconnect":
			wa.WakeReconnect()
			tgBridge.WakeReconnect()

		case "logout":
			if err := wa.Logout(); err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
			}
		}
	}

	sock := socketPath()
	server, err = ipc.NewServer(sock, onConnect, onRequest)
	if err != nil {
		log.Fatalf("chatd: unix socket error: %v", err)
	}
	defer server.Close()

	go server.Serve()
	wa.Start()
	tgBridge.Start()
	log.Printf("chatd: ready on %s", sock)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1)

	for sig := range sigCh {
		if sig == syscall.SIGUSR1 {
			wa.WakeReconnect()
			tgBridge.WakeReconnect()
			continue
		}
		break
	}

	log.Printf("chatd: shutting down cleanly")
	wa.Disconnect()
	tgBridge.Disconnect()
	cancel()
}
