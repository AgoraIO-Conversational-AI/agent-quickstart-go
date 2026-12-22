package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/AgoraIO/agora-agents-go/v2/option"
)

// areaByName maps AGORA_AREA values to SDK areas. Set AGORA_AREA to your
// project's Console region; unset means US.
var areaByName = map[string]option.Area{
	"US":            option.AreaUS,
	"NORTH_AMERICA": option.AreaUS,
	"EU":            option.AreaEU,
	"EUROPE":        option.AreaEU,
	"AP":            option.AreaAP,
	"ASIA_PACIFIC":  option.AreaAP,
	"CN":            option.AreaCN,
	"CHINA":         option.AreaCN,
}

const (
	defaultRegionalLLMURL     = "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions"
	defaultRegionalLLMModel   = "qwen-plus"
	defaultRegionalTTSModel   = "speech-01-turbo"
	defaultRegionalTTSVoiceID = "female-shaonv"
	regionalTTSSampleRate     = 16000
)

// parseArea reads an AGORA_AREA value. Empty means US.
func parseArea(value string) (option.Area, error) {
	name := strings.ToUpper(strings.TrimSpace(value))
	if name == "" {
		return option.AreaUS, nil
	}
	area, ok := areaByName[name]
	if !ok {
		names := make([]string, 0, len(areaByName))
		for key := range areaByName {
			names = append(names, key)
		}
		sort.Strings(names)
		return option.AreaUS, fmt.Errorf("unsupported AGORA_AREA %q; use one of: %s", value, strings.Join(names, ", "))
	}
	return area, nil
}

// regionalProviders holds the bring-your-own-key providers used in Console
// regions that do not have the default managed providers.
type regionalProviders struct {
	llmAPIKey  string
	llmURL     string
	llmModel   string
	ttsAPIKey  string
	ttsModel   string
	ttsVoiceID string
}

// loadRegionalProviders reads the provider settings from the environment and
// names any required key that is missing.
func loadRegionalProviders() (*regionalProviders, error) {
	providers := &regionalProviders{
		llmAPIKey:  strings.TrimSpace(os.Getenv("LLM_API_KEY")),
		llmURL:     firstNonEmpty(strings.TrimSpace(os.Getenv("LLM_URL")), defaultRegionalLLMURL),
		llmModel:   firstNonEmpty(strings.TrimSpace(os.Getenv("LLM_MODEL")), defaultRegionalLLMModel),
		ttsAPIKey:  strings.TrimSpace(os.Getenv("TTS_API_KEY")),
		ttsModel:   firstNonEmpty(strings.TrimSpace(os.Getenv("TTS_MODEL")), defaultRegionalTTSModel),
		ttsVoiceID: firstNonEmpty(strings.TrimSpace(os.Getenv("TTS_VOICE_ID")), defaultRegionalTTSVoiceID),
	}

	var missing []string
	if providers.llmAPIKey == "" {
		missing = append(missing, "LLM_API_KEY")
	}
	if providers.ttsAPIKey == "" {
		missing = append(missing, "TTS_API_KEY")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("this AGORA_AREA uses your own provider keys; set %s in server/.env", strings.Join(missing, " and "))
	}
	return providers, nil
}
