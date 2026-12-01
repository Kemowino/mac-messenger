package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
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
	// Phase 2 runtime hardening: cap OS threads & reduce background GC wakeups while keeping RAM tight.
	runtime.GOMAXPROCS(2)
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(64 << 20)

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

	broadcastChatsSnapshot := func() {
		if server == nil || server.VisibleClientCount() == 0 {
			return
		}
		if chats, err := db.ListChats(400); err == nil {
			server.BroadcastToVisible(ipc.Event{Type: "chats", Chats: chats})
		}
	}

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

	broadcastMessageUpdated := func(msg storage.Message) {
		if server == nil {
			return
		}
		server.BroadcastToChat(msg.ChatID, ipc.Event{
			Type:    "message_updated",
			Network: msg.Network,
			ChatID:  msg.ChatID,
			MsgID:   msg.ID,
			Message: msg,
		})
	}

	broadcastContactsSnapshot := func() {
		if server == nil || server.VisibleClientCount() == 0 {
			return
		}
		if contacts, err := db.ListContacts(1000); err == nil {
			server.BroadcastToVisible(ipc.Event{Type: "contacts", Contacts: contacts})
		}
	}

	handleIncomingForIPC := func(network string, msg storage.Message, chatTitle string, muted bool) {
		if server == nil {
			return
		}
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
		if muted || msg.IsFromMe {
			return
		}
		if server.IsChatOpenInVisibleUI(msg.ChatID) {
			return
		}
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
		OnMessageUpdated:  broadcastMessageUpdated,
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
		OnMessageUpdated: broadcastMessageUpdated,
		OnChatDelta:      broadcastChatDelta,
		OnMessagesSynced: func(chatID string) {
			if server != nil && server.IsChatOpenInVisibleUI(chatID) {
				if msgs, err := db.ListMessagesPage(chatID, 0, 50); err == nil {
					server.BroadcastToChat(chatID, ipc.Event{
						Type:     "messages",
						Network:  "telegram",
						ChatID:   chatID,
						Messages: msgs,
						HasMore:  len(msgs) >= 50,
					})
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

			if visible && !wasVisible {
				sendStatusSnapshot(c)
				if chats, err := db.ListChats(400); err == nil {
					_ = c.Send(ipc.Event{Type: "chats", Chats: chats})
				}
				if req.ActiveChatID != "" {
					if msgs, err := db.ListMessagesPage(req.ActiveChatID, 0, 50); err == nil {
						_ = c.Send(ipc.Event{
							Type:     "messages",
							ChatID:   req.ActiveChatID,
							Messages: msgs,
							HasMore:  len(msgs) >= 50,
						})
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
			limit := req.Limit
			if limit <= 0 {
				limit = 50
			}
			msgs, err := db.ListMessagesPage(req.ChatID, 0, limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{
				Type:     "messages",
				ChatID:   req.ChatID,
				Messages: msgs,
				HasMore:  len(msgs) >= limit,
			})
			if isTelegramChat(req.ChatID) {
				go tgBridge.FetchHistory(req.ChatID, 0, 50)
				go tgBridge.DownloadPendingMediaForChat(req.ChatID)
				go tgBridge.EnsureAvatar(req.ChatID)
			} else {
				go wa.DownloadPendingMediaForChat(req.ChatID)
				go wa.EnsureAvatar(req.ChatID)
			}

		case "load_older_messages":
			limit := req.Limit
			if limit <= 0 {
				limit = 50
			}
			msgs, err := db.ListMessagesPage(req.ChatID, req.BeforeTS, limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{
				Type:     "older_messages",
				ChatID:   req.ChatID,
				Messages: msgs,
				HasMore:  len(msgs) >= limit,
			})
			if isTelegramChat(req.ChatID) && len(msgs) < limit {
				// Ask Telegram servers for older messages if local cache reached the end.
				offsetID := telegram.ParseMsgNum(req.MsgID)
				if offsetID > 0 {
					go tgBridge.FetchHistory(req.ChatID, offsetID, 50)
				}
			}

		case "search_messages":
			results, err := db.SearchMessages(req.Query, req.Network, req.Limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{Type: "search_results", SearchResults: results})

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
			// Phase 4: Two-way read receipt sync back to phone.
			if isTelegramChat(req.ChatID) {
				go tgBridge.MarkRead(req.ChatID)
			} else {
				go wa.MarkRead(req.ChatID)
			}

		case "send_message":
			var (
				msg storage.Message
				err error
			)
			if isTelegramChat(req.ChatID) {
				msg, err = tgBridge.SendText(req.ChatID, req.Text, req.ReplyToID)
			} else {
				msg, err = wa.SendText(req.ChatID, req.Text, req.ReplyToID)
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

		case "send_media":
			go func(r ipc.Request) {
				var (
					msg storage.Message
					err error
				)
				if isTelegramChat(r.ChatID) {
					msg, err = tgBridge.SendMedia(r.ChatID, r.FilePath, r.Text, r.ReplyToID, r.IsVoice)
				} else {
					msg, err = wa.SendMedia(r.ChatID, r.FilePath, r.Text, r.ReplyToID, r.IsVoice)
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
			}(req)

		case "react_message":
			go func(r ipc.Request) {
				var (
					updated *storage.Message
					err     error
				)
				if isTelegramChat(r.ChatID) {
					updated, err = tgBridge.SendReaction(r.ChatID, r.MsgID, r.Emoji)
				} else {
					updated, err = wa.SendReaction(r.ChatID, r.MsgID, r.Emoji)
				}
				if err != nil {
					_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
					return
				}
				if updated != nil {
					broadcastMessageUpdated(*updated)
				}
			}(req)

		case "edit_message":
			go func(r ipc.Request) {
				var (
					updated *storage.Message
					err     error
				)
				if isTelegramChat(r.ChatID) {
					updated, err = tgBridge.EditMessage(r.ChatID, r.MsgID, r.Text)
				} else {
					updated, err = wa.EditMessage(r.ChatID, r.MsgID, r.Text)
				}
				if err != nil {
					_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
					return
				}
				if updated != nil {
					broadcastMessageUpdated(*updated)
				}
			}(req)

		case "delete_message":
			go func(r ipc.Request) {
				var (
					updated *storage.Message
					err     error
				)
				if isTelegramChat(r.ChatID) {
					updated, err = tgBridge.DeleteMessage(r.ChatID, r.MsgID)
				} else {
					updated, err = wa.DeleteMessage(r.ChatID, r.MsgID)
				}
				if err != nil {
					_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
					return
				}
				if updated != nil {
					broadcastMessageUpdated(*updated)
				}
			}(req)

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
	log.Printf("chatd: ready on %s (GOMAXPROCS=2, GOGC=200, GOMEMLIMIT=64MiB)", sock)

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
