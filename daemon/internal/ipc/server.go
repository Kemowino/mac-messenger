package ipc

import (
	"bufio"
	"encoding/json"
	"log"
	"net"
	"os"
	"sync"
)

type Request struct {
	Cmd      string `json:"cmd"`
	Network  string `json:"network,omitempty"`
	ChatID   string `json:"chat_id,omitempty"`
	MsgID    string `json:"msg_id,omitempty"`
	Text     string `json:"text,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	APIID    int    `json:"api_id,omitempty"`
	APIHash  string `json:"api_hash,omitempty"`
	Password string `json:"password,omitempty"`
}

type Event struct {
	Type       string `json:"type"`
	Network    string `json:"network,omitempty"`
	Status     string `json:"status,omitempty"`
	Code       string `json:"code,omitempty"`
	Error      string `json:"error,omitempty"`
	ChatID     string `json:"chat_id,omitempty"`
	ChatName   string `json:"chat_name,omitempty"`
	MsgID      string `json:"msg_id,omitempty"`
	MediaPath  string `json:"media_path,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	AvatarPath string `json:"avatar_path,omitempty"`
	APIID      int    `json:"api_id,omitempty"`
	APIHash    string `json:"api_hash,omitempty"`
	Chats      any    `json:"chats,omitempty"`
	Contacts   any    `json:"contacts,omitempty"`
	Messages   any    `json:"messages,omitempty"`
	Message    any    `json:"message,omitempty"`
}

type Handler func(conn *ClientConn, req Request)

type ClientConn struct {
	conn net.Conn
	mu   sync.Mutex
}

func (c *ClientConn) Send(evt Event) error {
	data, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	data = append(data, '\n')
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
		client := &ClientConn{conn: conn}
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
	data, err := json.Marshal(evt)
	if err != nil {
		return
	}
	data = append(data, '\n')

	s.mu.RLock()
	targets := make([]*ClientConn, 0, len(s.clients))
	for c := range s.clients {
		targets = append(targets, c)
	}
	s.mu.RUnlock()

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

func (s *Server) Close() {
	_ = s.ln.Close()
	_ = os.Remove(s.sockPath)
}
