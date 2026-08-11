# agent-drivers-go

A lightweight HTTP gateway that drives AI coding agents (Claude Code and pi) as long-running subprocesses. Written in pure Go (standard library only) — a single static executable, no runtime dependencies.

Remote clients (e.g. a phone running Termux over SSH) send tasks via `POST /chat`; the server spawns/keeps the agent processes, streams their JSONL protocols, and returns the final text with session continuity.

## Features

- **Unified HTTP API** — `POST /chat`, `POST /abort`, `GET /health`, `GET /state`
- **Claude Code engine** — hand-written `stream-json` protocol layer (spawn `claude -p`, `--continue` session continuity, `acceptEdits` permission mode, timeout auto-abort with process-tree kill)
- **pi engine** — long-lived `pi --mode rpc` child process with manual JSONL protocol (prompt / abort / get_state polling)
- **Token auth** — `X-Auth-Token` header (env `AUTH_TOKEN` or `config.json`), dev mode when unset
- **Context-driven** — client disconnect, timeout and abort all cancel via `context.Context`; graceful shutdown kills child process trees
- **Single binary** — pure stdlib, ~2 MB with UPX (`-ldflags "-s -w"` + `upx --best`)

## Build

```bash
go build -ldflags "-s -w" -trimpath -o agent-drivers-go.exe .   # Windows
# optional: upx --best agent-drivers-go.exe                      # ~2 MB
```

## Configuration (environment variables)

| Env | Default | Description |
|-----|---------|-------------|
| `PORT` | `2224` | HTTP listen port |
| `AUTH_TOKEN` | empty (dev mode) | Token required in `X-Auth-Token` header |
| `AGENT_CWD` | process cwd | Default working directory for agent processes |
| `PI_CLI` | `pi` on PATH | Path to the pi CLI entry (`node cli.js --mode rpc`) |

`config.json` (optional, in the executable's directory): `{"authToken": "..."}` — used when `AUTH_TOKEN` is unset.

## API

All endpoints require `X-Auth-Token` when auth is enabled.

### `POST /chat`

```json
{ "agent": "claude", "text": "refactor this", "maxTurns": 60, "timeout": 240000, "cwd": "D:/repo" }
```

- `agent`: `claude` (default) or `pi`
- `maxTurns`: claude only (default 60)
- `timeout`: ms; claude default 240000, pi default 120000
- `cwd`: override working directory (pi engine restarts its child process to switch)

Returns `{ "agent", "text", "aborted", "session_id"? }`. `session_id` lets subsequent calls continue the same Claude session (`--continue`).

`409` when the engine is busy; `400` on missing text; `500` on engine errors.

### `POST /abort`

Cancels the current request (kills the claude process tree / sends protocol abort to pi).

### `GET /health`

```json
{ "ok": true, "busy": false, "agent": null, "auth": false }
```

### `GET /state`

Per-engine busy state and engine types.

## Architecture

```
HTTP :2224 ──┬─ claude_engine.go ── spawn `claude -p --input-format stream-json ...`
             │                      parse init/assistant/result events
             └─ pi_engine.go     ── spawn `node <pi cli.js> --mode rpc --no-session`
                                   JSONL request/response with id matching
```

Key protocol details (validated against real CLI behavior):

- Claude: write `{"type":"user","message":{"role":"user","content":"..."}}` then **close stdin** — otherwise the CLI waits for more input forever.
- Claude: read stdout line-by-line with `bufio.Reader.ReadBytes('\n')` (no 64 KB Scanner limit); skip unrelated `system` hook events.
- Windows: `claude` is a `cmd.exe` wrapper around node — abort must use `taskkill /T /F` (process tree), not `Process.Kill()`.
- pi: normal completion is signaled by `agent_settled`; after a protocol abort pi does not emit it, so poll `get_state.isStreaming`.

## Smoke test

```powershell
pwsh -File scripts/smoke-test.ps1   # health/chat/busy/abort/auth/chinese, 10 cases
```

## License

GPL-3.0 — see [LICENSE](LICENSE).
