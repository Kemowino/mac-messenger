package whatsapp

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"macmessenger/daemon/internal/storage"
)

type Callbacks struct {
	OnStatus       func(status string)
	OnQR           func(code string)
	OnNewMessage   func(msg storage.Message, chatTitle string)
	OnChatsUpdated func()
	HasActiveUI    func() bool
}

type Bridge struct {
	ctx       context.Context
	db        *storage.Store
	container *sqlstore.Container
	client    *whatsmeow.Client
	cb        Callbacks

	mu        sync.RWMutex
	status    string
	currentQR string
	sleeping  bool
}

func NewBridge(ctx context.Context, waSessionPath string, db *storage.Store, cb Callbacks) (*Bridge, error) {
	store.DeviceProps.Os = proto.String("MacMessenger")
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()

	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", waSessionPath)
	container, err := sqlstore.New(ctx, "sqlite", dsn, waLog.Noop)
	if err != nil {
		return nil, fmt.Errorf("whatsmeow sqlstore init: %w", err)
	}

	b := &Bridge{
		ctx:       ctx,
		db:        db,
		container: container,
		cb:        cb,
		status:    "starting",
	}
	if err := b.initClient(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Bridge) initClient() error {
	deviceStore, err := b.container.GetFirstDevice(b.ctx)
	if err != nil {
		return fmt.Errorf("whatsmeow get device: %w", err)
	}
	client := whatsmeow.NewClient(deviceStore, waLog.Noop)
	client.AddEventHandler(b.handleEvent)

	b.mu.Lock()
	b.client = client
	b.mu.Unlock()
	return nil
}

func (b *Bridge) Start() {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()

	if cli == nil {
		return
	}

	if cli.Store.ID == nil {
		b.setStatus("qr_required")
		qrChan, err := cli.GetQRChannel(b.ctx)
		if err != nil {
			log.Printf("whatsapp: GetQRChannel failed: %v", err)
			return
		}
		if err := cli.Connect(); err != nil {
			log.Printf("whatsapp: connect for QR failed: %v", err)
			b.setStatus("disconnected")
			return
		}
		go func() {
			for evt := range qrChan {
				switch evt.Event {
				case "code":
					b.mu.Lock()
					b.currentQR = evt.Code
					b.status = "qr_required"
					b.mu.Unlock()
					if b.cb.OnQR != nil {
						b.cb.OnQR(evt.Code)
					}
				case "success":
					b.mu.Lock()
					b.currentQR = ""
					b.mu.Unlock()
					b.setStatus("connected")
				case "timeout":
					b.mu.Lock()
					b.currentQR = ""
					b.mu.Unlock()
					b.setStatus("qr_timeout")
				}
			}
		}()
		return
	}

	b.setStatus("connecting")
	if err := cli.Connect(); err != nil {
		log.Printf("whatsapp: connect failed: %v", err)
		b.setStatus("disconnected")
	}
}

func (b *Bridge) Status() (string, string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status, b.currentQR
}

func (b *Bridge) setStatus(st string) {
	b.mu.Lock()
	changed := b.status != st
	b.status = st
	if st == "connected" {
		b.currentQR = ""
	}
	b.mu.Unlock()
	if changed && b.cb.OnStatus != nil {
		b.cb.OnStatus(st)
	}
}

// PrepareSleep cleanly closes the socket before macOS suspends Wi-Fi,
// preventing zombie TCP connections and multi-minute delays after wake.
func (b *Bridge) PrepareSleep() {
	b.mu.Lock()
	b.sleeping = true
	cli := b.client
	b.mu.Unlock()

	if cli != nil && cli.IsConnected() {
		cli.Disconnect()
	}
	b.setStatus("sleeping")
}

// WakeReconnect immediately re-establishes the socket when macOS wakes or Wi-Fi returns.
func (b *Bridge) WakeReconnect() {
	b.mu.Lock()
	b.sleeping = false
	cli := b.client
	b.mu.Unlock()

	if cli == nil {
		return
	}
	if cli.Store.ID == nil {
		b.Start()
		return
	}
	if cli.IsConnected() {
		cli.Disconnect()
	}
	b.setStatus("connecting")
	go func() {
		// Brief backoff retries in case Wi-Fi DHCP is still settling on wake.
		delays := []time.Duration{0, 1500 * time.Millisecond, 3 * time.Second, 6 * time.Second}
		for _, d := range delays {
			if d > 0 {
				time.Sleep(d)
			}
			b.mu.RLock()
			isSleeping := b.sleeping
			b.mu.RUnlock()
			if isSleeping {
				return
			}
			if err := cli.Connect(); err == nil {
				return
			}
		}
		b.setStatus("disconnected")
	}()
}

func (b *Bridge) Logout() error {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return nil
	}
	if cli.Store.ID != nil {
		ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
		defer cancel()
		_ = cli.Logout(ctx)
	}
	cli.Disconnect()
	if err := b.initClient(); err != nil {
		return err
	}
	b.Start()
	return nil
}

func (b *Bridge) SendText(chatID, text string) (storage.Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return storage.Message{}, fmt.Errorf("empty message")
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return storage.Message{}, fmt.Errorf("whatsapp not connected")
	}

	jid, err := types.ParseJID(chatID)
	if err != nil {
		return storage.Message{}, fmt.Errorf("invalid chat id: %w", err)
	}

	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	resp, err := cli.SendMessage(ctx, jid, &waE2E.Message{
		Conversation: proto.String(text),
	})
	if err != nil {
		return storage.Message{}, err
	}

	ts := resp.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	msgID := string(resp.ID)
	if msgID == "" {
		msgID = fmt.Sprintf("local-%d", time.Now().UnixNano())
	}

	msg := storage.Message{
		ID:         msgID,
		ChatID:     jid.String(),
		Network:    "whatsapp",
		SenderID:   "me",
		SenderName: "You",
		Body:       text,
		Timestamp:  ts,
		IsFromMe:   true,
	}
	_, _ = b.db.InsertMessage(msg, false)
	return msg, nil
}

func (b *Bridge) Disconnect() {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli != nil {
		cli.Disconnect()
	}
}

func (b *Bridge) handleEvent(raw any) {
	// Zero-allocation noise filtering: ignore Presence, ChatPresence (typing),
	// Receipts, AppState, etc. before decoding or touching SQLite.
	switch e := raw.(type) {
	case *events.Connected:
		b.setStatus("connected")

	case *events.Disconnected:
		b.mu.RLock()
		isSleeping := b.sleeping
		b.mu.RUnlock()
		if !isSleeping {
			b.setStatus("disconnected")
		}

	case *events.LoggedOut:
		b.setStatus("logged_out")
		go func() {
			if err := b.initClient(); err == nil {
				b.Start()
			}
		}()

	case *events.Message:
		b.handleMessage(e)

	case *events.HistorySync:
		b.handleHistorySync(e)
	}
}

func (b *Bridge) handleMessage(evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}
	chatID := evt.Info.Chat.String()
	// Filter WhatsApp Status/Stories broadcasts so they never wake UI or pollute chats.
	if chatID == "" || chatID == "status@broadcast" {
		return
	}

	body := extractText(evt.Message)
	if body == "" {
		return
	}

	title := b.resolveChatTitle(evt.Info.Chat, evt.Info.PushName)
	_ = b.db.UpsertChat(storage.Chat{
		ID:      chatID,
		Network: "whatsapp",
		Title:   title,
		IsGroup: evt.Info.IsGroup,
	})

	senderName := evt.Info.PushName
	if evt.Info.IsFromMe {
		senderName = "You"
	} else if senderName == "" {
		senderName = b.resolveContactName(evt.Info.Sender)
	}

	ts := evt.Info.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}

	msg := storage.Message{
		ID:         evt.Info.ID,
		ChatID:     chatID,
		Network:    "whatsapp",
		SenderID:   evt.Info.Sender.String(),
		SenderName: senderName,
		Body:       body,
		Timestamp:  ts,
		IsFromMe:   evt.Info.IsFromMe,
	}

	inserted, err := b.db.InsertMessage(msg, true)
	if err != nil || !inserted {
		return
	}

	if b.cb.OnNewMessage != nil {
		b.cb.OnNewMessage(msg, title)
	}

	// If the Swift AppKit UI is completely quit (LaunchAgent 24/7 mode),
	// fire a native macOS notification directly so no message is missed.
	if !msg.IsFromMe && b.cb.HasActiveUI != nil && !b.cb.HasActiveUI() {
		go postFallbackNotification(title, senderName, body, evt.Info.IsGroup)
	}
}

func (b *Bridge) handleHistorySync(evt *events.HistorySync) {
	if evt == nil || evt.Data == nil {
		return
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}

	changed := false
	for _, conv := range evt.Data.GetConversations() {
		chatID := conv.GetID()
		if chatID == "" || chatID == "status@broadcast" {
			continue
		}
		chatJID, err := types.ParseJID(chatID)
		if err != nil {
			continue
		}
		title := strings.TrimSpace(conv.GetName())
		if title == "" {
			title = b.resolveChatTitle(chatJID, "")
		}
		isGroup := chatJID.Server == types.GroupServer
		_ = b.db.UpsertChat(storage.Chat{
			ID:      chatID,
			Network: "whatsapp",
			Title:   title,
			IsGroup: isGroup,
		})

		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			parsed, err := cli.ParseWebMessage(chatJID, wm)
			if err != nil || parsed == nil || parsed.Message == nil {
				continue
			}
			body := extractText(parsed.Message)
			if body == "" {
				continue
			}
			ts := parsed.Info.Timestamp.Unix()
			if ts <= 0 {
				ts = int64(wm.GetMessageTimestamp())
			}
			senderName := parsed.Info.PushName
			if parsed.Info.IsFromMe {
				senderName = "You"
			} else if senderName == "" {
				senderName = parsed.Info.Sender.User
			}
			msgID := parsed.Info.ID
			if msgID == "" {
				continue
			}
			inserted, _ := b.db.InsertMessage(storage.Message{
				ID:         msgID,
				ChatID:     chatID,
				Network:    "whatsapp",
				SenderID:   parsed.Info.Sender.String(),
				SenderName: senderName,
				Body:       body,
				Timestamp:  ts,
				IsFromMe:   parsed.Info.IsFromMe,
			}, false)
			if inserted {
				changed = true
			}
		}
	}

	if changed && b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
}

func (b *Bridge) resolveChatTitle(chatJID types.JID, pushName string) string {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()

	if cli != nil {
		if chatJID.Server == types.GroupServer {
			ctx, cancel := context.WithTimeout(b.ctx, 3*time.Second)
			info, err := cli.GetGroupInfo(ctx, chatJID)
			cancel()
			if err == nil && info != nil && strings.TrimSpace(info.Name) != "" {
				return info.Name
			}
		} else {
			if name := b.resolveContactName(chatJID); name != "" && name != chatJID.User {
				return name
			}
		}
	}
	if strings.TrimSpace(pushName) != "" && chatJID.Server != types.GroupServer {
		return pushName
	}
	if chatJID.User != "" {
		return "+" + chatJID.User
	}
	return chatJID.String()
}

func (b *Bridge) resolveContactName(jid types.JID) string {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || cli.Store == nil || cli.Store.Contacts == nil {
		return jid.User
	}
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
	info, err := cli.Store.Contacts.GetContact(ctx, jid)
	cancel()
	if err == nil && info.Found {
		if info.FullName != "" {
			return info.FullName
		}
		if info.FirstName != "" {
			return info.FirstName
		}
		if info.BusinessName != "" {
			return info.BusinessName
		}
		if info.PushName != "" {
			return info.PushName
		}
	}
	return jid.User
}

func extractText(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}
	if s := msg.GetConversation(); s != "" {
		return s
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		return ext.GetText()
	}
	if img := msg.GetImageMessage(); img != nil {
		if c := img.GetCaption(); c != "" {
			return "[Photo] " + c
		}
		return "[Photo]"
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		if c := vid.GetCaption(); c != "" {
			return "[Video] " + c
		}
		return "[Video]"
	}
	if aud := msg.GetAudioMessage(); aud != nil {
		if aud.GetPTT() {
			return "[Voice Note]"
		}
		return "[Audio]"
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		if fn := doc.GetFileName(); fn != "" {
			return "[File: " + fn + "]"
		}
		return "[File]"
	}
	if msg.GetStickerMessage() != nil {
		return "[Sticker]"
	}
	return ""
}

func escapeAppleScript(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

func postFallbackNotification(chatTitle, sender, body string, isGroup bool) {
	title := escapeAppleScript(chatTitle)
	text := body
	if isGroup && sender != "" {
		text = sender + ": " + body
	}
	if len(text) > 160 {
		text = text[:157] + "..."
	}
	text = escapeAppleScript(text)
	script := fmt.Sprintf(`display notification "%s" with title "%s" subtitle "WhatsApp" sound name "default"`, text, title)
	_ = exec.Command("osascript", "-e", script).Run()
}
