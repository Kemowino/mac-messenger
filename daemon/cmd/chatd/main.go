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

	broadcastChats := func() {
		if server == nil {
			return
		}
		if chats, err := db.ListChats(400); err == nil {
			server.Broadcast(ipc.Event{Type: "chats", Chats: chats})
		}
	}

	broadcastContacts := func() {
		if server == nil {
			return
		}
		if contacts, err := db.ListContacts(1000); err == nil {
			server.Broadcast(ipc.Event{Type: "contacts", Contacts: contacts})
		}
	}

	waCB := whatsapp.Callbacks{
		OnStatus: func(status string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "status", Network: "whatsapp", Status: status})
			}
		},
		OnQR: func(code string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "qr", Network: "whatsapp", Code: code})
			}
		},
		OnNewMessage: func(msg storage.Message, chatTitle string) {
			if server != nil {
				server.Broadcast(ipc.Event{
					Type:     "new_message",
					Network:  "whatsapp",
					ChatID:   msg.ChatID,
					ChatName: chatTitle,
					Message:  msg,
				})
				broadcastChats()
			}
		},
		OnChatsUpdated:    broadcastChats,
		OnContactsUpdated: broadcastContacts,
		OnMediaReady: func(chatID, msgID, mediaPath, mediaType string) {
			if server != nil {
				server.Broadcast(ipc.Event{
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
				server.Broadcast(ipc.Event{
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
	}

	tgCB := telegram.Callbacks{
		OnStatus: func(status string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "tg_status", Network: "telegram", Status: status})
			}
		},
		OnQR: func(code string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "tg_qr", Network: "telegram", Code: code})
			}
		},
		OnError: func(errMsg string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "tg_error", Network: "telegram", Error: errMsg})
			}
		},
		OnNewMessage: func(msg storage.Message, chatTitle string) {
			if server != nil {
				server.Broadcast(ipc.Event{
					Type:     "new_message",
					Network:  "telegram",
					ChatID:   msg.ChatID,
					ChatName: chatTitle,
					Message:  msg,
				})
				broadcastChats()
			}
		},
		OnMessagesSynced: func(chatID string) {
			if server != nil {
				if msgs, err := db.ListMessages(chatID, 150); err == nil {
					server.Broadcast(ipc.Event{Type: "messages", Network: "telegram", ChatID: chatID, Messages: msgs})
				}
				broadcastChats()
			}
		},
		OnChatsUpdated:    broadcastChats,
		OnContactsUpdated: broadcastContacts,
		OnMediaReady: func(chatID, msgID, mediaPath, mediaType string) {
			if server != nil {
				server.Broadcast(ipc.Event{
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
				server.Broadcast(ipc.Event{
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
	}

	wa, err = whatsapp.NewBridge(ctx, dir, db, waCB)
	if err != nil {
		log.Fatalf("chatd: whatsapp init: %v", err)
	}
	tgBridge = telegram.NewBridge(ctx, dir, db, tgCB)

	onConnect := func(c *ipc.ClientConn) {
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

		if chats, err := db.ListChats(400); err == nil {
			_ = c.Send(ipc.Event{Type: "chats", Chats: chats})
		}
		if contacts, err := db.ListContacts(1000); err == nil {
			_ = c.Send(ipc.Event{Type: "contacts", Contacts: contacts})
		}
	}

	onRequest := func(c *ipc.ClientConn, req ipc.Request) {
		switch req.Cmd {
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
				broadcastChats()
			}

		case "set_archived":
			if req.ChatID != "" {
				if isTelegramChat(req.ChatID) {
					go func() {
						tgBridge.SetArchived(req.ChatID, req.Archived)
						broadcastChats()
					}()
				} else {
					_ = db.SetChatArchived(req.ChatID, req.Archived)
					broadcastChats()
				}
			}

		case "sync_all":
			go wa.SyncAll(true)
			go tgBridge.SyncAll()

		case "mark_read":
			_ = db.MarkChatRead(req.ChatID)
			broadcastChats()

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
			server.Broadcast(ipc.Event{
				Type:    "new_message",
				Network: msg.Network,
				ChatID:  msg.ChatID,
				Message: msg,
			})
			broadcastChats()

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
