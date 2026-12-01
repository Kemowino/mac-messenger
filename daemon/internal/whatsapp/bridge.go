package whatsapp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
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

const avatarNegativeCacheTTL = 7 * 24 * 3600 // 7 days

type Callbacks struct {
	OnStatus          func(status string)
	OnQR              func(code string)
	OnNewMessage      func(msg storage.Message, chatTitle string, muted bool)
	OnMessageUpdated  func(msg storage.Message)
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
		dlSem:          make(chan struct{}, 2),
		avatarSem:      make(chan struct{}, 2),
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

func (b *Bridge) SyncAll(fullAppState bool) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return
	}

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

	b.syncContactsFromStore()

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

	b.refreshAllChatTitlesAndAvatars()

	if b.cb.OnContactsUpdated != nil {
		b.cb.OnContactsUpdated()
	}
	if b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}

	// Release post-sync burst heap pages back to macOS.
	debug.FreeOSMemory()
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

	batch := make([]storage.ContactBatchItem, 0, len(contacts))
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
		batch = append(batch, storage.ContactBatchItem{
			JID:      canonJID.String(),
			RawJID:   jid.String(),
			Network:  "whatsapp",
			Phone:    phone,
			FullName: fullName,
			PushName: pushName,
		})
	}
	_ = b.db.UpsertContactsBatch(batch)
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
		if b.db.ShouldCheckAvatar(id, avatarNegativeCacheTTL) {
			go b.EnsureAvatar(id)
		}
	}
}

func (b *Bridge) EnsureAvatar(jidStr string) {
	if jidStr == "" || jidStr == "status@broadcast" {
		return
	}

	safe := safeFilename(jidStr) + ".jpg"
	localPath := filepath.Join(b.avatarDir, safe)
	if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
		_ = b.db.SetAvatarPath(jidStr, localPath)
		return
	}

	if !b.db.ShouldCheckAvatar(jidStr, avatarNegativeCacheTTL) {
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
		// Negative cache: skip re-checking hidden/missing avatars for 7 days.
		b.db.MarkAvatarChecked(jidStr)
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
		b.db.MarkAvatarChecked(jidStr)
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
	items, err := b.db.GetPendingMediaForChat(chatID, 25)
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
		return
	}

	ctx, cancel := context.WithTimeout(b.ctx, 45*time.Second)
	rawBytes, err := cli.DownloadAny(ctx, &waMsg)
	cancel()
	if err != nil || len(rawBytes) == 0 {
		return
	}

	ext := extForMedia(item.MediaType, item.MediaMime, item.Filename)
	outBytes := rawBytes

	if item.MediaType == "audio" && (strings.Contains(strings.ToLower(item.MediaMime), "ogg") || strings.HasPrefix(string(rawBytes), "OggS")) {
		if cafBytes, convErr := media.OggOpusToCAF(rawBytes); convErr == nil && len(cafBytes) > 0 {
			outBytes = cafBytes
			ext = ".caf"
		}
	}

	destPath := filepath.Join(b.mediaDir, safeFilename(item.ID)+ext)
	if err := os.WriteFile(destPath, outBytes, 0600); err != nil {
		return
	}

	_ = b.db.SetMessageMediaPath("whatsapp", item.ID, destPath)
	if b.cb.OnMediaReady != nil {
		b.cb.OnMediaReady(item.ChatID, item.ID, destPath, item.MediaType)
	}
}

// MarkRead sends two-way read receipts to WhatsApp so phone badges clear immediately.
func (b *Bridge) MarkRead(chatID string) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return
	}
	chatJID, err := types.ParseJID(chatID)
	if err != nil {
		return
	}
	recent, err := b.db.GetRecentIncomingMessages(chatID, 15)
	if err != nil || len(recent) == 0 {
		return
	}

	// Group message IDs by sender (important for group chats).
	bySender := make(map[string][]types.MessageID)
	for _, m := range recent {
		if m.ID == "" || strings.HasPrefix(m.ID, "local-") {
			continue
		}
		bySender[m.SenderID] = append(bySender[m.SenderID], types.MessageID(m.ID))
	}

	now := time.Now()
	for senderStr, ids := range bySender {
		senderJID := types.EmptyJID
		if chatJID.Server == types.GroupServer {
			if parsed, err := types.ParseJID(senderStr); err == nil {
				senderJID = parsed
			}
		}
		ctx, cancel := context.WithTimeout(b.ctx, 8*time.Second)
		_ = cli.MarkRead(ctx, ids, now, chatJID, senderJID)
		cancel()
	}
}

func (b *Bridge) buildReplyContext(chatID, replyToID string) (*waE2E.ContextInfo, string, string) {
	if strings.TrimSpace(replyToID) == "" {
		return nil, "", ""
	}
	quoted, err := b.db.GetMessageByID("whatsapp", replyToID)
	if err != nil || quoted == nil {
		return nil, "", ""
	}
	ci := &waE2E.ContextInfo{
		StanzaID: proto.String(quoted.ID),
		QuotedMessage: &waE2E.Message{
			Conversation: proto.String(quoted.Body),
		},
	}
	if quoted.SenderID != "" && quoted.SenderID != "me" {
		ci.Participant = proto.String(quoted.SenderID)
	}
	return ci, quoted.SenderName, quoted.Body
}

func (b *Bridge) SendText(chatID, text, replyToID string) (storage.Message, error) {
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

	var payload *waE2E.Message
	ci, replySender, replyBody := b.buildReplyContext(chatID, replyToID)
	if ci != nil {
		payload = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(text),
				ContextInfo: ci,
			},
		}
	} else {
		payload = &waE2E.Message{
			Conversation: proto.String(text),
		}
	}

	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	resp, err := cli.SendMessage(ctx, jid, payload)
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
		ID:            msgID,
		ChatID:        b.canonicalJID(jid).String(),
		Network:       "whatsapp",
		SenderID:      "me",
		SenderName:    "You",
		Body:          text,
		Timestamp:     ts,
		IsFromMe:      true,
		ReplyToID:     replyToID,
		ReplyToSender: replySender,
		ReplyToBody:   replyBody,
	}
	_, _ = b.db.InsertMessage(msg, nil, false)
	return msg, nil
}

func (b *Bridge) SendMedia(chatID, filePath, caption, replyToID string, isVoice bool) (storage.Message, error) {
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
	data, err := os.ReadFile(filePath)
	if err != nil {
		return storage.Message{}, err
	}
	if len(data) == 0 {
		return storage.Message{}, fmt.Errorf("empty file")
	}

	fileName := filepath.Base(filePath)
	ext := strings.ToLower(filepath.Ext(fileName))
	mimeType := mime.TypeByExtension(ext)
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	caption = strings.TrimSpace(caption)

	mediaKind := classifyOutgoingMedia(ext, mimeType, isVoice)
	ci, replySender, replyBody := b.buildReplyContext(chatID, replyToID)

	var uploadType whatsmeow.MediaType
	switch mediaKind {
	case "image":
		uploadType = whatsmeow.MediaImage
	case "video":
		uploadType = whatsmeow.MediaVideo
	case "audio":
		uploadType = whatsmeow.MediaAudio
	default:
		uploadType = whatsmeow.MediaDocument
	}

	ctx, cancel := context.WithTimeout(b.ctx, 60*time.Second)
	defer cancel()
	up, err := cli.Upload(ctx, data, uploadType)
	if err != nil {
		return storage.Message{}, fmt.Errorf("whatsapp upload failed: %w", err)
	}

	var waMsg *waE2E.Message
	body := caption
	switch mediaKind {
	case "image":
		if body == "" {
			body = "Photo"
		}
		waMsg = &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{
				Caption:       proto.String(caption),
				Mimetype:      proto.String(mimeType),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(uint64(len(data))),
				ContextInfo:   ci,
			},
		}
	case "video":
		if body == "" {
			body = "Video"
		}
		waMsg = &waE2E.Message{
			VideoMessage: &waE2E.VideoMessage{
				Caption:       proto.String(caption),
				Mimetype:      proto.String(mimeType),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(uint64(len(data))),
				ContextInfo:   ci,
			},
		}
	case "audio":
		if isVoice {
			body = "Voice Note"
		} else {
			body = "Audio"
		}
		waMsg = &waE2E.Message{
			AudioMessage: &waE2E.AudioMessage{
				Mimetype:      proto.String(mimeType),
				PTT:           proto.Bool(isVoice),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(uint64(len(data))),
				ContextInfo:   ci,
			},
		}
	default:
		if body == "" {
			body = fileName
		}
		waMsg = &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				Title:         proto.String(fileName),
				FileName:      proto.String(fileName),
				Caption:       proto.String(caption),
				Mimetype:      proto.String(mimeType),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(uint64(len(data))),
				ContextInfo:   ci,
			},
		}
	}

	resp, err := cli.SendMessage(ctx, jid, waMsg)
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

	// Copy sent media into our local cache so it renders immediately without re-downloading.
	localCopy := filepath.Join(b.mediaDir, safeFilename(msgID)+ext)
	_ = os.WriteFile(localCopy, data, 0600)

	msg := storage.Message{
		ID:            msgID,
		ChatID:        b.canonicalJID(jid).String(),
		Network:       "whatsapp",
		SenderID:      "me",
		SenderName:    "You",
		Body:          body,
		Timestamp:     ts,
		IsFromMe:      true,
		MediaType:     mediaKind,
		MediaMime:     mimeType,
		MediaPath:     localCopy,
		MediaFilename: fileName,
		ReplyToID:     replyToID,
		ReplyToSender: replySender,
		ReplyToBody:   replyBody,
	}
	_, _ = b.db.InsertMessage(msg, nil, false)
	return msg, nil
}

func (b *Bridge) SendReaction(chatID, msgID, emoji string) (*storage.Message, error) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return nil, fmt.Errorf("whatsapp not connected")
	}
	chatJID, err := types.ParseJID(chatID)
	if err != nil {
		return nil, err
	}
	target, _ := b.db.GetMessageByID("whatsapp", msgID)
	senderJID := types.EmptyJID
	if target != nil && !target.IsFromMe && target.SenderID != "" && target.SenderID != "me" {
		if parsed, err := types.ParseJID(target.SenderID); err == nil {
			senderJID = parsed
		}
	}

	reactMsg := cli.BuildReaction(chatJID, senderJID, types.MessageID(msgID), emoji)
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	if _, err := cli.SendMessage(ctx, chatJID, reactMsg); err != nil {
		return nil, err
	}
	return b.db.SetReaction("whatsapp", msgID, "me", emoji)
}

func (b *Bridge) EditMessage(chatID, msgID, newText string) (*storage.Message, error) {
	newText = strings.TrimSpace(newText)
	if newText == "" {
		return nil, fmt.Errorf("empty edit")
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return nil, fmt.Errorf("whatsapp not connected")
	}
	chatJID, err := types.ParseJID(chatID)
	if err != nil {
		return nil, err
	}

	editPayload := cli.BuildEdit(chatJID, types.MessageID(msgID), &waE2E.Message{
		Conversation: proto.String(newText),
	})
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	if _, err := cli.SendMessage(ctx, chatJID, editPayload); err != nil {
		return nil, err
	}
	return b.db.EditMessageBody("whatsapp", msgID, newText)
}

func (b *Bridge) DeleteMessage(chatID, msgID string) (*storage.Message, error) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil || !cli.IsConnected() {
		return nil, fmt.Errorf("whatsapp not connected")
	}
	chatJID, err := types.ParseJID(chatID)
	if err != nil {
		return nil, err
	}

	revokePayload := cli.BuildRevoke(chatJID, types.EmptyJID, types.MessageID(msgID))
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	if _, err := cli.SendMessage(ctx, chatJID, revokePayload); err != nil {
		return nil, err
	}
	return b.db.MarkMessageDeleted("whatsapp", msgID)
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
				debug.FreeOSMemory()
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
	if b.cb.OnChatDelta != nil {
		b.cb.OnChatDelta(canonJID.String())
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

	// 1. Handle incoming ReactionMessage
	if rm := unwrapped.GetReactionMessage(); rm != nil && rm.GetKey() != nil {
		targetID := rm.GetKey().GetID()
		senderKey := b.canonicalJID(evt.Info.Sender).String()
		if evt.Info.IsFromMe {
			senderKey = "me"
		}
		if updated, err := b.db.SetReaction("whatsapp", targetID, senderKey, rm.GetText()); err == nil && updated != nil {
			if b.cb.OnMessageUpdated != nil {
				b.cb.OnMessageUpdated(*updated)
			}
		}
		return
	}

	// 2. Handle incoming ProtocolMessage (Revoke / Delete & Message Edit)
	if pm := unwrapped.GetProtocolMessage(); pm != nil && pm.GetKey() != nil {
		targetID := pm.GetKey().GetID()
		switch pm.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			if updated, err := b.db.MarkMessageDeleted("whatsapp", targetID); err == nil && updated != nil {
				if b.cb.OnMessageUpdated != nil {
					b.cb.OnMessageUpdated(*updated)
				}
			}
			return
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			if em := pm.GetEditedMessage(); em != nil {
				info := extractMessageInfo(unwrapMessage(em))
				if info.Body != "" {
					if updated, err := b.db.EditMessageBody("whatsapp", targetID, info.Body); err == nil && updated != nil {
						if b.cb.OnMessageUpdated != nil {
							b.cb.OnMessageUpdated(*updated)
						}
					}
				}
			}
			return
		}
	}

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

	replySender := info.ReplyToSender
	if replySender != "" {
		if rJID, err := types.ParseJID(replySender); err == nil {
			replySender = b.resolveContactName(b.canonicalJID(rJID))
		}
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
		ReplyToID:     info.ReplyToID,
		ReplyToSender: replySender,
		ReplyToBody:   info.ReplyToBody,
	}

	inserted, err := b.db.InsertMessage(msg, protoBytes, true)
	if err != nil || !inserted {
		return
	}

	muted := b.db.IsChatMuted(chatID)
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

	// Batch pushnames in a single transaction
	pnBatch := make([]storage.ContactBatchItem, 0, len(evt.Data.GetPushnames()))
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
			pnBatch = append(pnBatch, storage.ContactBatchItem{
				JID:      canon.String(),
				RawJID:   jid.String(),
				Network:  "whatsapp",
				Phone:    phone,
				PushName: strings.TrimSpace(pn.GetPushname()),
			})
		}
	}
	_ = b.db.UpsertContactsBatch(pnBatch)
	b.syncContactsFromStore()

	changed := false
	msgBatch := make([]storage.MessageBatchItem, 0, 256)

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

			msgBatch = append(msgBatch, storage.MessageBatchItem{
				Msg: storage.Message{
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
					ReplyToID:     info.ReplyToID,
					ReplyToSender: info.ReplyToSender,
					ReplyToBody:   info.ReplyToBody,
				},
				MediaProto: protoBytes,
			})
		}

		if b.db.ShouldCheckAvatar(chatID, avatarNegativeCacheTTL) {
			go b.EnsureAvatar(chatID)
		}
	}

	if n, _ := b.db.InsertMessagesBatch(msgBatch); n > 0 {
		changed = true
	}

	if changed && b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
	debug.FreeOSMemory()
}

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
	ReplyToID     string
	ReplyToSender string
	ReplyToBody   string
}

func extractContextReply(ci *waE2E.ContextInfo) (string, string, string) {
	if ci == nil || ci.GetStanzaID() == "" {
		return "", "", ""
	}
	qBody := ""
	if qm := ci.GetQuotedMessage(); qm != nil {
		qInfo := extractMessageInfo(unwrapMessage(qm))
		qBody = qInfo.Body
	}
	return ci.GetStanzaID(), ci.GetParticipant(), qBody
}

func extractMessageInfo(msg *waE2E.Message) extractedMsg {
	if msg == nil {
		return extractedMsg{}
	}
	if s := msg.GetConversation(); s != "" {
		return extractedMsg{Body: s}
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		rID, rSender, rBody := extractContextReply(ext.GetContextInfo())
		return extractedMsg{
			Body:          ext.GetText(),
			ReplyToID:     rID,
			ReplyToSender: rSender,
			ReplyToBody:   rBody,
		}
	}
	if img := msg.GetImageMessage(); img != nil {
		body := strings.TrimSpace(img.GetCaption())
		if body == "" {
			body = "Photo"
		}
		rID, rSender, rBody := extractContextReply(img.GetContextInfo())
		return extractedMsg{
			Body:          body,
			MediaType:     "image",
			MediaMime:     img.GetMimetype(),
			ReplyToID:     rID,
			ReplyToSender: rSender,
			ReplyToBody:   rBody,
		}
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		body := strings.TrimSpace(vid.GetCaption())
		if body == "" {
			body = "Video"
		}
		rID, rSender, rBody := extractContextReply(vid.GetContextInfo())
		return extractedMsg{
			Body:          body,
			MediaType:     "video",
			MediaMime:     vid.GetMimetype(),
			MediaDuration: int(vid.GetSeconds()),
			ReplyToID:     rID,
			ReplyToSender: rSender,
			ReplyToBody:   rBody,
		}
	}
	if aud := msg.GetAudioMessage(); aud != nil {
		label := "Audio"
		if aud.GetPTT() {
			label = "Voice Note"
		}
		rID, rSender, rBody := extractContextReply(aud.GetContextInfo())
		return extractedMsg{
			Body:          label,
			MediaType:     "audio",
			MediaMime:     aud.GetMimetype(),
			MediaDuration: int(aud.GetSeconds()),
			ReplyToID:     rID,
			ReplyToSender: rSender,
			ReplyToBody:   rBody,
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
		rID, rSender, rBody := extractContextReply(doc.GetContextInfo())
		return extractedMsg{
			Body:          fn,
			MediaType:     "document",
			MediaMime:     doc.GetMimetype(),
			MediaFilename: fn,
			ReplyToID:     rID,
			ReplyToSender: rSender,
			ReplyToBody:   rBody,
		}
	}
	return extractedMsg{}
}

func classifyOutgoingMedia(ext, mimeType string, isVoice bool) string {
	if isVoice {
		return "audio"
	}
	m := strings.ToLower(mimeType)
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".heic":
		return "image"
	case ".mp4", ".mov", ".m4v", ".webm":
		return "video"
	case ".m4a", ".mp3", ".ogg", ".opus", ".aac", ".wav", ".caf":
		return "audio"
	}
	if strings.HasPrefix(m, "image/") {
		return "image"
	}
	if strings.HasPrefix(m, "video/") {
		return "video"
	}
	if strings.HasPrefix(m, "audio/") {
		return "audio"
	}
	return "document"
}

func safeFilename(id string) string {
	h := sha1.Sum([]byte(id))
	return hex.EncodeToString(h[:])
}

func extForMedia(mediaType, mimeStr, origName string) string {
	if origName != "" {
		if ext := filepath.Ext(origName); ext != "" && len(ext) <= 10 {
			return ext
		}
	}
	m := strings.ToLower(mimeStr)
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
