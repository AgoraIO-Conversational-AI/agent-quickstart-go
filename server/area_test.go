package main

import (
	"strings"
	"testing"

	"github.com/AgoraIO/agora-agents-go/v2/agentkit"
	"github.com/AgoraIO/agora-agents-go/v2/agentkit/cn"
	"github.com/AgoraIO/agora-agents-go/v2/option"
)

func TestParseArea(t *testing.T) {
	cases := map[string]option.Area{
		"":              option.AreaUS,
		"US":            option.AreaUS,
		"us":            option.AreaUS,
		" EU ":          option.AreaEU,
		"ap":            option.AreaAP,
		"CN":            option.AreaCN,
		"cn":            option.AreaCN,
		"NORTH_AMERICA": option.AreaUS,
		"europe":        option.AreaEU,
		"ASIA_PACIFIC":  option.AreaAP,
		"CHINA":         option.AreaCN,
	}
	for value, want := range cases {
		got, err := parseArea(value)
		if err != nil {
			t.Fatalf("parseArea(%q) returned error: %v", value, err)
		}
		if got != want {
			t.Fatalf("parseArea(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestParseAreaRejectsUnknownValue(t *testing.T) {
	_, err := parseArea("MARS")
	if err == nil {
		t.Fatal("expected an error for an unknown AGORA_AREA")
	}
	for _, name := range []string{"MARS", "US", "EU", "AP", "CN"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("expected error to mention %s, got %q", name, err)
		}
	}
}

func setRequiredEnv(t *testing.T, area string) {
	t.Helper()
	t.Setenv("AGORA_APP_ID", "0123456789abcdef0123456789abcdef")
	t.Setenv("AGORA_APP_CERTIFICATE", "fedcba9876543210fedcba9876543210")
	t.Setenv("AGORA_AREA", area)
	for _, key := range []string{"LLM_API_KEY", "LLM_URL", "LLM_MODEL", "TTS_API_KEY", "TTS_MODEL", "TTS_VOICE_ID"} {
		t.Setenv(key, "")
	}
}

func TestNewAgentServiceRejectsUnknownArea(t *testing.T) {
	setRequiredEnv(t, "MARS")
	if _, err := newAgentService(); err == nil || !strings.Contains(err.Error(), "AGORA_AREA") {
		t.Fatalf("expected AGORA_AREA error, got %v", err)
	}
}

func TestNewAgentServiceRequiresRegionalKeys(t *testing.T) {
	setRequiredEnv(t, "CN")
	_, err := newAgentService()
	if err == nil {
		t.Fatal("expected an error without LLM_API_KEY and TTS_API_KEY")
	}
	if !strings.Contains(err.Error(), "LLM_API_KEY") || !strings.Contains(err.Error(), "TTS_API_KEY") {
		t.Fatalf("expected both missing keys in error, got %q", err)
	}

	t.Setenv("LLM_API_KEY", "llm-key")
	_, err = newAgentService()
	if err == nil || !strings.Contains(err.Error(), "TTS_API_KEY") || strings.Contains(err.Error(), "LLM_API_KEY") {
		t.Fatalf("expected only TTS_API_KEY in error, got %v", err)
	}
}

func TestBuildAgentUsesManagedProvidersByDefault(t *testing.T) {
	setRequiredEnv(t, "")
	service, err := newAgentService()
	if err != nil {
		t.Fatalf("newAgentService returned error: %v", err)
	}
	if service.area != option.AreaUS {
		t.Fatalf("expected default area US, got %v", service.area)
	}

	agent, ok := service.buildAgent().(*agentkit.Agent)
	if !ok {
		t.Fatalf("expected *agentkit.Agent, got %T", service.buildAgent())
	}
	if got := agent.Stt()["vendor"]; got != "deepgram" {
		t.Fatalf("expected deepgram STT, got %v", got)
	}
	if got := agent.LlmConfig()["params"].(map[string]interface{})["model"]; got != "gpt-4o-mini" {
		t.Fatalf("expected gpt-4o-mini LLM, got %v", got)
	}
	if _, ok := agent.LlmConfig()["api_key"]; ok {
		t.Fatal("expected no LLM api_key on the managed path")
	}
	if got := agent.TtsConfig()["vendor"]; got != "minimax" {
		t.Fatalf("expected minimax TTS, got %v", got)
	}
}

func TestBuildAgentUsesRegionalProviders(t *testing.T) {
	setRequiredEnv(t, "cn")
	t.Setenv("LLM_API_KEY", "llm-key")
	t.Setenv("TTS_API_KEY", "tts-key")
	service, err := newAgentService()
	if err != nil {
		t.Fatalf("newAgentService returned error: %v", err)
	}

	agent, ok := service.buildAgent().(*cn.Agent)
	if !ok {
		t.Fatalf("expected *cn.Agent, got %T", service.buildAgent())
	}
	if got := agent.Stt()["vendor"]; got != "fengming" {
		t.Fatalf("expected fengming STT, got %v", got)
	}

	llm := agent.LlmConfig()
	if llm["vendor"] != "aliyun" || llm["api_key"] != "llm-key" || llm["url"] != defaultRegionalLLMURL {
		t.Fatalf("unexpected LLM config: vendor=%v url=%v", llm["vendor"], llm["url"])
	}
	if got := llm["params"].(map[string]interface{})["model"]; got != "qwen-plus" {
		t.Fatalf("expected qwen-plus LLM, got %v", got)
	}

	tts := agent.TtsConfig()
	params := tts["params"].(map[string]interface{})
	if tts["vendor"] != "minimax" || params["key"] != "tts-key" || params["model"] != "speech-01-turbo" {
		t.Fatalf("unexpected TTS config: vendor=%v model=%v", tts["vendor"], params["model"])
	}
	if got := params["voice_setting"].(map[string]interface{})["voice_id"]; got != "female-shaonv" {
		t.Fatalf("expected female-shaonv voice, got %v", got)
	}
	if got := params["audio_setting"].(map[string]interface{})["sample_rate"]; got != 16000 {
		t.Fatalf("expected 16000 sample rate, got %v", got)
	}
}

func TestBuildAgentRegionalOverrides(t *testing.T) {
	setRequiredEnv(t, "CN")
	t.Setenv("LLM_API_KEY", "llm-key")
	t.Setenv("TTS_API_KEY", "tts-key")
	t.Setenv("LLM_MODEL", "qwen-max")
	t.Setenv("LLM_URL", "https://llm.example.com/v1/chat/completions")
	t.Setenv("TTS_MODEL", "speech-02-turbo")
	t.Setenv("TTS_VOICE_ID", "male-qn-qingse")
	service, err := newAgentService()
	if err != nil {
		t.Fatalf("newAgentService returned error: %v", err)
	}

	agent := service.buildAgent().(*cn.Agent)
	llm := agent.LlmConfig()
	if llm["url"] != "https://llm.example.com/v1/chat/completions" || llm["params"].(map[string]interface{})["model"] != "qwen-max" {
		t.Fatalf("expected LLM overrides, got url=%v", llm["url"])
	}
	params := agent.TtsConfig()["params"].(map[string]interface{})
	if params["model"] != "speech-02-turbo" || params["voice_setting"].(map[string]interface{})["voice_id"] != "male-qn-qingse" {
		t.Fatalf("expected TTS overrides, got model=%v", params["model"])
	}
}
