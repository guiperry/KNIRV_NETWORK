# KNIRV Client

KNIRV Client is the desktop entry point for KNIRV. It opens the desktop application first; it does **not** download, pull, or start a KNIRVSERVER image on launch. The previous image installer is retained inside the client as an optional, entitlement-gated path.

The desktop application lets a user:

- Download or update the KNIRV CLI using the official `@knirv/cli` npm installer.
- Open a successfully installed CLI in a terminal.
- Connect the desktop to the KNIRV Controller mobile app through a short-lived QR code.
- Register this computer as an OS-side DVE, synchronize its wallet-backed badges, and pair a locally approved host shell with the Controller.
- Open the CLI's authenticated one-time QR pairing flow when the Controller should attach to its supervisor session.
- Open a running KNIRVSERVER frontend using the appropriate port for the user's mode.
- Install a KNIRVSERVER locally or remotely only when the Controller-provided mode is Enterprise or Investor.

## Start the desktop client

Run the client with no command:

```bash
./knirv-client
```

The window opens before any server operation. It shows the resolved user mode, CLI state, controller-pairing action, server link, and the optional installer action.

`monitor` remains an alias for `desktop` so existing launcher integrations continue to open the desktop application.

## Controller and CLI pairing

1. Start KNIRV Client. It immediately creates a short-lived desktop QR code.
2. Scan it with the authenticated KNIRV Controller mobile app. The Controller approves the login through its active gateway, and the desktop stores the resulting gateway-issued session with user-only file permissions.
3. Select **Download / Update CLI** if the CLI is not already installed. This runs the official platform-aware installer:

   ```bash
   npm install -g @knirv/cli
   ```

4. Select **Pair Controller with CLI** when you want mobile control of the CLI. The client starts `knirv supervisor pair` in a terminal using the saved Controller session; no user-controlled environment variable is required.
5. Scan that CLI QR with the KNIRV Controller mobile app's Scanner. The Controller verifies and claims the existing `cli_supervisor_pairing` payload before joining the session.

Once paired, the mobile Controller can attach to the CLI supervisor session and send authorized CLI commands on demand. Pairing expires if it is not claimed promptly; start a fresh pairing rather than reusing an old QR.

## Controller host pairing and OS badges

**Pair Controller with Host** is the OS counterpart to the browser bridge. It registers this desktop as a software DVE, retrieves the authenticated wallet's DVE badges from the same Controller gateway, and advertises only the capabilities from badges enabled in the client. The badge list refreshes every five minutes; use **Refresh Host Badges** to update it immediately, or toggle a badge locally to remove or restore its contributed capabilities.

**Model bridge** exposes this desktop's already-authenticated provider CLI sessions on loopback. It runs in KNIRVCLI, not in this client: the client starts `knirv proxy start` as a detached child, reads its status lines, and calls `knirv proxy stop` or `knirv proxy status --json` as needed. The CLI owns the embedded CLIProxyAPI, the CPA Manager Plus panel (opened with **Open CPA Manager**), and the gateway tunnel when a Controller session exists. The CLI must be installed first. The bridge never has a path to a PTY or session registry; see `packages/cli/internal/modelproxy`.

The client then displays a one-time host pairing QR. Scan it in KNIRV Controller to attach the signed supervisor relay to the `host-shell` session. Controller input and interrupts are rejected unless all of these conditions hold:

- The QR-created pairing is active and addressed to this host.
- The Controller's relay request has a valid signature, matching payload digest, and a new sequence number.
- A person at this desktop confirms the individual input or interrupt in the desktop dialog.

The client starts only its built-in platform shell (`/bin/sh` on Unix-like systems or `cmd.exe` on Windows); the Controller cannot select an executable or arguments. **Stop Host Control** closes the paired process and WebSocket and marks the OS DVE inactive at the gateway.

## User modes and optional KNIRVSERVER installation

The desktop loads the user mode from the authenticated Controller gateway, never from a local role flag or `KNIRV_USER_MODE`. The QR approval gives the desktop a gateway-issued signed bearer token; it sends that token to `GET /api/auth/me` and `GET /api/auth/entitlement` over HTTPS, then combines the verified role and paid entitlement. Until that check succeeds, the client shows **Not verified** and does not display the KNIRVSERVER install action.

| Mode | CLI and Controller pairing | KNIRVSERVER install | KNIRVSERVER link |
|---|---:|---:|---|
| Developer | Yes | No | `http://localhost:8080` |
| Professional | Yes | No | `http://localhost:8080` |
| Enterprise | Yes | Yes — local or remote | `http://localhost:8090` |
| Investor | Yes | Yes — local or remote | `http://localhost:8090` |

An `admin` / `administrator` mode supplied by an existing Controller integration also uses `http://localhost:8090`, but is not granted the Enterprise/Investor installation entitlement.

The desktop hides the installer for every mode except an entitled Enterprise or Investor account. Command-line installation performs the same live Controller check before Docker or SSH work begins:

```bash
# Available only with an entitled Enterprise or Investor Controller account.
./knirv-client install
./knirv-client install --mode cloud --ssh-host 203.0.113.5 --ssh-user ubuntu
```

The saved QR-approved session is used for the authenticated request and passed only to the CLI child process when pairing it. Neither the desktop nor its installer accepts a user-controlled role value; the gateway verifies the signed bearer token and remains the authority for role and entitlement.

## Commands

```text
knirv-client [command] [flags]

desktop       Open the desktop client (default)
monitor       Alias for desktop
install       Optional KNIRVSERVER image install (Enterprise/Investor only)
update        Update KNIRVSERVER (Enterprise/Investor only)
start         Start KNIRVSERVER (Enterprise/Investor only)
stop          Stop KNIRVSERVER
status        Print KNIRVSERVER status
uninstall     Remove the KNIRVSERVER container
version       Print client version
```

The optional installer retains the Docker, key staging, local/cloud deployment, health checking, and data persistence behavior from the former standalone KNIRVSERVER installer. It does not run until `install` is explicitly selected from the desktop or command line.

## Installer flags

| Flag | Description |
|---|---|
| `--edition` | `pro` (Debian image) or `enterprise` (Kali image) |
| `--mode` | `local` or `cloud` |
| `--ssh-host`, `--ssh-port`, `--ssh-user` | Remote target for `--mode cloud` |
| `--env` | `production` or `testnet` |
| `--port` | Host port for the wrapper API gateway (default `8090`) |
| `--data-dir` | Persistent node-data directory |
| `--privileged` | Use Docker `--privileged` instead of targeted capabilities |
| `--quiet` | Suppress installer progress output |

## Building from source

```bash
cd KNIRV_NETWORK/packages/KNIRVCLIENT
make build
make test
```

The client uses Fyne for the desktop surface. The existing Makefile retains native and cross-platform build targets.
