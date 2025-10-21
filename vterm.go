package main

import (
	"context"
	"fmt"
	"io"
	"log"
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
	done         chan struct{} // Closed when the container exec terminates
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
		done:        make(chan struct{}),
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
		close(session.done) // Signal all clients that the session is done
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

	// Channel to signal when output reading is done
	outputDone := make(chan struct{})

	// Broadcast container output to all connected clients
	go func() {
		defer close(outputDone)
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

	// Monitor exec status to detect when bash exits
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-outputDone:
				// Output stream closed, exec likely finished
				// Cancel context to trigger cleanup
				session.cancel()
				return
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
		outputBuf := make([]byte, 4096)
		pendingCtrlP := false
		pendingCSICtrlP := false // For ESC[112;5u (Kitty keyboard protocol)
		csiBuffer := make([]byte, 0, 16)

		for {
			n, err := reader.Read(buf)
			if err != nil {
				close(client.done)
				return
			}

			// DEBUG: Log received bytes
			log.Printf("[DEBUG] Received %d bytes: %v (pendingCtrlP=%v, pendingCSICtrlP=%v)", n, buf[:n], pendingCtrlP, pendingCSICtrlP)

			// Filter out detach sequence and forward the rest
			writePos := 0
			for i := 0; i < n; i++ {
				currentByte := buf[i]

				// Check for CSI u sequence completion (ESC[113;5u = Ctrl+Q after Ctrl+P)
				if pendingCSICtrlP {
					csiBuffer = append(csiBuffer, currentByte)
					// Check if we have ESC[113;5u (Ctrl+Q in CSI u format)
					if len(csiBuffer) >= 8 && currentByte == 'u' {
						csiSeq := string(csiBuffer)
						if csiSeq == "\x1b[113;5u" {
							// Detach sequence detected (CSI u format)!
							log.Printf("[DEBUG] DETACH SEQUENCE DETECTED (CSI u format)!")
							if writePos > 0 {
								session.toContainer.Write(outputBuf[:writePos])
							}
							close(detached)
							return
						}
						// Not the detach sequence, forward the buffered CSI sequence
						copy(outputBuf[writePos:], csiBuffer)
						writePos += len(csiBuffer)
						pendingCSICtrlP = false
						csiBuffer = csiBuffer[:0]
						continue
					}
					// If buffer gets too long without matching, forward it
					if len(csiBuffer) > 10 {
						copy(outputBuf[writePos:], csiBuffer)
						writePos += len(csiBuffer)
						pendingCSICtrlP = false
						csiBuffer = csiBuffer[:0]
					}
					continue
				}

				// Check for raw Ctrl+P followed by raw Ctrl+Q (legacy format)
				if pendingCtrlP && currentByte == 17 {
					// Detach sequence detected (raw format)!
					log.Printf("[DEBUG] DETACH SEQUENCE DETECTED (raw format)!")
					if writePos > 0 {
						session.toContainer.Write(outputBuf[:writePos])
					}
					close(detached)
					return
				}

				// If we had a pending Ctrl+P but current byte isn't Ctrl+Q,
				// we need to forward the Ctrl+P now
				if pendingCtrlP {
					outputBuf[writePos] = 16 // Forward the pending Ctrl+P
					writePos++
					pendingCtrlP = false
				}

				// Check if current byte is raw Ctrl+P (potential start of detach)
				if currentByte == 16 {
					// Don't forward yet, wait to see if next byte is Ctrl+Q
					pendingCtrlP = true
					continue
				}

				// Check for CSI u sequence start (ESC[112;5u = Ctrl+P in Kitty protocol)
				if currentByte == 27 && i+7 < n {
					// Check if we have ESC[112;5u (Ctrl+P in CSI u format)
					potentialSeq := string(buf[i : i+8])
					if potentialSeq == "\x1b[112;5u" {
						// Start looking for Ctrl+Q
						pendingCSICtrlP = true
						csiBuffer = csiBuffer[:0]
						i += 7 // Skip the rest of this sequence
						continue
					}
				}

				// Forward this byte
				outputBuf[writePos] = currentByte
				writePos++
			}

			// Forward all accumulated bytes (excluding any pending Ctrl+P)
			if session.toContainer != nil && writePos > 0 {
				session.toContainer.Write(outputBuf[:writePos])
			}

			// Note: pendingCtrlP and pendingCSICtrlP persist across iterations to handle
			// the case where Ctrl+P and Ctrl+Q arrive in separate reads
		}
	}()

	// Wait for disconnect, detach, or session termination
	select {
	case <-client.done:
		return nil
	case <-detached:
		return nil
	case <-session.done:
		// Container exec has terminated, clean exit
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
