package telegram

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"macmessenger/daemon/internal/media"
	"macmessenger/daemon/internal/storage"
)

type Config struct {
	APIID   int    `json:"api_id"`
	APIHash string `json:"api_hash"`
}

type Callbacks struct {
	OnStatus          func(status string)
	OnQR              func(code string)
	OnError           func(errMsg string)
	OnNewMessage      func(msg storage.Message, chatTitle string, muted bool)
	OnChatDelta       func(chatID string)
	OnMessagesSynced  func(chatID string)
	OnChatsUpdated    func()
	OnContactsUpdated func()
	OnMediaReady      func(chatID, msgID, mediaPath, mediaType string)
	OnAvatarReady     func(chatID, avatarPath string)
	HasActiveUI       func() bool
	IsChatOpenInUI    func(chatID string) bool
}

type tgMediaMeta struct {
	Kind       string `json:"kind"` // "photo" or "doc"
	ID         int64  `json:"id"`
	AccessHash int64  `json:"access_hash"`
	FileRef    []byte `json:"file_ref"`
	ThumbSize  string `json:"thumb_size,omitempty"`
	MediaType  string `json:"media_type"`
	MimeType   string `json:"mime_type,omitempty"`
	Filename   string `json:"filename,omitempty"`
}

type Bridge struct {
	parentCtx   context.Context
	db          *storage.Store
	dataDir     string
	mediaDir    string
	avatarDir   string
	configPath  string
	sessionPath string
	cb          Callbacks

	mu             sync.RWMutex
	cfg            Config
	status         string
	currentQR      string
	sleeping       bool
	selfID         int64
	client         *telegram.Client
	runCancel      context.CancelFunc
	runGen         uint64
	passwordCh     chan string
	dlSem          chan struct{}
	avatarSem      chan struct{}
	avatarInFlight map[string]bool
	avatarMu       sync.Mutex
	mediaInFlight  map[string]bool
	mediaMu        sync.Mutex
}

func NewBridge(ctx context.Context, dataDir string, db *storage.Store, cb Callbacks) *Bridge {
	mediaDir := filepath.Join(dataDir, "media")
	avatarDir := filepath.Join(dataDir, "avatars")
	_ = os.MkdirAll(mediaDir, 0700)
	_ = os.MkdirAll(avatarDir, 0700)

	b := &Bridge{
		parentCtx:      ctx,
		db:             db,
		dataDir:        dataDir,
		mediaDir:       mediaDir,
		avatarDir:      avatarDir,
		configPath:     filepath.Join(dataDir, "tg_config.json"),
		sessionPath:    filepath.Join(dataDir, "tg_session.json"),
		cb:             cb,
		status:         "unconfigured",
		passwordCh:     make(chan string, 1),
		dlSem:          make(chan struct{}, 3),
		avatarSem:      make(chan struct{}, 3),
		avatarInFlight: make(map[string]bool),
		mediaInFlight:  make(map[string]bool),
	}
	b.loadConfig()
	return b
}

func (b *Bridge) loadConfig() {
	raw, err := os.ReadFile(b.configPath)
	if err != nil {
		return
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err == nil && cfg.APIID > 0 && strings.TrimSpace(cfg.APIHash) != "" {
		b.mu.Lock()
		b.cfg = cfg
		b.status = "disconnected"
		b.mu.Unlock()
	}
}

func (b *Bridge) Config() Config {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.cfg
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
	if st == "connected" || st == "unconfigured" || st == "sleeping" {
		b.currentQR = ""
	}
	b.mu.Unlock()
	if changed && b.cb.OnStatus != nil {
		b.cb.OnStatus(st)
	}
}

func (b *Bridge) Configure(apiID int, apiHash string) error {
	apiHash = strings.TrimSpace(apiHash)
	if apiID <= 0 || apiHash == "" {
		return errors.New("valid Telegram API ID and API Hash are required")
	}
	cfg := Config{APIID: apiID, APIHash: apiHash}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(b.configPath, raw, 0600); err != nil {
		return err
	}
	b.mu.Lock()
	b.cfg = cfg
	b.sleeping = false
	b.mu.Unlock()

	b.Start()
	return nil
}

func (b *Bridge) SubmitPassword(pwd string) {
	select {
	case b.passwordCh <- pwd:
	default:
		// Replace stale entry
		select {
		case <-b.passwordCh:
		default:
		}
		b.passwordCh <- pwd
	}
}

func (b *Bridge) Start() {
	b.mu.Lock()
	cfg := b.cfg
	if cfg.APIID <= 0 || cfg.APIHash == "" {
		b.mu.Unlock()
		b.setStatus("unconfigured")
		return
	}
	if b.runCancel != nil {
		b.runCancel()
		b.runCancel = nil
	}
	b.runGen++
	gen := b.runGen
	runCtx, cancel := context.WithCancel(b.parentCtx)
	b.runCancel = cancel
	b.sleeping = false
	b.mu.Unlock()

	go b.runLoop(runCtx, gen, cfg)
}

func (b *Bridge) PrepareSleep() {
	b.mu.Lock()
	b.sleeping = true
	if b.runCancel != nil {
		b.runCancel()
		b.runCancel = nil
	}
	b.client = nil
	cfgValid := b.cfg.APIID > 0 && b.cfg.APIHash != ""
	b.mu.Unlock()

	if cfgValid {
		b.setStatus("sleeping")
	}
}

func (b *Bridge) WakeReconnect() {
	b.mu.RLock()
	cfgValid := b.cfg.APIID > 0 && b.cfg.APIHash != ""
	b.mu.RUnlock()
	if !cfgValid {
		return
	}
	b.Start()
}

func (b *Bridge) Disconnect() {
	b.mu.Lock()
	if b.runCancel != nil {
		b.runCancel()
		b.runCancel = nil
	}
	b.client = nil
	b.mu.Unlock()
}

func (b *Bridge) Logout() error {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()

	if cli != nil {
		ctx, cancel := context.WithTimeout(b.parentCtx, 8*time.Second)
		_, _ = cli.API().AuthLogOut(ctx)
		cancel()
	}

	b.Disconnect()
	_ = os.Remove(b.sessionPath)
	b.setStatus("disconnected")

	// Immediately restart so a fresh QR code is generated if credentials exist.
	b.Start()
	return nil
}

func (b *Bridge) runLoop(ctx context.Context, gen uint64, cfg Config) {
	b.setStatus("connecting")

	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(&dispatcher)

	dispatcher.OnNewMessage(func(uCtx context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		b.handleIncomingMessage(u.Message, e)
		return nil
	})
	dispatcher.OnNewChannelMessage(func(uCtx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		b.handleIncomingMessage(u.Message, e)
		return nil
	})
	dispatcher.OnNotifySettings(func(uCtx context.Context, e tg.Entities, u *tg.UpdateNotifySettings) error {
		b.handleNotifySettingsUpdate(u)
		return nil
	})

	client := telegram.NewClient(cfg.APIID, cfg.APIHash, telegram.Options{
		SessionStorage: &telegram.FileSessionStorage{Path: b.sessionPath},
		UpdateHandler:  dispatcher,
		Device: telegram.DeviceConfig{
			DeviceModel:   "MacBook Pro",
			SystemVersion: "macOS",
			AppVersion:    "0.3.0",
		},
		Resolver: telegram.TDesktopResolver(),
	})

	err := client.Run(ctx, func(runCtx context.Context) error {
		b.mu.Lock()
		if b.runGen != gen {
			b.mu.Unlock()
			return context.Canceled
		}
		b.client = client
		b.mu.Unlock()

		authStatus, err := client.Auth().Status(runCtx)
		if err != nil {
			return err
		}

		if !authStatus.Authorized {
			b.setStatus("qr_required")
			showQR := func(qCtx context.Context, token qrlogin.Token) error {
				urlStr := token.URL()
				b.mu.Lock()
				b.currentQR = urlStr
				b.status = "qr_required"
				b.mu.Unlock()
				if b.cb.OnQR != nil {
					b.cb.OnQR(urlStr)
				}
				return nil
			}

			if _, err := client.QR().Auth(runCtx, loggedIn, showQR); err != nil {
				if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
					if err := b.complete2FA(runCtx, client); err != nil {
						return err
					}
				} else {
					return err
				}
			}
		}

		if self, err := client.Self(runCtx); err == nil && self != nil {
			b.mu.Lock()
			b.selfID = self.ID
			b.mu.Unlock()
		}

		b.setStatus("connected")
		go b.SyncAll()

		<-runCtx.Done()
		return runCtx.Err()
	})

	b.mu.Lock()
	if b.runGen == gen {
		b.client = nil
	}
	isSleeping := b.sleeping
	stillCurrent := (b.runGen == gen)
	b.mu.Unlock()

	if !stillCurrent || isSleeping || errors.Is(err, context.Canceled) {
		return
	}

	if err != nil {
		log.Printf("telegram: runLoop ended: %v", err)
		b.setStatus("disconnected")
		if b.cb.OnError != nil {
			b.cb.OnError("Telegram: " + err.Error())
		}
		// Auto-retry cleanly after brief backoff if still configured and awake
		time.Sleep(5 * time.Second)
		b.mu.RLock()
		shouldRetry := (b.runGen == gen) && !b.sleeping && b.cfg.APIID > 0 && b.parentCtx.Err() == nil
		b.mu.RUnlock()
		if shouldRetry {
			b.Start()
		}
	}
}

func (b *Bridge) complete2FA(ctx context.Context, client *telegram.Client) error {
	for {
		b.setStatus("password_required")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case pwd := <-b.passwordCh:
			if _, err := client.Auth().Password(ctx, pwd); err != nil {
				if b.cb.OnError != nil {
					b.cb.OnError("Telegram 2FA error: " + err.Error())
				}
				continue
			}
			return nil
		}
	}
}

func (b *Bridge) SyncAll() {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}

	b.syncDialogsFolder(cli, 0, false)
	b.syncDialogsFolder(cli, 1, true)
	b.syncContacts(cli)

	if b.cb.OnContactsUpdated != nil {
		b.cb.OnContactsUpdated()
	}
	if b.cb.OnChatsUpdated != nil {
		b.cb.OnChatsUpdated()
	}
}

func (b *Bridge) syncDialogsFolder(cli *telegram.Client, folderID int, archived bool) {
	ctx, cancel := context.WithTimeout(b.parentCtx, 25*time.Second)
	defer cancel()

	req := &tg.MessagesGetDialogsRequest{
		OffsetPeer: &tg.InputPeerEmpty{},
		Limit:      100,
	}
	req.SetFolderID(folderID)

	res, err := cli.API().MessagesGetDialogs(ctx, req)
	if err != nil {
		log.Printf("telegram: GetDialogs(folder=%d) error: %v", folderID, err)
		return
	}

	var dialogs []tg.DialogClass
	var rawMsgs []tg.MessageClass
	var rawChats []tg.ChatClass
	var rawUsers []tg.UserClass

	switch d := res.(type) {
	case *tg.MessagesDialogs:
		dialogs, rawMsgs, rawChats, rawUsers = d.Dialogs, d.Messages, d.Chats, d.Users
	case *tg.MessagesDialogsSlice:
		dialogs, rawMsgs, rawChats, rawUsers = d.Dialogs, d.Messages, d.Chats, d.Users
	default:
		return
	}

	usersByID := make(map[int64]*tg.User, len(rawUsers))
	chatsByID := make(map[int64]*tg.Chat, len(rawChats))
	channelsByID := make(map[int64]*tg.Channel, len(rawChats))
	msgsByID := make(map[int]*tg.Message, len(rawMsgs))

	for _, u := range rawUsers {
		if user, ok := u.(*tg.User); ok {
			usersByID[user.ID] = user
			b.storeUserPeerAndContact(user)
		}
	}
	for _, c := range rawChats {
		switch ch := c.(type) {
		case *tg.Chat:
			chatsByID[ch.ID] = ch
			b.storeChatPeer(ch)
		case *tg.Channel:
			channelsByID[ch.ID] = ch
			b.storeChannelPeer(ch)
		}
	}
	for _, m := range rawMsgs {
		if msg, ok := m.(*tg.Message); ok {
			msgsByID[msg.ID] = msg
		}
	}

	for _, dc := range dialogs {
		dlg, ok := dc.(*tg.Dialog)
		if !ok {
			continue
		}
		chatID, title, isGroup := resolvePeerMeta(dlg.Peer, usersByID, chatsByID, channelsByID)
		if chatID == "" {
			continue
		}

		isArch := archived
		if fID, ok := dlg.GetFolderID(); ok && fID == 1 {
			isArch = true
		}
		isMuted, muteUntil := parseTGNotifySettings(dlg.NotifySettings)

		var lastBody string
		var lastTS int64
		if topMsg, ok := msgsByID[dlg.TopMessage]; ok && topMsg != nil {
			info := extractTGMessageInfo(topMsg)
			lastBody = info.Body
			lastTS = int64(topMsg.Date)
		}

		_ = b.db.UpsertChat(storage.Chat{
			ID:            chatID,
			Network:       "telegram",
			Title:         title,
			IsGroup:       isGroup,
			IsArchived:    isArch,
			IsMuted:       isMuted,
			MuteUntil:     muteUntil,
			LastMessage:   lastBody,
			LastTimestamp: lastTS,
			UnreadCount:   dlg.UnreadCount,
		})
		_ = b.db.SetChatTitle(chatID, title)
		_ = b.db.SetChatArchived(chatID, isArch)
		_ = b.db.SetChatMute(chatID, isMuted, muteUntil)

		// Store the top message itself so opening the chat shows content immediately.
		if topMsg, ok := msgsByID[dlg.TopMessage]; ok && topMsg != nil {
			b.storeTGMessage(topMsg, chatID, usersByID, chatsByID, channelsByID, false)
		}

		go b.EnsureAvatar(chatID)
	}
}

func (b *Bridge) syncContacts(cli *telegram.Client) {
	ctx, cancel := context.WithTimeout(b.parentCtx, 20*time.Second)
	defer cancel()

	res, err := cli.API().ContactsGetContacts(ctx, 0)
	if err != nil {
		log.Printf("telegram: ContactsGetContacts error: %v", err)
		return
	}
	cc, ok := res.(*tg.ContactsContacts)
	if !ok {
		return
	}
	for _, u := range cc.Users {
		if user, ok := u.(*tg.User); ok {
			b.storeUserPeerAndContact(user)
			go b.EnsureAvatar(userChatID(user.ID))
		}
	}
}

func (b *Bridge) FetchHistory(chatID string, limit int) {
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}
	inputPeer, err := b.inputPeerForChat(chatID)
	if err != nil {
		return
	}
	if limit <= 0 || limit > 80 {
		limit = 50
	}

	ctx, cancel := context.WithTimeout(b.parentCtx, 20*time.Second)
	defer cancel()

	res, err := cli.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:  inputPeer,
		Limit: limit,
	})
	if err != nil {
		log.Printf("telegram: GetHistory(%s) error: %v", chatID, err)
		return
	}

	var rawMsgs []tg.MessageClass
	var rawChats []tg.ChatClass
	var rawUsers []tg.UserClass

	switch m := res.(type) {
	case *tg.MessagesMessages:
		rawMsgs, rawChats, rawUsers = m.Messages, m.Chats, m.Users
	case *tg.MessagesMessagesSlice:
		rawMsgs, rawChats, rawUsers = m.Messages, m.Chats, m.Users
	case *tg.MessagesChannelMessages:
		rawMsgs, rawChats, rawUsers = m.Messages, m.Chats, m.Users
	default:
		return
	}

	usersByID := make(map[int64]*tg.User, len(rawUsers))
	chatsByID := make(map[int64]*tg.Chat, len(rawChats))
	channelsByID := make(map[int64]*tg.Channel, len(rawChats))

	for _, u := range rawUsers {
		if user, ok := u.(*tg.User); ok {
			usersByID[user.ID] = user
			b.storeUserPeerAndContact(user)
		}
	}
	for _, c := range rawChats {
		switch ch := c.(type) {
		case *tg.Chat:
			chatsByID[ch.ID] = ch
			b.storeChatPeer(ch)
		case *tg.Channel:
			channelsByID[ch.ID] = ch
			b.storeChannelPeer(ch)
		}
	}

	insertedAny := false
	for _, mc := range rawMsgs {
		msg, ok := mc.(*tg.Message)
		if !ok {
			continue
		}
		if _, inserted := b.storeTGMessage(msg, chatID, usersByID, chatsByID, channelsByID, false); inserted {
			insertedAny = true
		}
	}

	if insertedAny && b.cb.OnMessagesSynced != nil {
		b.cb.OnMessagesSynced(chatID)
	}
	go b.DownloadPendingMediaForChat(chatID)
}

func (b *Bridge) handleIncomingMessage(mc tg.MessageClass, entities tg.Entities) {
	msg, ok := mc.(*tg.Message)
	if !ok {
		return
	}

	for _, user := range entities.Users {
		if user != nil {
			b.storeUserPeerAndContact(user)
		}
	}
	for _, ch := range entities.Chats {
		if ch != nil {
			b.storeChatPeer(ch)
		}
	}
	for _, ch := range entities.Channels {
		if ch != nil {
			b.storeChannelPeer(ch)
		}
	}

	chatID, title, isGroup := resolvePeerMeta(msg.PeerID, entities.Users, entities.Chats, entities.Channels)
	if chatID == "" {
		return
	}

	_ = b.db.UpsertChat(storage.Chat{
		ID:      chatID,
		Network: "telegram",
		Title:   title,
		IsGroup: isGroup,
	})

	stored, inserted := b.storeTGMessage(msg, chatID, entities.Users, entities.Chats, entities.Channels, true)
	if !inserted {
		return
	}

	muted := b.db.IsChatMuted(chatID)
	chatOpen := b.cb.IsChatOpenInUI != nil && b.cb.IsChatOpenInUI(chatID)
	if chatOpen {
		go b.EnsureAvatar(chatID)
		if stored.HasMediaProto {
			go b.DownloadMediaByID(stored.ID)
		}
	}

	if b.cb.OnNewMessage != nil {
		b.cb.OnNewMessage(stored, title, muted)
	}

	if !muted && !stored.IsFromMe && b.cb.HasActiveUI != nil && !b.cb.HasActiveUI() {
		go postFallbackNotification(title, stored.SenderName, stored.Body, isGroup)
	}
}

func (b *Bridge) storeTGMessage(
	msg *tg.Message,
	chatID string,
	users map[int64]*tg.User,
	chats map[int64]*tg.Chat,
	channels map[int64]*tg.Channel,
	incrementUnread bool,
) (storage.Message, bool) {
	info := extractTGMessageInfo(msg)
	if info.Body == "" && info.MediaType == "" {
		return storage.Message{}, false
	}

	senderID := chatID
	senderName := "Telegram"
	if msg.Out {
		senderID = "me"
		senderName = "You"
	} else if msg.FromID != nil {
		sID, sName, _ := resolvePeerMeta(msg.FromID, users, chats, channels)
		if sID != "" {
			senderID = sID
		}
		if sName != "" {
			senderName = sName
		}
	} else {
		_, cName, _ := resolvePeerMeta(msg.PeerID, users, chats, channels)
		if cName != "" {
			senderName = cName
		}
	}

	var protoBytes []byte
	if info.Meta != nil {
		protoBytes, _ = json.Marshal(info.Meta)
	}

	msgID := fmt.Sprintf("%s:%d", chatID, msg.ID)
	stored := storage.Message{
		ID:            msgID,
		ChatID:        chatID,
		Network:       "telegram",
		SenderID:      senderID,
		SenderName:    senderName,
		Body:          info.Body,
		Timestamp:     int64(msg.Date),
		IsFromMe:      msg.Out,
		MediaType:     info.MediaType,
		MediaMime:     info.MediaMime,
		MediaDuration: info.MediaDuration,
		MediaFilename: info.MediaFilename,
		HasMediaProto: len(protoBytes) > 0,
	}

	inserted, err := b.db.InsertMessage(stored, protoBytes, incrementUnread)
	if err != nil {
		return stored, false
	}
	return stored, inserted
}

func (b *Bridge) SendText(chatID, text string) (storage.Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return storage.Message{}, errors.New("empty message")
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return storage.Message{}, errors.New("telegram not connected")
	}

	peer, err := b.inputPeerForChat(chatID)
	if err != nil {
		return storage.Message{}, err
	}
	rnd, err := cli.RandInt64()
	if err != nil {
		rnd = time.Now().UnixNano()
	}

	ctx, cancel := context.WithTimeout(b.parentCtx, 15*time.Second)
	defer cancel()
	updates, err := cli.API().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer:     peer,
		Message:  text,
		RandomID: rnd,
	})
	if err != nil {
		return storage.Message{}, err
	}

	msgNum := extractSentMsgID(updates)
	msgID := fmt.Sprintf("%s:%d", chatID, msgNum)
	if msgNum == 0 {
		msgID = fmt.Sprintf("%s:local-%d", chatID, time.Now().UnixNano())
	}

	msg := storage.Message{
		ID:         msgID,
		ChatID:     chatID,
		Network:    "telegram",
		SenderID:   "me",
		SenderName: "You",
		Body:       text,
		Timestamp:  time.Now().Unix(),
		IsFromMe:   true,
	}
	_, _ = b.db.InsertMessage(msg, nil, false)
	return msg, nil
}

func (b *Bridge) handleNotifySettingsUpdate(u *tg.UpdateNotifySettings) {
	if u == nil {
		return
	}
	np, ok := u.Peer.(*tg.NotifyPeer)
	if !ok || np == nil {
		return
	}
	chatID, _, _ := resolvePeerMeta(np.Peer, nil, nil, nil)
	if chatID == "" {
		return
	}
	muted, muteUntil := parseTGNotifySettings(u.NotifySettings)
	_ = b.db.SetChatMute(chatID, muted, muteUntil)
	if b.cb.OnChatDelta != nil {
		b.cb.OnChatDelta(chatID)
	}
}

func parseTGNotifySettings(ns tg.PeerNotifySettings) (bool, int64) {
	if silent, ok := ns.GetSilent(); ok && silent {
		return true, -1
	}
	if until, ok := ns.GetMuteUntil(); ok && until > 0 {
		now := time.Now().Unix()
		if int64(until) > now {
			return true, int64(until)
		}
	}
	return false, 0
}

func (b *Bridge) SetMuted(chatID string, muted bool) {
	muteUntil := int64(0)
	if muted {
		muteUntil = 2147483647
	}
	_ = b.db.SetChatMute(chatID, muted, muteUntil)

	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}
	peer, err := b.inputPeerForChat(chatID)
	if err != nil {
		return
	}
	var settings tg.InputPeerNotifySettings
	settings.SetSilent(muted)
	settings.SetMuteUntil(int(muteUntil))

	ctx, cancel := context.WithTimeout(b.parentCtx, 10*time.Second)
	defer cancel()
	_, _ = cli.API().AccountUpdateNotifySettings(ctx, &tg.AccountUpdateNotifySettingsRequest{
		Peer:     &tg.InputNotifyPeer{Peer: peer},
		Settings: settings,
	})
}

func (b *Bridge) SetArchived(chatID string, archived bool) {
	_ = b.db.SetChatArchived(chatID, archived)
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}
	peer, err := b.inputPeerForChat(chatID)
	if err != nil {
		return
	}
	folderID := 0
	if archived {
		folderID = 1
	}
	ctx, cancel := context.WithTimeout(b.parentCtx, 10*time.Second)
	defer cancel()
	_, _ = cli.API().FoldersEditPeerFolders(ctx, []tg.InputFolderPeer{
		{Peer: peer, FolderID: folderID},
	})
}

func (b *Bridge) EnsureAvatar(chatID string) {
	if chatID == "" {
		return
	}
	safe := safeFilename(chatID) + ".jpg"
	localPath := filepath.Join(b.avatarDir, safe)
	if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
		_ = b.db.SetAvatarPath(chatID, localPath)
		return
	}

	peerRec, err := b.db.GetTGPeer(chatID)
	if err != nil || peerRec == nil || peerRec.PhotoID == 0 {
		return
	}

	b.avatarMu.Lock()
	if b.avatarInFlight[chatID] {
		b.avatarMu.Unlock()
		return
	}
	b.avatarInFlight[chatID] = true
	b.avatarMu.Unlock()

	defer func() {
		b.avatarMu.Lock()
		delete(b.avatarInFlight, chatID)
		b.avatarMu.Unlock()
	}()

	b.avatarSem <- struct{}{}
	defer func() { <-b.avatarSem }()

	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return
	}

	inputPeer, err := buildInputPeer(peerRec)
	if err != nil {
		return
	}

	loc := &tg.InputPeerPhotoFileLocation{
		Big:     false,
		Peer:    inputPeer,
		PhotoID: peerRec.PhotoID,
	}

	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(b.parentCtx, 15*time.Second)
	_, err = cli.Download(loc).Stream(ctx, &buf)
	cancel()
	if err != nil || buf.Len() == 0 {
		return
	}

	if err := os.WriteFile(localPath, buf.Bytes(), 0600); err != nil {
		return
	}
	_ = b.db.SetAvatarPath(chatID, localPath)
	if b.cb.OnAvatarReady != nil {
		b.cb.OnAvatarReady(chatID, localPath)
	}
}

func (b *Bridge) DownloadPendingMediaForChat(chatID string) {
	items, err := b.db.GetPendingMediaForChat(chatID, 30)
	if err != nil || len(items) == 0 {
		return
	}
	for _, item := range items {
		if item.Network != "telegram" {
			continue
		}
		p := item
		go b.downloadMediaItem(p)
	}
}

func (b *Bridge) DownloadMediaByID(msgID string) {
	item, err := b.db.GetPendingMediaByID("telegram", msgID)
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
	if cli == nil {
		return
	}

	var meta tgMediaMeta
	if err := json.Unmarshal(item.Proto, &meta); err != nil {
		return
	}

	var loc tg.InputFileLocationClass
	switch meta.Kind {
	case "photo":
		loc = &tg.InputPhotoFileLocation{
			ID:            meta.ID,
			AccessHash:    meta.AccessHash,
			FileReference: meta.FileRef,
			ThumbSize:     meta.ThumbSize,
		}
	case "doc":
		loc = &tg.InputDocumentFileLocation{
			ID:            meta.ID,
			AccessHash:    meta.AccessHash,
			FileReference: meta.FileRef,
			ThumbSize:     meta.ThumbSize,
		}
	default:
		return
	}

	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(b.parentCtx, 45*time.Second)
	_, err := cli.Download(loc).Stream(ctx, &buf)
	cancel()
	if err != nil || buf.Len() == 0 {
		log.Printf("telegram: media download %s failed: %v", item.ID, err)
		return
	}

	rawBytes := buf.Bytes()
	outBytes := rawBytes
	ext := extForTGMedia(meta.MediaType, meta.MimeType, meta.Filename, meta.ThumbSize != "")

	// Remux Telegram Ogg/Opus voice notes to native Apple .caf for inline AVAudioPlayer playback!
	if meta.MediaType == "audio" && (strings.Contains(strings.ToLower(meta.MimeType), "ogg") || bytes.HasPrefix(rawBytes, []byte("OggS"))) {
		if cafBytes, convErr := media.OggOpusToCAF(rawBytes); convErr == nil && len(cafBytes) > 0 {
			outBytes = cafBytes
			ext = ".caf"
		}
	}

	destPath := filepath.Join(b.mediaDir, safeFilename("tg-"+item.ID)+ext)
	if err := os.WriteFile(destPath, outBytes, 0600); err != nil {
		return
	}

	_ = b.db.SetMessageMediaPath("telegram", item.ID, destPath)
	if b.cb.OnMediaReady != nil {
		b.cb.OnMediaReady(item.ChatID, item.ID, destPath, meta.MediaType)
	}
}

// MARK: - Helpers

func userChatID(id int64) string {
	return "tg:u:" + strconv.FormatInt(id, 10)
}

func groupChatID(id int64) string {
	return "tg:c:" + strconv.FormatInt(id, 10)
}

func channelChatID(id int64) string {
	return "tg:ch:" + strconv.FormatInt(id, 10)
}

func (b *Bridge) storeUserPeerAndContact(u *tg.User) {
	if u == nil {
		return
	}
	chatID := userChatID(u.ID)
	var photoID int64
	if p, ok := u.Photo.(*tg.UserProfilePhoto); ok && p != nil {
		photoID = p.PhotoID
	}
	_ = b.db.UpsertTGPeer(storage.TGPeer{
		ChatID:     chatID,
		PeerType:   "user",
		PeerID:     u.ID,
		AccessHash: u.AccessHash,
		PhotoID:    photoID,
	})

	fullName := formatUserName(u)
	phone := ""
	if u.Phone != "" {
		phone = "+" + strings.TrimPrefix(u.Phone, "+")
	}
	username := ""
	if u.Username != "" {
		username = "@" + u.Username
	}
	_ = b.db.UpsertContact(chatID, "telegram", phone, fullName, username)
	if fullName != "" {
		_ = b.db.SetChatTitle(chatID, fullName)
		_ = b.db.UpdateSenderNames(chatID, fullName)
	}
}

func (b *Bridge) storeChatPeer(c *tg.Chat) {
	if c == nil {
		return
	}
	chatID := groupChatID(c.ID)
	var photoID int64
	if p, ok := c.Photo.(*tg.ChatPhoto); ok && p != nil {
		photoID = p.PhotoID
	}
	_ = b.db.UpsertTGPeer(storage.TGPeer{
		ChatID:   chatID,
		PeerType: "chat",
		PeerID:   c.ID,
		PhotoID:  photoID,
	})
	if strings.TrimSpace(c.Title) != "" {
		_ = b.db.SetChatTitle(chatID, c.Title)
	}
}

func (b *Bridge) storeChannelPeer(c *tg.Channel) {
	if c == nil {
		return
	}
	chatID := channelChatID(c.ID)
	var photoID int64
	if p, ok := c.Photo.(*tg.ChatPhoto); ok && p != nil {
		photoID = p.PhotoID
	}
	_ = b.db.UpsertTGPeer(storage.TGPeer{
		ChatID:     chatID,
		PeerType:   "channel",
		PeerID:     c.ID,
		AccessHash: c.AccessHash,
		PhotoID:    photoID,
	})
	if strings.TrimSpace(c.Title) != "" {
		_ = b.db.SetChatTitle(chatID, c.Title)
	}
}

func (b *Bridge) inputPeerForChat(chatID string) (tg.InputPeerClass, error) {
	rec, err := b.db.GetTGPeer(chatID)
	if err != nil {
		return nil, fmt.Errorf("unknown telegram peer %s", chatID)
	}
	return buildInputPeer(rec)
}

func buildInputPeer(rec *storage.TGPeer) (tg.InputPeerClass, error) {
	switch rec.PeerType {
	case "user":
		return &tg.InputPeerUser{UserID: rec.PeerID, AccessHash: rec.AccessHash}, nil
	case "chat":
		return &tg.InputPeerChat{ChatID: rec.PeerID}, nil
	case "channel":
		return &tg.InputPeerChannel{ChannelID: rec.PeerID, AccessHash: rec.AccessHash}, nil
	default:
		return nil, fmt.Errorf("invalid peer type %s", rec.PeerType)
	}
}

func formatUserName(u *tg.User) string {
	if u == nil {
		return ""
	}
	if u.Self {
		return "Saved Messages"
	}
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" {
		return name
	}
	if u.Username != "" {
		return "@" + u.Username
	}
	if u.Phone != "" {
		return "+" + strings.TrimPrefix(u.Phone, "+")
	}
	return fmt.Sprintf("User %d", u.ID)
}

func resolvePeerMeta(
	peer tg.PeerClass,
	users map[int64]*tg.User,
	chats map[int64]*tg.Chat,
	channels map[int64]*tg.Channel,
) (chatID string, title string, isGroup bool) {
	switch p := peer.(type) {
	case *tg.PeerUser:
		chatID = userChatID(p.UserID)
		if u := users[p.UserID]; u != nil {
			title = formatUserName(u)
		} else {
			title = fmt.Sprintf("User %d", p.UserID)
		}
		return chatID, title, false

	case *tg.PeerChat:
		chatID = groupChatID(p.ChatID)
		if c := chats[p.ChatID]; c != nil && strings.TrimSpace(c.Title) != "" {
			title = c.Title
		} else {
			title = fmt.Sprintf("Group %d", p.ChatID)
		}
		return chatID, title, true

	case *tg.PeerChannel:
		chatID = channelChatID(p.ChannelID)
		if ch := channels[p.ChannelID]; ch != nil && strings.TrimSpace(ch.Title) != "" {
			title = ch.Title
		} else {
			title = fmt.Sprintf("Channel %d", p.ChannelID)
		}
		return chatID, title, true
	}
	return "", "", false
}

type extractedTGMsg struct {
	Body          string
	MediaType     string
	MediaMime     string
	MediaDuration int
	MediaFilename string
	Meta          *tgMediaMeta
}

func extractTGMessageInfo(msg *tg.Message) extractedTGMsg {
	if msg == nil {
		return extractedTGMsg{}
	}
	out := extractedTGMsg{
		Body: strings.TrimSpace(msg.Message),
	}

	switch m := msg.Media.(type) {
	case *tg.MessageMediaPhoto:
		if p, ok := m.Photo.(*tg.Photo); ok && p != nil {
			thumbType := pickBestPhotoSizeType(p.Sizes)
			out.MediaType = "image"
			out.MediaMime = "image/jpeg"
			if out.Body == "" {
				out.Body = "Photo"
			}
			out.Meta = &tgMediaMeta{
				Kind:       "photo",
				ID:         p.ID,
				AccessHash: p.AccessHash,
				FileRef:    p.FileReference,
				ThumbSize:  thumbType,
				MediaType:  "image",
				MimeType:   "image/jpeg",
			}
		}

	case *tg.MessageMediaDocument:
		if doc, ok := m.Document.(*tg.Document); ok && doc != nil {
			var isSticker, isVoice, isAudio, isVideo bool
			var duration int
			var fileName string

			for _, attr := range doc.Attributes {
				switch a := attr.(type) {
				case *tg.DocumentAttributeSticker:
					isSticker = true
				case *tg.DocumentAttributeAudio:
					isAudio = true
					if a.Voice {
						isVoice = true
					}
					duration = int(a.Duration)
				case *tg.DocumentAttributeVideo:
					isVideo = true
					duration = int(a.Duration)
				case *tg.DocumentAttributeFilename:
					fileName = strings.TrimSpace(a.FileName)
				}
			}

			mediaType := "document"
			thumbSize := ""
			mimeLower := strings.ToLower(doc.MimeType)

			switch {
			case isSticker:
				mediaType = "sticker"
				if out.Body == "" {
					out.Body = "Sticker"
				}
				// For animated Lottie (.tgs) or video (.webm) stickers, fetch the static preview thumbnail so AppKit displays it cleanly.
				if strings.Contains(mimeLower, "tgsticker") || strings.Contains(mimeLower, "webm") || strings.HasSuffix(strings.ToLower(fileName), ".tgs") {
					thumbSize = pickBestPhotoSizeType(doc.Thumbs)
				}
			case isVoice || isAudio:
				mediaType = "audio"
				if out.Body == "" {
					if isVoice {
						out.Body = "Voice Note"
					} else {
						out.Body = "Audio"
					}
				}
			case isVideo:
				mediaType = "video"
				if out.Body == "" {
					out.Body = "Video"
				}
			default:
				if out.Body == "" {
					if fileName != "" {
						out.Body = fileName
					} else {
						out.Body = "Document"
					}
				}
			}

			out.MediaType = mediaType
			out.MediaMime = doc.MimeType
			out.MediaDuration = duration
			out.MediaFilename = fileName
			out.Meta = &tgMediaMeta{
				Kind:       "doc",
				ID:         doc.ID,
				AccessHash: doc.AccessHash,
				FileRef:    doc.FileReference,
				ThumbSize:  thumbSize,
				MediaType:  mediaType,
				MimeType:   doc.MimeType,
				Filename:   fileName,
			}
		}
	}

	return out
}

func pickBestPhotoSizeType(sizes []tg.PhotoSizeClass) string {
	bestType := ""
	bestArea := -1
	for _, s := range sizes {
		switch ps := s.(type) {
		case *tg.PhotoSize:
			area := ps.W * ps.H
			if area > bestArea {
				bestArea = area
				bestType = ps.Type
			}
		case *tg.PhotoSizeProgressive:
			area := ps.W * ps.H
			if area > bestArea {
				bestArea = area
				bestType = ps.Type
			}
		}
	}
	if bestType == "" && len(sizes) > 0 {
		if ps, ok := sizes[len(sizes)-1].(*tg.PhotoSize); ok {
			return ps.Type
		}
	}
	return bestType
}

func extractSentMsgID(updates tg.UpdatesClass) int {
	switch u := updates.(type) {
	case *tg.UpdateShortSentMessage:
		return u.ID
	case *tg.Updates:
		for _, upd := range u.Updates {
			switch item := upd.(type) {
			case *tg.UpdateMessageID:
				return item.ID
			case *tg.UpdateNewMessage:
				if m, ok := item.Message.(*tg.Message); ok {
					return m.ID
				}
			case *tg.UpdateNewChannelMessage:
				if m, ok := item.Message.(*tg.Message); ok {
					return m.ID
				}
			}
		}
	}
	return 0
}

func safeFilename(id string) string {
	h := sha1.Sum([]byte(id))
	return hex.EncodeToString(h[:])
}

func extForTGMedia(mediaType, mime, origName string, isThumb bool) string {
	if isThumb {
		return ".webp"
	}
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
		return ".jpg"
	case "sticker":
		return ".webp"
	case "video":
		return ".mp4"
	case "audio":
		if strings.Contains(m, "mpeg") || strings.Contains(m, "mp3") {
			return ".mp3"
		}
		if strings.Contains(m, "mp4") || strings.Contains(m, "m4a") {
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
	script := fmt.Sprintf(`display notification "%s" with title "%s" subtitle "Telegram" sound name "default"`, text, title)
	_ = exec.Command("osascript", "-e", script).Run()
}
