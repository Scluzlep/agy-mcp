# AgyMCP (`agy-mcp`)

[![CI](https://github.com/Scluzlep/agy-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/Scluzlep/agy-mcp/actions/workflows/ci.yml)
[![Release](https://github.com/Scluzlep/agy-mcp/actions/workflows/release.yml/badge.svg)](https://github.com/Scluzlep/agy-mcp/actions/workflows/release.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/Scluzlep/agy-mcp)](./go.mod)

A lightweight, single-binary **Go** MCP server and web console that exposes the local **Antigravity CLI (`agy`)** over **Streamable HTTP (`/mcp`)** with **Cloudflare Zero Trust Access** authentication, hybrid sync/async execution, optional **Turbo** (`--dangerously-skip-permissions`) mode, `agy` CLI process/daemon lifecycle control, and native **Windows Service / Elevated Scheduled Task** support.

## Key Features

- **Hybrid Sync/Async `agy -p` Execution**: Waits up to `AGY_DEFAULT_SYNC_WAIT_SEC` (default `45s`) so fast prompts return directly in one HTTP turn, while long-running tasks automatically return a `task_id` (`status: "running"`) to poll via `agy_task_status` without hitting Cloudflare/AI-client HTTP timeouts.
- **Per-Call Permission Modes + Optional Turbo**: Supports `plan`, `accept-edits`, `auto`, and optional `turbo: true` (`--dangerously-skip-permissions`) gated by the server-side `AGY_ALLOW_TURBO` switch and `AGY_ALLOWED_DIRS` directory allowlist.
- **CLI Status & Lifecycle Control**: Inspect `agy` version, `remote-control` daemon state, and running `agy` processes, and start / stop / restart `remote-control` or terminate active tasks/processes via MCP or the Web Console (`/`).
- **Native Windows Service & Elevated Task Registration**:
  - `agy-mcp.exe service <install|uninstall|start|stop|restart|status>` registers a native Windows Service under SCM.
  - `agy-mcp.exe task <install|uninstall|start|stop|status> --highest` registers an elevated Windows Task Scheduler job (Administrator privileges inside your logged-in user session so `agy` login credentials remain accessible).
- **Cloudflare Zero Trust Access JWT Auth**: Validates `Cf-Access-Jwt-Assertion` against `${TEAM_DOMAIN}/cdn-cgi/access/certs` JWKS (`iss` + `aud`), supporting both User OAuth JWTs (`email`) and Service Token JWTs (`common_name`), plus `DisableLocalhostProtection: true` for Cloudflare Tunnel proxying.

## MCP Tools

| Tool | Mode | Description |
| :--- | :--- | :--- |
| `agy_cli_status` | Read-only | Check `agy` binary, version, `remote-control` daemon status, running `agy` processes, and active tasks |
| `agy_cli_control` | Mutating | `status`, `start`, `stop`, or `restart` on `remote-control`, `tasks`, `all`, or a specific `agy` `pid` |
| `agy_usage` | Read-only | Check account quota remaining and reset times (`agy usage --json`) |
| `agy_update` | Mutating | Update the installed `agy` CLI binary (`agy update`) |
| `agy_changelog` | Read-only | Read Antigravity CLI release notes (`agy changelog`) |
| `agy_projects_list` | Read-only | List saved Antigravity Projects (`~/.gemini/config/projects/*.json`) |
| `agy_project_create` | Mutating | Create and register a new Antigravity Project with bound folder(s) |
| `agy_workspace_list` | Read-only | Browse subdirectories inside a workspace root |
| `agy_run` | Mutating | Run `agy -p` (`mode`, `turbo`, `project`, `new_project`, `remote_agent`, `sandbox`, `json_schema`, `disable_slash_commands`, `sync_wait_sec`/`async`) |
| `agy_task_status` | Read-only | Query a specific `task_id` or list recent managed tasks |
| `agy_task_cancel` | Mutating | Cancel a running `agy_run` task and terminate its process tree |
| `agy_conversations_list` | Read-only | List saved CLI conversations (`agy conversations list --limit --sort`) |
| `agy_conversations_maintain` | Mutating | Clean old/large conversations or compact idle conversations (`--dry-run` supported) |
| `agy_desktop_conversations_list` | Read-only | List Antigravity Desktop App conversations safely (read-only) |
| `agy_desktop_conversation_import` | Mutating | Clone a Desktop conversation (`.db` + `brain/` + summary) into CLI for resuming via `agy_run` |
| `agy_models_list` | Read-only | List available models (`agy models`) |
| `agy_agents_list` | Read-only | List custom agents (`agy agents`) |
| `agy_mcp_manage` | Mutating | List, add, remove, enable, or disable MCP servers in `agy` (`agy mcp`) |
| `agy_plugin_manage` | Mutating | List, install, uninstall, enable, or disable plugins in `agy` (`agy plugin`) |

## Installation

### 1. Prerequisite: Antigravity CLI (`agy`)

```powershell
# Windows (PowerShell)
irm https://antigravity.google/cli/install.ps1 | iex
```

Sign in once with `agy login` (or verify `agy models`).

### 2. Prebuilt Binaries (GitHub Releases)

Download the archive for your OS/architecture (`linux/amd64`, `linux/arm64`, `linux/armv7`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`, `windows/arm64`) from [GitHub Releases](https://github.com/Scluzlep/agy-mcp/releases/latest).

### 3. `go install` or Build from Source

```bash
go install github.com/Scluzlep/agy-mcp/cmd/agy-mcp@latest
```

```bash
git clone https://github.com/Scluzlep/agy-mcp.git
cd agy-mcp
cp .env.example .env
go run ./cmd/agy-mcp --env-file .env
```

## Running as a Windows Service or Elevated Task

Run these commands from an **elevated (Administrator) PowerShell**:

### Option A: Native Windows Service (`service`)

```powershell
# Run under a specific local user account (recommended if using Windows Service so agy can access user credentials)
.\agy-mcp.exe service install --env-file C:\path\to\agy-mcp\.env --user .\YourUsername --password "YourPassword"
.\agy-mcp.exe service start
.\agy-mcp.exe service status
```

> **Important**: Windows Services running under `LocalSystem` have a separate user profile and cannot read your interactive Windows user's `agy` login keyring. If your Windows account uses Microsoft Login / Windows Hello PIN without a local password, prefer **Option B** below.

### Option B: Elevated Windows Task (`task --highest`, Recommended for User Keyring + Admin)

```powershell
# Runs headlessly (no console window) at user logon with Highest (Administrator) privileges in your user session
.\agy-mcp.exe task install --highest --env-file C:\path\to\agy-mcp\.env
.\agy-mcp.exe task start
.\agy-mcp.exe task status
```

To route `agy` CLI traffic through a local HTTP proxy, set `AGY_PROXY=http://127.0.0.1:<port>` (and optionally `AGY_NO_PROXY`) in `.env`.

## Cloudflare Tunnel + Zero Trust Access Setup

1. Expose `http://127.0.0.1:8788` via `cloudflared` (or bind `LISTEN_ADDR` to a private Tailscale/VPN IP and route to it from an existing LAN `cloudflared` tunnel).
2. In **Cloudflare Zero Trust → Access → Applications**, create a **Self-hosted** application for `agy-mcp.example.com`:
   - Add an **Allow** policy for your email (and optionally a **Service Auth** policy for headless CLI clients).
   - Enable **Managed OAuth** under advanced settings and add your AI client's redirect URI under **Allowed Redirect URIs**.
3. Set `TEAM_DOMAIN`, `POLICY_AUD`, and `ACCESS_LOCAL_DEV=false` in `.env`, then restart `agy-mcp`.

### Manual DCR Registration for AI Clients (e.g. Gemini)

```bash
curl -sS -X POST "https://<your-team>.cloudflareaccess.com/cdn-cgi/access/oauth/registration" \
  -H "Content-Type: application/json" \
  -d '{
    "client_name": "My AgyMCP Client",
    "redirect_uris": ["<client-redirect-uri>"],
    "grant_types": ["authorization_code", "refresh_token"],
    "response_types": ["code"],
    "token_endpoint_auth_method": "client_secret_post",
    "resource": "https://agy-mcp.example.com/mcp"
  }'
```

## License

Licensed under the [MIT License](./LICENSE).
