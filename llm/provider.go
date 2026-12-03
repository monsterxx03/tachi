package llm

import (
	"context"
	"errors"
	"fmt"

	"github.com/monsterxx03/tachi/config"
)

// Version is set from main at startup (populated via ldflags at build time).
var Version string

// userAgent returns the User-Agent header value for LLM API requests.
func userAgent() string {
	if Version != "" {
		return "tachi/" + Version
	}
	return "tachi/dev"
}

// ctxKeySessionID is the context key for the x-tachi-session-id header value.
type ctxKeySessionID struct{}

// WithSessionID injects a session ID into the context so that HTTP transports
// can attach it as an x-tachi-session-id header on outgoing API requests.
func WithSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeySessionID{}, id)
}

// SessionIDFromCtx extracts the session ID previously stored via WithSessionID.
func SessionIDFromCtx(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(ctxKeySessionID{}).(string)
	return id, ok
}

// Provider type constants live in config (ProviderTypeOpenAI etc.) — the
// canonical identifiers shared with the config package.

type ThinkingBlock struct {
	Type      string // "thinking" | "redacted_thinking"
	Thinking  string
	Signature string
	Data      string // for redacted_thinking
}

type Usage struct {
	// InputTokens is the cumulative total of input tokens across all API calls
	// in the session (summed, not replaced).
	InputTokens int64
	// LastInputTokens is the input token count from the most recent API call.
	// This is the "current context size" — used for context-window percentage display.
	LastInputTokens          int64
	OutputTokens             int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
}

type ChatOptions struct {
	MaxTokens int
	// Thinking controls the thinking/reasoning mode.
	// nil = provider default (adaptive for Anthropic, enabled for DeepSeek)
	// true = enabled, false = disabled
	Thinking *bool
	// ThinkingEffort sets the reasoning effort when thinking is enabled.
	// Supported values: "low", "medium", "high", "xhigh", "max".
	// Empty string falls back to the provider/model default ("high" for
	// Anthropic and DeepSeek).
	//   - Anthropic provider: sent as output_config.effort.
	//   - OpenAI provider: sent as reasoning_effort (DeepSeek included).
	ThinkingEffort string
	// SessionID, when non-empty, is sent as the x-tachi-session-id HTTP header
	// on API calls to the LLM provider.
	SessionID string
}

// ToolParameterProperty describes a single property in a tool's parameter schema.
// Type is omitted when empty on purpose: a property the MCP server declared
// without a usable type (a $ref-only schema, say) must serialize as a schema
// that constrains nothing — "type": "" is not valid JSON Schema and makes the
// provider reject the whole request.
type ToolParameterProperty struct {
	Type        string   `json:"type,omitempty"`
	Description string   `json:"description"`
	Enum        []string `json:"enum,omitempty"`    // Allowed values — mirrors tools.PropertySchema.Enum
	Format      string   `json:"format,omitempty"`  // JSON Schema format hint (e.g. "date-time", "uri")
	Minimum     *float64 `json:"minimum,omitempty"` // Inclusive lower bound (numeric types)
	Maximum     *float64 `json:"maximum,omitempty"` // Inclusive upper bound (numeric types)
	Default     any      `json:"default,omitempty"` // Default value shown to the model
	Items       any      `json:"items,omitempty"`   // JSON Schema for array element type
}

// ToolParameters describes the JSON Schema for a tool's input parameters.
type ToolParameters struct {
	Type       string                           `json:"type"`
	Properties map[string]ToolParameterProperty `json:"properties"`
	Required   []string                         `json:"required"`
}

// Tool represents a function tool that can be called by the LLM.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  ToolParameters `json:"parameters"`
}

// NewTool constructs a Tool from its component parts.
// OpenAI requires "required" to be an array (never null), so we normalize
// nil slices to an empty slice here at the single construction point.
func NewTool(name, description string, properties map[string]ToolParameterProperty, required []string) Tool {
	if required == nil {
		required = []string{}
	}
	return Tool{
		Name:        name,
		Description: description,
		Parameters: ToolParameters{
			Type:       "object",
			Properties: properties,
			Required:   required,
		},
	}
}

// Message role constants.
const (
	RoleSteer = "steer" // Internal role: steer input injected at tool-call boundaries.
	// Provider converters handle this differently based on API protocol.
)

// ContentPartType identifies the type of a content part.
type ContentPartType string

const (
	ContentPartText  ContentPartType = "text"
	ContentPartImage ContentPartType = "image"
)

// ContentPart represents a single part of a multi-modal message.
// When Message.ContentParts is non-empty, providers use it instead of
// Message.Content to construct the API request (enabling image inputs).
type ContentPart struct {
	Type      ContentPartType `json:"type"`
	Text      string          `json:"text,omitempty"`       // for ContentPartText
	MediaType string          `json:"media_type,omitempty"` // e.g. "image/jpeg", "image/png"
	Data      string          `json:"data,omitempty"`       // base64-encoded image data
}

// Message represents a chat message
type Message struct {
	Role           string          `json:"role"`
	Content        string          `json:"content"`
	ContentParts   []ContentPart   `json:"content_parts,omitempty"` // multi-modal content; when set, providers prefer this over Content
	ToolCalls      []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID     string          `json:"tool_call_id,omitempty"`
	Name           string          `json:"name,omitempty"`
	IsError        bool            `json:"is_error,omitempty"`
	ThinkingBlocks []ThinkingBlock `json:"thinking_blocks,omitempty"`
}

// IsEmptyAssistant reports whether this is an assistant message that says nothing at all: no
// text, no thinking, no tool call, no content part. It exists because such a message has no
// valid wire form. Anthropic's MessageParam.Content is tagged `json:"content,omitzero"`, so an
// empty block list marshals as `{"role":"assistant"}` — the field disappears from the JSON and
// the upstream rejects the WHOLE request with 「messages[N]: missing field content」, taking
// every other turn of the conversation with it.
//
// An upstream can hand one back (a stop with no text, no thinking and no tool call), so every
// place that puts an accumulated response into a history asks this first, and the places that
// rebuild a history (session conversion) drop the ones already recorded elsewhere.
func (m Message) IsEmptyAssistant() bool {
	return m.Role == "assistant" &&
		m.Content == "" &&
		len(m.ContentParts) == 0 &&
		len(m.ToolCalls) == 0 &&
		len(m.ThinkingBlocks) == 0
}

// ToolCallFunction represents the function called by the LLM
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall represents a tool call from the LLM
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// Response represents an LLM response
type Response struct {
	Content        string          `json:"content"`
	ToolCalls      []ToolCall      `json:"tool_calls,omitempty"`
	FinishReason   string          `json:"finish_reason"`
	Reasoning      string          `json:"reasoning,omitempty"`
	ThinkingBlocks []ThinkingBlock `json:"thinking_blocks,omitempty"`
	Usage          *Usage          `json:"usage,omitempty"`
}

const (
	StreamEventTextDelta      = "text_delta"
	StreamEventThinkingDelta  = "thinking_delta"
	StreamEventSignatureDelta = "signature_delta"
	StreamEventToolUseStart   = "tool_use_start"
	StreamEventInputJSONDelta = "input_json_delta"
	StreamEventMessageDelta   = "message_delta"
	StreamEventDone           = "done"
	StreamEventError          = "error"
)

type StreamEvent struct {
	Type           string
	TextDelta      string
	ThinkingDelta  string
	SignatureDelta string
	ToolCall       *ToolCall
	ToolIndex      int // OpenAI parallel tool call index
	InputDelta     string
	FinishReason   string
	Usage          *Usage
	Error          error
}

// Provider defines the interface for LLM providers
type Provider interface {
	Name() string
	// ProviderName returns the CONFIG provider name (e.g. "deepseek-v4-flash")
	// — distinct from Name(), which returns the type name ("openai"/"anthropic")
	// and cannot distinguish two providers of the same type. Every provider
	// must implement it: config-resolved providers carry their name (see
	// NewNamedProvider), decorators forward it from their inner provider, and
	// providers without a config name (test mocks, ad-hoc construction)
	// return "". This is how usage-ledger rows group by the real provider
	// without callers threading names around.
	ProviderName() string
	Model() string
	CreateChat(ctx context.Context, messages []Message, tools []Tool, opts ChatOptions) (*Response, error)
	CreateChatStream(ctx context.Context, messages []Message, tools []Tool, opts ChatOptions) (<-chan StreamEvent, error)
}

// NewProvider constructs a provider from type + credentials (no config name).
// opts may carry WithMaxRetries / WithTimeout to override default behavior.
func NewProvider(providerType, apiKey, baseURL, model string, opts ...config.ProviderOption) (Provider, error) {
	return NewNamedProvider(providerType, "", apiKey, baseURL, model, opts...)
}

// NewNamedProvider is NewProvider with the provider's CONFIG name (e.g.
// "deepseek-v4-flash") attached, so the constructed provider can report it
// via ProviderName. name may be "" for providers not backed by a config
// entry. This is the single construction point for config-resolved
// providers — see config.NewProviderFromResolved.
func NewNamedProvider(providerType, name, apiKey, baseURL, model string, opts ...config.ProviderOption) (Provider, error) {
	switch providerType {
	case config.ProviderTypeOpenAI:
		// go-openai has no built-in retry; wrap with RetryProvider so
		// transient failures (connection reset, 429/5xx) don't abort
		// the whole turn. The retry count comes from the provider itself:
		// NewOpenAIProvider keeps the legacy default of 2 unless overridden
		// via WithMaxRetries.
		p := NewOpenAIProvider(apiKey, baseURL, model, opts...)
		p.name = name
		return NewRetryProvider(
			p,
			RetryConfig{MaxRetries: p.retryMax},
		), nil
	case config.ProviderTypeOpenAIResponses:
		// No retry wrapping needed: the official openai-go SDK retries
		// 408/409/429/5xx and connection errors internally (default
		// MaxRetries=2, honoring Retry-After headers). The RetryProvider
		// cannot classify its errors anyway (apierror is an internal
		// package), so wrapping here would only add duplicate retries.
		// WithMaxRetries / WithTimeout flow into the SDK client via opts.
		p := NewOpenAIResponsesProvider(apiKey, baseURL, model, opts...)
		p.name = name
		return p, nil
	case config.ProviderTypeAnthropic:
		// anthropic-sdk-go already retries internally (default MaxRetries=2),
		// so no extra wrapping is needed here. WithMaxRetries / WithTimeout
		// flow into the SDK client via opts.
		p := NewAnthropicProvider(apiKey, baseURL, model, opts...)
		p.name = name
		return p, nil
	case config.ProviderTypeACP:
		return newACPMetadataProvider(name, model, nil), nil
	default:
		return nil, fmt.Errorf("unsupported provider type: %s", providerType)
	}
}

// ErrACPBackend is returned when a stateless LLM call (CreateChat / CreateChatStream)
// is attempted against a metadata stub representing an external ACP agent.
// Conversation turns route through AIAgent's ACP client loop instead; auxiliary
// callers (e.g. title generation when no dedicated title_provider is set) inspect
// or fall back on this error cleanly.
var ErrACPBackend = errors.New("acp provider runs an external agent loop; stateless LLM calls are not supported")

// acpMetadataProvider satisfies Provider's identity contract (Name / ProviderName /
// Model) for `type: "acp"` entries so status bars, model pickers, and session
// metadata call sites never encounter a nil Provider. It also carries the launch
// spec so one-off runs passed a dedicated ACP provider can route to the right backend.
type acpMetadataProvider struct {
	name  string
	model string
	spec  *ACPBackendSpec
}

func newACPMetadataProvider(name, model string, spec *ACPBackendSpec) *acpMetadataProvider {
	return &acpMetadataProvider{name: name, model: model, spec: spec}
}

func (p *acpMetadataProvider) Name() string         { return config.ProviderTypeACP }
func (p *acpMetadataProvider) ProviderName() string { return p.name }
func (p *acpMetadataProvider) Model() string        { return p.model }

func (p *acpMetadataProvider) CreateChat(context.Context, []Message, []Tool, ChatOptions) (*Response, error) {
	return nil, ErrACPBackend
}

func (p *acpMetadataProvider) CreateChatStream(context.Context, []Message, []Tool, ChatOptions) (<-chan StreamEvent, error) {
	return nil, ErrACPBackend
}

// ACPSpecOf unwraps decorator providers (RecordingProvider, RetryProvider) and
// returns the ACPBackendSpec when p represents an external ACP provider, or nil
// for ordinary stateless LLM providers.
func ACPSpecOf(p Provider) *ACPBackendSpec {
	for p != nil {
		switch v := p.(type) {
		case *acpMetadataProvider:
			return v.spec
		case *RecordingProvider:
			p = v.inner
		case *RetryProvider:
			p = v.inner
		default:
			return nil
		}
	}
	return nil
}
