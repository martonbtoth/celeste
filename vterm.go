package main

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// VTermManager manages persistent virtual terminals for containers
type VTermManager struct {
	sessions map[string]*SessionMultiplexer
	mu       sync.RWMutex
	docker   *client.Client
}

// SessionMultiplexer multiplexes a single Docker container session to multiple SSH clients
type SessionMultiplexer struct {
	containerID  string
	execID       string // Docker exec ID for resize operations
	cancel       context.CancelFunc
	mu           sync.RWMutex
	clients      map[int]*Client
	nextClientID int
	toContainer  io.Writer
	scrollback   []byte // Circular buffer for recent output
	scrollbackMu sync.Mutex
}

// Client represents a connected SSH client
type Client struct {
	id     int
	reader io.Reader
	writer io.Writer
	done   chan struct{}
}

var globalVTermManager *VTermManager
var vtmOnce sync.Once

// GetVTermManager returns the global VTermManager singleton
func GetVTermManager() (*VTermManager, error) {
	var err error
	vtmOnce.Do(func() {
		cli, e := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
		if e != nil {
			err = fmt.Errorf("failed to create docker client: %w", e)
			return
		}
		globalVTermManager = &VTermManager{
			sessions: make(map[string]*SessionMultiplexer),
			docker:   cli,
		}
	})
	return globalVTermManager, err
}

// CreateVTerm creates a new session multiplexer for a container
func (m *VTermManager) CreateVTerm(containerID string, width, height int) (*SessionMultiplexer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if session already exists for this container
	if session, exists := m.sessions[containerID]; exists {
		return session, nil
	}

	// Create context for cancellation
	ctx, cancel := context.WithCancel(context.Background())

	session := &SessionMultiplexer{
		containerID: containerID,
		cancel:      cancel,
		clients:     make(map[int]*Client),
	}

	m.sessions[containerID] = session

	// Start the goroutine that connects the container
	go m.runContainerSession(ctx, session, width, height)

	return session, nil
}

// runContainerSession manages the container exec session
func (m *VTermManager) runContainerSession(ctx context.Context, session *SessionMultiplexer, width, height int) {
	defer func() {
		m.mu.Lock()
		delete(m.sessions, session.containerID)
		m.mu.Unlock()
	}()

	// Create exec in the container
	execConfig := types.ExecConfig{
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          true,
		Cmd:          []string{"/bin/bash"},
	}

	execResp, err := m.docker.ContainerExecCreate(ctx, session.containerID, execConfig)
	if err != nil {
		return
	}

	// Store exec ID for resize operations
	session.execID = execResp.ID

	attachResp, err := m.docker.ContainerExecAttach(ctx, execResp.ID, types.ExecStartCheck{
		Tty: true,
	})
	if err != nil {
		return
	}
	defer attachResp.Close()

	// Set initial terminal size
	m.docker.ContainerExecResize(ctx, execResp.ID, container.ResizeOptions{
		Height: uint(height),
		Width:  uint(width),
	})

	// Store the writer to container
	session.toContainer = attachResp.Conn

	// Broadcast container output to all connected clients
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := attachResp.Reader.Read(buf)
			if err != nil {
				return
			}
			if n > 0 {
				session.broadcast(buf[:n])
			}
		}
	}()

	<-ctx.Done()
}

// broadcast sends data to all connected clients
func (s *SessionMultiplexer) broadcast(data []byte) {
	// Add to scrollback buffer (keep last 64KB)
	s.scrollbackMu.Lock()
	s.scrollback = append(s.scrollback, data...)
	if len(s.scrollback) > 65536 {
		s.scrollback = s.scrollback[len(s.scrollback)-65536:]
	}
	s.scrollbackMu.Unlock()

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, client := range s.clients {
		client.writer.Write(data)
	}
}

// GetVTerm retrieves an existing session for a container
func (m *VTermManager) GetVTerm(containerID string) (*SessionMultiplexer, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, exists := m.sessions[containerID]
	return session, exists
}

// AttachSession attaches an SSH session to a container session
func (m *VTermManager) AttachSession(containerID string, reader io.Reader, writer io.Writer, width, height int) error {
	session, exists := m.GetVTerm(containerID)
	if !exists {
		return fmt.Errorf("no session found for container %s", containerID)
	}

	// Send terminal initialization sequences
	// Reset terminal state and clear screen
	writer.Write([]byte("\033c"))           // Full reset (RIS)
	writer.Write([]byte("\033[?1049h"))     // Save screen and switch to alt screen
	writer.Write([]byte("\033[2J\033[H"))   // Clear screen and move to home

	// Send scrollback buffer to show recent context
	session.scrollbackMu.Lock()
	if len(session.scrollback) > 0 {
		// Send last portion of scrollback (e.g., last 16KB)
		start := 0
		if len(session.scrollback) > 16384 {
			start = len(session.scrollback) - 16384
		}
		writer.Write(session.scrollback[start:])
	}
	session.scrollbackMu.Unlock()

	// Register this client
	session.mu.Lock()
	clientID := session.nextClientID
	session.nextClientID++
	client := &Client{
		id:     clientID,
		reader: reader,
		writer: writer,
		done:   make(chan struct{}),
	}
	session.clients[clientID] = client
	session.mu.Unlock()

	// Cleanup on exit
	defer func() {
		session.mu.Lock()
		delete(session.clients, clientID)
		session.mu.Unlock()

		// Send terminal cleanup sequences on detach
		writer.Write([]byte("\033[?1049l"))   // Restore screen
		writer.Write([]byte("\033[2J\033[H")) // Clear screen
		writer.Write([]byte("\033[0m"))       // Reset all attributes
	}()

	// Read from SSH client and forward to container
	detached := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		lastByte := byte(0)

		for {
			n, err := reader.Read(buf)
			if err != nil {
				close(client.done)
				return
			}

			// Check for detach sequence (Ctrl+P followed by Ctrl+Q: bytes 16, 17)
			for i := 0; i < n; i++ {
				if lastByte == 16 && buf[i] == 17 {
					// Don't send the detach sequence to container
					if i > 1 {
						session.toContainer.Write(buf[:i-1])
					}
					close(detached)
					return
				}
				lastByte = buf[i]
			}

			// Forward input to container
			if session.toContainer != nil {
				session.toContainer.Write(buf[:n])
			}
		}
	}()

	// Wait for disconnect or detach
	select {
	case <-client.done:
		return nil
	case <-detached:
		return nil
	}
}

// Resize resizes a container session
func (m *VTermManager) Resize(containerID string, width, height int) error {
	session, exists := m.GetVTerm(containerID)
	if !exists {
		return fmt.Errorf("no session found for container %s", containerID)
	}

	if session.execID == "" {
		return fmt.Errorf("exec ID not available for container %s", containerID)
	}

	ctx := context.Background()
	return m.docker.ContainerExecResize(ctx, session.execID, container.ResizeOptions{
		Height: uint(height),
		Width:  uint(width),
	})
}

// Cleanup removes a session for a container
func (m *VTermManager) Cleanup(containerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if session, exists := m.sessions[containerID]; exists {
		session.cancel()
		delete(m.sessions, containerID)
	}
}

// ListVTerms returns a list of container IDs with active sessions
func (m *VTermManager) ListVTerms() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	return ids
}
