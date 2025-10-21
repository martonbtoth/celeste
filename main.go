package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/wish"
	bm "github.com/charmbracelet/wish/bubbletea"
	lm "github.com/charmbracelet/wish/logging"
	"github.com/charmbracelet/ssh"
)

func teaHandler(session ssh.Session) (tea.Model, []tea.ProgramOption) {
	pty, _, active := session.Pty()
	if !active {
		wish.Fatalln(session, "no active terminal, skipping")
		return nil, nil
	}

	m := newModel(session, pty.Window.Width, pty.Window.Height)
	return m, []tea.ProgramOption{tea.WithAltScreen()}
}

func attachHandler(session ssh.Session) {
	ctx := session.Context()
	if containerID, ok := ctx.Value("containerID").(string); ok {
		docker, err := NewDockerManager()
		if err != nil {
			wish.Println(session, "Error creating docker manager:", err)
			return
		}
		defer docker.Close()

		if err := docker.AttachToContainer(session, containerID); err != nil {
			wish.Println(session, "Error attaching to container:", err)
		}
	}
}

func attachMiddleware() wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(session ssh.Session) {
			next(session)
			attachHandler(session)
		}
	}
}

func main() {
	port := flag.String("port", "2222", "Port to listen on")
	hostKeyPath := flag.String("key", ".ssh/celeste_ed25519", "Path to host key")
	flag.Parse()

	s, err := wish.NewServer(
		wish.WithAddress("0.0.0.0:"+*port),
		wish.WithHostKeyPath(*hostKeyPath),
		wish.WithMiddleware(
			attachMiddleware(),
			bm.Middleware(teaHandler),
			lm.Middleware(),
		),
	)
	if err != nil {
		log.Fatalln(err)
	}

	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	log.Printf("Starting Celeste SSH server on port %s", *port)
	go func() {
		if err = s.ListenAndServe(); err != nil {
			log.Fatalln(err)
		}
	}()

	<-done
	log.Println("Stopping SSH server")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		log.Fatalln(err)
	}
}
