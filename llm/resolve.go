package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/httpx"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// defaultContextWindow is used when the model is unknown and no override is configured.
const defaultContextWindow int64 = 128_000

// ErrProviderNotFound is returned by BuildProvider when the requested name is
// empty or not present in the providers list. Callers decide between silent
// fallback (dedicated providers) and fail-fast (/model switch) — and because
// they branch on THIS (errors.Is), the error BuildProvider hands back is this
// one wrapped with what was looked up and what exists, not this alone.
var ErrProviderNotFound = errors.New("provider not found")

// NewProviderFromConfig constructs a Provider from a config.ProviderConfig
// and returns it embedded in the ResolvedProvider — one object carrying both
// the instance and its resolved config. This is the low-level entry for
// callers that hold a ProviderConfig directly (deepresearch's provider
// snapshot); most callers use BuildProvider(cfg, name) or
// DefaultProvider(cfg) instead.
func NewProviderFromConfig(pCfg *config.ProviderConfig) (*ResolvedProvider, error) {
	resolved, err := resolveProviderConfig(pCfg)
	if err != nil {
		return nil, fmt.Errorf("resolve provider %q: %w", pCfg.Name, err)
	}
	if resolved.Type == config.ProviderTypeACP {
		resolved.Provider = newACPMetadataProvider(resolved.Name, resolved.Model, resolved.ACP)
		return resolved, nil
	}
	// Map the resolved fields onto NewNamedProvider's positional args
	// (type, name, apiKey, baseURL, model — the order matches the signature),
	// plus provider options resolved from the spec (retry / timeout).
	p, err := NewNamedProvider(resolved.Type, resolved.Name, resolved.APIKey, resolved.BaseURL, resolved.Model, providerOptionsFromSpec(&pCfg.Spec)...)
	if err != nil {
		return nil, fmt.Errorf("create provider %q: %w", pCfg.Name, err)
	}
	resolved.Provider = p
	return resolved, nil
}

// providerOptionsFromSpec 将 ProviderConfig.Spec 中可配置的 provider 行为
// （重试次数、请求超时、代理）转换为 config.ProviderOption。未设置的字段不产生
// option，由各 provider 路径使用默认值。
func providerOptionsFromSpec(spec *config.ModelSpec) []config.ProviderOption {
	var opts []config.ProviderOption
	if spec.MaxRetries != nil {
		opts = append(opts, config.WithMaxRetries(*spec.MaxRetries))
	}
	if spec.Timeout > 0 {
		opts = append(opts, config.WithTimeout(time.Duration(spec.Timeout)))
	}
	if spec.Proxy != "" {
		opts = append(opts, config.WithProxy(spec.Proxy))
	}
	return opts
}

// BuildProvider resolves a named provider and constructs the Provider —
// the single home of the ProviderConfig → NewProvider dance that used to be
// hand-copied across frontends (channel /model, tui selectors, acp,
// main). An empty name resolves to the DEFAULT provider (same as
// DefaultProvider). Returns ErrProviderNotFound when neither the name nor
// the default resolves; resolution/construction errors are wrapped with
// context — and so is the not-found one, which carries WHAT it looked for
// and WHAT exists (see providerNotFoundMessage): a bare "provider not found"
// at startup names neither the missing name nor the file to fix.
//
// The returned ResolvedProvider embeds the provider instance (Provider) plus
// its resolved config — callers that need ContextWindow / Model don't
// re-resolve.
func BuildProvider(cfg *config.Config, name string) (*ResolvedProvider, error) {
	pCfg := cfg.ProviderConfig(name)
	if pCfg == nil {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, providerNotFoundMessage(cfg, name))
	}
	resolved, err := NewProviderFromConfig(pCfg)
	if err != nil {
		return nil, err
	}
	// Session-level execution limits live on the Config, not the ProviderConfig
	// — fill them here so every caller gets a complete ResolvedProvider.
	resolved.MaxTokens = cfg.MaxTokens
	resolved.MaxIterations = cfg.GetMaxIterations()
	return resolved, nil
}

// providerNotFoundMessage says which name was looked up and which names ARE
// defined, each with the provider file that defines it.
//
// The name is what the lookup asked for rather than what the caller passed
// (config.ResolveProviderName): "the default provider" and an alias are both
// real lookups whose failure has to be reported under the name that was
// actually compared against the list.
//
// The files are worth naming because providers live in provider.*.json beside
// config.yaml, not in it (config/provider_json.go) — so "which file do I open
// to fix this" is a real question, and the answer is one the loader already
// knows (SourceFile). A provider the settings page just added exists only in
// memory and has no file yet; it is listed by name alone.
func providerNotFoundMessage(cfg *config.Config, name string) string {
	target := cfg.ResolveProviderName(name)
	if len(cfg.Providers) == 0 {
		return fmt.Sprintf("no provider named %q, and none is defined; add one to %s",
			target, filepath.Join(config.ProviderConfigDir(), "provider.<name>.json"))
	}
	return fmt.Sprintf("no provider named %q; defined: %s", target, definedProviders(cfg))
}

// definedProviders lists the names that DO exist, each with the file defining it —
// the answer to "so what can I write instead?". Providers come from provider.*.json
// beside config.yaml, so the file is a real part of the answer; an entry the settings
// page just added lives only in memory and is listed by name alone.
func definedProviders(cfg *config.Config) string {
	names := make([]string, 0, len(cfg.Providers))
	for _, p := range cfg.Providers {
		if p.SourceFile == "" {
			names = append(names, p.Name)
			continue
		}
		names = append(names, fmt.Sprintf("%s (%s)", p.Name, filepath.Base(p.SourceFile)))
	}
	return strings.Join(names, ", ")
}

// DefaultProvider resolves and constructs the DEFAULT provider in one step —
// the standard entry point for frontends (TUI, ACP, channel) that need both
// the provider instance and its resolved config (ContextWindow / Thinking /
// MaxTokens). The constructed provider carries its config name
// (NewNamedProvider) for ledger grouping. Equivalent to BuildProvider(cfg, "").
//
// "No default" has two causes and they need different fixes — nothing defined
// (write a provider file) versus several defined and none chosen (name one) —
// so the error says which one it is, and the second one lists the candidates.
func DefaultProvider(cfg *config.Config) (*ResolvedProvider, error) {
	if cfg.DefaultProviderName() == "" {
		if len(cfg.Providers) == 0 {
			return nil, fmt.Errorf("no provider configured; add one in %s",
				filepath.Join(config.ProviderConfigDir(), "provider.<name>.json"))
		}
		return nil, fmt.Errorf("no default provider chosen; set `provider` in %s to one of: %s",
			filepath.Join(config.ProviderConfigDir(), "config.yaml"), definedProviders(cfg))
	}
	return BuildProvider(cfg, "")
}

// ACPBackendSpec carries the subprocess launch parameters and optional explicit
// model override of a `type: "acp"` provider entry. Kept on ResolvedProvider so
// the agent layer can spawn and compare external ACP runners without re-reading
// the raw config list.
type ACPBackendSpec struct {
	Command string
	Args    []string
	Env     []string
	// Model is the explicitly configured model ID (empty when omitted in config).
	// Intentionally excluded from Equal so switching between two entries that
	// share a binary reuses the live subprocess and session.
	Model string
}

// Equal reports whether two ACP backend specs describe the exact same launch
// configuration. Used by SetResolvedProvider to keep an idle ACP subprocess
// alive when unrelated provider entries are edited.
func (s *ACPBackendSpec) Equal(other *ACPBackendSpec) bool {
	if s == nil || other == nil {
		return s == other
	}
	return s.Command == other.Command &&
		slices.Equal(s.Args, other.Args) &&
		slices.Equal(s.Env, other.Env)
}

// ResolvedProvider carries a constructed provider instance plus its resolved
// config in one object — the return type of BuildProvider / DefaultProvider.
type ResolvedProvider struct {
	// Provider is the constructed Provider instance (nil on resolution
	// failure). Embedded so callers get provider + resolved config in one
	// object.
	Provider Provider

	// ACP is non-nil when Type == config.ProviderTypeACP; conversation turns
	// dispatch through the external ACP client loop rather than Provider.
	ACP *ACPBackendSpec

	Type          string
	Model         string
	BaseURL       string
	APIKey        string
	ContextWindow int64  // Resolved context window size (from model info or config override)
	Name          string // Provider config name (e.g., "gpt-5.2", "claude")

	// Thinking 思考模式显式开关（nil = 使用 provider/模型默认）。
	// 由 ProviderConfig.ThinkingLevel 解析而来："none" → false，其余 → nil。
	Thinking *bool
	// ThinkingEffort 思考强度（原样透传；空 = 模型默认）。
	ThinkingEffort string
	// ThinkingEfforts 该 provider 端点接受的思考档位（配置声明）。
	// 空 = 全部档位都可用（未声明的 provider 与引入本字段前行为一致）。
	// 前端据此过滤可选档位——端点对不认的档位是整单拒绝，不是降级。
	ThinkingEfforts []string

	// SupportsVision 标记模型是否支持图片（多模态）输入。
	// 由 ProviderConfig.Spec.Vision 显式配置解析而来；未配置时按模型名
	// 内置能力表（ModelSupportsVision）自动判断。为 false 时，若输入包含
	// 图片，agent 会用配置中第一个支持图片的 provider 描述图片后再交给
	// 当前模型（见 agent.describeImages）。
	SupportsVision bool

	// Session-level execution limits, resolved from the config (per-session
	// values, not per-provider — kept here so every caller of BuildProvider /
	// DefaultProvider gets them in one struct).
	MaxTokens     int
	MaxIterations int
}

// IsACP reports whether this resolved provider delegates turns to an external
// ACP agent subprocess rather than running Tachi's built-in LLM loop.
func (r *ResolvedProvider) IsACP() bool {
	return r != nil && r.Type == config.ProviderTypeACP && r.ACP != nil
}

// resolveProviderConfig resolves a single ProviderConfig into a
// ResolvedProvider. Package-internal: callers use the named entry points
// (BuildProvider / DefaultProvider / NewProvider).
func resolveProviderConfig(pCfg *config.ProviderConfig) (*ResolvedProvider, error) {
	if pCfg.Type == "" {
		return nil, fmt.Errorf("provider %q has no type set", pCfg.Name)
	}
	if pCfg.Type == config.ProviderTypeACP {
		return resolveACPProviderConfig(pCfg)
	}
	if pCfg.Model == "" {
		return nil, fmt.Errorf("model is required for provider %q", pCfg.Name)
	}
	apiKey, envName := resolveAPIKey(pCfg)
	if apiKey == "" {
		if envName != "" {
			return nil, fmt.Errorf("API key required for provider %q; set %s or add api_key in config", pCfg.Name, envName)
		}
		return nil, fmt.Errorf("API key required for provider %q; add api_key in config", pCfg.Name)
	}

	// A proxy URL is parsed HERE and not only where its transport is built
	// (llm httpClient): an unusable one is a config typo, and it belongs at
	// resolve time — where the settings page reports it while the user is
	// still editing the field — rather than as a direct-connection error much
	// later, or as a silent direct connection that looks like the proxy works.
	if _, err := httpx.NewTransport(pCfg.Spec.Proxy); err != nil {
		return nil, fmt.Errorf("provider %q: %w", pCfg.Name, err)
	}

	// Resolve context window: config override > model info lookup > default
	contextWindow := defaultContextWindow
	if pCfg.Spec.ContextWindow != nil && *pCfg.Spec.ContextWindow > 0 {
		contextWindow = *pCfg.Spec.ContextWindow
	} else if cw := ModelContextWindow(pCfg.Model); cw > 0 {
		contextWindow = cw
	}

	// Resolve thinking level: "none" disables thinking mode; any other
	// non-empty level sets the effort. Levels are passed through to the API
	// unchanged — providers that accept a subset map the effort server-side
	// (e.g. DeepSeek's thinking_mode docs), so client-side normalization
	// would only distort the user's intent. Empty leaves both nil/empty,
	// meaning "use the provider/model default".
	var thinking *bool
	var thinkingEffort string
	switch pCfg.Spec.ThinkingLevel {
	case "":
		// model default
	case "none":
		v := false
		thinking = &v
		// o1/o3/o4/gpt-5/gpt-6 等推理模型的思考模式无法关闭：Thinking=false
		// 在 OpenAI 路径只会"不设置 ReasoningEffort"，模型仍会推理。
		if IsReasoningModelPrefix(pCfg.Model) {
			logger.New("llm").Warn(context.Background(),
				"thinking_level: none has no effect on reasoning models (o1/o3/o4/gpt-5/gpt-6); thinking stays on",
				"model", pCfg.Model)
		}
	default:
		thinkingEffort = pCfg.Spec.ThinkingLevel
	}

	// Resolve the accepted effort set: explicit spec.thinking_efforts wins (a
	// deployment's endpoint may reject what the model itself accepts), then the
	// model's own built-in set, then no claim = every level. Same shape as
	// vision below, and for the same reason: the registry describes the MODEL,
	// the config describes THIS endpoint.
	thinkingEfforts := pCfg.Spec.ThinkingEfforts
	if len(thinkingEfforts) == 0 {
		thinkingEfforts = ModelThinkingEfforts(pCfg.Model)
	}

	// An effort the resolved set doesn't contain is a contradiction between two
	// config values (or between the config and the model): every request will be
	// rejected whole (see ModelSpec.ThinkingEfforts). Warn once here rather than
	// letting the first turn fail with an API error.
	if thinkingEffort != "" && len(thinkingEfforts) > 0 && !slices.Contains(thinkingEfforts, thinkingEffort) {
		logger.New("llm").Warn(context.Background(),
			"thinking_level is not accepted by this provider/model; requests will be rejected",
			"provider", pCfg.Name, "model", pCfg.Model, "thinking_level", thinkingEffort,
			"thinking_efforts", strings.Join(thinkingEfforts, ","))
	}

	// Resolve vision capability: explicit spec.vision override wins;
	// otherwise fall back to the built-in model-name capability table.
	// ModelSupportsVision is conservative (unknown names → false), so an
	// unmarked text-only model is never assumed vision-capable.
	supportsVision := ProviderConfigSupportsVision(pCfg)

	return &ResolvedProvider{
		Type:            pCfg.Type,
		Model:           pCfg.Model,
		BaseURL:         pCfg.BaseURL,
		APIKey:          apiKey,
		ContextWindow:   contextWindow,
		Name:            pCfg.Name,
		Thinking:        thinking,
		ThinkingEffort:  thinkingEffort,
		ThinkingEfforts: thinkingEfforts,
		SupportsVision:  supportsVision,
	}, nil
}

// ProviderConfigSupportsVision reports whether a provider config's model
// accepts image input for stateless LLM calls: an explicit spec.vision override
// wins, otherwise the built-in model-name capability table (ModelSupportsVision)
// is consulted. External ACP providers are excluded here so vision_fallback
// never selects an ACP entry as a stateless image-description delegate.
func ProviderConfigSupportsVision(pCfg *config.ProviderConfig) bool {
	if pCfg == nil || pCfg.Type == config.ProviderTypeACP {
		return false
	}
	if pCfg.Spec.Vision != nil {
		return *pCfg.Spec.Vision
	}
	return ModelSupportsVision(pCfg.Model)
}

// resolveACPProviderConfig resolves a `type: "acp"` provider entry. Unlike
// stateless HTTP providers, authentication and model selection belong to the
// external ACP agent CLI, so `command` is required while `api_key` and `model`
// are optional (`model` defaults to the binary basename for display).
func resolveACPProviderConfig(pCfg *config.ProviderConfig) (*ResolvedProvider, error) {
	cmd := strings.TrimSpace(pCfg.Command)
	if cmd == "" {
		return nil, fmt.Errorf("command is required for acp provider %q", pCfg.Name)
	}
	explicitModel := strings.TrimSpace(pCfg.Model)
	model := explicitModel
	if model == "" {
		model = filepath.Base(cmd)
	}

	contextWindow := defaultContextWindow
	if pCfg.Spec.ContextWindow != nil && *pCfg.Spec.ContextWindow > 0 {
		contextWindow = *pCfg.Spec.ContextWindow
	} else if cw := ModelContextWindow(model); cw > 0 {
		contextWindow = cw
	}

	var thinking *bool
	var thinkingEffort string
	switch pCfg.Spec.ThinkingLevel {
	case "":
	case "none":
		v := false
		thinking = &v
	default:
		thinkingEffort = pCfg.Spec.ThinkingLevel
	}

	supportsVision := true
	if pCfg.Spec.Vision != nil {
		supportsVision = *pCfg.Spec.Vision
	}

	return &ResolvedProvider{
		ACP: &ACPBackendSpec{
			Command: cmd,
			Args:    slices.Clone(pCfg.Args),
			Env:     slices.Clone(pCfg.Env),
			Model:   explicitModel,
		},
		Type:            pCfg.Type,
		Model:           model,
		ContextWindow:   contextWindow,
		Name:            pCfg.Name,
		Thinking:        thinking,
		ThinkingEffort:  thinkingEffort,
		ThinkingEfforts: slices.Clone(pCfg.Spec.ThinkingEfforts),
		SupportsVision:  supportsVision,
	}, nil
}

func resolveAPIKey(pCfg *config.ProviderConfig) (key string, envName string) {
	envName = envForProviderType(pCfg.Type)
	if envName != "" {
		if v := os.Getenv(envName); v != "" {
			return v, envName
		}
	}
	return pCfg.APIKey, envName
}

func envForProviderType(providerType string) string {
	switch providerType {
	case config.ProviderTypeOpenAI:
		return "OPENAI_API_KEY"
	case config.ProviderTypeOpenAIResponses:
		return "OPENAI_API_KEY"
	case config.ProviderTypeAnthropic:
		return "ANTHROPIC_API_KEY"
	default:
		return ""
	}
}

// PricingSchedule returns the provider's pricing override block verbatim
// (nil = unknown provider or no pricing configured — ResolveModelPriceAt
// then uses the built-in table alone). The type is config.PricingConfig, so
// there is NO translation: the config carries the resolver's own schema, one
// source of truth.
//
// This is the llm side of the pricing resolver: all pricing SEMANTICS
// (built-in table, versioning, band inheritance, time pinning) live here;
// config only loads user-facing YAML into config types.
func PricingSchedule(cfg *config.Config, providerName string) *config.PricingConfig {
	if cfg == nil || providerName == "" {
		return nil
	}
	pCfg := cfg.ProviderConfig(providerName)
	if pCfg == nil {
		return nil
	}
	return pCfg.Spec.Pricing
}
