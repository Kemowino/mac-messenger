package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

type Chat struct {
	ID            string `json:"id"`
	Network       string `json:"network"`
	Title         string `json:"title"`
	IsGroup       bool   `json:"is_group"`
	LastMessage   string `json:"last_message"`
	LastTimestamp int64  `json:"last_timestamp"`
	UnreadCount   int    `json:"unread_count"`
}

type Message struct {
	ID         string `json:"id"`
	ChatID     string `json:"chat_id"`
	Network    string `json:"network"`
	SenderID   string `json:"sender_id"`
	SenderName string `json:"sender_name"`
	Body       string `json:"body"`
	Timestamp  int64  `json:"timestamp"`
	IsFromMe   bool   `json:"is_from_me"`
}

type Store struct {
	db *sql.DB
	mu sync.Mutex
}

func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Single connection eliminates SQLITE_BUSY contention and minimizes memory overhead.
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

	CREATE TABLE IF NOT EXISTS chats (
		id TEXT PRIMARY KEY,
		network TEXT NOT NULL,
		title TEXT NOT NULL,
		is_group INTEGER NOT NULL DEFAULT 0,
		last_message TEXT NOT NULL DEFAULT '',
		last_timestamp INTEGER NOT NULL DEFAULT 0,
		unread_count INTEGER NOT NULL DEFAULT 0
	);

	CREATE INDEX IF NOT EXISTS idx_chats_sort ON chats(last_timestamp DESC);

	CREATE TABLE IF NOT EXISTS messages (
		id TEXT NOT NULL,
		chat_id TEXT NOT NULL,
		network TEXT NOT NULL,
		sender_id TEXT NOT NULL,
		sender_name TEXT NOT NULL,
		body TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		is_from_me INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (network, id),
		FOREIGN KEY (chat_id) REFERENCES chats(id) ON DELETE CASCADE
	);

	CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_id, timestamp DESC);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *Store) UpsertChat(c Chat) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	isGroup := 0
	if c.IsGroup {
		isGroup = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO chats (id, network, title, is_group, last_message, last_timestamp, unread_count)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = CASE WHEN excluded.title != '' AND (chats.title = '' OR chats.title = chats.id) THEN excluded.title ELSE chats.title END,
			is_group = excluded.is_group
	`, c.ID, c.Network, c.Title, isGroup, c.LastMessage, c.LastTimestamp, c.UnreadCount)
	return err
}

func (s *Store) UpdateChatTitle(chatID, title string) error {
	if strings.TrimSpace(title) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET title = ? WHERE id = ?`, title, chatID)
	return err
}

// InsertMessage stores a message idempotently and updates chat preview metadata.
// Returns true if this was a newly inserted message.
func (s *Store) InsertMessage(m Message, incrementUnread bool) (bool, error) {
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

	isFromMe := 0
	if m.IsFromMe {
		isFromMe = 1
	}

	// Ensure parent chat row exists
	fallbackTitle := m.SenderName
	if fallbackTitle == "" || m.IsFromMe {
		fallbackTitle = m.ChatID
	}
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO chats (id, network, title, is_group, last_message, last_timestamp, unread_count)
		VALUES (?, ?, ?, 0, '', 0, 0)
	`, m.ChatID, m.Network, fallbackTitle); err != nil {
		return false, err
	}

	res, err := tx.Exec(`
		INSERT OR IGNORE INTO messages (id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, m.ID, m.ChatID, m.Network, m.SenderID, m.SenderName, m.Body, m.Timestamp, isFromMe)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	inserted := affected > 0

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
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	tx = nil
	return inserted, nil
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
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT id, network, title, is_group, last_message, last_timestamp, unread_count
		FROM chats
		WHERE last_timestamp > 0 OR last_message != ''
		ORDER BY last_timestamp DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	chats := make([]Chat, 0, 64)
	for rows.Next() {
		var c Chat
		var isGroup int
		if err := rows.Scan(&c.ID, &c.Network, &c.Title, &isGroup, &c.LastMessage, &c.LastTimestamp, &c.UnreadCount); err != nil {
			return nil, err
		}
		c.IsGroup = isGroup != 0
		chats = append(chats, c)
	}
	return chats, rows.Err()
}

func (s *Store) ListMessages(chatID string, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 150
	}
	rows, err := s.db.Query(`
		SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me
		FROM (
			SELECT id, chat_id, network, sender_id, sender_name, body, timestamp, is_from_me
			FROM messages
			WHERE chat_id = ?
			ORDER BY timestamp DESC
			LIMIT ?
		)
		ORDER BY timestamp ASC
	`, chatID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	msgs := make([]Message, 0, 64)
	for rows.Next() {
		var m Message
		var isFromMe int
		if err := rows.Scan(&m.ID, &m.ChatID, &m.Network, &m.SenderID, &m.SenderName, &m.Body, &m.Timestamp, &isFromMe); err != nil {
			return nil, err
		}
		m.IsFromMe = isFromMe != 0
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}
