package ipc

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"net"
	"os"
	"sync"
)

var bufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 2048))
	},
}

func encodeEventLine(evt Event) ([]byte, error) {
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(evt) // appends '\n' automatically
	if err != nil {
		bufPool.Put(buf)
		return nil, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	if buf.Cap() <= 64*1024 {
		bufPool.Put(buf)
	}
	return out, nil
}

type Request struct {
	Cmd          string `json:"cmd"`
	Network      string `json:"network,omitempty"`
	ChatID       string `json:"chat_id,omitempty"`
	MsgID        string `json:"msg_id,omitempty"`
	Text         string `json:"text,omitempty"`
	Query        string `json:"query,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
	ReplyToID    string `json:"reply_to_id,omitempty"`
	Emoji        string `json:"emoji,omitempty"`
	IsVoice      bool   `json:"is_voice,omitempty"`
	BeforeTS     int64  `json:"before_ts,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Archived     bool   `json:"archived,omitempty"`
	Muted        bool   `json:"muted,omitempty"`
	UIVisible    *bool  `json:"ui_visible,omitempty"`
	ActiveChatID string `json:"active_chat_id,omitempty"`
	APIID        int    `json:"api_id,omitempty"`
	APIHash      string `json:"api_hash,omitempty"`
	Password     string `json:"password,omitempty"`
}

type Event struct {
	Type          string `json:"type"`
	Network       string `json:"network,omitempty"`
	Status        string `json:"status,omitempty"`
	Code          string `json:"code,omitempty"`
	Error         string `json:"error,omitempty"`
	ChatID        string `json:"chat_id,omitempty"`
	ChatName      string `json:"chat_name,omitempty"`
	SenderName    string `json:"sender_name,omitempty"`
	Body          string `json:"body,omitempty"`
	MsgID         string `json:"msg_id,omitempty"`
	MediaPath     string `json:"media_path,omitempty"`
	MediaType     string `json:"media_type,omitempty"`
	AvatarPath    string `json:"avatar_path,omitempty"`
	APIID         int    `json:"api_id,omitempty"`
	APIHash       string `json:"api_hash,omitempty"`
	HasMore       bool   `json:"has_more,omitempty"`
	Chat          any    `json:"chat,omitempty"`
	Chats         any    `json:"chats,omitempty"`
	Contacts      any    `json:"contacts,omitempty"`
	Messages      any    `json:"messages,omitempty"`
	Message       any    `json:"message,omitempty"`
	SearchResults any    `json:"search_results,omitempty"`
}

type Handler func(conn *ClientConn, req Request)

type ClientConn struct {
	conn         net.Conn
	mu           sync.Mutex
	uiVisible    bool
	activeChatID string
}

func (c *ClientConn) SetUIState(visible bool, activeChatID string) {
	c.mu.Lock()
	c.uiVisible = visible
	if !visible {
		c.activeChatID = ""
	} else {
		c.activeChatID = activeChatID
	}
	c.mu.Unlock()
}

func (c *ClientConn) IsUIVisible() bool {
	c.mu.Lock()
	v := c.uiVisible
	c.mu.Unlock()
	return v
}

func (c *ClientConn) IsViewingChat(chatID string) bool {
	c.mu.Lock()
	v := c.uiVisible && c.activeChatID == chatID
	c.mu.Unlock()
	return v
}

func (c *ClientConn) Send(evt Event) error {
	data, err := encodeEventLine(evt)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.conn.Write(data)
	return err
}

type Server struct {
	sockPath  string
	ln        net.Listener
	mu        sync.RWMutex
	clients   map[*ClientConn]struct{}
	onRequest Handler
	onConnect func(c *ClientConn)
}

func NewServer(sockPath string, onConnect func(c *ClientConn), onRequest Handler) (*Server, error) {
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(sockPath, 0600)

	return &Server{
		sockPath:  sockPath,
		ln:        ln,
		clients:   make(map[*ClientConn]struct{}),
		onConnect: onConnect,
		onRequest: onRequest,
	}, nil
}

func (s *Server) Serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		client := &ClientConn{conn: conn, uiVisible: true}
		s.mu.Lock()
		s.clients[client] = struct{}{}
		s.mu.Unlock()

		if s.onConnect != nil {
			go s.onConnect(client)
		}
		go s.readLoop(client)
	}
}

func (s *Server) readLoop(client *ClientConn) {
	defer func() {
		s.mu.Lock()
		delete(s.clients, client)
		s.mu.Unlock()
		_ = client.conn.Close()
	}()

	scanner := bufio.NewScanner(client.conn)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			log.Printf("ipc: bad json: %v", err)
			continue
		}
		if s.onRequest != nil {
			s.onRequest(client, req)
		}
	}
}

func (s *Server) Broadcast(evt Event) {
	s.broadcastFiltered(evt, nil)
}

func (s *Server) BroadcastToVisible(evt Event) {
	s.broadcastFiltered(evt, func(c *ClientConn) bool {
		return c.IsUIVisible()
	})
}

func (s *Server) BroadcastToChat(chatID string, evt Event) {
	s.broadcastFiltered(evt, func(c *ClientConn) bool {
		return c.IsViewingChat(chatID)
	})
}

func (s *Server) broadcastFiltered(evt Event, filter func(*ClientConn) bool) {
	s.mu.RLock()
	targets := make([]*ClientConn, 0, len(s.clients))
	for c := range s.clients {
		if filter == nil || filter(c) {
			targets = append(targets, c)
		}
	}
	s.mu.RUnlock()

	if len(targets) == 0 {
		return
	}

	data, err := encodeEventLine(evt)
	if err != nil {
		return
	}

	for _, c := range targets {
		c.mu.Lock()
		_, err := c.conn.Write(data)
		c.mu.Unlock()
		if err != nil {
			_ = c.conn.Close()
		}
	}
}

func (s *Server) ClientCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.clients)
}

func (s *Server) VisibleClientCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for c := range s.clients {
		if c.IsUIVisible() {
			n++
		}
	}
	return n
}

func (s *Server) IsChatOpenInVisibleUI(chatID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for c := range s.clients {
		if c.IsViewingChat(chatID) {
			return true
		}
	}
	return false
}

func (s *Server) Close() {
	_ = s.ln.Close()
	_ = os.Remove(s.sockPath)
}
