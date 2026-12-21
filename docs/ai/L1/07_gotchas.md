# 07 Gotchas

> Concrete pitfalls that have been hit before. Read this before refactoring across the proxy boundary.

## `AGENT_BACKEND_URL` Is Mandatory for the Client

`client/next.config.ts` only registers `/api/*` rewrites when `AGENT_BACKEND_URL` is a non-empty trimmed string. If it is unset:

- `client/scripts/doctor.ts` exits with an error.
- `make dev` starts, but every `/api/*` request 404s.
- The browser silently shows "failed to start agent" with a network-tab 404.

`make dev` always exports `AGENT_BACKEND_URL=http://localhost:8000`. Ad-hoc client runs and deploy hosts must set it manually.

## No `client/app/api/**/route.ts`

`client/scripts/verify-api-contracts.ts` asserts that no `app/api` route handlers exist. The client must be rewrite-only. Adding a Next route handler would:

- Shadow the rewrite path (Next matches local routes before applying rewrites).
- Diverge behavior between local dev and deployed environments.
- Fail `make verify-web-api` immediately.

## Deploy Must Stay Rewrite-Backed

- Deploy the Next app and Go service separately, then set `AGENT_BACKEND_URL` on the Next host to the public Go service URL.
- A single-target Next deployment with in-process `/api/*` handlers does **not** exist in this repo today; adding it requires an intentional architecture change and docs updates.
- Per-module `AGENTS.md` / `ARCHITECTURE.md` under `client/` and `server/` were removed. Use repo-root `ARCHITECTURE.md`, `AGENTS.md`, and `docs/ai/L1/` instead of looking for copies next to each crate.

## StrictMode + RTC

- `client/next.config.ts` sets `reactStrictMode: true`. RTC client creation must stay inside the dynamically imported `AgoraRTCProvider` with a `useRef`-held instance.
- `useJoin`, `useLocalMicrophoneTrack`, `usePublish` own their lifecycles; do not call `.leave()`, `.close()`, or `unpublish` manually.

## `uid="0"` Sentinel

`normalizeTranscript` in `client/src/lib/conversation.ts` maps `uid === '0'` to the local UID before rendering. New transcript renderers must use the normalized turn list — bypassing the helper puts the user on the wrong side.

## Token Renewal Uses Two `getConfig` Calls

`handleTokenWillExpire` in `LandingPage.tsx` issues two `getConfig()` requests:

- One with the RTC `client.uid` for the RTC renewal.
- One with the stored `agoraData.uid` for the RTM renewal.

If RTC's `client.uid` is `0` (never reported), the handler skips. Swapping the two UIDs silently breaks RTM renewal.

## Server `uid <= 0` Means "Generate One"

`generateConfig` treats any `uid <= 0` query value as "give me a random user UID." `main_test.go` asserts the generated UID is not `"0"`. If you change this behavior, update the test in the same commit.

## One Token String, Concrete UID

The quickstart deliberately uses one `GenerateClientToken` string for both RTC and RTM to keep setup simple. It carries no ConvoAI service, so it cannot call the Conversational AI REST API; keep it that way. That only works after the backend has resolved a concrete user UID. Do not pass `0` through to RTM login or RTM renewal.

## CORS Is Wide Open

`server/main.go` uses `cors.AllowAllOrigins: true` with `AllowCredentials: true`. This is fine for a local quickstart but is **not** appropriate for production behind a reverse proxy that already enforces CORS. Tighten this before exposing the Go service publicly.

## `make verify-local-go` Builds a Binary

`verify-local-go.ts` produces `server/bin/fake-server-smoke` and execs it. The binary is gitignored but is not cleaned by `make clean` (which removes `server/bin` entirely — see `clean-backend`). If you run the script from a clean checkout, expect ~10 seconds the first time while the binary builds.

## No `Co-Authored-By` in Commit Messages

The repo's git history is short and entirely human-authored. Keep it that way — see `AGENTS.md` "Git Conventions."

## `server/.env` Is CWD-Sensitive

`loadEnvFiles` reads `.env` from the **current working directory**. `make dev` and `make backend` run `go run .` from inside `server/`, so they find the file. Running `go run ./server` from the repo root would silently skip it because the CWD is the repo root, not `server/`. Always cd into `server/` for ad-hoc commands.

## Verify Scripts Spawn Subprocesses

`verify-local-proxy.ts` and `verify-local-go.ts` spawn child processes (Next dev, the fake-server binary). In a restricted sandbox these may fail with `EACCES` or port-binding errors. The pure contract checks (`verify-web-api`, `verify-backend`) run without spawning servers and are safe in sandboxed CI.

## Server-Side Agent Flags

Agent settings belong in `server/agent.go`; the browser only consumes the resulting events and should not invent server-side agent parameters. On v3 sessions there are no RTM, data-channel, metrics, or error-message switches: the API rejects them, and RTM is always the data channel (server-selected). Agent metrics and error events are not delivered in this preview.

## v3 Preview Session Limits

- The session API preview is US-only; the client is built with `option.AreaUS`.
- `CreateSession` rejects `ExpiresIn`; use `MaxDuration`.
- `session.Start` returns a session ID (returned as `agent_id`); stop falls back to `client.Sessions.Stop`, which treats 404 and 409 `TaskNotRunning` / `TaskConflict` as already stopped. The SDK returns `*v3.APIError` with the parsed `Reason`; `sessionAlreadyStopped` reads it first.
- Platform limits are checked before any API call and return 400: channel names are at most 64 bytes, and numeric RTC UIDs (`uid`, `rtcUid`, `userUid`) are at most 2147483647. Session lifecycle durations may reach 72 hours; the quickstart keeps its one-hour `MaxDuration`.
- Managed MiniMax accepts only `speech-2.6-turbo` or `speech-2.8-turbo`; the underscore form (`speech_2_6_turbo`) is rejected for managed credentials. AgentKit sends `voice_setting.speed: 1` by default.
- Platform session status values are lowercase (`starting`, `running`, `stopping`, `stopped`, `failed`), and session start returns `201`.
- Interrupt, speak, and think are not available on Platform sessions.
- `server/go.mod` pins the v3 preview by pseudo-version (`v2.21.1-0.20261219155844-45d1c0c8f63d`), because the Go preview is not tagged. `go get -u` would move it to the stable v2 line, which has no v3 sessions.

## Toolkit 2.10.0 Migration

Pass `rtmEngine` directly to `AgoraVoiceAI.init`; the nested `rtmConfig` is no longer supported. UIKit 1.1.0 declares an optional Toolkit ^1.2.0 peer, while this workspace resolves Toolkit 2.10.0. Validate transcript, agent state, and teardown in a real call before shipping (metrics are not delivered on v3 preview sessions).

## Related Deep Dives

- [Managed Agent Config](L2/managed_agent_config.md) — Server-side defaults.
- [Verification Scripts](L2/verification_scripts.md) — Each verify script in detail.
