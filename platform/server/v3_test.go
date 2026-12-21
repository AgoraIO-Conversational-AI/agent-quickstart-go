package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type recordedRequest struct {
	Method, Path, Query, Authorization, IfMatch, Body string
}

// stubV3 routes SDK traffic to handler and records every request.
func stubV3(t *testing.T, handler func(r *http.Request) (int, http.Header, string)) (*gin.Engine, *[]recordedRequest) {
	t.Helper()
	var requests []recordedRequest
	v3HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		raw := ""
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			raw = string(b)
		}
		requests = append(requests, recordedRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("If-Match"), raw})
		status, header, body := handler(r)
		if header == nil {
			header = http.Header{}
		}
		header.Set("Content-Type", "application/json")
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	t.Cleanup(func() { v3HTTPClient = nil })
	t.Setenv("AGORA_AGENTS_V3_BASE_URL", "https://v3.invalid")
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.HandleMethodNotAllowed = true
	registerRoutes(router, Settings{
		AuthModeSetting: "bypass", AppPublicURL: "http://localhost:3000",
		AgoraAppID: "app", AgoraCustomerID: "customer", AgoraCustomerSecret: "secret",
	}, ".")
	return router, &requests
}

func serve(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return serveWithHeaders(router, method, path, body, nil)
}

func serveWithHeaders(router *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	router.ServeHTTP(response, request)
	return response
}

func TestV3ListUsesSDKWithBasicAuthAndQuery(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, nil, `{"data":{"count":1,"list":[{"agent_id":"a1","agent_name":"Support"}]},"has_more":false,"next_cursor":null}`
	})
	response := serve(router, http.MethodGet, "/api/v3/agents?limit=5&order=create_ts.desc&ignored=x", "")
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"agent_id":"a1"`) {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
	got := (*requests)[0]
	if got.Path != "/conversational-ai/v1/projects/app/agents" || strings.Contains(got.Query, "ignored") || !strings.Contains(got.Query, "limit=5") {
		t.Fatalf("unexpected upstream request: %#v", got)
	}
	if got.Authorization != "Basic "+base64.StdEncoding.EncodeToString([]byte("customer:secret")) {
		t.Fatalf("unexpected authorization %q", got.Authorization)
	}
}

func TestV3PatchReadsETagThenWrites(t *testing.T) {
	router, requests := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		return 200, http.Header{"Etag": []string{`"v1"`}}, `{"agent_id":"a1","agent_name":"Support"}`
	})
	response := serve(router, http.MethodPatch, "/api/v3/agents/a1", `{"instructions":"Be brief."}`)
	if response.Code != 200 || len(*requests) != 2 {
		t.Fatalf("unexpected response: %d %s %#v", response.Code, response.Body.String(), *requests)
	}
	if (*requests)[0].Method != http.MethodGet || (*requests)[1].Method != http.MethodPatch || (*requests)[1].IfMatch != `"v1"` {
		t.Fatalf("expected GET then PATCH with If-Match: %#v", *requests)
	}
}

func TestV3UpstreamErrorMapping(t *testing.T) {
	router, _ := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 404, http.Header{"Agora-Request-Id": []string{"req-1"}}, `{"detail":"Agent not found","reason":"NOT_FOUND"}`
	})
	response := serve(router, http.MethodGet, "/api/v3/agents/missing", "")
	var payload map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &payload)
	if response.Code != 404 || payload["error"] != "Agent not found" || payload["reason"] != "NOT_FOUND" || payload["requestId"] != "req-1" || payload["details"] == nil {
		t.Fatalf("unexpected error mapping: %d %s", response.Code, response.Body.String())
	}
}

func TestV3CampaignActionAndSessionStop(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) { return 200, nil, `{}` })
	if response := serve(router, http.MethodPost, "/api/v3/campaigns/c1/pause", ""); response.Code != 200 {
		t.Fatalf("pause: %d %s", response.Code, response.Body.String())
	}
	if response := serve(router, http.MethodPost, "/api/v3/sessions/s1/stop", ""); response.Code != 200 {
		t.Fatalf("stop: %d %s", response.Code, response.Body.String())
	}
	if response := serve(router, http.MethodPost, "/api/v3/agents/a1/pause", ""); response.Code != 404 {
		t.Fatalf("unknown action: %d %s", response.Code, response.Body.String())
	}
	if (*requests)[0].Path != "/conversational-ai/v1/projects/app/campaigns/c1:pause" || (*requests)[1].Path != "/conversational-ai/v1/projects/app/sessions/s1:stop" {
		t.Fatalf("unexpected upstream paths: %#v", *requests)
	}
}

func TestCallValidationAndSessionStart(t *testing.T) {
	router, requests := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		if r.Header.Get("Idempotency-Key") == "" || r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("customer:secret")) {
			t.Fatal("expected idempotent call with customer credentials")
		}
		return 201, nil, `{"agent_session_id":"s1","status":"starting","create_ts":1}`
	})
	t.Setenv("AGORA_AGENTS_V3_BASE_URL", "https://agents.api.agora.io")
	if response := serve(router, http.MethodPost, "/api/call", `{"to":"12025550123","agentId":"a1","phoneNumberId":"n1"}`); response.Code != 400 {
		t.Fatalf("expected validation error, got %d", response.Code)
	}
	response := serve(router, http.MethodPost, "/api/call", `{"to":"+12025550123","agentId":"a1","phoneNumberId":"n1"}`)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"agentSessionId":"s1"`) {
		t.Fatalf("unexpected call response: %d %s", response.Code, response.Body.String())
	}
	if len(*requests) != 1 || (*requests)[0].Path != "/v1/projects/app/sessions" {
		t.Fatal("expected one session start request on the Platform endpoint")
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte((*requests)[0].Body), &sent)
	transport := jsonObject(sent["transport"])
	if len(transport) != 3 || sent["agent_id"] != "a1" || transport["type"] != "telephony" || transport["from"] != "n1" || transport["to"] != "+12025550123" {
		t.Fatalf("unexpected session start body: %s", (*requests)[0].Body)
	}
}

func TestV3RejectsMalformedInputLocally(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) { return 200, nil, `{}` })
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v3/agents?limit=ten", ""},
		{http.MethodGet, "/api/v3/sessions?started_after=yesterday", ""},
		{http.MethodPost, "/api/v3/agents", `{"agent_name":"Support","appid":"other"}`},
		{http.MethodPost, "/api/v3/numbers", `{"number":"+12025550123","sip_trunk":{"hostname":"sip.example.com"}} {}`},
	}
	for _, tc := range cases {
		if response := serve(router, tc.method, tc.path, tc.body); response.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d %s, want 400", tc.method, tc.path, response.Code, response.Body.String())
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("malformed input reached the upstream API: %#v", *requests)
	}
}

func TestV3MissingETagIsBadGateway(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) { return 200, nil, `{"agent_id":"a1"}` })
	response := serve(router, http.MethodPatch, "/api/v3/agents/a1", `{"instructions":"Be brief."}`)
	if response.Code != http.StatusBadGateway || len(*requests) != 1 {
		t.Fatalf("got %d %s after %d requests, want 502 after the GET only", response.Code, response.Body.String(), len(*requests))
	}
}

func TestV3TransportFailureIsBadGateway(t *testing.T) {
	router, _ := stubV3(t, nil)
	v3HTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	response := serve(router, http.MethodGet, "/api/v3/agents", "")
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "Could not reach") {
		t.Fatalf("got %d %s, want 502", response.Code, response.Body.String())
	}
}

func TestV3SDKValidationErrorIsBadRequest(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) { return 200, nil, `{}` })
	response := serve(router, http.MethodPost, "/api/v3/secrets", `{"name":"bad-name","secrets":{"k":"v"}}`)
	if response.Code != http.StatusBadRequest || len(*requests) != 0 {
		t.Fatalf("got %d %s after %d requests, want 400 before any request", response.Code, response.Body.String(), len(*requests))
	}
}

func TestV3ContractViolationIsBadGateway(t *testing.T) {
	router, _ := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, http.Header{"Agora-Request-Id": []string{"req-2"}}, `<html>`
	})
	response := serve(router, http.MethodGet, "/api/v3/agents/a1", "")
	var body map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusBadGateway || body["requestId"] != "req-2" || !strings.Contains(body["error"].(string), "invalid response") {
		t.Fatalf("got %d %s, want 502 with the request ID", response.Code, response.Body.String())
	}
}

func TestV3RetrieveSessionOnRegionalOrigin(t *testing.T) {
	router, _ := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		if r.Method != "GET" || r.URL.Host != "jp.agents.api.agora.io" || r.URL.Path != "/v1/projects/app/sessions/s1" {
			t.Fatalf("unexpected session request %s %s", r.Method, r.URL)
		}
		return 200, nil, `{"agent_session_id":"s1","status":"stopped","start_ts":1,"stop_ts":2}`
	})
	t.Setenv("AGORA_AGENTS_V3_BASE_URL", "https://jp.agents.api.agora.io")
	response := serve(router, http.MethodGet, "/api/v3/sessions/s1", "")
	// Clause GA returns lowercase session status values; the SDK keeps them lowercase.
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"status":"stopped"`) {
		t.Fatalf("unexpected session detail %d %s", response.Code, response.Body.String())
	}
}

func TestCallReportsLowercaseStartingStatus(t *testing.T) {
	router, _ := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 201, nil, `{"agent_session_id":"s1","agent_id":"a1","agent_name":"Support","status":"STARTING","create_ts":1,"start_ts":null,"stop_ts":null,"labels":{},"failure":null}`
	})
	response := serve(router, http.MethodPost, "/api/call", `{"to":"+12025550123","agentId":"a1","phoneNumberId":"n1"}`)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"status":"starting"`) {
		t.Fatalf("unexpected call response: %d %s", response.Code, response.Body.String())
	}
}

func TestV3CreatePreservesUpstreamCreatedStatus(t *testing.T) {
	router, _ := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 201, nil, `{"agent_id":"a1","agent_name":"Support","create_ts":1,"update_ts":1}`
	})
	response := serve(router, http.MethodPost, "/api/v3/agents", `{"agent_name":"Support"}`)
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"agent_id":"a1"`) {
		t.Fatalf("got %d %s, want 201", response.Code, response.Body.String())
	}
}

func TestV3ForwardsOptionalIdempotencyKey(t *testing.T) {
	var keys []string
	router, requests := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			return 201, nil, `{"name":"providers","keys":[{"key":"k","create_ts":1,"update_ts":1}],"create_ts":1,"update_ts":1}`
		}
		return 201, nil, `{"campaign_id":"c1","name":"Follow-up","status":"scheduled"}`
	})
	key := map[string]string{"Idempotency-Key": "6f1c1d0e-6c1b-4f53-9a43-5d0f4f0d2b8e"}
	if response := serveWithHeaders(router, http.MethodPost, "/api/v3/secrets", `{"name":"providers","secrets":{"k":"v"}}`, key); response.Code != http.StatusCreated {
		t.Fatalf("secret create: %d %s", response.Code, response.Body.String())
	}
	if response := serve(router, http.MethodPost, "/api/v3/secrets", `{"name":"providers","secrets":{"k":"v"}}`); response.Code != http.StatusCreated {
		t.Fatalf("secret create without key: %d %s", response.Code, response.Body.String())
	}
	campaign := `{"name":"Follow-up","agent_id":"a1","transport":{"type":"telephony","from":["n1"]},"contacts":[{"phone":"+12025550123"},{"phone":"alice.ext-1001"}],"schedule":{"mode":"immediate"}}`
	if response := serveWithHeaders(router, http.MethodPost, "/api/v3/campaigns", campaign, key); response.Code != http.StatusCreated {
		t.Fatalf("campaign create: %d %s", response.Code, response.Body.String())
	}
	if len(*requests) != 3 || keys[0] != key["Idempotency-Key"] || keys[1] != "" || keys[2] != key["Idempotency-Key"] {
		t.Fatalf("unexpected idempotency keys %q for %#v", keys, *requests)
	}
	// Clause GA accepts non-E.164 campaign destinations such as SIP user parts.
	if !strings.Contains((*requests)[2].Body, `"phone":"alice.ext-1001"`) {
		t.Fatalf("campaign contacts were not forwarded: %s", (*requests)[2].Body)
	}
}

func TestV3SessionActions(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, nil, `{"agent_session_id":"s1","channel":"room","start_ts":1}`
	})
	cases := []struct{ action, body, sent string }{
		{"speak", `{"text":"One moment please.","if_busy":"queue","interruption":"off"}`, `{"text":"One moment please.","if_busy":"queue","interruption":"off"}`},
		{"inject", `{"messages":[{"role":"user","content":"What's my balance?"}],"if_busy":{"speaking":"interrupt"}}`, `{"messages":[{"role":"user","content":"What's my balance?"}],"if_busy":{"speaking":"interrupt"}}`},
		{"interrupt", "", ""},
	}
	for i, tc := range cases {
		response := serve(router, http.MethodPost, "/api/v3/sessions/s1/"+tc.action, tc.body)
		if response.Code != 200 || !strings.Contains(response.Body.String(), `"agent_session_id":"s1"`) {
			t.Fatalf("%s: %d %s", tc.action, response.Code, response.Body.String())
		}
		got := (*requests)[i]
		if got.Method != http.MethodPost || got.Path != "/conversational-ai/v1/projects/app/sessions/s1:"+tc.action || strings.TrimSpace(got.Body) != tc.sent {
			t.Fatalf("%s: unexpected upstream request %#v", tc.action, got)
		}
	}
	invalid := []struct{ path, body string }{
		{"/api/v3/sessions/s1/inject", `{"messages":[{"role":"assistant","content":"hi"}]}`},
		{"/api/v3/sessions/s1/speak", `{"text":"   "}`},
		{"/api/v3/sessions/s1/speak", `{"text":"hi","if_busy":"merge"}`},
		{"/api/v3/sessions/s1/interrupt", `{"reason":"x"}`},
	}
	for _, tc := range invalid {
		if response := serve(router, http.MethodPost, tc.path, tc.body); response.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d %s, want 400", tc.path, tc.body, response.Code, response.Body.String())
		}
	}
	if response := serve(router, http.MethodGet, "/api/v3/sessions/s1/speak", ""); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET action: got %d, want 405", response.Code)
	}
	if len(*requests) != len(cases) {
		t.Fatalf("invalid actions reached the upstream API: %#v", *requests)
	}
}

func TestV3SessionListUsesGAFilters(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, nil, `{"data":{"count":0,"list":[]},"has_more":false,"next_cursor":null}`
	})
	response := serve(router, http.MethodGet, "/api/v3/sessions?status=RUNNING,stopped&order=create_ts.desc&limit=20", "")
	if response.Code != 200 {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
	query := (*requests)[0].Query
	if strings.Contains(query, "order") || !strings.Contains(query, "status=running%2Cstopped") {
		t.Fatalf("unexpected session list query %q", query)
	}
	if response := serve(router, http.MethodGet, "/api/v3/sessions?status=done", ""); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid status filter: got %d, want 400", response.Code)
	}
}

func TestV3NumberPatchPassesGAInbound(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, http.Header{"Etag": []string{`"v1"`}}, `{"number_id":"n1","number":"+12025550123","inbound":null,"create_ts":1}`
	})
	bind := `{"inbound":{"agent_id":"a1","call_policy":{"max_call_duration_ms":1800000,"transfer_enabled":true,"transfer":[{"to":"+12025550100","condition":"The caller asks for a person."}]}}}`
	if response := serve(router, http.MethodPatch, "/api/v3/numbers/n1", bind); response.Code != 200 {
		t.Fatalf("bind: %d %s", response.Code, response.Body.String())
	}
	if response := serve(router, http.MethodPatch, "/api/v3/numbers/n1", `{"inbound":null}`); response.Code != 200 {
		t.Fatalf("unbind: %d %s", response.Code, response.Body.String())
	}
	if len(*requests) != 4 || (*requests)[1].IfMatch != `"v1"` || (*requests)[3].Body != `{"inbound":null}` {
		t.Fatalf("unexpected number requests %#v", *requests)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte((*requests)[1].Body), &sent)
	inbound := jsonObject(sent["inbound"])
	if inbound["agent_id"] != "a1" || jsonObject(inbound["call_policy"])["max_call_duration_ms"] != float64(1800000) {
		t.Fatalf("unexpected bind body %s", (*requests)[1].Body)
	}
}

// studioAgentBody mirrors buildAgentBody in agent-studio-panel.tsx.
const studioAgentBody = `{"agent_name":"Outbound concierge","instructions":"Be brief.","greeting":{"mode":"text","text":"Hello"},"variables":{"call_outcome":{"type":"str","extract":true,"description":"Outcome"}},"pipeline":{"mode":"cascaded","asr":{"vendor":"ares","language":"en-US","credential":{"mode":"managed"},"params":{"keywords":["Agora"]}},"llm":{"vendor":"openai","style":"openai","max_history":10,"failure_message":"Please hold on a second.","url":"https://api.openai.com/v1/chat/completions","params":{"model":"gpt-4o-mini"},"credential":{"mode":"managed"}},"tts":{"vendor":"minimax","params":{"url":"wss://api-uw.minimax.io/ws/v1/t2a_v2","model":"speech-2.8-turbo","voice_setting":{"voice_id":"English_radiant_girl","speed":1},"audio_setting":{"sample_rate":24000}},"credential":{"mode":"managed"}},"turn_detection":{"start_of_speech":{"type":"vad","prefix_padding_ms":800},"end_of_speech":{"type":"vad","silence_duration_ms":480},"interruption":{"mode":"start_of_speech"}},"silence_config":{"enabled":true,"action":"think","content":"politely ask if the user is still online","timeout_ms":10000}}}`

func TestV3StudioAgentBodiesPassSDKValidation(t *testing.T) {
	router, requests := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		status := 200
		if r.Method == http.MethodPost {
			status = 201
		}
		return status, http.Header{"Etag": []string{`"v1"`}}, `{"agent_id":"a1","agent_name":"Outbound concierge","create_ts":1,"update_ts":1}`
	})
	if response := serve(router, http.MethodPost, "/api/v3/agents", studioAgentBody); response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	// A merge patch switching a BYOK Deepgram ASR to managed ARES: removed keys
	// become null, the managed credential has no fields, and pipeline is never null.
	patch := `{"agent_name":"Outbound concierge","pipeline":{"mode":"cascaded","asr":{"vendor":"ares","language":"en-US","credential":{"mode":"managed"},"params":null},"tts":{"vendor":"minimax","credential":{"mode":"managed"},"params":{"voice_setting":{"voice_id":"English_radiant_girl","speed":1}}}}}`
	if response := serve(router, http.MethodPatch, "/api/v3/agents/a1", patch); response.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", response.Code, response.Body.String())
	}
	if len(*requests) != 3 || strings.Contains((*requests)[2].Body, `"fields"`) || strings.Contains((*requests)[2].Body, `"pipeline":null`) {
		t.Fatalf("unexpected agent requests %#v", *requests)
	}
	// GA: pipeline is optional but never null, and never an empty object on create.
	if response := serve(router, http.MethodPatch, "/api/v3/agents/a1", `{"pipeline":null}`); response.Code != http.StatusBadRequest {
		t.Errorf("patch pipeline null: got %d %s, want 400", response.Code, response.Body.String())
	}
	if response := serve(router, http.MethodPost, "/api/v3/agents", `{"agent_name":"Empty","pipeline":{}}`); response.Code != http.StatusBadRequest {
		t.Errorf("create empty pipeline: got %d %s, want 400", response.Code, response.Body.String())
	}
	writes := 0
	for _, request := range *requests {
		if request.Method != http.MethodGet {
			writes++
		}
	}
	if writes != 2 {
		t.Fatalf("invalid pipelines were written upstream: %#v", *requests)
	}
}
