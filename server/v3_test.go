package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/AgoraIO/agora-agents-go/v2/core"
	v3 "github.com/AgoraIO/agora-agents-go/v2/v3"
)

// tokenServices maps AccessToken2 service type to account (RTC = 1, RTM = 2, ConvoAI = 9).
func tokenServices(t *testing.T, token string) map[uint16]string {
	t.Helper()
	if !strings.HasPrefix(token, "007") {
		t.Fatalf("expected an AccessToken2 token, got %q", token)
	}
	compressed, err := base64.StdEncoding.DecodeString(token[3:])
	if err != nil {
		t.Fatalf("decode token: %v", err)
	}
	reader, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("inflate token: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("inflate token: %v", err)
	}
	offset := 0
	u16 := func() uint16 {
		value := binary.LittleEndian.Uint16(data[offset:])
		offset += 2
		return value
	}
	raw := func() []byte {
		size := int(u16())
		offset += size
		return data[offset-size : offset]
	}
	raw()        // signature
	raw()        // app ID
	offset += 12 // issued, expiry, salt
	services := map[uint16]string{}
	for count := u16(); count > 0; count-- {
		serviceType := u16()
		offset += 6 * int(u16()) // uint16 key + uint32 expiry per privilege
		if serviceType == 1 {
			raw() // channel
		}
		account := ""
		if serviceType == 1 || serviceType == 2 {
			account = string(raw())
		}
		services[serviceType] = account
	}
	return services
}

func TestGenerateConfigTokenIsRTCAndRTMOnly(t *testing.T) {
	service := &agentService{
		appID:       "0123456789abcdef0123456789abcdef",
		certificate: "fedcba9876543210fedcba9876543210",
	}
	config, err := service.generateConfig("room", 4321)
	if err != nil {
		t.Fatalf("generateConfig returned error: %v", err)
	}
	got := tokenServices(t, config.Token)
	// The client token must not carry the ConvoAI service (9), which authenticates REST calls.
	if len(got) != 2 || got[1] != "4321" || got[2] != "4321" {
		t.Fatalf("expected RTC and RTM services for 4321 only, got %v", got)
	}
}

func TestSessionAlreadyStopped(t *testing.T) {
	apiError := func(status int, body string) error {
		return core.NewAPIError(status, http.Header{}, errors.New(body))
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"not found", apiError(http.StatusNotFound, `{"reason":"TaskNotFound"}`), true},
		{"not running", apiError(http.StatusConflict, `{"reason":"TaskNotRunning"}`), true},
		{"stopping", apiError(http.StatusConflict, `{"reason":"TaskConflict"}`), true},
		{"other conflict", apiError(http.StatusConflict, `{"reason":"IdempotencyKeyConflict"}`), false},
		// The v3 sessions client returns *v3.APIError with the parsed GA reason.
		{"v3 not found", &v3.APIError{StatusCode: http.StatusNotFound, Reason: "TaskNotFound"}, true},
		{"v3 not running", &v3.APIError{StatusCode: http.StatusConflict, Reason: "TaskNotRunning"}, true},
		{"v3 stopping", &v3.APIError{StatusCode: http.StatusConflict, Reason: "TaskConflict"}, true},
		{"v3 idempotency conflict", &v3.APIError{StatusCode: http.StatusConflict, Reason: "IdempotencyKeyConflict"}, false},
		{"v3 server error", &v3.APIError{StatusCode: http.StatusInternalServerError, Reason: "InternalError"}, false},
		{"server error", apiError(http.StatusInternalServerError, `{"reason":"InternalError"}`), false},
		{"transport error", errors.New("connection reset"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := sessionAlreadyStopped(tc.err); got != tc.want {
			t.Errorf("%s: sessionAlreadyStopped = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestStartAndStopUseEphemeralSessionAPI runs the real SDK against a local Platform API stub.
func TestStartAndStopUseEphemeralSessionAPI(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]map[string]any{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		requests[r.Method+" "+r.URL.Path] = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, ":stop") {
			if strings.Contains(r.URL.Path, "/gone:") {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"reason":"TaskNotRunning"}`))
				return
			}
			_, _ = w.Write([]byte(`{"agent_session_id":"sess-1","agent_id":null,"agent_name":"","status":"stopping","create_ts":1,"start_ts":2,"stop_ts":null,"labels":{},"failure":null}`))
			return
		}
		// Clause GA: session start returns 201 with the unified lowercase Session.
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"agent_session_id":"sess-1","agent_id":null,"agent_name":"","status":"starting","create_ts":1,"start_ts":null,"stop_ts":null,"labels":{},"failure":null}`))
	}))
	defer stub.Close()

	t.Setenv("AGORA_AGENTS_V3_BASE_URL", stub.URL)
	t.Setenv("AGORA_APP_ID", "0123456789abcdef0123456789abcdef")
	t.Setenv("AGORA_APP_CERTIFICATE", "fedcba9876543210fedcba9876543210")
	service, err := newAgentService()
	if err != nil {
		t.Fatalf("newAgentService returned error: %v", err)
	}

	result, err := service.start("room", 111, 222)
	if err != nil {
		t.Fatalf("start returned error: %v", err)
	}
	if result.AgentID != "sess-1" {
		t.Fatalf("expected session ID sess-1, got %q", result.AgentID)
	}

	prefix := "POST /conversational-ai/v1/projects/0123456789abcdef0123456789abcdef/sessions"
	body, ok := requests[prefix+"/ephemeral"]
	if !ok {
		t.Fatalf("expected an ephemeral session start, got %v", keys(requests))
	}
	agent, _ := body["agent"].(map[string]any)
	if pipeline, ok := agent["pipeline"]; !ok || pipeline == nil {
		t.Fatal("expected an explicit cascaded pipeline, never null")
	}
	greeting, _ := agent["greeting"].(map[string]any)
	pipeline, _ := agent["pipeline"].(map[string]any)
	llm, _ := pipeline["llm"].(map[string]any)
	if greeting["text"] != defaultGreeting || llm["max_history"] != float64(50) || llm["failure_message"] != "Please wait a moment." {
		t.Fatal("missing agent greeting or LLM settings")
	}
	tts, _ := pipeline["tts"].(map[string]any)
	ttsParams, _ := tts["params"].(map[string]any)
	voice, _ := ttsParams["voice_setting"].(map[string]any)
	if tts["vendor"] != "minimax" || ttsParams["model"] != "speech-2.6-turbo" || voice["speed"] != float64(1) {
		t.Fatalf("expected managed MiniMax speech-2.6-turbo with voice_setting.speed 1, got %v", tts)
	}
	if credential, _ := tts["credential"].(map[string]any); credential["mode"] != "managed" || credential["fields"] != nil {
		t.Fatalf("expected a managed TTS credential without fields, got %v", tts["credential"])
	}
	detection, _ := pipeline["turn_detection"].(map[string]any)
	for _, boundary := range []string{"start_of_speech", "end_of_speech"} {
		config, _ := detection[boundary].(map[string]any)
		if config["type"] != "vad" {
			t.Fatalf("expected VAD for %s", boundary)
		}
	}
	transport, _ := body["transport"].(map[string]any)
	if transport["channel"] != "room" || transport["uid"] != "111" || transport["audio_scenario"] != "chorus" {
		t.Fatalf("unexpected transport: %v", transport)
	}
	if subscribers, _ := transport["subscribe_uids"].([]any); len(subscribers) != 1 || subscribers[0] != "222" {
		t.Fatalf("expected subscribe_uids [222], got %v", transport["subscribe_uids"])
	}
	agentToken, _ := transport["token"].(string)
	if services := tokenServices(t, agentToken); len(services) != 3 || services[2] != "111" {
		t.Fatalf("expected an RTC + RTM + ConvoAI agent token for 111, got %v", services)
	}
	lifecycle, _ := body["lifecycle"].(map[string]any)
	if lifecycle["idle_timeout_ms"] != float64(30000) || lifecycle["max_duration_ms"] != float64(3600000) {
		t.Fatalf("unexpected lifecycle: %v", lifecycle)
	}

	if err := service.stop("sess-1"); err != nil {
		t.Fatalf("stop returned error: %v", err)
	}
	if _, ok := requests[prefix+"/sess-1:stop"]; !ok {
		t.Fatalf("expected a session stop, got %v", keys(requests))
	}
	// A session this process never started, already stopped server-side, still stops cleanly.
	if err := service.stop("gone"); err != nil {
		t.Fatalf("stop of a finished session returned error: %v", err)
	}
	if _, ok := requests[prefix+"/gone:stop"]; !ok {
		t.Fatal("expected direct stop by session ID without a local handle")
	}
}

// TestStartRejectsPlatformLimitsLocally checks the GA channel and UID caps
// before any request reaches the Platform API.
func TestStartRejectsPlatformLimitsLocally(t *testing.T) {
	var calls int
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer stub.Close()
	t.Setenv("AGORA_AGENTS_V3_BASE_URL", stub.URL)
	t.Setenv("AGORA_APP_ID", "0123456789abcdef0123456789abcdef")
	t.Setenv("AGORA_APP_CERTIFICATE", "fedcba9876543210fedcba9876543210")
	service, err := newAgentService()
	if err != nil {
		t.Fatalf("newAgentService returned error: %v", err)
	}
	router := newRouter(service)
	cases := []struct{ body, detail string }{
		{`{"channelName":"` + strings.Repeat("c", 65) + `","rtcUid":1,"userUid":2}`, errChannelNameTooLong},
		{`{"channelName":"room","rtcUid":2147483648,"userUid":2}`, errAgentUIDTooLarge},
		{`{"channelName":"room","rtcUid":1,"userUid":2147483648}`, errUserUIDTooLarge},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(http.MethodPost, "/startAgent", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		var payload map[string]any
		_ = json.Unmarshal(response.Body.Bytes(), &payload)
		if response.Code != http.StatusBadRequest || payload["detail"] != tc.detail {
			t.Errorf("%s: got %d %s, want 400 %q", tc.body, response.Code, response.Body.String(), tc.detail)
		}
	}
	for _, query := range []string{"?channel=" + strings.Repeat("c", 65), "?uid=2147483648"} {
		request := httptest.NewRequest(http.MethodGet, "/get_config"+query, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("get_config%s: got %d %s, want 400", query, response.Code, response.Body.String())
		}
	}
	// The boundary values themselves are accepted.
	if _, err := service.generateConfig(strings.Repeat("c", 64), 2147483647); err != nil {
		t.Fatalf("expected 64-byte channel and UID 2147483647 to be accepted: %v", err)
	}
	if calls != 0 {
		t.Fatalf("limit violations reached the Platform API %d times", calls)
	}
}

func keys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
