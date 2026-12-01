package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"

	"macmessenger/daemon/internal/ipc"
	"macmessenger/daemon/internal/storage"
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

func main() {
	// Keep Go heap strictly bounded for near-zero idle footprint on 2017 Intel MacBook Pro.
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

	cb := whatsapp.Callbacks{
		OnStatus: func(status string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "status", Status: status})
			}
		},
		OnQR: func(code string) {
			if server != nil {
				server.Broadcast(ipc.Event{Type: "qr", Code: code})
			}
		},
		OnNewMessage: func(msg storage.Message, chatTitle string) {
			if server != nil {
				server.Broadcast(ipc.Event{
					Type:     "new_message",
					ChatID:   msg.ChatID,
					ChatName: chatTitle,
					Message:  msg,
				})
				if chats, err := db.ListChats(200); err == nil {
					server.Broadcast(ipc.Event{Type: "chats", Chats: chats})
				}
			}
		},
		OnChatsUpdated: func() {
			if server != nil {
				if chats, err := db.ListChats(200); err == nil {
					server.Broadcast(ipc.Event{Type: "chats", Chats: chats})
				}
			}
		},
		HasActiveUI: func() bool {
			return server != nil && server.ClientCount() > 0
		},
	}

	wa, err = whatsapp.NewBridge(ctx, filepath.Join(dir, "wa_session.db"), db, cb)
	if err != nil {
		log.Fatalf("chatd: whatsapp init: %v", err)
	}

	onConnect := func(c *ipc.ClientConn) {
		status, qr := wa.Status()
		_ = c.Send(ipc.Event{Type: "status", Status: status})
		if qr != "" {
			_ = c.Send(ipc.Event{Type: "qr", Code: qr})
		}
		if chats, err := db.ListChats(200); err == nil {
			_ = c.Send(ipc.Event{Type: "chats", Chats: chats})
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

		case "get_messages":
			msgs, err := db.ListMessages(req.ChatID, req.Limit)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			_ = c.Send(ipc.Event{Type: "messages", ChatID: req.ChatID, Messages: msgs})

		case "mark_read":
			_ = db.MarkChatRead(req.ChatID)
			if chats, err := db.ListChats(200); err == nil {
				server.Broadcast(ipc.Event{Type: "chats", Chats: chats})
			}

		case "send_message":
			msg, err := wa.SendText(req.ChatID, req.Text)
			if err != nil {
				_ = c.Send(ipc.Event{Type: "error", Error: err.Error()})
				return
			}
			server.Broadcast(ipc.Event{
				Type:    "new_message",
				ChatID:  msg.ChatID,
				Message: msg,
			})
			if chats, err := db.ListChats(200); err == nil {
				server.Broadcast(ipc.Event{Type: "chats", Chats: chats})
			}

		case "prepare_sleep":
			wa.PrepareSleep()

		case "wake_reconnect":
			wa.WakeReconnect()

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
	log.Printf("chatd: ready on %s", sock)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1)

	for sig := range sigCh {
		if sig == syscall.SIGUSR1 {
			wa.WakeReconnect()
			continue
		}
		break
	}

	log.Printf("chatd: shutting down cleanly")
	wa.Disconnect()
	cancel()
}
