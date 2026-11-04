> **When to Read This:** Load this document when you are changing the agent's prompt, voice, VAD behavior, model selection, session options, or wiring a bring-your-own-key (BYOK) provider on the Go side.

# Managed Agent Config

## Where It Lives

All managed agent configuration is in `server/agent.go`. The browser sends `{ channelName, rtcUid, userUid }` to `POST /startAgent`, which calls `agentService.start(...)`. That function builds an SDK-driven agent and starts a session.

## The Agent Builder Chain

`agentkit.NewAgent` takes the `AgoraClient` first, then functional options; vendors are attached with `WithLlm` / `WithStt` / `WithTts`. There are no RTM, data-channel, metrics, or error-message switches: the v3 session API rejects them, and RTM is always the data channel (server-selected).

```go
agent := agentkit.NewAgent(
    s.sessionClient,
    agentkit.WithInstructions(adaPrompt),
    agentkit.WithGreeting(s.greeting),
    agentkit.WithFailureMessage("Please wait a moment."),
    agentkit.WithMaxHistory(50),
    agentkit.WithTurnDetectionConfig(&agentkit.TurnDetectionConfig{
        Config: &agentkit.TurnDetectionNestedConfig{
            SpeechThreshold: float64Ptr(0.5),
            StartOfSpeech: &agentkit.StartOfSpeechConfig{
                Mode: agentkit.StartOfSpeechMode("vad"),
                VadConfig: &agentkit.StartOfSpeechVadConfig{
                    InterruptDurationMs: intPtr(160),
                    PrefixPaddingMs:     intPtr(300),
                },
            },
            EndOfSpeech: &agentkit.EndOfSpeechConfig{
                Mode: &endOfSpeechMode,   // agentkit.EndOfSpeechMode("vad")
                VadConfig: &agentkit.EndOfSpeechVadConfig{
                    SilenceDurationMs: intPtr(480),
                },
            },
        },
    }),
    // No RTM or data-channel switches: v3 sessions always deliver transcripts
    // and agent state to the client over RTM.
).
    WithLlm(vendors.NewOpenAI(vendors.OpenAIOptions{
        Model:           "gpt-4o-mini",
        GreetingMessage: s.greeting,
        FailureMessage:  "Please wait a moment.",
        MaxHistory:      intPtr(15),
        MaxTokens:       intPtr(1024),
        Temperature:     float64Ptr(0.7),
        TopP:            float64Ptr(0.95),
    })).
    WithStt(vendors.NewDeepgramSTT(vendors.DeepgramSTTOptions{
        Model:    "nova-3",
        Language: "en",
    })).
    WithTts(vendors.NewMiniMaxTTS(vendors.MiniMaxTTSOptions{
        Model:   "speech_2_6_turbo",
        VoiceID: "English_captivating_female1",
    }))
```

The exact field names match `agora-agents-go`. If you bump the SDK, re-check field names — some options moved between minor versions.

## Session Options

`agent.CreateEphemeralSession` starts the configuration once through the v3 Platform session API without saving it. The preview session API is US-only, so the client is built with `option.AreaUS`. `session.Start(ctx)` is called separately and returns the **session ID**, which the backend still returns as `agent_id`.

```go
session := agent.CreateEphemeralSession(agentkit.CreateSessionOptions{
    Channel:       channelName,
    AgentUID:      strconv.Itoa(agentUID),
    RemoteUIDs:    []string{strconv.Itoa(userUID)},
    IdleTimeout:   &idleTimeout,   // 30
    MaxDuration:   &maxDuration,   // 3600
    AudioScenario: "chorus",
})

agentID, err := session.Start(ctx) // session ID
```

| Option          | Effect                                                                      |
| --------------- | --------------------------------------------------------------------------- |
| `Channel`       | The RTC channel the agent joins.                                            |
| `AgentUID`      | UID the agent occupies; the backend returns this as `agent_uid` for the web client. |
| `RemoteUIDs`    | Restricts the agent to the requester's UID; prevents cross-channel sniping. |
| `IdleTimeout`   | Seconds of silence before the session ends.                                 |
| `MaxDuration`   | Hard stop after one hour (seconds), mirrors the 1-hour token.               |
| `AudioScenario` | `"chorus"` selects the ultra-low-latency profile for the web client.        |

Do not set `ExpiresIn`: the ephemeral session path rejects it. `MaxDuration` is the session ceiling.

## Editing Each Surface

### Change the prompt

Edit the `adaPrompt` string constant at the top of `agent.go`. Keep it concise — long prompts amplify LLM latency.

### Change the greeting

Change `defaultGreeting` in `server/agent.go`.

### Change VAD

Edit the `TurnDetectionConfig` passed to `agentkit.WithTurnDetectionConfig`. The struct uses a `Config` wrapper field with nested `StartOfSpeech` and `EndOfSpeech` sub-structs — do **not** use a flat struct shape. Tuning notes:

- `SpeechThreshold` (on `TurnDetectionNestedConfig`) — VAD activation sensitivity (0.0–1.0). Lower values trigger on quieter audio.
- `InterruptDurationMs` (on `StartOfSpeechVadConfig`) — minimum user speech before the agent yields. Lower = more responsive interruptions.
- `PrefixPaddingMs` (on `StartOfSpeechVadConfig`) — audio captured before VAD triggers; raise this if early phonemes are clipped.
- `SilenceDurationMs` (on `EndOfSpeechVadConfig`) — silence after speech before VAD ends the turn. Raise this for slow speakers.

### Swap STT / LLM / TTS

Replace the corresponding `vendors.New*` constructor. The SDK exposes alternatives — check `github.com/AgoraIO/agora-agents-go/v2/agentkit/vendors`. For a BYOK provider, pass `APIKey: os.Getenv("PROVIDER_API_KEY")` to the constructor and document the env var in `server/.env.example`.

### Session-Level Tuning

- Lower `IdleTimeout` (e.g. 15) for short demos. It is a pointer field (`&idleTimeout`).
- Lower `MaxDuration` to cap demo sessions more tightly.
- There is no data-channel choice on v3 sessions: RTM is the only data channel and is always on. Agent metrics and error events are not delivered in this preview.

## Response Contract

`startAgent` returns:

```json
{
  "code": 0,
  "msg": "success",
  "data": {
    "agent_id": "string",
    "channel_name": "string",
    "status": "started"
  }
}
```

The client stores `agent_id` in `agoraData` and later passes it to `/api/stopAgent`.

Stop is best-effort from the browser perspective: `LandingPage` catches and logs stop failures. On the server, `agentService.stop` tries `session.Stop(ctx)` on the in-memory session first (mutex-protected), then falls back to `v3SessionStopper`, which calls `client.V3.Sessions.Stop(ctx, sessionID)`, and returns any fallback error. `sessionAlreadyStopped` treats 404 and 409 `TaskNotRunning` / `TaskConflict` as already stopped, so repeated stops succeed. Interrupt, speak, and think are not available on Platform sessions.

## Verification

`server/main_test.go` exercises:

- `newAgentService` env requirement (returns error when `AGORA_APP_ID` / `AGORA_APP_CERTIFICATE` are missing).
- `generateConfig` UID generation behavior.
- `start` / `stop` validation behavior.

`server/v3_test.go` exercises:

- `generateConfig` returns a client token with exactly the RTC and RTM services (no ConvoAI service).
- `sessionAlreadyStopped` for 404 and 409 `TaskNotRunning` / `TaskConflict`.
- Real `start` / `stop` against a local Platform API stub, selected with `AGORA_AGENTS_V3_BASE_URL`.

After editing `agent.go`, run `make fmt && make verify-backend`.

## Failure Modes

| Symptom                                              | Cause                                                                  |
| ---------------------------------------------------- | ---------------------------------------------------------------------- |
| `500 Service not properly configured`                | Missing `AGORA_APP_ID` / `AGORA_APP_CERTIFICATE` in `server/.env`.       |
| Agent joins but never speaks                         | TTS vendor key missing or wrong `VoiceID`.                              |
| Agent state stuck in `IDLE`                          | RTM subscribed before login, or the client is not logged in to RTM.     |
| Metrics or error events missing                      | Expected: v3 preview sessions do not deliver agent metrics or error events. |
| `start agent` fails with a 4xx naming RTM / data channel / metrics | A v2-era switch was re-added; v3 rejects it. Remove it.     |
| Build fails: `unknown field`                         | SDK version mismatch; run `go mod tidy` and check `server/go.mod`.      |

## Parity With the Python Quickstart

The sibling [`agent-quickstart-python`](https://github.com/AgoraIO-Conversational-AI/agent-quickstart-python) repo builds the same managed pipeline in `server/src/agent.py`. When you change a managed agent field here:

- Mirror the change in the Python repo's `agent.py` if the field is part of the family-wide product surface (model, voice, VAD, session options).
- Keep the field name identical wherever the SDK exposes it under the same name (e.g. `idle_timeout`, `max_duration`, `audio_scenario`).
- Cosmetic differences (snake_case Python vs CamelCase Go) are expected; semantic differences are not.

There is no automated cross-repo check today — review by diffing `server/agent.go` against `server/src/agent.py` before merging.

## See Also

- [Back to Architecture](../02_architecture.md)
- [Back to Workflows](../05_workflows.md)
- [Session Lifecycle](session_lifecycle.md)
