# Celeste

A wish-based SSH application for launching TUI-based coding assistants in Docker containers with persistent terminal sessions.

## Features

- **SSH server with interactive TUI menu**
- **Launch Docker containers with custom images**
- **Persistent terminal sessions** - Sessions survive SSH disconnects and can be reattached
- **Session multiplexing** - Multiple users can attach to the same container session
- **Detach keys (Ctrl+P, Ctrl+Q)** - Detach from container without ending SSH session
- **VT indicators** - See which containers have active persistent sessions
- **Clean, minimal interface**

## Usage

1. Build the application:
```bash
go build -o celeste
```

2. Run the SSH server:
```bash
./celeste
```

3. Connect via SSH:
```bash
ssh localhost -p 2222
```

4. Use the interactive menu to:
   - **Launch New Container**: Start a container and auto-attach to its persistent session
   - **List Running Containers**: View containers (those with `[VT]` have persistent sessions)
   - **Detach**: Press `Ctrl+P` then `Ctrl+Q` to detach and return to menu
   - **Reattach**: Select a container from the list to reattach to its persistent session

## Persistent Sessions

Each Docker container gets a persistent terminal session that:
- Survives SSH disconnects
- Can be reattached from the same or different SSH connection
- Allows multiple simultaneous viewers (shared session)
- Continues running in the background when detached

### Detach Keys
Press `Ctrl+P` followed by `Ctrl+Q` to detach from a container session without ending it.

## Requirements

- Go 1.24+
- Docker daemon running
- SSH client

## Configuration

- `--port`: SSH server port (default: 2222)
- `--key`: Path to SSH host key (default: .ssh/celeste_ed25519)

The host key will be generated automatically on first run if it doesn't exist.

## Architecture

```
SSH Session <-> Session Multiplexer <-> Docker Container
```

The session multiplexer acts as a proxy, allowing multiple SSH clients to attach to a single Docker exec session while maintaining persistent state.
