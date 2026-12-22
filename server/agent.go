package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AgoraIO/agora-agents-go/v2/agentkit"
	"github.com/AgoraIO/agora-agents-go/v2/agentkit/cn"
	cnvendors "github.com/AgoraIO/agora-agents-go/v2/agentkit/cn/vendors"
	"github.com/AgoraIO/agora-agents-go/v2/agentkit/vendors"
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
	area          option.Area
	regional      *regionalProviders
	sessionClient *agentkit.AgoraClient
	stopClient    agentStopper

	mu       sync.Mutex
	sessions map[string]sessionStopper
}

type agentStopper interface {
	StopAgent(ctx context.Context, agentID string) error
}

type sessionStopper interface {
	Stop(ctx context.Context) error
}

// sessionCreator is satisfied by both the global agentkit.Agent and cn.Agent.
type sessionCreator interface {
	CreateSession(opts agentkit.CreateSessionOptions) *agentkit.AgentSession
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

	area, err := parseArea(os.Getenv("AGORA_AREA"))
	if err != nil {
		return nil, err
	}

	var regional *regionalProviders
	var agoraClient *agentkit.AgoraClient
	if area == option.AreaCN {
		// Some Console regions use their own provider catalog and the cn facade.
		regional, err = loadRegionalProviders()
		if err != nil {
			return nil, err
		}
		agoraClient = cn.NewAgoraClient(cn.ClientOptions{
			AppID:          appID,
			AppCertificate: certificate,
		})
	} else {
		agoraClient = agentkit.NewAgoraClient(agentkit.AgoraClientOptions{
			Area:           area,
			AppID:          appID,
			AppCertificate: certificate,
		})
	}

	return &agentService{
		appID:         appID,
		certificate:   certificate,
		greeting:      defaultGreeting,
		area:          area,
		regional:      regional,
		sessionClient: agoraClient,
		stopClient:    agoraClient,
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

	expiresIn, err := agentkit.ExpiresInHours(1)
	if err != nil {
		return nil, fmt.Errorf("resolve session expiry: %w", err)
	}

	enableStringUID := false
	idleTimeout := 30

	agent := s.buildAgent()

	session := agent.CreateSession(agentkit.CreateSessionOptions{
		Channel:         channelName,
		AgentUID:        strconv.Itoa(agentUID),
		RemoteUIDs:      []string{strconv.Itoa(userUID)},
		EnableStringUID: &enableStringUID,
		IdleTimeout:     &idleTimeout,
		ExpiresIn:       expiresIn,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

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

// buildAgent returns the agent for the configured AGORA_AREA. Every area
// shares the same agent options; only the provider chain differs.
func (s *agentService) buildAgent() sessionCreator {
	enableRTM := true
	enableTools := true
	enableErrorMessage := true
	enableMetrics := true
	dataChannel := agentkit.ParametersDataChannel("rtm")
	speechThreshold := 0.5
	endOfSpeechMode := agentkit.EndOfSpeechMode("vad")
	interruptDurationMs := 160
	prefixPaddingMs := 300
	silenceDurationMs := 480

	opts := []agentkit.AgentOption{
		agentkit.WithInstructions(adaPrompt),
		agentkit.WithGreeting(s.greeting),
		agentkit.WithFailureMessage("Please wait a moment."),
		agentkit.WithMaxHistory(50),
		agentkit.WithTurnDetectionConfig(&agentkit.TurnDetectionConfig{
			Config: &agentkit.TurnDetectionNestedConfig{
				SpeechThreshold: &speechThreshold,
				StartOfSpeech: &agentkit.StartOfSpeechConfig{
					Mode: agentkit.StartOfSpeechMode("vad"),
					VadConfig: &agentkit.StartOfSpeechVadConfig{
						InterruptDurationMs: &interruptDurationMs,
						PrefixPaddingMs:     &prefixPaddingMs,
					},
				},
				EndOfSpeech: &agentkit.EndOfSpeechConfig{
					Mode: &endOfSpeechMode,
					VadConfig: &agentkit.EndOfSpeechVadConfig{
						SilenceDurationMs: &silenceDurationMs,
					},
				},
			},
		}),
		agentkit.WithAdvancedFeatures(&agentkit.AdvancedFeatures{
			EnableRtm:   &enableRTM,
			EnableTools: &enableTools,
		}),
		agentkit.WithParameters(&agentkit.SessionParams{
			DataChannel:        &dataChannel,
			EnableErrorMessage: &enableErrorMessage,
			EnableMetrics:      &enableMetrics,
		}),
		// web client → ultra-low-latency chorus profile
		agentkit.WithAudioScenario(agentkit.ParametersAudioScenario("chorus")),
	}

	if s.area == option.AreaCN {
		return cn.NewAgent(s.sessionClient, opts...).
			WithLlm(cnvendors.NewAliyun(cnvendors.AliyunOptions{
				APIKey:          s.regional.llmAPIKey,
				BaseURL:         s.regional.llmURL,
				Model:           s.regional.llmModel,
				GreetingMessage: s.greeting,
				FailureMessage:  "Please wait a moment.",
				MaxHistory:      intPtr(15),
				MaxTokens:       intPtr(1024),
				Temperature:     float64Ptr(0.7),
				TopP:            float64Ptr(0.95),
			})).
			WithStt(cnvendors.NewFengmingSTT()).
			WithTts(cnvendors.NewMiniMaxTTS(cnvendors.MiniMaxTTSOptions{
				Key:          s.regional.ttsAPIKey,
				Model:        s.regional.ttsModel,
				VoiceSetting: &cnvendors.MiniMaxVoiceSetting{VoiceID: s.regional.ttsVoiceID},
				AudioSetting: &cnvendors.MiniMaxAudioSetting{SampleRate: regionalTTSSampleRate},
			}))
	}

	return agentkit.NewAgent(s.sessionClient, opts...).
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

	if err := s.stopClient.StopAgent(ctx, agentID); err != nil {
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
