package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Chat struct {
	ID            string `json:"id"`
	Network       string `json:"network"`
	Title         string `json:"title"`
	IsGroup       bool   `json:"is_group"`
	IsArchived    bool   `json:"is_archived"`
	IsMuted       bool   `json:"is_muted"`
	MuteUntil     int64  `json:"mute_until,omitempty"`
	AvatarPath    string `json:"avatar_path,omitempty"`
	LastMessage   string `json:"last_message"`
	LastTimestamp int64  `json:"last_timestamp"`
	UnreadCount   int    `json:"unread_count"`
}

type Contact struct {
	JID        string `json:"jid"`
	Network    string `json:"network"`
	Phone      string `json:"phone,omitempty"`
	FullName   string `json:"full_name,omitempty"`
	PushName   string `json:"push_name,omitempty"`
	Display    string `json:"display_name"`
	AvatarPath string `json:"avatar_path,omitempty"`
}

type ContactBatchItem struct {
	JID      string
	RawJID   string
	Network  string
	Phone    string
	FullName string
	PushName string
}

type Message struct {
	ID            string            `json:"id"`
	ChatID        string            `json:"chat_id"`
	Network       string            `json:"network"`
	SenderID      string            `json:"sender_id"`
	SenderName    string            `json:"sender_name"`
	Body          string            `json:"body"`
	Timestamp     int64             `json:"timestamp"`
	IsFromMe      bool              `json:"is_from_me"`
	MediaType     string            `json:"media_type,omitempty"`
	MediaMime     string            `json:"media_mime,omitempty"`
	MediaPath     string            `json:"media_path,omitempty"`
	MediaDuration int               `json:"media_duration,omitempty"`
	MediaFilename string            `json:"media_filename,omitempty"`
	HasMediaProto bool              `json:"has_media_proto,omitempty"`
	ReplyToID     string            `json:"reply_to_id,omitempty"`
	ReplyToSender string            `json:"reply_to_sender,omitempty"`
	ReplyToBody   string            `json:"reply_to_body,omitempty"`
	Reactions     map[string]string `json:"reactions,omitempty"` // senderID -> emoji
	IsEdited      bool              `json:"is_edited,omitempty"`
	IsDeleted     bool              `json:"is_deleted,omitempty"`
}

type MessageBatchItem struct {
	Msg        Message
	MediaProto []byte
}

type SearchResult struct {
	ChatID     string `json:"chat_id"`
	ChatTitle  string `json:"chat_title"`
	Network    string `json:"network"`
	MsgID      string `json:"msg_id"`
	SenderName string `json:"sender_name"`
	Body       string `json:"body"`
	Timestamp  int64  `json:"timestamp"`
}

type TGPeer struct {
	ChatID     string
	PeerType   string // "user", "chat", "channel"
	PeerID     int64
	AccessHash int64
	PhotoID    int64
}

type Store struct {
	db      *sql.DB
	mu      sync.Mutex
	hasFTS5 bool
}

func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	schema := `
	CREATE TABLE IF NOT EXISTS accounts (
		id TEXT PRIMARY KEY,
		network TEXT NOT NULL,
		display_name TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'disconnected',
		updated_at INTEGER NOT NULL DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS contacts (
		jid TEXT PRIMARY KEY,
		network TEXT NOT NULL DEFAULT 'whatsapp',
		phone TEXT NOT NULL DEFAULT '',
		full_name TEXT NOT NULL DEFAULT '',
		push_name TEXT NOT NULL DEFAULT '',
		avatar_path TEXT NOT NULL DEFAULT '',
		avatar_checked_at INTEGER NOT NULL DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS chats (
		id TEXT PRIMARY KEY,
		network TEXT NOT NULL,
		title TEXT NOT NULL,
		is_group INTEGER NOT NULL DEFAULT 0,
		is_archived INTEGER NOT NULL DEFAULT 0,
		is_muted INTEGER NOT NULL DEFAULT 0,
		mute_until INTEGER NOT NULL DEFAULT 0,
		avatar_path TEXT NOT NULL DEFAULT '',
		avatar_checked_at INTEGER NOT NULL DEFAULT 0,
		last_message TEXT NOT NULL DEFAULT '',
		last_timestamp INTEGER NOT NULL DEFAULT 0,
		unread_count INTEGER NOT NULL DEFAULT 0
	);

	CREATE INDEX IF NOT EXISTS idx_chats_sort ON chats(is_archived, last_timestamp DESC);

	CREATE TABLE IF NOT EXISTS tg_peers (
		chat_id TEXT PRIMARY KEY,
		peer_type TEXT NOT NULL,
		peer_id INTEGER NOT NULL,
		access_hash INTEGER NOT NULL DEFAULT 0,
		photo_id INTEGER NOT NULL DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS messages (
		id TEXT NOT NULL,
		chat_id TEXT NOT NULL,
		network TEXT NOT NULL,
		sender_id TEXT NOT NULL,
		sender_name TEXT NOT NULL,
		body TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		is_from_me INTEGER NOT NULL DEFAULT 0,
		media_type TEXT NOT NULL DEFAULT '',
		media_mime TEXT NOT NULL DEFAULT '',
		media_path TEXT NOT NULL DEFAULT '',
		media_duration INTEGER NOT NULL DEFAULT 0,
		media_filename TEXT NOT NULL DEFAULT '',
		media_proto BLOB,
		reply_to_id TEXT NOT NULL DEFAULT '',
		reply_to_sender TEXT NOT NULL DEFAULT '',
		reply_to_body TEXT NOT NULL DEFAULT '',
		reactions_json TEXT NOT NULL DEFAULT '',
		is_edited INTEGER NOT NULL DEFAULT 0,
		is_deleted INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (network, id),
		FOREIGN KEY (chat_id) REFERENCES chats(id) ON DELETE CASCADE
	);

	CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_id, timestamp DESC);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}

	s := &Store{db: db}
	s.migrateExistingTables()
	s.initFTS5()
	return s, nil
}

func (s *Store) migrateExistingTables() {
	alterStmts := []string{
		`ALTER TABLE contacts ADD COLUMN avatar_checked_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN is_archived INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN is_muted INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN mute_until INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN avatar_path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE chats ADD COLUMN avatar_checked_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE messages ADD COLUMN media_type TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN media_mime TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN media_path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN media_duration INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE messages ADD COLUMN media_filename TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN media_proto BLOB`,
		`ALTER TABLE messages ADD COLUMN reply_to_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN reply_to_sender TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN reply_to_body TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN reactions_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE messages ADD COLUMN is_edited INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE messages ADD COLUMN is_deleted INTEGER NOT NULL DEFAULT 0`,
	}
	for _, stmt := range alterStmts {
		_, _ = s.db.Exec(stmt)
	}
}

func (s *Store) initFTS5() {
	_, err := s.db.Exec(`
		CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
			chat_id UNINDEXED,
			msg_id UNINDEXED,
			network UNINDEXED,
			sender_name,
			body,
			timestamp UNINDEXED
		)
	`)
	if err != nil {
		s.hasFTS5 = false
		return
	}
	s.hasFTS5 = true

	// Backfill FTS5 index once if empty while messages exist (upgrading from v0.4).
	var ftsCount, msgCount int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM messages_fts`).Scan(&ftsCount)
	if ftsCount == 0 {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE body != '' AND is_deleted = 0`).Scan(&msgCount)
		if msgCount > 0 {
			_, _ = s.db.Exec(`
				INSERT INTO messages_fts(chat_id, msg_id, network, sender_name, body, timestamp)
				SELECT chat_id, id, network, sender_name, body, timestamp
				FROM messages
				WHERE body != '' AND is_deleted = 0
			`)
		}
	}
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func computeMutedFlag(isMuted int, muteUntil int64, now int64) bool {
	if isMuted == 0 {
		return false
	}
	if muteUntil <= 0 {
		return true
	}
	return muteUntil > now
}

func marshalReactions(r map[string]string) string {
	if len(r) == 0 {
		return ""
	}
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	return string(b)
}

func unmarshalReactions(raw string) map[string]string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil
	}
	return m
}

// Negative avatar caching: skip re-fetching missing avatars for ttlSeconds (e.g., 7 days).
func (s *Store) ShouldCheckAvatar(jid string, ttlSeconds int64) bool {
	if strings.TrimSpace(jid) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var checkedAt int64
	var path string
	err := s.db.QueryRow(`SELECT avatar_path, avatar_checked_at FROM chats WHERE id = ?`, jid).Scan(&path, &checkedAt)
	if err != nil {
		err = s.db.QueryRow(`SELECT avatar_path, avatar_checked_at FROM contacts WHERE jid = ?`, jid).Scan(&path, &checkedAt)
		if err != nil {
			return true
		}
	}
	if path != "" {
		return false
	}
	if checkedAt <= 0 {
		return true
	}
	return time.Now().Unix()-checkedAt >= ttlSeconds
}

func (s *Store) MarkAvatarChecked(jid string) {
	if strings.TrimSpace(jid) == "" {
		return
	}
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`UPDATE chats SET avatar_checked_at = ? WHERE id = ?`, now, jid)
	_, _ = s.db.Exec(`UPDATE contacts SET avatar_checked_at = ? WHERE jid = ?`, now, jid)
}

func (s *Store) UpsertTGPeer(p TGPeer) error {
	if p.ChatID == "" || p.PeerType == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
		INSERT INTO tg_peers (chat_id, peer_type, peer_id, access_hash, photo_id)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(chat_id) DO UPDATE SET
			peer_type = excluded.peer_type,
			peer_id = excluded.peer_id,
			access_hash = CASE WHEN excluded.access_hash != 0 THEN excluded.access_hash ELSE tg_peers.access_hash END,
			photo_id = CASE WHEN excluded.photo_id != 0 THEN excluded.photo_id ELSE tg_peers.photo_id END
	`, p.ChatID, p.PeerType, p.PeerID, p.AccessHash, p.PhotoID)
	return err
}

func (s *Store) GetTGPeer(chatID string) (*TGPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p TGPeer
	err := s.db.QueryRow(`
		SELECT chat_id, peer_type, peer_id, access_hash, photo_id
		FROM tg_peers
		WHERE chat_id = ?
	`, chatID).Scan(&p.ChatID, &p.PeerType, &p.PeerID, &p.AccessHash, &p.PhotoID)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) UpsertContact(jid, network, phone, fullName, pushName string) error {
	if strings.TrimSpace(jid) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
		INSERT INTO contacts (jid, network, phone, full_name, push_name)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE contacts.phone END,
			full_name = CASE WHEN excluded.full_name != '' THEN excluded.full_name ELSE contacts.full_name END,
			push_name = CASE WHEN excluded.push_name != '' THEN excluded.push_name ELSE contacts.push_name END
	`, jid, network, phone, fullName, pushName)
	return err
}

// UpsertContactsBatch commits hundreds of contact updates in a single SQLite WAL transaction.
func (s *Store) UpsertContactsBatch(items []ContactBatchItem) error {
	if len(items) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	stmtContact, err := tx.Prepare(`
		INSERT INTO contacts (jid, network, phone, full_name, push_name)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE contacts.phone END,
			full_name = CASE WHEN excluded.full_name != '' THEN excluded.full_name ELSE contacts.full_name END,
			push_name = CASE WHEN excluded.push_name != '' THEN excluded.push_name ELSE contacts.push_name END
	`)
	if err != nil {
		return err
	}
	defer stmtContact.Close()

	stmtTitle, err := tx.Prepare(`UPDATE chats SET title = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmtTitle.Close()

	stmtSender, err := tx.Prepare(`UPDATE messages SET sender_name = ? WHERE sender_id = ? AND is_from_me = 0`)
	if err != nil {
		return err
	}
	defer stmtSender.Close()

	for _, it := range items {
		if strings.TrimSpace(it.JID) == "" {
			continue
		}
		_, _ = stmtContact.Exec(it.JID, it.Network, it.Phone, it.FullName, it.PushName)
		if it.FullName != "" {
			_, _ = stmtTitle.Exec(it.FullName, it.JID)
			_, _ = stmtSender.Exec(it.FullName, it.JID)
			if it.RawJID != "" && it.RawJID != it.JID {
				_, _ = stmtTitle.Exec(it.FullName, it.RawJID)
				_, _ = stmtSender.Exec(it.FullName, it.RawJID)
			}
		} else if it.PushName != "" {
			_, _ = stmtSender.Exec(it.PushName, it.JID)
			if it.RawJID != "" && it.RawJID != it.JID {
				_, _ = stmtSender.Exec(it.PushName, it.RawJID)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

func (s *Store) ListContacts(limit int) ([]Contact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.Query(`
		SELECT jid, network, phone, full_name, push_name, avatar_path
		FROM contacts
		WHERE full_name != '' OR push_name != ''
		ORDER BY LOWER(CASE WHEN full_name != '' THEN full_name ELSE push_name END) ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Contact, 0, 128)
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.JID, &c.Network, &c.Phone, &c.FullName, &c.PushName, &c.AvatarPath); err != nil {
			return nil, err
		}
		c.Display = c.FullName
		if c.Display == "" {
			c.Display = c.PushName
		}
		if c.Display == "" {
			c.Display = c.Phone
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) UpsertChat(c Chat) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	isGroup, isArchived, isMuted := 0, 0, 0
	if c.IsGroup {
		isGroup = 1
	}
	if c.IsArchived {
		isArchived = 1
	}
	if c.IsMuted {
		isMuted = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO chats (id, network, title, is_group, is_archived, is_muted, mute_until, avatar_path, last_message, last_timestamp, unread_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = CASE
				WHEN excluded.title != '' AND excluded.title != chats.id AND (chats.title = '' OR chats.title = chats.id OR chats.title LIKE '+%' OR chats.title LIKE '%@%' OR chats.title LIKE 'tg:%')
				THEN excluded.title
				ELSE chats.title
			END,
			is_group = CASE WHEN excluded.is_group = 1 THEN 1 ELSE chats.is_group END,
			is_archived = CASE WHEN excluded.is_archived = 1 THEN 1 ELSE chats.is_archived END,
			is_muted = CASE WHEN excluded.is_muted = 1 THEN 1 ELSE chats.is_muted END,
			mute_until = CASE WHEN excluded.is_muted = 1 THEN excluded.mute_until ELSE chats.mute_until END,
			last_message = CASE WHEN excluded.last_message != '' AND excluded.last_timestamp >= chats.last_timestamp THEN excluded.last_message ELSE chats.last_message END,
			last_timestamp = CASE WHEN excluded.last_timestamp > chats.last_timestamp THEN excluded.last_timestamp ELSE chats.last_timestamp END,
			unread_count = CASE WHEN excluded.unread_count > chats.unread_count THEN excluded.unread_count ELSE chats.unread_count END
	`, c.ID, c.Network, c.Title, isGroup, isArchived, isMuted, c.MuteUntil, c.AvatarPath, c.LastMessage, c.LastTimestamp, c.UnreadCount)
	return err
}

func (s *Store) SetChatTitle(chatID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET title = ? WHERE id = ?`, title, chatID)
	return err
}

func (s *Store) SetChatArchived(chatID string, archived bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	val := 0
	if archived {
		val = 1
	}
	_, err := s.db.Exec(`UPDATE chats SET is_archived = ? WHERE id = ?`, val, chatID)
	return err
}

func (s *Store) SetChatMute(chatID string, muted bool, muteUntil int64) error {
	if strings.TrimSpace(chatID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	val := 0
	if muted {
		val = 1
	} else {
		muteUntil = 0
	}
	_, err := s.db.Exec(`UPDATE chats SET is_muted = ?, mute_until = ? WHERE id = ?`, val, muteUntil, chatID)
	return err
}

func (s *Store) IsChatMuted(chatID string) bool {
	if strings.TrimSpace(chatID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var isMuted int
	var muteUntil int64
	err := s.db.QueryRow(`SELECT is_muted, mute_until FROM chats WHERE id = ?`, chatID).Scan(&isMuted, &muteUntil)
	if err != nil {
		return false
	}
	return computeMutedFlag(isMuted, muteUntil, time.Now().Unix())
}

func (s *Store) GetChat(chatID string) (*Chat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var c Chat
	var isGroup, isArchived, isMuted int
	err := s.db.QueryRow(`
		SELECT id, network, title, is_group, is_archived, is_muted, mute_until, avatar_path, last_message, last_timestamp, unread_count
		FROM chats
		WHERE id = ?
	`, chatID).Scan(
		&c.ID, &c.Network, &c.Title, &isGroup, &isArchived, &isMuted, &c.MuteUntil,
		&c.AvatarPath, &c.LastMessage, &c.LastTimestamp, &c.UnreadCount,
	)
	if err != nil {
		return nil, err
	}
	c.IsGroup = isGroup != 0
	c.IsArchived = isArchived != 0
	c.IsMuted = computeMutedFlag(isMuted, c.MuteUntil, time.Now().Unix())
	return &c, nil
}

func (s *Store) SetAvatarPath(jid, avatarPath string) error {
	if jid == "" || avatarPath == "" {
		return nil
	}
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`UPDATE chats SET avatar_path = ?, avatar_checked_at = ? WHERE id = ?`, avatarPath, now, jid)
	_, _ = s.db.Exec(`UPDATE contacts SET avatar_path = ?, avatar_checked_at = ? WHERE jid = ?`, avatarPath, now, jid)
	return nil
}

func (s *Store) UpdateSenderNames(senderID, name string) error {
	if senderID == "" || strings.TrimSpace(name) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE messages SET sender_name = ? WHERE sender_id = ? AND is_from_me = 0`, name, senderID)
	return err
}

func (s *Store) AllChatIDs() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id FROM chats WHERE network = 'whatsapp'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (s *Store) InsertMessage(m Message, mediaProto []byte, incrementUnread bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	inserted, err := s.insertMessageInTx(tx, m, mediaProto, incrementUnread)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	tx = nil
	return inserted, nil
}

// InsertMessagesBatch writes an entire history/dialog chunk in one single SQLite transaction.
func (s *Store) InsertMessagesBatch(items []MessageBatchItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	insertedCount := 0
	for _, it := range items {
		ins, err := s.insertMessageInTx(tx, it.Msg, it.MediaProto, false)
		if err != nil {
			continue
		}
		if ins {
			insertedCount++
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	tx = nil
	return insertedCount, nil
}

func (s *Store) insertMessageInTx(tx *sql.Tx, m Message, mediaProto []byte, incrementUnread bool) (bool, error) {
	isFromMe := 0
	if m.IsFromMe {
		isFromMe = 1
	}
	isEdited := 0
	if m.IsEdited {
		isEdited = 1
	}
	isDeleted := 0
	if m.IsDeleted {
		isDeleted = 1
	}

	fallbackTitle := m.SenderName
	if fallbackTitle == "" || m.IsFromMe {
		fallbackTitle = m.ChatID
	}
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO chats (id, network, title, is_group, is_archived, is_muted, mute_until, avatar_path, last_message, last_timestamp, unread_count)
		VALUES (?, ?, ?, 0, 0, 0, 0, '', '', 0, 0)
	`, m.ChatID, m.Network, fallbackTitle); err != nil {
		return false, err
	}

	// Fill reply preview from local DB if reply_to_id was supplied without body
	if m.ReplyToID != "" && m.ReplyToBody == "" {
		var rSender, rBody string
		if err := tx.QueryRow(`SELECT sender_name, body FROM messages WHERE chat_id = ? AND id = ?`, m.ChatID, m.ReplyToID).Scan(&rSender, &rBody); err == nil {
			m.ReplyToSender = rSender
			m.ReplyToBody = rBody
		}
	}

	res, err := tx.Exec(`
		INSERT OR IGNORE INTO messages (
			id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
			media_type, media_mime, media_path, media_duration, media_filename, media_proto,
			reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, m.ID, m.ChatID, m.Network, m.SenderID, m.SenderName, m.Body, m.Timestamp, isFromMe,
		m.MediaType, m.MediaMime, m.MediaPath, m.MediaDuration, m.MediaFilename, mediaProto,
		m.ReplyToID, m.ReplyToSender, m.ReplyToBody, marshalReactions(m.Reactions), isEdited, isDeleted)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	inserted := affected > 0

	if !inserted && len(mediaProto) > 0 {
		_, _ = tx.Exec(`
			UPDATE messages
			SET media_type = CASE WHEN media_type = '' THEN ? ELSE media_type END,
				media_mime = CASE WHEN media_mime = '' THEN ? ELSE media_mime END,
				media_duration = CASE WHEN media_duration = 0 THEN ? ELSE media_duration END,
				media_filename = CASE WHEN media_filename = '' THEN ? ELSE media_filename END,
				media_proto = CASE WHEN media_proto IS NULL THEN ? ELSE media_proto END
			WHERE network = ? AND id = ?
		`, m.MediaType, m.MediaMime, m.MediaDuration, m.MediaFilename, mediaProto, m.Network, m.ID)
	}

	if inserted {
		unreadDelta := 0
		if incrementUnread && !m.IsFromMe {
			unreadDelta = 1
		}
		if _, err := tx.Exec(`
			UPDATE chats
			SET
				last_message = CASE WHEN ? >= last_timestamp THEN ? ELSE last_message END,
				last_timestamp = CASE WHEN ? >= last_timestamp THEN ? ELSE last_timestamp END,
				unread_count = unread_count + ?
			WHERE id = ?
		`, m.Timestamp, m.Body, m.Timestamp, m.Timestamp, unreadDelta, m.ChatID); err != nil {
			return false, err
		}

		if s.hasFTS5 && m.Body != "" && !m.IsDeleted {
			_, _ = tx.Exec(`
				INSERT INTO messages_fts(chat_id, msg_id, network, sender_name, body, timestamp)
				VALUES (?, ?, ?, ?, ?, ?)
			`, m.ChatID, m.ID, m.Network, m.SenderName, m.Body, m.Timestamp)
		}
	}

	return inserted, nil
}

func (s *Store) GetMessageByID(network, msgID string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE network = ? AND id = ?
	`, network, msgID))
}

func (s *Store) GetRecentIncomingMessages(chatID string, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE chat_id = ? AND is_from_me = 0
		ORDER BY timestamp DESC
		LIMIT ?
	`, chatID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessageRows(rows)
}

func (s *Store) GetLatestMessage(chatID string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE chat_id = ?
		ORDER BY timestamp DESC
		LIMIT 1
	`, chatID))
}

func (s *Store) SetReaction(network, msgID, senderID, emoji string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	err := s.db.QueryRow(`SELECT reactions_json FROM messages WHERE network = ? AND id = ?`, network, msgID).Scan(&raw)
	if err != nil {
		return nil, err
	}
	m := unmarshalReactions(raw)
	if m == nil {
		m = make(map[string]string)
	}
	if strings.TrimSpace(emoji) == "" {
		delete(m, senderID)
	} else {
		m[senderID] = emoji
	}
	if _, err := s.db.Exec(`UPDATE messages SET reactions_json = ? WHERE network = ? AND id = ?`, marshalReactions(m), network, msgID); err != nil {
		return nil, err
	}
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE network = ? AND id = ?
	`, network, msgID))
}

func (s *Store) ReplaceReactions(network, msgID string, reactions map[string]string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE messages SET reactions_json = ? WHERE network = ? AND id = ?`, marshalReactions(reactions), network, msgID); err != nil {
		return nil, err
	}
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE network = ? AND id = ?
	`, network, msgID))
}

func (s *Store) EditMessageBody(network, msgID, newBody string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE messages SET body = ?, is_edited = 1 WHERE network = ? AND id = ?`, newBody, network, msgID)
	if err != nil {
		return nil, err
	}
	if s.hasFTS5 {
		_, _ = s.db.Exec(`DELETE FROM messages_fts WHERE network = ? AND msg_id = ?`, network, msgID)
		_, _ = s.db.Exec(`
			INSERT INTO messages_fts(chat_id, msg_id, network, sender_name, body, timestamp)
			SELECT chat_id, id, network, sender_name, body, timestamp
			FROM messages WHERE network = ? AND id = ? AND is_deleted = 0
		`, network, msgID)
	}
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE network = ? AND id = ?
	`, network, msgID))
}

func (s *Store) MarkMessageDeleted(network, msgID string) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
		UPDATE messages
		SET body = 'This message was deleted', media_type = '', media_path = '', reactions_json = '', is_deleted = 1
		WHERE network = ? AND id = ?
	`, network, msgID)
	if err != nil {
		return nil, err
	}
	if s.hasFTS5 {
		_, _ = s.db.Exec(`DELETE FROM messages_fts WHERE network = ? AND msg_id = ?`, network, msgID)
	}
	return s.scanSingleMessage(s.db.QueryRow(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
		       media_type, media_mime, media_path, media_duration, media_filename,
		       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
		       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
		FROM messages
		WHERE network = ? AND id = ?
	`, network, msgID))
}

func (s *Store) SearchMessages(query, network string, limit int) ([]SearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var rows *sql.Rows
	var err error

	if s.hasFTS5 {
		// Sanitize user query into safe FTS5 prefix terms so punctuation never throws syntax errors.
		ftsQuery := buildFTS5Query(q)
		if ftsQuery != "" {
			if network != "" && network != "all" {
				rows, err = s.db.Query(`
					SELECT f.chat_id, COALESCE(c.title, f.chat_id), f.network, f.msg_id, f.sender_name, f.body, f.timestamp
					FROM messages_fts f
					LEFT JOIN chats c ON c.id = f.chat_id
					WHERE messages_fts MATCH ? AND f.network = ?
					ORDER BY f.timestamp DESC
					LIMIT ?
				`, ftsQuery, network, limit)
			} else {
				rows, err = s.db.Query(`
					SELECT f.chat_id, COALESCE(c.title, f.chat_id), f.network, f.msg_id, f.sender_name, f.body, f.timestamp
					FROM messages_fts f
					LEFT JOIN chats c ON c.id = f.chat_id
					WHERE messages_fts MATCH ?
					ORDER BY f.timestamp DESC
					LIMIT ?
				`, ftsQuery, limit)
			}
		}
	}

	if rows == nil || err != nil {
		like := "%" + q + "%"
		if network != "" && network != "all" {
			rows, err = s.db.Query(`
				SELECT m.chat_id, COALESCE(c.title, m.chat_id), m.network, m.id, m.sender_name, m.body, m.timestamp
				FROM messages m
				LEFT JOIN chats c ON c.id = m.chat_id
				WHERE m.is_deleted = 0 AND m.network = ? AND (m.body LIKE ? OR m.sender_name LIKE ?)
				ORDER BY m.timestamp DESC
				LIMIT ?
			`, network, like, like, limit)
		} else {
			rows, err = s.db.Query(`
				SELECT m.chat_id, COALESCE(c.title, m.chat_id), m.network, m.id, m.sender_name, m.body, m.timestamp
				FROM messages m
				LEFT JOIN chats c ON c.id = m.chat_id
				WHERE m.is_deleted = 0 AND (m.body LIKE ? OR m.sender_name LIKE ?)
				ORDER BY m.timestamp DESC
				LIMIT ?
			`, like, like, limit)
		}
		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()

	results := make([]SearchResult, 0, 24)
	for rows.Next() {
		var r SearchResult
		if err := rows.Scan(&r.ChatID, &r.ChatTitle, &r.Network, &r.MsgID, &r.SenderName, &r.Body, &r.Timestamp); err == nil {
			results = append(results, r)
		}
	}
	return results, rows.Err()
}

func buildFTS5Query(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, """, "")
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}
		parts = append(parts, `"`+clean+`"*`)
	}
	return strings.Join(parts, " ")
}

func (s *Store) SetMessageMediaPath(network, msgID, mediaPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE messages SET media_path = ? WHERE network = ? AND id = ?`, mediaPath, network, msgID)
	return err
}

type PendingMedia struct {
	ID        string
	ChatID    string
	Network   string
	MediaType string
	MediaMime string
	Filename  string
	Proto     []byte
}

func (s *Store) GetPendingMediaForChat(chatID string, limit int) ([]PendingMedia, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.db.Query(`
		SELECT id, chat_id, network, media_type, media_mime, media_filename, media_proto
		FROM messages
		WHERE chat_id = ? AND media_type != '' AND media_path = '' AND media_proto IS NOT NULL AND is_deleted = 0
		ORDER BY timestamp DESC
		LIMIT ?
	`, chatID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []PendingMedia
	for rows.Next() {
		var p PendingMedia
		if err := rows.Scan(&p.ID, &p.ChatID, &p.Network, &p.MediaType, &p.MediaMime, &p.Filename, &p.Proto); err == nil {
			items = append(items, p)
		}
	}
	return items, rows.Err()
}

func (s *Store) GetPendingMediaByID(network, msgID string) (*PendingMedia, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p PendingMedia
	err := s.db.QueryRow(`
		SELECT id, chat_id, network, media_type, media_mime, media_filename, media_proto
		FROM messages
		WHERE network = ? AND id = ? AND media_proto IS NOT NULL
	`, network, msgID).Scan(&p.ID, &p.ChatID, &p.Network, &p.MediaType, &p.MediaMime, &p.Filename, &p.Proto)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) MarkChatRead(chatID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET unread_count = 0 WHERE id = ?`, chatID)
	return err
}

func (s *Store) ListChats(limit int) ([]Chat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 400
	}
	rows, err := s.db.Query(`
		SELECT id, network, title, is_group, is_archived, is_muted, mute_until, avatar_path, last_message, last_timestamp, unread_count
		FROM chats
		WHERE last_timestamp > 0 OR last_message != '' OR is_archived = 1
		ORDER BY last_timestamp DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now().Unix()
	chats := make([]Chat, 0, 128)
	for rows.Next() {
		var c Chat
		var isGroup, isArchived, isMuted int
		if err := rows.Scan(
			&c.ID, &c.Network, &c.Title, &isGroup, &isArchived, &isMuted, &c.MuteUntil,
			&c.AvatarPath, &c.LastMessage, &c.LastTimestamp, &c.UnreadCount,
		); err != nil {
			return nil, err
		}
		c.IsGroup = isGroup != 0
		c.IsArchived = isArchived != 0
		c.IsMuted = computeMutedFlag(isMuted, c.MuteUntil, now)
		chats = append(chats, c)
	}
	return chats, rows.Err()
}

func (s *Store) ListMessages(chatID string, limit int) ([]Message, error) {
	return s.ListMessagesPage(chatID, 0, limit)
}

// ListMessagesPage supports infinite scroll pagination (beforeTS == 0 fetches latest chunk).
func (s *Store) ListMessagesPage(chatID string, beforeTS int64, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}

	var rows *sql.Rows
	var err error
	if beforeTS > 0 {
		rows, err = s.db.Query(`
			SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
			       media_type, media_mime, media_path, media_duration, media_filename,
			       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
			       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
			FROM (
				SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
				       media_type, media_mime, media_path, media_duration, media_filename, media_proto,
				       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
				FROM messages
				WHERE chat_id = ? AND timestamp < ?
				ORDER BY timestamp DESC
				LIMIT ?
			)
			ORDER BY timestamp ASC
		`, chatID, beforeTS, limit)
	} else {
		rows, err = s.db.Query(`
			SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
			       media_type, media_mime, media_path, media_duration, media_filename,
			       CASE WHEN media_proto IS NOT NULL THEN 1 ELSE 0 END,
			       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
			FROM (
				SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me,
				       media_type, media_mime, media_path, media_duration, media_filename, media_proto,
				       reply_to_id, reply_to_sender, reply_to_body, reactions_json, is_edited, is_deleted
				FROM messages
				WHERE chat_id = ?
				ORDER BY timestamp DESC
				LIMIT ?
			)
			ORDER BY timestamp ASC
		`, chatID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessageRows(rows)
}

func (s *Store) scanSingleMessage(row *sql.Row) (*Message, error) {
	var m Message
	var isFromMe, hasProto, isEdited, isDeleted int
	var reactionsJSON string
	err := row.Scan(
		&m.ID, &m.ChatID, &m.Network, &m.SenderID, &m.SenderName, &m.Body, &m.Timestamp, &isFromMe,
		&m.MediaType, &m.MediaMime, &m.MediaPath, &m.MediaDuration, &m.MediaFilename, &hasProto,
		&m.ReplyToID, &m.ReplyToSender, &m.ReplyToBody, &reactionsJSON, &isEdited, &isDeleted,
	)
	if err != nil {
		return nil, err
	}
	m.IsFromMe = isFromMe != 0
	m.HasMediaProto = hasProto != 0
	m.IsEdited = isEdited != 0
	m.IsDeleted = isDeleted != 0
	m.Reactions = unmarshalReactions(reactionsJSON)
	return &m, nil
}

func scanMessageRows(rows *sql.Rows) ([]Message, error) {
	msgs := make([]Message, 0, 50)
	for rows.Next() {
		var m Message
		var isFromMe, hasProto, isEdited, isDeleted int
		var reactionsJSON string
		if err := rows.Scan(
			&m.ID, &m.ChatID, &m.Network, &m.SenderID, &m.SenderName, &m.Body, &m.Timestamp, &isFromMe,
			&m.MediaType, &m.MediaMime, &m.MediaPath, &m.MediaDuration, &m.MediaFilename, &hasProto,
			&m.ReplyToID, &m.ReplyToSender, &m.ReplyToBody, &reactionsJSON, &isEdited, &isDeleted,
		); err != nil {
			return nil, err
		}
		m.IsFromMe = isFromMe != 0
		m.HasMediaProto = hasProto != 0
		m.IsEdited = isEdited != 0
		m.IsDeleted = isDeleted != 0
		m.Reactions = unmarshalReactions(reactionsJSON)
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}
