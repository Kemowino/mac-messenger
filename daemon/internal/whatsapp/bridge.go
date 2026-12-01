package whatsapp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"macmessenger/daemon/internal/media"
	"macmessenger/daemon/internal/storage"
)

type Callbacks struct {
	OnStatus          func(status string)
	OnQR              func(code string)
	OnNewMessage      func(msg storage.Message, chatTitle string, muted bool)
	OnChatDelta       func(chatID string)
	OnChatsUpdated    func()
	OnContactsUpdated func()
	OnMediaReady      func(chatID, msgID, mediaPath, mediaType string)
	OnAvatarReady     func(jid, avatarPath string)
	HasActiveUI       func() bool
	IsChatOpenInUI    func(chatID string) bool
}

type Bridge struct {
	ctx        context.Context
	db         *storage.Store
	dataDir    string
	mediaDir   string
	avatarDir  string
	container  *sqlstore.Container
	client     *whatsmeow.Client
	httpClient *http.Client
	cb         Callbacks

	mu             sync.RWMutex
	status         string
	currentQR      string
	sleeping       bool
	dlSem          chan struct{}
	avatarSem      chan struct{}
	avatarInFlight map[string]bool
	avatarMu       sync.Mutex
	mediaInFlight  map[string]bool
	mediaMu        sync.Mutex
}

func NewBridge(ctx context.Context, dataDir string, db *storage.Store, cb Callbacks) (*Bridge, error) {
	store.DeviceProps.Os = proto.String("MacMessenger")
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()

	mediaDir := filepath.Join(dataDir, "media")
	avatarDir := filepath.Join(dataDir, "avatars")
	_ = os.MkdirAll(mediaDir, 0700)
	_ = os.MkdirAll(avatarDir, 0700)

	waSessionPath := filepath.Join(dataDir, "wa_session.db")
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", waSessionPath)
	container, err := sqlstore.New(ctx, "sqlite", dsn, waLog.Noop)
	if err != nil {
		return nil, fmt.Errorf("whatsmeow sqlstore init: %w", err)
	}

	b := &Bridge{
		ctx:            ctx,
		db:             db,
		dataDir:        dataDir,
		mediaDir:       mediaDir,
		avatarDir:      avatarDir,
		container:      container,
		httpClient:     &http.Client{Timeout: 20 * time.Second},
		cb:             cb,
		status:         "starting",
		dlSem:          make(chan struct{}, 3),
		avatarSem:      make(chan struct{}, 3),
		avatarInFlight: make(map[string]bool),
		mediaInFlight:  make(map[string]bool),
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

// SyncAll pulls AppState (contacts + archived chats), joined group subjects,
// refreshes all stored chat titles via LID/phone contact resolution, and fetches missing avatars.
func (b *Bridge) SyncAll(fullAppState bool) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return
	}

	// 1. Fetch WhatsApp AppState patches (this populates contacts + archived states).
	patches := []appstate.WAPatchName{
		appstate.WAPatchCriticalUnblockLow,
		appstate.WAPatchRegular,
		appstate.WAPatchRegularLow,
		appstate.WAPatchRegularHigh,
	}
	for _, p := range patches {
		ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
		if err := cli.FetchAppState(ctx, p, fullAppState, false); err != nil {
			log.Printf("whatsapp: FetchAppState(%s) note: %v", p, err)
		}
		cancel()
	}

	// 2. Sync whatsmeow's internal contact store into our unified contacts table & backfill chat names.
	b.syncContactsFromStore()

	// 3. Sync joined groups so every group has its real subject immediately.
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	groups, err := cli.GetJoinedGroups(ctx)
	cancel()
	if err == nil {
		for _, g := range groups {
			if g == nil {
				continue
			}
			jidStr := g.JID.String()
			name := strings.TrimSpace(g.Name)
			if name != "" {
				_ = b.db.UpsertChat(storage.Chat{
					ID:      jidStr,
					Network: "whatsapp",
					Title:   name,
					IsGroup: true,
				})
				_ = b.db.SetChatTitle(jidStr, name)
			}
		}
	}

	// 4. Re-resolve titles for all chats currently in DB and queue avatar fetches.
	b.refreshAllChatTitlesAndAvatars()

	if b.cb.OnContactsUpdated != nil {
		b.cb.OnContactsUpdated()
	}
	if b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
}

func (b *Bridge) syncContactsFromStore() {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || cli.Store == nil || cli.Store.Contacts == nil {
		return
	}

	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	contacts, err := cli.Store.Contacts.GetAllContacts(ctx)
	cancel()
	if err != nil {
		log.Printf("whatsapp: GetAllContacts error: %v", err)
		return
	}

	for jid, info := range contacts {
		if jid.Server == types.BroadcastServer {
			continue
		}
		canonJID := b.canonicalJID(jid)
		fullName := bestContactName(info)
		pushName := strings.TrimSpace(info.PushName)
		phone := ""
		if canonJID.Server == types.DefaultUserServer && canonJID.User != "" {
			phone = "+" + canonJID.User
		}

		_ = b.db.UpsertContact(canonJID.String(), "whatsapp", phone, fullName, pushName)
		if fullName != "" {
			_ = b.db.SetChatTitle(canonJID.String(), fullName)
			_ = b.db.SetChatTitle(jid.String(), fullName)
			_ = b.db.UpdateSenderNames(canonJID.String(), fullName)
			_ = b.db.UpdateSenderNames(jid.String(), fullName)
		} else if pushName != "" {
			_ = b.db.UpdateSenderNames(canonJID.String(), pushName)
			_ = b.db.UpdateSenderNames(jid.String(), pushName)
		}
	}
}

func (b *Bridge) refreshAllChatTitlesAndAvatars() {
	chatIDs, err := b.db.AllChatIDs()
	if err != nil {
		return
	}
	for _, id := range chatIDs {
		jid, err := types.ParseJID(id)
		if err != nil || id == "status@broadcast" {
			continue
		}
		title := b.resolveChatTitle(jid, "")
		if title != "" && title != id && !strings.HasPrefix(title, "+") && !strings.Contains(title, "@") {
			_ = b.db.SetChatTitle(id, title)
		}
		go b.EnsureAvatar(id)
	}
}

func (b *Bridge) EnsureAvatar(jidStr string) {
	if jidStr == "" || jidStr == "status@broadcast" {
		return
	}

	// Check local cache first so we don't hit WhatsApp servers repeatedly.
	safe := safeFilename(jidStr) + ".jpg"
	localPath := filepath.Join(b.avatarDir, safe)
	if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
		_ = b.db.SetAvatarPath(jidStr, localPath)
		return
	}

	b.avatarMu.Lock()
	if b.avatarInFlight[jidStr] {
		b.avatarMu.Unlock()
		return
	}
	b.avatarInFlight[jidStr] = true
	b.avatarMu.Unlock()

	defer func() {
		b.avatarMu.Lock()
		delete(b.avatarInFlight, jidStr)
		b.avatarMu.Unlock()
	}()

	b.avatarSem <- struct{}{}
	defer func() { <-b.avatarSem }()

	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return
	}

	jid, err := types.ParseJID(jidStr)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	pic, err := cli.GetProfilePictureInfo(ctx, jid, &whatsmeow.GetProfilePictureParams{Preview: true})
	cancel()
	if err != nil || pic == nil || pic.URL == "" {
		return
	}

	req, err := http.NewRequestWithContext(b.ctx, http.MethodGet, pic.URL, nil)
	if err != nil {
		return
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil || len(data) == 0 {
		return
	}
	if err := os.WriteFile(localPath, data, 0600); err != nil {
		return
	}
	_ = b.db.SetAvatarPath(jidStr, localPath)
	if b.cb.OnAvatarReady != nil {
		b.cb.OnAvatarReady(jidStr, localPath)
	}
}

func (b *Bridge) DownloadPendingMediaForChat(chatID string) {
	items, err := b.db.GetPendingMediaForChat(chatID, 35)
	if err != nil || len(items) == 0 {
		return
	}
	for _, item := range items {
		p := item
		go b.downloadMediaItem(p)
	}
}

func (b *Bridge) DownloadMediaByID(msgID string) {
	item, err := b.db.GetPendingMediaByID("whatsapp", msgID)
	if err != nil || item == nil {
		return
	}
	go b.downloadMediaItem(*item)
}

func (b *Bridge) downloadMediaItem(item storage.PendingMedia) {
	b.mediaMu.Lock()
	if b.mediaInFlight[item.ID] {
		b.mediaMu.Unlock()
		return
	}
	b.mediaInFlight[item.ID] = true
	b.mediaMu.Unlock()

	defer func() {
		b.mediaMu.Lock()
		delete(b.mediaInFlight, item.ID)
		b.mediaMu.Unlock()
	}()

	b.dlSem <- struct{}{}
	defer func() { <-b.dlSem }()

	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return
	}

	var waMsg waE2E.Message
	if err := proto.Unmarshal(item.Proto, &waMsg); err != nil {
		log.Printf("whatsapp: unmarshal media proto %s: %v", item.ID, err)
		return
	}

	ctx, cancel := context.WithTimeout(b.ctx, 45*time.Second)
	rawBytes, err := cli.DownloadAny(ctx, &waMsg)
	cancel()
	if err != nil || len(rawBytes) == 0 {
		log.Printf("whatsapp: media download %s (%s) failed: %v", item.ID, item.MediaType, err)
		return
	}

	ext := extForMedia(item.MediaType, item.MediaMime, item.Filename)
	outBytes := rawBytes

	// Remux WhatsApp Ogg/Opus voice notes to native Apple .caf so AVAudioPlayer plays them directly!
	if item.MediaType == "audio" && (strings.Contains(strings.ToLower(item.MediaMime), "ogg") || strings.HasPrefix(string(rawBytes), "OggS")) {
		if cafBytes, convErr := media.OggOpusToCAF(rawBytes); convErr == nil && len(cafBytes) > 0 {
			outBytes = cafBytes
			ext = ".caf"
		} else if convErr != nil {
			log.Printf("whatsapp: ogg2caf fallback for %s: %v", item.ID, convErr)
		}
	}

	fileName := safeFilename(item.ID) + ext
	destPath := filepath.Join(b.mediaDir, fileName)
	if err := os.WriteFile(destPath, outBytes, 0600); err != nil {
		log.Printf("whatsapp: write media %s: %v", destPath, err)
		return
	}

	_ = b.db.SetMessageMediaPath("whatsapp", item.ID, destPath)
	if b.cb.OnMediaReady != nil {
		b.cb.OnMediaReady(item.ChatID, item.ID, destPath, item.MediaType)
	}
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
		ChatID:     b.canonicalJID(jid).String(),
		Network:    "whatsapp",
		SenderID:   "me",
		SenderName: "You",
		Body:       text,
		Timestamp:  ts,
		IsFromMe:   true,
	}
	_, _ = b.db.InsertMessage(msg, nil, false)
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
	switch e := raw.(type) {
	case *events.Connected:
		b.setStatus("connected")
		go b.SyncAll(false)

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

	case *events.Contact:
		b.handleContactEvent(e)

	case *events.PushName:
		b.handlePushNameEvent(e)

	case *events.Archive:
		b.handleArchiveEvent(e)

	case *events.Mute:
		b.handleMuteEvent(e)

	case *events.AppStateSyncComplete:
		if e.Name == appstate.WAPatchCriticalUnblockLow || e.Name == appstate.WAPatchRegular || e.Name == appstate.WAPatchRegularLow || e.Name == appstate.WAPatchRegularHigh {
			go func() {
				b.syncContactsFromStore()
				b.refreshAllChatTitlesAndAvatars()
				if b.cb.OnContactsUpdated != nil {
					b.cb.OnContactsUpdated()
				}
				if b.cb.OnChatsUpdated != nil {
					b.cb.OnChatsUpdated()
				}
			}()
		}

	case *events.Message:
		b.handleMessage(e)

	case *events.HistorySync:
		b.handleHistorySync(e)
	}
}

func (b *Bridge) handleContactEvent(evt *events.Contact) {
	if evt == nil {
		return
	}
	canonJID := b.canonicalJID(evt.JID)
	fullName := ""
	if evt.Action != nil {
		fullName = strings.TrimSpace(evt.Action.GetFullName())
		if fullName == "" {
			fullName = strings.TrimSpace(evt.Action.GetFirstName())
		}
	}
	phone := ""
	if canonJID.Server == types.DefaultUserServer && canonJID.User != "" {
		phone = "+" + canonJID.User
	}
	_ = b.db.UpsertContact(canonJID.String(), "whatsapp", phone, fullName, "")
	if fullName != "" {
		_ = b.db.SetChatTitle(canonJID.String(), fullName)
		_ = b.db.SetChatTitle(evt.JID.String(), fullName)
		_ = b.db.UpdateSenderNames(canonJID.String(), fullName)
		_ = b.db.UpdateSenderNames(evt.JID.String(), fullName)
	}
	if b.cb.OnContactsUpdated != nil {
		b.cb.OnContactsUpdated()
	}
	if b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
}

func (b *Bridge) handlePushNameEvent(evt *events.PushName) {
	if evt == nil || strings.TrimSpace(evt.NewPushName) == "" {
		return
	}
	canonJID := b.canonicalJID(evt.JID)
	phone := ""
	if canonJID.Server == types.DefaultUserServer && canonJID.User != "" {
		phone = "+" + canonJID.User
	}
	_ = b.db.UpsertContact(canonJID.String(), "whatsapp", phone, "", evt.NewPushName)
	// Only overwrite chat title if it does not already have a saved full contact name.
	resolved := b.resolveChatTitle(canonJID, evt.NewPushName)
	if resolved != "" {
		_ = b.db.SetChatTitle(canonJID.String(), resolved)
	}
	if b.cb.OnChatDelta != nil {
		b.cb.OnChatDelta(canonJID.String())
	}
}

func (b *Bridge) handleArchiveEvent(evt *events.Archive) {
	if evt == nil || evt.Action == nil {
		return
	}
	archived := evt.Action.GetArchived()
	canonJID := b.canonicalJID(evt.JID)

	// Ensure archived chat exists in chats table even if no messages were synced yet
	title := b.resolveChatTitle(canonJID, "")
	_ = b.db.UpsertChat(storage.Chat{
		ID:         canonJID.String(),
		Network:    "whatsapp",
		Title:      title,
		IsGroup:    canonJID.Server == types.GroupServer,
		IsArchived: archived,
	})
	_ = b.db.SetChatArchived(canonJID.String(), archived)
	_ = b.db.SetChatArchived(evt.JID.String(), archived)

	if b.cb.OnChatDelta != nil {
		b.cb.OnChatDelta(canonJID.String())
	}
}

func (b *Bridge) handleMuteEvent(evt *events.Mute) {
	if evt == nil || evt.Action == nil {
		return
	}
	muted := evt.Action.GetMuted()
	muteEnd := evt.Action.GetMuteEndTimestamp()
	if muteEnd > 1_000_000_000_000 {
		// WhatsApp sometimes stores muteEndTimestamp in milliseconds.
		muteEnd /= 1000
	}
	canonJID := b.canonicalJID(evt.JID)
	_ = b.db.SetChatMute(canonJID.String(), muted, muteEnd)
	_ = b.db.SetChatMute(evt.JID.String(), muted, muteEnd)
	if b.cb.OnChatDelta != nil {
		b.cb.OnChatDelta(canonJID.String())
	}
}

func (b *Bridge) handleMessage(evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}
	chatJID := b.canonicalJID(evt.Info.Chat)
	chatID := chatJID.String()
	if chatID == "" || chatID == "status@broadcast" || chatJID.Server == types.BroadcastServer {
		return
	}

	unwrapped := unwrapMessage(evt.Message)
	info := extractMessageInfo(unwrapped)
	if info.Body == "" && info.MediaType == "" {
		return
	}

	title := b.resolveChatTitle(chatJID, evt.Info.PushName)
	_ = b.db.UpsertChat(storage.Chat{
		ID:      chatID,
		Network: "whatsapp",
		Title:   title,
		IsGroup: evt.Info.IsGroup,
	})

	senderJID := b.canonicalJID(evt.Info.Sender)
	senderName := evt.Info.PushName
	if evt.Info.IsFromMe {
		senderName = "You"
	} else {
		if resolved := b.resolveContactName(senderJID); resolved != "" && resolved != senderJID.User {
			senderName = resolved
		} else if senderName == "" {
			senderName = "+" + senderJID.User
		}
	}

	ts := evt.Info.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}

	var protoBytes []byte
	if info.MediaType != "" {
		protoBytes, _ = proto.Marshal(unwrapped)
	}

	msg := storage.Message{
		ID:            evt.Info.ID,
		ChatID:        chatID,
		Network:       "whatsapp",
		SenderID:      senderJID.String(),
		SenderName:    senderName,
		Body:          info.Body,
		Timestamp:     ts,
		IsFromMe:      evt.Info.IsFromMe,
		MediaType:     info.MediaType,
		MediaMime:     info.MediaMime,
		MediaDuration: info.MediaDuration,
		MediaFilename: info.MediaFilename,
		HasMediaProto: len(protoBytes) > 0,
	}

	inserted, err := b.db.InsertMessage(msg, protoBytes, true)
	if err != nil || !inserted {
		return
	}

	muted := b.db.IsChatMuted(chatID)

	// Only fetch avatar / media eagerly if the chat is currently open in a visible window.
	// Muted or closed chats keep SSD & network quiet until the user actually clicks them!
	chatOpen := b.cb.IsChatOpenInUI != nil && b.cb.IsChatOpenInUI(chatID)
	if chatOpen {
		go b.EnsureAvatar(chatID)
		if len(protoBytes) > 0 {
			go b.downloadMediaItem(storage.PendingMedia{
				ID:        msg.ID,
				ChatID:    msg.ChatID,
				Network:   "whatsapp",
				MediaType: msg.MediaType,
				MediaMime: msg.MediaMime,
				Filename:  msg.MediaFilename,
				Proto:     protoBytes,
			})
		}
	}

	if b.cb.OnNewMessage != nil {
		b.cb.OnNewMessage(msg, title, muted)
	}

	if !muted && !msg.IsFromMe && b.cb.HasActiveUI != nil && !b.cb.HasActiveUI() {
		go postFallbackNotification(title, senderName, msg.Body, evt.Info.IsGroup)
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

	// Ingest pushnames bundled inside HistorySync so contact names resolve immediately.
	for _, pn := range evt.Data.GetPushnames() {
		if pn == nil || strings.TrimSpace(pn.GetPushname()) == "" || pn.GetID() == "" {
			continue
		}
		if jid, err := types.ParseJID(pn.GetID()); err == nil {
			canon := b.canonicalJID(jid)
			phone := ""
			if canon.Server == types.DefaultUserServer && canon.User != "" {
				phone = "+" + canon.User
			}
			_ = b.db.UpsertContact(canon.String(), "whatsapp", phone, "", strings.TrimSpace(pn.GetPushname()))
		}
	}

	// Sync any contacts we already have so history sync resolves names accurately.
	b.syncContactsFromStore()

	changed := false
	for _, conv := range evt.Data.GetConversations() {
		rawChatID := conv.GetID()
		if rawChatID == "" || rawChatID == "status@broadcast" {
			continue
		}
		rawJID, err := types.ParseJID(rawChatID)
		if err != nil || rawJID.Server == types.BroadcastServer {
			continue
		}
		chatJID := b.canonicalJID(rawJID)
		chatID := chatJID.String()

		title := strings.TrimSpace(conv.GetName())
		if title == "" || strings.Contains(title, "@") {
			title = b.resolveChatTitle(chatJID, "")
		}
		isGroup := chatJID.Server == types.GroupServer
		isArchived := conv.GetArchived()
		muteEnd := int64(conv.GetMuteEndTime())
		if muteEnd > 1_000_000_000_000 {
			muteEnd /= 1000
		}
		isMuted := muteEnd < 0 || muteEnd > time.Now().Unix()
		convTS := int64(conv.GetConversationTimestamp())

		_ = b.db.UpsertChat(storage.Chat{
			ID:            chatID,
			Network:       "whatsapp",
			Title:         title,
			IsGroup:       isGroup,
			IsArchived:    isArchived,
			IsMuted:       isMuted,
			MuteUntil:     muteEnd,
			LastTimestamp: convTS,
			UnreadCount:   int(conv.GetUnreadCount()),
		})
		if isMuted {
			_ = b.db.SetChatMute(chatID, true, muteEnd)
		}
		if isArchived {
			_ = b.db.SetChatArchived(chatID, true)
		}
		changed = true

		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			parsed, err := cli.ParseWebMessage(rawJID, wm)
			if err != nil || parsed == nil || parsed.Message == nil {
				continue
			}
			unwrapped := unwrapMessage(parsed.Message)
			info := extractMessageInfo(unwrapped)
			if info.Body == "" && info.MediaType == "" {
				continue
			}

			ts := parsed.Info.Timestamp.Unix()
			if ts <= 0 {
				ts = int64(wm.GetMessageTimestamp())
			}
			senderJID := b.canonicalJID(parsed.Info.Sender)
			senderName := parsed.Info.PushName
			if parsed.Info.IsFromMe {
				senderName = "You"
			} else if resolved := b.resolveContactName(senderJID); resolved != "" && resolved != senderJID.User {
				senderName = resolved
			} else if senderName == "" {
				senderName = "+" + senderJID.User
			}

			msgID := parsed.Info.ID
			if msgID == "" {
				continue
			}

			var protoBytes []byte
			if info.MediaType != "" {
				protoBytes, _ = proto.Marshal(unwrapped)
			}

			inserted, _ := b.db.InsertMessage(storage.Message{
				ID:            msgID,
				ChatID:        chatID,
				Network:       "whatsapp",
				SenderID:      senderJID.String(),
				SenderName:    senderName,
				Body:          info.Body,
				Timestamp:     ts,
				IsFromMe:      parsed.Info.IsFromMe,
				MediaType:     info.MediaType,
				MediaMime:     info.MediaMime,
				MediaDuration: info.MediaDuration,
				MediaFilename: info.MediaFilename,
				HasMediaProto: len(protoBytes) > 0,
			}, protoBytes, false)
			if inserted {
				changed = true
			}
		}

		go b.EnsureAvatar(chatID)
	}

	if changed && b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
}

// canonicalJID resolves WhatsApp LID JIDs (@lid) to their phone-number JID (@s.whatsapp.net)
// when known, preventing split chats and missing contact names.
func (b *Bridge) canonicalJID(jid types.JID) types.JID {
	jid = jid.ToNonAD()
	if jid.Server != types.HiddenUserServer {
		return jid
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || cli.Store == nil || cli.Store.LIDs == nil {
		return jid
	}
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
	pn, err := cli.Store.LIDs.GetPNForLID(ctx, jid)
	cancel()
	if err == nil && !pn.IsEmpty() {
		return pn.ToNonAD()
	}
	return jid
}

func (b *Bridge) resolveChatTitle(chatJID types.JID, pushName string) string {
	chatJID = b.canonicalJID(chatJID)
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()

	if cli != nil {
		if chatJID.Server == types.GroupServer {
			ctx, cancel := context.WithTimeout(b.ctx, 4*time.Second)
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
	jid = jid.ToNonAD()
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || cli.Store == nil || cli.Store.Contacts == nil {
		return jid.User
	}

	candidates := []types.JID{jid}
	if cli.Store.LIDs != nil {
		ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
		if jid.Server == types.HiddenUserServer {
			if pn, err := cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
				candidates = append([]types.JID{pn.ToNonAD()}, candidates...)
			}
		} else if jid.Server == types.DefaultUserServer {
			if lid, err := cli.Store.LIDs.GetLIDForPN(ctx, jid); err == nil && !lid.IsEmpty() {
				candidates = append(candidates, lid.ToNonAD())
			}
		}
		cancel()
	}

	for _, cand := range candidates {
		ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
		info, err := cli.Store.Contacts.GetContact(ctx, cand)
		cancel()
		if err == nil && info.Found {
			if name := bestContactName(info); name != "" {
				return name
			}
			if strings.TrimSpace(info.PushName) != "" {
				return strings.TrimSpace(info.PushName)
			}
		}
	}
	return jid.User
}

func bestContactName(info types.ContactInfo) string {
	if s := strings.TrimSpace(info.FullName); s != "" {
		return s
	}
	if s := strings.TrimSpace(info.FirstName); s != "" {
		return s
	}
	if s := strings.TrimSpace(info.BusinessName); s != "" {
		return s
	}
	return ""
}

// unwrapMessage extracts inner messages from disappearing/ephemeral/view-once wrappers.
func unwrapMessage(msg *waE2E.Message) *waE2E.Message {
	for i := 0; i < 4 && msg != nil; i++ {
		switch {
		case msg.GetEphemeralMessage() != nil && msg.GetEphemeralMessage().GetMessage() != nil:
			msg = msg.GetEphemeralMessage().GetMessage()
		case msg.GetViewOnceMessage() != nil && msg.GetViewOnceMessage().GetMessage() != nil:
			msg = msg.GetViewOnceMessage().GetMessage()
		case msg.GetViewOnceMessageV2() != nil && msg.GetViewOnceMessageV2().GetMessage() != nil:
			msg = msg.GetViewOnceMessageV2().GetMessage()
		case msg.GetDocumentWithCaptionMessage() != nil && msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
			msg = msg.GetDocumentWithCaptionMessage().GetMessage()
		default:
			return msg
		}
	}
	return msg
}

type extractedMsg struct {
	Body          string
	MediaType     string
	MediaMime     string
	MediaDuration int
	MediaFilename string
}

func extractMessageInfo(msg *waE2E.Message) extractedMsg {
	if msg == nil {
		return extractedMsg{}
	}
	if s := msg.GetConversation(); s != "" {
		return extractedMsg{Body: s}
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		return extractedMsg{Body: ext.GetText()}
	}
	if img := msg.GetImageMessage(); img != nil {
		body := strings.TrimSpace(img.GetCaption())
		if body == "" {
			body = "Photo"
		}
		return extractedMsg{
			Body:      body,
			MediaType: "image",
			MediaMime: img.GetMimetype(),
		}
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		body := strings.TrimSpace(vid.GetCaption())
		if body == "" {
			body = "Video"
		}
		return extractedMsg{
			Body:          body,
			MediaType:     "video",
			MediaMime:     vid.GetMimetype(),
			MediaDuration: int(vid.GetSeconds()),
		}
	}
	if aud := msg.GetAudioMessage(); aud != nil {
		label := "Audio"
		if aud.GetPTT() {
			label = "Voice Note"
		}
		return extractedMsg{
			Body:          label,
			MediaType:     "audio",
			MediaMime:     aud.GetMimetype(),
			MediaDuration: int(aud.GetSeconds()),
		}
	}
	if st := msg.GetStickerMessage(); st != nil {
		return extractedMsg{
			Body:      "Sticker",
			MediaType: "sticker",
			MediaMime: st.GetMimetype(),
		}
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		fn := strings.TrimSpace(doc.GetFileName())
		if fn == "" {
			fn = "Document"
		}
		return extractedMsg{
			Body:          fn,
			MediaType:     "document",
			MediaMime:     doc.GetMimetype(),
			MediaFilename: fn,
		}
	}
	return extractedMsg{}
}

func safeFilename(id string) string {
	h := sha1.Sum([]byte(id))
	return hex.EncodeToString(h[:])
}

func extForMedia(mediaType, mime, origName string) string {
	if origName != "" {
		if ext := filepath.Ext(origName); ext != "" && len(ext) <= 10 {
			return ext
		}
	}
	m := strings.ToLower(mime)
	switch mediaType {
	case "image":
		if strings.Contains(m, "png") {
			return ".png"
		}
		if strings.Contains(m, "webp") {
			return ".webp"
		}
		return ".jpg"
	case "sticker":
		return ".webp"
	case "video":
		return ".mp4"
	case "audio":
		if strings.Contains(m, "mpeg") || strings.Contains(m, "mp3") {
			return ".mp3"
		}
		if strings.Contains(m, "mp4") || strings.Contains(m, "m4a") || strings.Contains(m, "aac") {
			return ".m4a"
		}
		return ".ogg"
	default:
		if strings.Contains(m, "pdf") {
			return ".pdf"
		}
		return ".bin"
	}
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
