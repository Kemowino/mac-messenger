package ipc

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestAppNapVisibilityGating(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "test.sock")
	srv, err := NewServer(sock, nil, nil)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Close()
	go srv.Serve()

	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer conn.Close()

	// Wait briefly for Accept to register client
	deadline := time.Now().Add(time.Second)
	for srv.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.VisibleClientCount() != 1 {
		t.Fatalf("expected 1 visible client, got %d", srv.VisibleClientCount())
	}

	// Put client into hidden App Nap state
	srv.mu.RLock()
	for c := range srv.clients {
		c.SetUIState(false, "")
	}
	srv.mu.RUnlock()

	if srv.VisibleClientCount() != 0 {
		t.Fatalf("expected 0 visible clients after hiding")
	}

	// BroadcastToVisible MUST NOT wake the hidden client socket
	srv.BroadcastToVisible(Event{Type: "chat_updated", ChatID: "123@s.whatsapp.net"})

	// Broadcast (urgent notify) MUST arrive
	srv.Broadcast(Event{Type: "notify", ChatID: "123@s.whatsapp.net", Body: "hello"})

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		t.Fatalf("expected urgent notify event")
	}
	var got Event
	if err := json.Unmarshal(scanner.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if got.Type != "notify" {
		t.Fatalf("expected only 'notify' while hidden, got %q (chat_updated leaked!)", got.Type)
	}
}
