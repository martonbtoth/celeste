package main

import (
	"context"
	"fmt"
	"io"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"
	"github.com/charmbracelet/ssh"
)

type DockerManager struct {
	client      *client.Client
	vtermManager *VTermManager
}

func NewDockerManager() (*DockerManager, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("failed to create docker client: %w", err)
	}

	vtm, err := GetVTermManager()
	if err != nil {
		return nil, fmt.Errorf("failed to get vterm manager: %w", err)
	}

	return &DockerManager{
		client:      cli,
		vtermManager: vtm,
	}, nil
}

func (d *DockerManager) LaunchContainer(imageName string, width, height int) (string, error) {
	ctx := context.Background()

	// Check if image exists locally first
	_, _, err := d.client.ImageInspectWithRaw(ctx, imageName)
	if err != nil {
		// Image not found locally, try to pull it
		reader, err := d.client.ImagePull(ctx, imageName, image.PullOptions{})
		if err != nil {
			return "", fmt.Errorf("failed to pull image: %w", err)
		}
		defer reader.Close()
		io.Copy(io.Discard, reader)
	}

	config := &container.Config{
		Image:        imageName,
		Tty:          true,
		OpenStdin:    true,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          []string{"/bin/bash"},
	}

	hostConfig := &container.HostConfig{}

	resp, err := d.client.ContainerCreate(ctx, config, hostConfig, nil, nil, "")
	if err != nil {
		return "", fmt.Errorf("failed to create container: %w", err)
	}

	if err := d.client.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	// Create a virtual terminal for this container
	_, err = d.vtermManager.CreateVTerm(resp.ID, width, height)
	if err != nil {
		return "", fmt.Errorf("failed to create virtual terminal: %w", err)
	}

	return resp.ID, nil
}

func (d *DockerManager) AttachToContainer(session ssh.Session, containerID string) error {
	pty, winCh, _ := session.Pty()

	// Handle window resize events
	go func() {
		for win := range winCh {
			d.vtermManager.Resize(containerID, int(win.Width), int(win.Height))
		}
	}()

	// Attach the session to the virtual terminal
	err := d.vtermManager.AttachSession(
		containerID,
		session,
		session,
		int(pty.Window.Width),
		int(pty.Window.Height),
	)

	if err != nil {
		return fmt.Errorf("failed to attach to virtual terminal: %w", err)
	}

	return nil
}

func (d *DockerManager) ListContainers() ([]string, []string, error) {
	ctx := context.Background()
	containers, err := d.client.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list containers: %w", err)
	}

	vtContainers := d.vtermManager.ListVTerms()
	vtMap := make(map[string]bool)
	for _, id := range vtContainers {
		vtMap[id] = true
	}

	var result []string
	var ids []string
	for _, c := range containers {
		// Only include containers that have a session multiplexer attached
		if !vtMap[c.ID] {
			continue
		}

		name := c.Names[0]
		if len(name) > 0 && name[0] == '/' {
			name = name[1:]
		}

		result = append(result, fmt.Sprintf("%s (%s)", name, c.ID[:12]))
		ids = append(ids, c.ID)
	}
	return result, ids, nil
}

func (d *DockerManager) Close() error {
	return d.client.Close()
}
