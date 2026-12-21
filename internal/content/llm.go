package content

import (
	"errors"
	"strings"
)

const (
	DefaultModelName   = "gemini-3.8-flash"
	DefaultModelRegion = "global"
)

// ErrInvalidLLMConfig is returned when model name and region are not specified as a pair.
var ErrInvalidLLMConfig = errors.New("model name and region must both be specified or both be empty")

// LLMModel holds a validated Gemini model name and Vertex AI region pair.
type LLMModel struct {
	region string
	name   string
}

// NewLLMModel validates and constructs an LLMModel. Both region and name must
// be provided together, or both left empty to use the default model and region.
func NewLLMModel(region, name string) (*LLMModel, error) {
	region = strings.TrimSpace(region)
	name = strings.TrimSpace(name)
	if (region == "") != (name == "") {
		return nil, ErrInvalidLLMConfig
	}
	if region == "" && name == "" {
		return &LLMModel{region: DefaultModelRegion, name: DefaultModelName}, nil
	}
	return &LLMModel{region: region, name: name}, nil
}

// GetLLM returns the configured Gemini model name and region as a two-element slice.
func (m *LLMModel) GetLLM() []string {
	if m == nil || (m.name == "" && m.region == "") {
		return []string{DefaultModelName, DefaultModelRegion}
	}
	return []string{m.name, m.region}
}
