package storage

import (
	"path/filepath"
	"testing"
	"time"
)

func TestPhase234StorageFeatures(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	chatID := "12345@g.us"
	if err := db.UpsertChat(Chat{ID: chatID, Network: "whatsapp", Title: "Study Group", IsGroup: true, LastTimestamp: 100}); err != nil {
		t.Fatalf("UpsertChat failed: %v", err)
	}

	// 1. Negative avatar caching
	if !db.ShouldCheckAvatar(chatID, 7*86400) {
		t.Fatalf("expected fresh chat to check avatar")
	}
	db.MarkAvatarChecked(chatID)
	if db.ShouldCheckAvatar(chatID, 7*86400) {
		t.Fatalf("expected recently checked missing avatar to be negative-cached")
	}

	// 2. Batch contact upsert
	err = db.UpsertContactsBatch([]ContactBatchItem{
		{JID: "111@s.whatsapp.net", Network: "whatsapp", Phone: "+111", FullName: "Alice"},
		{JID: "222@s.whatsapp.net", Network: "whatsapp", Phone: "+222", FullName: "Bob"},
	})
	if err != nil {
		t.Fatalf("UpsertContactsBatch failed: %v", err)
	}
	contacts, err := db.ListContacts(50)
	if err != nil || len(contacts) != 2 {
		t.Fatalf("expected 2 contacts, got %d (err=%v)", len(contacts), err)
	}

	// 3. Batch message insert + pagination
	batch := make([]MessageBatchItem, 0, 5)
	for i := 1; i <= 5; i++ {
		batch = append(batch, MessageBatchItem{
			Msg: Message{
				ID:         "m" + string(rune('0'+i)),
				ChatID:     chatID,
				Network:    "whatsapp",
				SenderID:   "111@s.whatsapp.net",
				SenderName: "Alice",
				Body:       "Hello cardiology lecture " + string(rune('0'+i)),
				Timestamp:  int64(1000 + i*10),
			},
		})
	}
	n, err := db.InsertMessagesBatch(batch)
	if err != nil || n != 5 {
		t.Fatalf("expected 5 batch messages inserted, got %d (err=%v)", n, err)
	}

	page1, err := db.ListMessagesPage(chatID, 0, 2)
	if err != nil || len(page1) != 2 || page1[0].ID != "m4" || page1[1].ID != "m5" {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	page2, err := db.ListMessagesPage(chatID, page1[0].Timestamp, 2)
	if err != nil || len(page2) != 2 || page2[0].ID != "m2" || page2[1].ID != "m3" {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	// 4. FTS5 search
	hits, err := db.SearchMessages("cardiology", "all", 20)
	if err != nil || len(hits) != 5 {
		t.Fatalf("expected 5 search hits, got %d (err=%v)", len(hits), err)
	}

	// 5. Reactions, Edit & Delete
	updated, err := db.SetReaction("whatsapp", "m5", "me", "🔥")
	if err != nil || updated.Reactions["me"] != "🔥" {
		t.Fatalf("SetReaction failed: %+v err=%v", updated, err)
	}
	edited, err := db.EditMessageBody("whatsapp", "m5", "Updated neurology notes")
	if err != nil || !edited.IsEdited || edited.Body != "Updated neurology notes" {
		t.Fatalf("EditMessageBody failed: %+v err=%v", edited, err)
	}
	hitsNeuro, err := db.SearchMessages("neurology", "whatsapp", 10)
	if err != nil || len(hitsNeuro) != 1 {
		t.Fatalf("expected FTS5 index updated on edit, got %d", len(hitsNeuro))
	}
	deleted, err := db.MarkMessageDeleted("whatsapp", "m5")
	if err != nil || !deleted.IsDeleted {
		t.Fatalf("MarkMessageDeleted failed: %+v err=%v", deleted, err)
	}

	// 6. Mute expiration check
	_ = db.SetChatMute(chatID, true, time.Now().Unix()+600)
	if !db.IsChatMuted(chatID) {
		t.Fatalf("expected muted chat")
	}
}
