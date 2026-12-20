package artifacts

import "context"

// Tier represents an optional LLM capability tier when a host wires an AI broker.
type Tier string

const (
	TierFast    Tier = "fast"
	TierDefault Tier = "default"
	TierQuality Tier = "quality"
	TierVision  Tier = "vision"
)

type ResponseFormat struct {
	Type string `json:"type"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Caller struct {
	ModuleID        string
	InstanceID      string
	CallerKind      string
	AllowedTiers    []Tier
	MaxOutputTokens int
	DailyTokenLimit int
}

type ChatRequest struct {
	Tier           Tier
	System         string
	Messages       []Message
	ResponseFormat *ResponseFormat
	MaxTokens      int
	Stream         bool
}

type ChatResponse struct {
	Text string
	Tier Tier
}

type ChatEvent struct {
	Type  string
	Text  string
	Error string
}

type Capabilities struct {
	Available bool
}

type UsageSnapshot struct {
	ModuleID        string
	DailyTokenLimit int
}

// Broker is an optional AI completion provider interface for Studio AI actions.
// When nil, all deterministic editing, export, and LAN collaboration features run offline.
type Broker interface {
	Capabilities(ctx context.Context, caller Caller) Capabilities
	Complete(ctx context.Context, caller Caller, req ChatRequest) (ChatResponse, error)
	Stream(ctx context.Context, caller Caller, req ChatRequest, emit func(ChatEvent) error) error
	Usage(moduleID string, dailyLimit int) UsageSnapshot
}
