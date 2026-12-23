package tools

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/llm"
)

// Tool name constants. Use these instead of string literals to avoid typos
// and enable compile-time checking when filtering or comparing tool names.
const (
	ToolNameAskUser      = "AskUserQuestion"
	ToolNameSubAgent     = "SubAgent"
	ToolNameBash         = "Bash"
	ToolNameRead         = "ReadFile"
	ToolNameWrite        = "WriteFile"
	ToolNameEdit         = "EditFile"
	ToolNameGlob         = "Glob"
	ToolNameGrep         = "Grep"
	ToolNameWebSearch    = "WebSearch"
	ToolNameWebFetch     = "WebFetch"
	ToolNameSkill        = "Skill"
	ToolNameSendFile     = "SendFile"
	ToolNameSavePlan     = "SavePlan"
	ToolNameNotifyUser   = "NotifyUser"
	ToolNameReadTerminal = "ReadTerminal"

	// Managed browser tools (agent/tools/browser.go)
	ToolNameBrowserOpen     = "BrowserOpen"
	ToolNameBrowserSnapshot = "BrowserSnapshot"
	ToolNameBrowserAct      = "BrowserAct"
	ToolNameBrowserTabs     = "BrowserTabs"
	ToolNameBrowserWait     = "BrowserWait"
	ToolNameBrowserEval     = "BrowserEval"

	// macOS computer-use tools (agent/tools/computer.go)
	ToolNameComputerListWindows = "ComputerListWindows"
	ToolNameComputerSnapshot    = "ComputerSnapshot"
	ToolNameComputerAct         = "ComputerAct"
	ToolNameComputerHandoff     = "ComputerHandoff"
	ToolNameComputerLaunchApp   = "ComputerLaunchApp"
)

// PropertySchema defines a single property in the schema
type PropertySchema struct {
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Enum        []string `json:"enum,omitempty"`    // Allowed values (constrained at the API level, not just described)
	Format      string   `json:"format,omitempty"`  // JSON Schema format hint (e.g. "date-time", "uri")
	Minimum     *float64 `json:"minimum,omitempty"` // Inclusive lower bound (numeric types)
	Maximum     *float64 `json:"maximum,omitempty"` // Inclusive upper bound (numeric types)
	Default     any      `json:"default,omitempty"` // Default value shown to the model
	Items       any      `json:"items,omitempty"`   // JSON Schema for array element type
}

// Tool is the interface that all tools must implement
type Tool interface {
	Name() string
	Description() string
	Properties() map[string]PropertySchema
	Required() []string
	Parallel() bool
	ExecuteContext(ctx context.Context, args string) (string, error)
}

// ConfirmationTool is an optional interface for tools that require
// user confirmation before execution. The tool should return a diff
// preview via GetDiff() when NeedsConfirmation() returns true.
type ConfirmationTool interface {
	NeedsConfirmation() bool
	GetDiff(ctx context.Context, args string) (string, error)
}

type ToolResultStatus int

const (
	ToolResultSuccess ToolResultStatus = iota
	ToolResultPendingConfirm
	ToolResultNeedUserInput
	ToolResultError
)

type ToolResult struct {
	Status     ToolResultStatus
	Output     string
	Err        error
	Name       string
	Args       string
	Diff       string
	Questions  []Question
	SubagentID string            // SubAgent shortID, for linking to subagent/<id>.jsonl
	Duration   time.Duration     // Wall-clock duration of tool execution
	IterCount  int               // SubAgent iteration count (populated in Invoke, correct per-invocation)
	ImageParts []llm.ContentPart // Image content parts (e.g., from ReadFile on image files)
}

// Schema defines the JSON schema for a tool
type Schema struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Parameters  ParametersSchema `json:"parameters"`
}

// ParametersSchema defines the JSON schema for tool parameters
type ParametersSchema struct {
	Type       string                    `json:"type"`
	Properties map[string]PropertySchema `json:"properties"`
	Required   []string                  `json:"required,omitempty"`
}

// ToSchema converts a Tool to its Schema representation
func ToSchema(t Tool) Schema {
	return Schema{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: ParametersSchema{
			Type:       "object",
			Properties: t.Properties(),
			Required:   t.Required(),
		},
	}
}

// Registry maintains a collection of available tools
type Registry struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	mcpOrder []string // registration order of MCP tools
}

// NewRegistry creates a new tool registry
func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

// Register registers a tool with the registry.
// For MCP tools, tracks registration order so GetSchemas() and GetToolNames()
// return them in the order they were registered (newly discovered tools
// always append at the end), keeping the tool list monotonic for prompt cache.
func (r *Registry) Register(tool Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if _, exists := r.tools[name]; !exists && strings.HasPrefix(name, "mcp__") {
		r.mcpOrder = append(r.mcpOrder, name)
	}
	r.tools[name] = tool
}

// Unregister removes a tool from the registry by name.
// Returns true if the tool was removed, false if it wasn't registered.
func (r *Registry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.tools[name]
	delete(r.tools, name)
	if strings.HasPrefix(name, "mcp__") {
		for i, n := range r.mcpOrder {
			if n == name {
				r.mcpOrder = append(r.mcpOrder[:i], r.mcpOrder[i+1:]...)
				break
			}
		}
	}
	return ok
}

// GetTool returns the tool with the given name, or nil if not found.
func (r *Registry) GetTool(name string) Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tools[name]
}

// getMCPOrder returns a copy of the MCP registration order for testing.
func (r *Registry) getMCPOrder() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]string, len(r.mcpOrder))
	copy(result, r.mcpOrder)
	return result
}

// GetToolNames returns all registered tool names in deterministic order:
// built-in tools first (alphabetically), then MCP tools in registration order.
func (r *Registry) GetToolNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	// Collect built-in names
	var builtins []string
	for name := range r.tools {
		if !strings.HasPrefix(name, "mcp__") {
			builtins = append(builtins, name)
		}
	}
	sort.Strings(builtins)

	// MCP tools in registration order
	names := append(builtins, r.mcpOrder...)
	return names
}

// --- Image Parts Carrier ---
//
// Tools that produce image content (e.g. ReadFile on image files) cannot return
// llm.ContentPart through the ExecuteContext(string, error) signature. Instead,
// they use a context-based side channel: AddImageParts(ctx, parts) stores image
// parts on a carrier embedded in the context, and Invoke() retrieves them to
// populate ToolResult.ImageParts.
//
// This is intentionally internal — external tool implementors should not depend
// on this mechanism.

type imagePartsCtxKey struct{}

type imagePartsCarrier struct {
	parts []llm.ContentPart
}

// WithImagePartsCarrier returns a child context with an image parts carrier
// attached. Call ImagePartsFromCtx on the same context after ExecuteContext
// returns to retrieve any images that were added.
func WithImagePartsCarrier(ctx context.Context) context.Context {
	return context.WithValue(ctx, imagePartsCtxKey{}, &imagePartsCarrier{})
}

// subagentMetaCtxKey carries the per-CALL identity of a SubAgent invocation.
//
// It is a carrier rather than fields on the tool because a batch can run several
// SubAgent calls in parallel: a shared "last one" field hands call B's id to call
// A's transcript record, which then links to the wrong sub-agent's file.
type subagentMetaCtxKey struct{}

type subagentMeta struct {
	id         string
	iterations int
}

// WithSubagentMetaCarrier returns a child context that a SubAgent tool can write
// its identity and iteration count into.
func WithSubagentMetaCarrier(ctx context.Context) context.Context {
	return context.WithValue(ctx, subagentMetaCtxKey{}, &subagentMeta{})
}

// SetSubagentMeta records which sub-agent this call produced. Safe to call when
// no carrier is present (every tool receives the ctx, but only this one writes).
func SetSubagentMeta(ctx context.Context, id string, iterations int) {
	if ctx == nil {
		return
	}
	if m, ok := ctx.Value(subagentMetaCtxKey{}).(*subagentMeta); ok {
		m.id = id
		m.iterations = iterations
	}
}

// SubagentMetaFromCtx reads what SetSubagentMeta recorded.
func SubagentMetaFromCtx(ctx context.Context) (id string, iterations int) {
	if ctx == nil {
		return "", 0
	}
	if m, ok := ctx.Value(subagentMetaCtxKey{}).(*subagentMeta); ok {
		return m.id, m.iterations
	}
	return "", 0
}

// AddImageParts stores image content parts on the carrier embedded in ctx, and
// returns them as they will be SENT — after llm.FittedImageParts has brought any
// oversized one within the inline budget.
//
// This is the one door every tool-produced image walks through (the Read tool,
// MCP screenshots), which is why the shrinking happens here rather than in each
// of them: a retina screenshot is 4–5MB, three of those in one history is a
// request body the provider refuses with 413, and no tool should have to know
// that. The returned slice is what the caller should describe to the model.
//
// No-op if ctx was not created via WithImagePartsCarrier. Safe for tools to
// call with nil/empty parts (carrier stays empty).
func AddImageParts(ctx context.Context, parts []llm.ContentPart) []llm.ContentPart {
	parts = llm.FittedImageParts(parts)
	carrier, ok := ctx.Value(imagePartsCtxKey{}).(*imagePartsCarrier)
	if !ok {
		return parts
	}
	carrier.parts = parts
	return parts
}

// SubagentEventSink allows subagent executor to report internal tool calls
// upstream to the parent agent's event channel. The parent creates one sink
// per SubAgent tool invocation and passes it via context.
type SubagentEventSink interface {
	// SendToolCallEvent is called when a subagent begins a tool call.
	SendToolCallEvent(toolName, args string)
	// SendToolResultEvent is called when a subagent tool completes.
	SendToolResultEvent(toolName, result string, isError bool)
}

type subagentEventSinkKey struct{}

// WithSubagentEventSink returns a context with a SubagentEventSink attached.
func WithSubagentEventSink(ctx context.Context, sink SubagentEventSink) context.Context {
	return context.WithValue(ctx, subagentEventSinkKey{}, sink)
}

// WithoutSubagentEventSink strips the per-turn sink. A background sub-agent
// needs this: the channel the sink writes to belongs to the turn that started it
// and is CLOSED when that turn ends — a send on a closed channel panics, and the
// non-blocking select in the sink does not save it. On the async path only the
// sub-agent's own transcript carries its progress.
func WithoutSubagentEventSink(ctx context.Context) context.Context {
	return context.WithValue(ctx, subagentEventSinkKey{}, SubagentEventSink(nil))
}

// GetSubagentEventSink extracts the SubagentEventSink from context, if any.
func GetSubagentEventSink(ctx context.Context) SubagentEventSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(subagentEventSinkKey{}).(SubagentEventSink)
	return sink
}

type toolIDKey struct{}

// WithToolID returns a context carrying the executing tool call's ID. The
// agent loop injects it before invoking a tool so tools that communicate
// with an external client (e.g. the ACP terminal Bash) can reference their
// own tool call (e.g. embedding a terminal in its tool-call update).
func WithToolID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolIDKey{}, id)
}

// ToolID extracts the current tool call ID from context, if any.
func ToolID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(toolIDKey{}).(string)
	return id
}

// ImagePartsFromCtx retrieves image parts previously stored via AddImageParts.
// Returns nil if the context has no carrier or no parts were added.
func ImagePartsFromCtx(ctx context.Context) []llm.ContentPart {
	carrier, ok := ctx.Value(imagePartsCtxKey{}).(*imagePartsCarrier)
	if !ok {
		return nil
	}
	return carrier.parts
}

type sessionIDCtxKey struct{}

// WithSessionID returns a context with a session ID attached.
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionIDCtxKey{}, sessionID)
}

// SessionIDFromCtx extracts the session ID from context, if any.
func SessionIDFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(sessionIDCtxKey{}).(string)
	return id
}

// Invoke calls a tool with the given arguments and context.
func (r *Registry) Invoke(ctx context.Context, name string, args string) ToolResult {
	r.mu.RLock()
	tool, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return ToolResult{Status: ToolResultError, Err: &UnknownToolError{name}}
	}

	if err := validateArgs(tool, args); err != nil {
		return ToolResult{Status: ToolResultError, Err: err}
	}

	if ct, ok := tool.(ConfirmationTool); ok && ct.NeedsConfirmation() {
		diff, err := ct.GetDiff(ctx, args)
		if err != nil {
			return ToolResult{Status: ToolResultError, Err: err}
		}
		return ToolResult{Status: ToolResultPendingConfirm, Name: name, Args: args, Diff: diff}
	}

	startTime := time.Now()
	// Per-call side channels: images the tool produced, and (for SubAgent) the
	// identity of the child this call started. Both are carried on the ctx so
	// parallel calls in one batch cannot read each other's values.
	imageCtx := WithImagePartsCarrier(ctx)
	callCtx := WithSubagentMetaCarrier(imageCtx)
	result, err := tool.ExecuteContext(callCtx, args)
	resultDuration := time.Since(startTime)
	if askErr, ok := err.(*AskUserQuestionError); ok {
		return ToolResult{Status: ToolResultNeedUserInput, Name: askErr.ToolName, Args: askErr.Args, Questions: askErr.Questions, Duration: resultDuration}
	}
	if err != nil {
		return ToolResult{Status: ToolResultError, Err: err, Duration: resultDuration}
	}

	tr := ToolResult{Status: ToolResultSuccess, Output: result, Duration: resultDuration, ImageParts: ImagePartsFromCtx(callCtx)}
	tr.SubagentID, tr.IterCount = SubagentMetaFromCtx(callCtx)
	return tr
}

// IsParallel returns whether the named tool supports parallel execution.
// Returns false for unknown tools (conservative default).
func (r *Registry) IsParallel(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	if !ok {
		return false
	}
	return tool.Parallel()
}

// ExecuteConfirmed executes a tool that was previously pending confirmation, with context
func (r *Registry) ExecuteConfirmed(ctx context.Context, name string, args string) (string, error) {
	r.mu.RLock()
	tool, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return "", &UnknownToolError{name}
	}

	return tool.ExecuteContext(ctx, args)
}

// ArgRequirements is the optional, argument-dependent half of a tool's schema: it lets a
// tool decide which fields are required from the ARGUMENTS THEMSELVES rather than from the
// tool alone. Bash is the only implementer today — its `list_bg`, `stop_name` and `wait_name`
// control calls REPLACE `command` instead of accompanying it, so a flat Required() list refuses
// exactly the calls its own description invites the model to make.
//
// Required() still describes the MODEL-FACING schema (see ToSchema), which is why a tool
// with an alternation like this keeps the flat list there: the tool list rides in every
// request, so changing it invalidates each session's prompt prefix (docs/agents/prompt-cache.md).
// A relaxed validator costs nothing, a changed schema costs the whole history.
type ArgRequirements interface {
	// RequiredFor returns the fields that must be present for THIS argument set. An empty
	// result means the call is complete as sent.
	RequiredFor(argMap map[string]any) []string
}

// validateArgs checks if the arguments match the tool's schema
func validateArgs(tool Tool, args string) error {
	if args == "" {
		args = "{}"
	}

	var argMap map[string]any
	if err := json.Unmarshal([]byte(args), &argMap); err != nil {
		return &InvalidArgsError{Name: tool.Name(), Err: err}
	}

	// Check required fields
	required := tool.Required()
	if ar, ok := tool.(ArgRequirements); ok {
		required = ar.RequiredFor(argMap)
	}
	for _, field := range required {
		if _, ok := argMap[field]; !ok {
			return &MissingArgError{Name: tool.Name(), Arg: field}
		}
	}

	return nil
}

// GetSchemas returns all tool schemas in deterministic order:
// built-in tools first (alphabetically by name), then MCP tools in registration order.
// Registration order ensures newly discovered tools always append at the end,
// keeping the tool list monotonic for prompt cache stability.
func (r *Registry) GetSchemas() []Schema {
	r.mu.RLock()
	defer r.mu.RUnlock()
	schemas := make([]Schema, 0, len(r.tools))

	// Built-in tools, sorted alphabetically
	var builtinSchemas []Schema
	for _, t := range r.tools {
		if !strings.HasPrefix(t.Name(), "mcp__") {
			builtinSchemas = append(builtinSchemas, ToSchema(t))
		}
	}
	sort.Slice(builtinSchemas, func(i, j int) bool {
		return builtinSchemas[i].Name < builtinSchemas[j].Name
	})
	schemas = append(schemas, builtinSchemas...)

	// MCP tools in registration order
	for _, name := range r.mcpOrder {
		if t, ok := r.tools[name]; ok {
			schemas = append(schemas, ToSchema(t))
		}
	}

	return schemas
}

// UnknownToolError is returned when a tool is not found
type UnknownToolError struct {
	Name string
}

func (e *UnknownToolError) Error() string {
	return "unknown tool: " + e.Name
}

// InvalidArgsError is returned when arguments are invalid JSON
type InvalidArgsError struct {
	Name string
	Err  error
}

func (e *InvalidArgsError) Error() string {
	return "invalid arguments for tool " + e.Name + ": " + e.Err.Error()
}

// MissingArgError is returned when a required argument is missing
type MissingArgError struct {
	Name string
	Arg  string
}

func (e *MissingArgError) Error() string {
	return "missing required argument '" + e.Arg + "' for tool " + e.Name
}

// AskUserQuestionError indicates a tool is an AskUserQuestion tool that needs user input
type AskUserQuestionError struct {
	ToolName  string
	Args      string
	Questions []Question
}

func (e *AskUserQuestionError) Error() string {
	return "tool requires user input"
}
