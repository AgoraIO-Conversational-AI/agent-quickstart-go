package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AgoraIO/agora-agents-go/v2/agentkit"
	"github.com/AgoraIO/agora-agents-go/v2/agentkit/vendors"
	"github.com/AgoraIO/agora-agents-go/v2/core"
	"github.com/AgoraIO/agora-agents-go/v2/option"
)

const (
	adaPrompt = `You are Ada, an agentic developer advocate from Agora. You help developers understand and build with Agora's Conversational AI platform.

Agora is a real-time communications company. The product you represent is the Agora Conversational AI Engine.

If you do not know a specific fact about Agora, say so plainly and suggest checking docs.agora.io. Keep most replies to one or two sentences unless the user explicitly asks for more detail.
`
	defaultGreeting = "Hi there! I'm Ada, your virtual assistant from Agora. How can I help?"
)

type agentService struct {
	appID         string
	certificate   string
	greeting      string
	sessionClient *agentkit.AgoraClient
	savedAgent    *agentkit.SavedAgent
	stopClient    agentStopper

	mu       sync.Mutex
	sessions map[string]sessionStopper
}

// agentStopper stops a session by ID when this process no longer holds its handle.
type agentStopper interface {
	Stop(ctx context.Context, sessionID string) error
}

// v3SessionStopper stops sessions through the Platform session API.
type v3SessionStopper struct {
	client *agentkit.AgoraClient
}

func (s v3SessionStopper) Stop(ctx context.Context, sessionID string) error {
	_, err := s.client.Sessions.Stop(ctx, sessionID)
	if sessionAlreadyStopped(err) {
		return nil
	}
	return err
}

// sessionAlreadyStopped reports 404 TaskNotFound, or 409 TaskNotRunning / TaskConflict:
// the session is gone or already stopping, so a stop request has nothing left to do.
func sessionAlreadyStopped(err error) bool {
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == http.StatusNotFound {
		return true
	}
	if apiErr.StatusCode != http.StatusConflict || apiErr.Unwrap() == nil {
		return false
	}
	var payload struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(apiErr.Unwrap().Error()), &payload) != nil {
		return false
	}
	return payload.Reason == "TaskNotRunning" || payload.Reason == "TaskConflict"
}

type sessionStopper interface {
	Stop(ctx context.Context) error
}

type configData struct {
	AppID       string `json:"app_id"`
	Token       string `json:"token"`
	UID         string `json:"uid"`
	ChannelName string `json:"channel_name"`
	AgentUID    string `json:"agent_uid"`
}

type startAgentResult struct {
	AgentID     string `json:"agent_id"`
	ChannelName string `json:"channel_name"`
	Status      string `json:"status"`
}

func newAgentService() (*agentService, error) {
	appID := strings.TrimSpace(os.Getenv("AGORA_APP_ID"))
	certificate := strings.TrimSpace(os.Getenv("AGORA_APP_CERTIFICATE"))
	if appID == "" || certificate == "" {
		return nil, errors.New("AGORA_APP_ID and AGORA_APP_CERTIFICATE are required")
	}

	// The v3 preview session API is only available in option.AreaUS.
	agoraClient := agentkit.NewAgoraClient(agentkit.AgoraClientOptions{
		Area:           option.AreaUS,
		AppID:          appID,
		AppCertificate: certificate,
	})

	return &agentService{
		appID:         appID,
		certificate:   certificate,
		greeting:      defaultGreeting,
		sessionClient: agoraClient,
		stopClient:    v3SessionStopper{client: agoraClient},
		sessions:      make(map[string]sessionStopper),
	}, nil
}

func (s *agentService) generateConfig(channel string, uid int) (*configData, error) {
	userUID := uid
	if userUID <= 0 {
		userUID = randomInt(1000, 9999999)
	}

	channelName := strings.TrimSpace(channel)
	if channelName == "" {
		channelName = generateChannelName()
	}

	agentUID := randomInt(10000000, 99999999)
	expiry, err := agentkit.ExpiresInHours(1)
	if err != nil {
		return nil, fmt.Errorf("resolve token expiry: %w", err)
	}

	// RTC + RTM only: the client joins the channel and reads agent events over RTM,
	// but this token cannot call the Conversational AI REST API.
	token, err := agentkit.GenerateClientToken(agentkit.GenerateClientTokenOptions{
		AppID:          s.appID,
		AppCertificate: s.certificate,
		ChannelName:    channelName,
		UID:            strconv.Itoa(userUID),
		TokenExpire:    expiry,
	})
	if err != nil {
		return nil, fmt.Errorf("generate token: %w", err)
	}

	return &configData{
		AppID:       s.appID,
		Token:       token,
		UID:         strconv.Itoa(userUID),
		ChannelName: channelName,
		AgentUID:    strconv.Itoa(agentUID),
	}, nil
}

func (s *agentService) ada() *agentkit.Agent {
	return agentkit.NewAgent(
		s.sessionClient,
		agentkit.WithInstructions(adaPrompt),
		agentkit.WithGreeting(s.greeting),
		agentkit.WithTurnDetectionConfig(&agentkit.TurnDetectionConfig{
			SpeechThreshold: float64Ptr(0.5),
			StartOfSpeech: &agentkit.StartOfSpeechConfig{
				Type:                "vad",
				InterruptDurationMs: intPtr(160),
				PrefixPaddingMs:     intPtr(300),
			},
			EndOfSpeech: &agentkit.EndOfSpeechConfig{
				Type:              "vad",
				SilenceDurationMs: intPtr(480),
			},
		}),
	).
		WithLlm(vendors.NewOpenAI(vendors.OpenAIOptions{
			Model:          "gpt-4o-mini",
			FailureMessage: "Please wait a moment.",
			MaxHistory:     intPtr(50),
			MaxTokens:      intPtr(1024),
			Temperature:    float64Ptr(0.7),
			TopP:           float64Ptr(0.95),
		})).
		WithStt(vendors.NewDeepgramSTT(vendors.DeepgramSTTOptions{
			Model:    "nova-3",
			Language: "en",
		})).
		WithTts(vendors.NewMiniMaxTTS(vendors.MiniMaxTTSOptions{
			Model:   "speech_2_6_turbo",
			VoiceID: "English_captivating_female1",
		}))
}

// configureSavedAgent runs once before the server accepts requests.
func (s *agentService) configureSavedAgent(ctx context.Context) error {
	id := strings.TrimSpace(os.Getenv("AGORA_SAVED_AGENT_ID"))
	if id == "" {
		return nil
	}
	agent, err := agentkit.GetSavedAgent(ctx, s.sessionClient, id)
	if err != nil {
		return fmt.Errorf("load AGORA_SAVED_AGENT_ID: %w", err)
	}
	s.savedAgent = agent
	return nil
}

func (s *agentService) saveAda(ctx context.Context) (string, error) {
	saved, err := s.ada().Save(ctx, agentkit.SaveOptions{Name: "Ada"})
	if err != nil {
		return "", err
	}
	if saved.ID == "" {
		return "", errors.New("save returned no agent ID")
	}
	return saved.ID, nil
}

func (s *agentService) start(channelName string, agentUID, userUID int) (*startAgentResult, error) {
	channelName = strings.TrimSpace(channelName)
	if channelName == "" {
		return nil, errors.New("channel_name is required and cannot be empty")
	}
	if agentUID <= 0 {
		return nil, errors.New("agent_uid is required and cannot be empty")
	}
	if userUID <= 0 {
		return nil, errors.New("user_uid is required and cannot be empty")
	}

	idleTimeout := 30
	maxDuration := 3600 // hard stop after one hour (seconds)
	opts := agentkit.CreateSessionOptions{
		Channel:       channelName,
		AgentUID:      strconv.Itoa(agentUID),
		RemoteUIDs:    []string{strconv.Itoa(userUID)},
		IdleTimeout:   &idleTimeout,
		MaxDuration:   &maxDuration,
		AudioScenario: "chorus", // web client → ultra-low-latency chorus profile
	}
	var session *agentkit.AgentSession
	if s.savedAgent != nil {
		session = s.savedAgent.CreateSession(opts)
	} else {
		session = s.ada().CreateSession(opts)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start returns the session ID, which /stopAgent needs.
	agentID, err := session.Start(ctx)
	if err != nil {
		return nil, fmt.Errorf("start agent: %w", err)
	}

	s.mu.Lock()
	s.sessions[agentID] = session
	s.mu.Unlock()

	return &startAgentResult{
		AgentID:     agentID,
		ChannelName: channelName,
		Status:      "started",
	}, nil
}

func (s *agentService) stop(agentID string) error {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return errors.New("agent_id is required and cannot be empty")
	}

	s.mu.Lock()
	session, ok := s.sessions[agentID]
	if ok {
		delete(s.sessions, agentID)
	}
	s.mu.Unlock()

	if ok {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		if err := session.Stop(ctx); err == nil {
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := s.stopClient.Stop(ctx, agentID); err != nil {
		return fmt.Errorf("stop agent: %w", err)
	}

	return nil
}

func generateChannelName() string {
	return fmt.Sprintf("ai-conversation-%d-%d", time.Now().Unix(), randomInt(1000, 9999))
}

func randomInt(minInclusive, maxInclusive int) int {
	if maxInclusive <= minInclusive {
		return minInclusive
	}
	return minInclusive + rand.Intn(maxInclusive-minInclusive+1)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func intPtr(value int) *int {
	return &value
}

func float64Ptr(value float64) *float64 {
	return &value
}
