# Agora Agent Service

Gin-based Agora Conversational AI backend using the official Go SDK: `github.com/AgoraIO/agora-agents-go/v2`.

> **v3 preview SDK.** `go.mod` pins the v3 preview by pseudo-version (`v2.21.1-0.20261218015335-975fc69ea0d4`), because the Go preview is not tagged. Agents start through the v3 session API preview, which is US-only (`option.AreaUS`).

## Quick Start

Recommended from the repo root.

Repo setup:

```bash
make setup
```

Setup preserves a configured `server/.env` and copies a legacy `server/.env.local` when needed. The completion message reflects the credential state. Setup and `doctor-local` replace an untouched example file with configured legacy credentials.

Agora credentials:

```bash
agora quickstart env write .
```

Run the app:

```bash
make dev
```

This assumes the Agora CLI is installed and logged in. The command uses the project selected in your Agora CLI context, which is usually your default account project.

`make setup` installs or refreshes both the Go backend dependencies and the frontend workspace dependencies. `make dev` runs the Gin backend and the Next.js frontend together, with the frontend proxying `/api/*` requests to the backend.

If you are not using the Agora CLI, create the env file manually and fill in your project values:

```bash
cp server/.env.example server/.env
```

Backend-only workflow from `server/`:

```bash
cp .env.example .env
go mod tidy
gofmt -w *.go cmd/fake-server/*.go
go test ./...
go build -o ./bin/agent-quickstart-go .
go run .
```

Backend-only Agora CLI env write from `server/`:

```bash
agora quickstart env write ..
```

Required env vars:

- `AGORA_APP_ID`
- `AGORA_APP_CERTIFICATE`

Optional:

- `PORT`

Example:

```bash
AGORA_APP_ID=your_agora_app_id
AGORA_APP_CERTIFICATE=your_agora_app_certificate
AGORA_SAVED_AGENT_ID=
PORT=8000
```

`.env.example` is only the reference template. The recommended setup flow is to let the Agora CLI write the real values into `.env`.

If you still need to authenticate with the CLI:

```bash
agora login
```

To select a specific existing project before writing env values, run this from the repo root:

```bash
agora project use <project-id-or-name>
agora quickstart env write .
```

To create a new project instead of using your default project:

```bash
agora project create my-first-voice-agent --feature rtc --feature convoai
agora project use my-first-voice-agent
agora quickstart env write .
```

## API Endpoints

- `GET /get_config`
- `POST /startAgent`
- `POST /stopAgent`

`/get_config` returns a one-hour combined RTC + RTM token minted with `agentkit.GenerateClientToken`. It carries no ConvoAI service, so it cannot call the Conversational AI REST API; ConvoAI-service tokens stay server-side.

By default, `/startAgent` starts an ephemeral v3 session (`agent.CreateSession`: unsaved config, `IdleTimeout` 30 s, `MaxDuration` 3600 s, `AudioScenario` `"chorus"`) and returns the session ID as `agent_id`. `/stopAgent` stops the in-memory session, or falls back to `client.Sessions.Stop`; 404 and 409 `TaskNotRunning` / `TaskConflict` count as already stopped. RTM is the only data channel on v3 sessions; agent metrics and error events are not delivered in this preview, and interrupt / speak / think are not available on Platform sessions.

The backend uses the same managed provider chain as the web deployment path: Deepgram `nova-3`, OpenAI `gpt-4o-mini`, and MiniMax `speech_2_6_turbo`.

Manual checks:

```bash
curl 'http://127.0.0.1:8000/get_config?uid=1234&channel=manual-check'
curl -X POST 'http://127.0.0.1:8000/startAgent' \
  -H 'Content-Type: application/json' \
  -d '{"channelName":"manual-check","rtcUid":9999,"userUid":1234}'
curl -X POST 'http://127.0.0.1:8000/stopAgent' \
  -H 'Content-Type: application/json' \
  -d '{"agentId":"fake-agent-9999"}'
```

## Verification

```bash
gofmt -w *.go cmd/fake-server/*.go
go test ./...
go build -o ./bin/agent-quickstart-go .
make verify-backend
```

`go test ./...` includes `v3_test.go`, which checks that the client token carries only RTC + RTM and runs real start/stop calls against a local Platform API stub (via `AGORA_AGENTS_V3_BASE_URL`), so it needs no network access or real credentials.

From the repo root, the real local smoke check is:

```bash
make doctor-local
make verify-local-go
```

## Repo Fit

- Local full-stack mode: Next rewrites proxy here through `AGENT_BACKEND_URL`
- Deployment mode: deploy this service separately and point the Next app's `AGENT_BACKEND_URL` at it
- This backend uses Gin plus the official Go Agent Server SDK, not a hand-written direct REST client

### Optional saved agent

Run `go run . -save-agent` once in this directory to create Ada. Put the printed
`AGORA_SAVED_AGENT_ID` assignment in `.env` and restart. The server fetches
the saved agent at startup and uses its ID on each RTC session start.
See [saved agent setup](../README.md#reuse-a-saved-rtc-agent).
