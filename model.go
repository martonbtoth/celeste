package main

import (
	"fmt"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
)

type state int

const (
	stateMenu state = iota
	stateImageInput
	stateLaunching
	stateAttached
	stateLoadingContainers
	stateContainerList
)

type model struct {
	session       ssh.Session
	state         state
	list          list.Model
	containerList list.Model
	imageInput    textinput.Model
	docker        *DockerManager
	width         int
	height        int
	err           error
	containerID   string
	containerIDs  []string
}

type item struct {
	title string
	desc  string
}

func (i item) Title() string       { return i.title }
func (i item) Description() string { return i.desc }
func (i item) FilterValue() string { return i.title }

func newModel(session ssh.Session, width, height int) model {
	items := []list.Item{
		item{title: "Launch New Container", desc: "Start a new coding assistant container"},
		item{title: "List Running Containers", desc: "View all active containers"},
		item{title: "Quit", desc: "Exit Celeste"},
	}

	l := list.New(items, list.NewDefaultDelegate(), width, height-4)
	l.Title = "Celeste - Docker TUI Launcher"
	l.SetShowStatusBar(false)

	ti := textinput.New()
	ti.Placeholder = "e.g., ubuntu:latest, python:3.11"
	ti.Focus()
	ti.CharLimit = 256
	ti.Width = 50

	docker, err := NewDockerManager()
	
	return model{
		session:    session,
		state:      stateMenu,
		list:       l,
		imageInput: ti,
		docker:     docker,
		width:      width,
		height:     height,
		err:        err,
	}
}

type containerLaunchedMsg struct {
	containerID string
	err         error
}

type containerAttachedMsg struct {
	err error
}

type containersListedMsg struct {
	containers   []string
	containerIDs []string
	err          error
}

func (m model) Init() tea.Cmd {
	return nil
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetSize(msg.Width, msg.Height-4)
		return m, nil

	case tea.KeyMsg:
		switch m.state {
		case stateMenu:
			// Handle error dismissal first
			if m.err != nil {
				m.err = nil
				return m, nil
			}
			switch msg.String() {
			case "q", "ctrl+c":
				return m, tea.Quit
			case "enter":
				selected := m.list.SelectedItem().(item)
				switch selected.title {
				case "Launch New Container":
					m.state = stateImageInput
					m.imageInput.Focus()
					return m, textinput.Blink
				case "List Running Containers":
					m.state = stateLoadingContainers
					return m, m.listContainers()
				case "Quit":
					return m, tea.Quit
				}
			}

		case stateImageInput:
			switch msg.String() {
			case "ctrl+c":
				return m, tea.Quit
			case "esc":
				m.state = stateMenu
				return m, nil
			case "enter":
				if m.imageInput.Value() != "" {
					m.state = stateLaunching
					image := m.imageInput.Value()
					return m, m.launchContainer(image)
				}
			}

		case stateContainerList:
			switch msg.String() {
			case "q", "ctrl+c":
				return m, tea.Quit
			case "esc":
				m.state = stateMenu
				return m, nil
			case "enter":
				idx := m.containerList.Index()
				if idx < len(m.containerIDs) {
					m.containerID = m.containerIDs[idx]
					m.state = stateAttached
					m.session.Context().SetValue("containerID", m.containerID)
					return m, tea.Quit
				}
			}

		case stateAttached:
			return m, tea.Quit
		}

	case containerLaunchedMsg:
		if msg.err != nil {
			m.err = msg.err
			m.state = stateMenu
			return m, nil
		}
		m.containerID = msg.containerID
		m.state = stateAttached
		m.session.Context().SetValue("containerID", msg.containerID)
		return m, tea.Quit

	case containersListedMsg:
		if msg.err != nil {
			m.err = msg.err
			m.state = stateMenu
			return m, nil
		}
		if len(msg.containers) == 0 {
			m.err = fmt.Errorf("no running containers found")
			m.state = stateMenu
			return m, nil
		}
		m.containerIDs = msg.containerIDs
		items := make([]list.Item, len(msg.containers))
		for i, c := range msg.containers {
			items[i] = item{title: c, desc: "Attach to this container"}
		}
		m.containerList = list.New(items, list.NewDefaultDelegate(), m.width, m.height-4)
		m.containerList.Title = "Running Containers"
		m.containerList.SetShowStatusBar(false)
		m.state = stateContainerList
		return m, nil
	}

	switch m.state {
	case stateMenu:
		var cmd tea.Cmd
		m.list, cmd = m.list.Update(msg)
		return m, cmd
	case stateImageInput:
		var cmd tea.Cmd
		m.imageInput, cmd = m.imageInput.Update(msg)
		return m, cmd
	case stateContainerList:
		var cmd tea.Cmd
		m.containerList, cmd = m.containerList.Update(msg)
		return m, cmd
	}

	return m, nil
}

func (m model) View() string {
	if m.err != nil {
		return errorStyle.Render(fmt.Sprintf("Error: %v\n\nPress any key to continue...", m.err))
	}

	switch m.state {
	case stateMenu:
		return m.list.View()

	case stateImageInput:
		return lipgloss.JoinVertical(
			lipgloss.Left,
			titleStyle.Render("Launch New Container"),
			"",
			"Docker Image:",
			m.imageInput.View(),
			"",
			helpStyle.Render("enter: launch • esc: back • ctrl+c: quit"),
		)

	case stateLaunching:
		return lipgloss.Place(
			m.width,
			m.height,
			lipgloss.Center,
			lipgloss.Center,
			statusStyle.Render("Launching container..."),
		)

	case stateAttached:
		return lipgloss.Place(
			m.width,
			m.height,
			lipgloss.Center,
			lipgloss.Center,
			statusStyle.Render("Attaching to container..."),
		)

	case stateLoadingContainers:
		return lipgloss.Place(
			m.width,
			m.height,
			lipgloss.Center,
			lipgloss.Center,
			statusStyle.Render("Loading containers..."),
		)

	case stateContainerList:
		return m.containerList.View()
	}

	return ""
}

func (m model) launchContainer(image string) tea.Cmd {
	return func() tea.Msg {
		containerID, err := m.docker.LaunchContainer(image, m.width, m.height)
		return containerLaunchedMsg{containerID: containerID, err: err}
	}
}

func (m model) attachToContainer(containerID string) tea.Cmd {
	return func() tea.Msg {
		err := m.docker.AttachToContainer(m.session, containerID)
		return containerAttachedMsg{err: err}
	}
}

func (m model) listContainers() tea.Cmd {
	return func() tea.Msg {
		containers, containerIDs, err := m.docker.ListContainers()
		return containersListedMsg{containers: containers, containerIDs: containerIDs, err: err}
	}
}

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("205")).
			MarginBottom(1)

	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241"))

	errorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("196")).
			Bold(true).
			Padding(1, 2)

	statusStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("86")).
			Bold(true).
			Padding(1, 2).
			Border(lipgloss.RoundedBorder())
)
