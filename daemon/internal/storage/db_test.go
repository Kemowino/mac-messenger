package storage

import (
	"path/filepath"
	"testing"
	"time"
)

func TestChatMuteAndGetChat(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	chatID := "12345@g.us"
	err = db.UpsertChat(Chat{
		ID:            chatID,
		Network:       "whatsapp",
		Title:         "Noisy Group",
		IsGroup:       true,
		LastTimestamp: 1000,
	})
	if err != nil {
		t.Fatalf("UpsertChat failed: %v", err)
	}

	if db.IsChatMuted(chatID) {
		t.Fatalf("expected chat to start unmuted")
	}

	// Mute indefinitely (muteUntil = -1)
	if err := db.SetChatMute(chatID, true, -1); err != nil {
		t.Fatalf("SetChatMute indefinite failed: %v", err)
	}
	if !db.IsChatMuted(chatID) {
		t.Fatalf("expected indefinite mute to be active")
	}

	c, err := db.GetChat(chatID)
	if err != nil {
		t.Fatalf("GetChat failed: %v", err)
	}
	if !c.IsMuted || c.Title != "Noisy Group" {
		t.Fatalf("unexpected chat delta: %+v", c)
	}

	// Expired mute timestamp should evaluate to unmuted
	past := time.Now().Unix() - 60
	if err := db.SetChatMute(chatID, true, past); err != nil {
		t.Fatalf("SetChatMute expired failed: %v", err)
	}
	if db.IsChatMuted(chatID) {
		t.Fatalf("expected expired mute timestamp to evaluate false")
	}

	// Future mute timestamp should evaluate to muted
	future := time.Now().Unix() + 3600
	if err := db.SetChatMute(chatID, true, future); err != nil {
		t.Fatalf("SetChatMute future failed: %v", err)
	}
	if !db.IsChatMuted(chatID) {
		t.Fatalf("expected future mute timestamp to evaluate true")
	}

	// Explicit unmute
	if err := db.SetChatMute(chatID, false, 0); err != nil {
		t.Fatalf("SetChatMute unmute failed: %v", err)
	}
	if db.IsChatMuted(chatID) {
		t.Fatalf("expected unmuted chat")
	}
}
