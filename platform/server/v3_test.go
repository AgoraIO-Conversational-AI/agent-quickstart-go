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
	return serveWithKey(router, method, path, body, "")
}

func serveWithKey(router *gin.Engine, method, path, body, idempotencyKey string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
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
	if len(transport) != 4 || sent["agent_id"] != "a1" || transport["type"] != "telephony" || transport["from"] != "n1" || transport["to"] != "+12025550123" {
		t.Fatalf("unexpected session start body: %s", (*requests)[0].Body)
	}
	if hangUp := jsonObject(jsonObject(transport["call_policy"])["end_call"])["on_user_request"]; hangUp != true {
		t.Fatalf("the agent should hang up on goodbye by default: %s", (*requests)[0].Body)
	}
	serve(router, http.MethodPost, "/api/call", `{"to":"+12025550123","agentId":"a1","phoneNumberId":"n1","hangUpOnGoodbye":false}`)
	if len(*requests) != 2 || strings.Contains((*requests)[1].Body, `"on_user_request":true`) {
		t.Fatalf("hangUpOnGoodbye=false was ignored: %#v", *requests)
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

func TestV3RetrieveSessionOnProductionOrigin(t *testing.T) {
	router, _ := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		if r.Method != "GET" || r.URL.Host != "agents.api.agora.io" || r.URL.Path != "/v1/projects/app/sessions/s1" {
			t.Fatalf("unexpected session request %s %s", r.Method, r.URL)
		}
		return 200, nil, `{"agent_session_id":"s1","status":"STOPPED","start_ts":1,"stop_ts":2}`
	})
	t.Setenv("AGORA_AGENTS_V3_BASE_URL", "") // blank means the SDK default
	response := serve(router, http.MethodGet, "/api/v3/sessions/s1", "")
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"status":"stopped"`) {
		t.Fatalf("unexpected session detail %d %s", response.Code, response.Body.String())
	}
}

// Partial stages and nulls sent by the agent editor pass SDK validation unchanged.
func TestV3AgentPatchAcceptsEditorUpdates(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, http.Header{"Etag": []string{`"v1"`}}, `{"agent_id":"a1","agent_name":"Support","create_ts":1,"update_ts":1}`
	})
	patch := `{"pipeline":{"asr":{"credential":{"fields":{"key":"$secrets.providers.azure"},"mode":"byok"},"params":{"keywords":null,"language":"en-US"},"vendor":"microsoft"},"llm":{"params":{"model":"gpt-4.1"}},"tts":{"credential":{"mode":"managed"},"params":{"url":null},"url":null}},"variables":{"outcome":{"extract":false,"options":null}}}`
	response := serve(router, http.MethodPatch, "/api/v3/agents/a1", patch)
	if response.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", response.Code, response.Body.String())
	}
	if len(*requests) != 2 || strings.TrimSpace((*requests)[1].Body) != patch {
		t.Fatalf("unexpected agent requests %#v", *requests)
	}
}

func TestV3CampaignAcceptsNumberListAndSIPUsernames(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 201, nil, `{"campaign_id":"c1","name":"Follow-up","status":"scheduled"}`
	})
	campaign := `{"name":"Follow-up","agent_id":"a1","transport":{"type":"telephony","from":["n1"]},"contacts":[{"phone":"+12025550123"},{"phone":"front-desk"}],"schedule":{"mode":"immediate"}}`
	if response := serve(router, http.MethodPost, "/api/v3/campaigns", campaign); response.Code != http.StatusCreated {
		t.Fatalf("campaign create: %d %s", response.Code, response.Body.String())
	}
	if sent := (*requests)[0].Body; !strings.Contains(sent, `"from":["n1"]`) || !strings.Contains(sent, `"phone":"front-desk"`) {
		t.Fatalf("unexpected campaign body %s", sent)
	}
}

func TestCallRequiresE164Destination(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) { return 201, nil, `{}` })
	for _, to := range []string{"15555550123", "+05555550123", "+1555555012345678", "front-desk"} {
		response := serve(router, http.MethodPost, "/api/call", `{"to":"`+to+`","agentId":"a1","phoneNumberId":"n1"}`)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", to, response.Code, response.Body.String())
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("invalid destinations reached the upstream API: %#v", *requests)
	}
}

func TestV3ForwardsOptionalIdempotencyKey(t *testing.T) {
	var keys []string
	router, _ := stubV3(t, func(r *http.Request) (int, http.Header, string) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			return 201, nil, `{"name":"providers","keys":[{"key":"k","create_ts":1,"update_ts":1}],"create_ts":1,"update_ts":1}`
		}
		return 201, nil, `{"campaign_id":"c1","name":"Follow-up","status":"scheduled"}`
	})
	const key = "6f1c1d0e-6c1b-4f53-9a43-5d0f4f0d2b8e"
	secret := `{"name":"providers","secrets":{"k":"v"}}`
	campaign := `{"name":"Follow-up","agent_id":"a1","transport":{"type":"telephony","from":["n1"]},"contacts":[{"phone":"+12025550123"}],"schedule":{"mode":"immediate"}}`
	for _, tc := range []struct{ path, body, key string }{
		{"/api/v3/secrets", secret, key}, {"/api/v3/secrets", secret, ""}, {"/api/v3/campaigns", campaign, key},
	} {
		if response := serveWithKey(router, http.MethodPost, tc.path, tc.body, tc.key); response.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", tc.path, response.Code, response.Body.String())
		}
	}
	if len(keys) != 3 || keys[0] != key || keys[1] != "" || keys[2] != key {
		t.Fatalf("unexpected idempotency keys %q", keys)
	}
}

func TestV3SessionActions(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 200, nil, `{"agent_session_id":"s1","channel":"room","start_ts":1}`
	})
	cases := []struct{ action, body string }{
		{"speak", `{"text":"One moment please.","if_busy":"queue"}`},
		{"inject", `{"messages":[{"role":"user","content":"What's my balance?"}]}`},
		{"interrupt", ""},
	}
	for i, tc := range cases {
		response := serve(router, http.MethodPost, "/api/v3/sessions/s1/"+tc.action, tc.body)
		if response.Code != 200 || !strings.Contains(response.Body.String(), `"agent_session_id":"s1"`) {
			t.Fatalf("%s: %d %s", tc.action, response.Code, response.Body.String())
		}
		got := (*requests)[i]
		if got.Method != http.MethodPost || !strings.HasSuffix(got.Path, "/projects/app/sessions/s1:"+tc.action) || strings.TrimSpace(got.Body) != tc.body {
			t.Fatalf("%s: unexpected upstream request %#v", tc.action, got)
		}
	}
	invalid := []struct{ action, body string }{
		{"speak", `{}`},
		{"speak", `{"text":"   "}`},
		{"speak", `{"text":"` + strings.Repeat("é", 257) + `"}`}, // 514 UTF-8 bytes
		{"speak", `{"text":"hi","if_busy":"merge"}`},
		{"speak", `{"text":"hi","agent_session_id":"other"}`},
		{"inject", `{"messages":[{"role":"assistant","content":"hi"}]}`},
		{"interrupt", `{"text":"no body allowed"}`},
		{"interrupt", `{}`},
	}
	for _, tc := range invalid {
		if response := serve(router, http.MethodPost, "/api/v3/sessions/s1/"+tc.action, tc.body); response.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d %s, want 400", tc.action, tc.body, response.Code, response.Body.String())
		}
	}
	if response := serve(router, http.MethodGet, "/api/v3/sessions/s1/speak", ""); response.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET speak: got %d, want 405", response.Code)
	}
	if response := serve(router, http.MethodPost, "/api/v3/campaigns/c1/speak", "{}"); response.Code != http.StatusNotFound {
		t.Errorf("campaign speak: got %d, want 404", response.Code)
	}
	if len(*requests) != len(cases) {
		t.Fatalf("invalid actions reached the upstream API: %#v", *requests)
	}
}

func TestV3AgentCreateAcceptsGenericHTTPTTSAndAresKeywords(t *testing.T) {
	router, requests := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return 201, nil, `{"agent_id":"a1","agent_name":"Support","create_ts":1,"update_ts":1}`
	})
	agent := `{"agent_name":"Support","pipeline":{"mode":"cascaded","asr":{"vendor":"ares","language":"en-US","params":{"keywords":["Agora","ConvoAI"]},"credential":{"mode":"managed"}},"llm":{"vendor":"openai","params":{"model":"gpt-4o-mini"},"credential":{"mode":"managed"}},"tts":{"vendor":"generic_http","url":"https://tts.example.com/v1/audio/speech","params":{"model":"tts-1","voice":"alloy"},"credential":{"mode":"byok","fields":{"api_key":"$secrets.providers.tts"}}}}}`
	response := serve(router, http.MethodPost, "/api/v3/agents", agent)
	if response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte((*requests)[0].Body), &sent)
	asr := jsonObject(jsonObject(sent["pipeline"])["asr"])
	if keywords, _ := jsonObject(asr["params"])["keywords"].([]any); len(keywords) != 2 {
		t.Fatalf("expected ARES keywords in params, got %v", asr)
	}
	tts := jsonObject(jsonObject(sent["pipeline"])["tts"])
	if tts["url"] != "https://tts.example.com/v1/audio/speech" || jsonObject(tts["params"])["url"] != nil {
		t.Fatalf("expected the endpoint in the stage url, got %v", tts)
	}
}

func TestV3KeepsUpstreamSuccessStatus(t *testing.T) {
	status := 201
	router, _ := stubV3(t, func(*http.Request) (int, http.Header, string) {
		return status, nil, `{"agent_id":"a1","agent_name":"Support","create_ts":1,"update_ts":1}`
	})
	response := serve(router, http.MethodPost, "/api/v3/agents", `{"agent_name":"Support"}`)
	if response.Code != 201 || !strings.Contains(response.Body.String(), `"agent_id":"a1"`) {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	status = 200
	if response := serve(router, http.MethodGet, "/api/v3/agents/a1", ""); response.Code != 200 {
		t.Fatalf("get: %d %s", response.Code, response.Body.String())
	}
}
