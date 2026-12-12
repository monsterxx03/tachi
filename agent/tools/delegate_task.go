package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// DelegateTask hands new work to another Tachi node and reports what came back.
//
// It is deliberately NOT a subagent (design §8.3): a remote task has its own identity, its own
// lifetime, its own permissions and its own answers, and pretending it were a local sub-agent
// would tangle inheritance, cancellation and paths. What the model gets back is a local id, a
// title and a state — and that id is what later turns use to continue, answer or cancel it.
const ToolNameDelegateTask = "DelegateTask"

// DelegateTaskTool submits work to a peer.
//
// One instance belongs to ONE conversation: the sending side files the record under the
// conversation it was built with, so a `list` (and the reminder) show each conversation its own
// work. The tools are attached to a run rather than registered, which is also what keeps them
// out of turns that must not delegate (§10.2.1: a cron or ambient turn gets no such tool).
type DelegateTaskTool struct {
	delegator RemoteDelegator
}

// NewDelegateTaskTool builds the tool over this machine's sending side.
func NewDelegateTaskTool(d RemoteDelegator) *DelegateTaskTool {
	return &DelegateTaskTool{delegator: d}
}

func (t *DelegateTaskTool) Name() string { return ToolNameDelegateTask }

// Parallel is false: a delegation is a side effect on another machine, and two of them racing
// would produce two tasks nobody asked for in an order nobody chose.
func (t *DelegateTaskTool) Parallel() bool { return false }

func (t *DelegateTaskTool) Description() string {
	return `Delegate a task to another Tachi node (use SubAgent for local tasks). The remote node runs on its own machine with its own workspace, tools, and model, and cannot see this conversation.

Provide exactly one of:
- "node": node id (or unique prefix from the peers reminder — display names are not accepted) to start a new remote conversation.
- "continue_from": a prior task_id to continue that remote conversation without repeating earlier context.

Replies return finished (with result), still running (check later with RemoteTask; do not resubmit), or waiting on a question (answer via RemoteTask action="reply" with question_id). If a connection error reports an unknown outcome, query the task_id via RemoteTask instead of delegating again.`
}

func (t *DelegateTaskTool) Properties() map[string]PropertySchema {
	return map[string]PropertySchema{
		"node": {
			Type:        "string",
			Description: `Target node id (or unique prefix, shown in parentheses in the peers reminder). Required unless "continue_from" is set.`,
		},
		"continue_from": {
			Type:        "string",
			Description: `Prior DelegateTask task_id to continue that remote conversation. Required unless "node" is set.`,
		},
		"prompt": {
			Type:        "string",
			Description: "Self-contained instructions for the remote machine: paths on that machine, what to do, and any read-only or do-not-modify constraints.",
		},
		"title": {
			Type:        "string",
			Description: "Optional short label shown in later turns (defaults to the first line of prompt).",
		},
	}
}

func (t *DelegateTaskTool) Required() []string { return []string{"prompt"} }

type delegateTaskArgs struct {
	Node         string `json:"node"`
	ContinueFrom string `json:"continue_from"`
	Prompt       string `json:"prompt"`
	Title        string `json:"title"`
}

func (t *DelegateTaskTool) ExecuteContext(ctx context.Context, args string) (string, error) {
	var in delegateTaskArgs
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	// "Exactly one" is the design's rule (§8.1) and it is checked here rather than resolved by
	// preference: a model that named both meant something this tool cannot know, and picking one
	// would be inventing it. The refusal says how to fix it.
	node := strings.TrimSpace(in.Node)
	from := strings.TrimSpace(in.ContinueFrom)
	switch {
	case node != "" && from != "":
		return "", fmt.Errorf(`give either "node" (new work on that node) or "continue_from" (continue that conversation), not both`)
	case node == "" && from == "":
		return "", fmt.Errorf(`give "node" to delegate new work, or "continue_from" to continue an earlier task`)
	case strings.TrimSpace(in.Prompt) == "":
		return "", fmt.Errorf("a delegation needs a prompt: the other machine cannot see this conversation")
	}

	if t.delegator == nil {
		return "", fmt.Errorf("this session cannot delegate: the sending side is not available in this entry point")
	}
	// A run without a conversation (the pipe entry: no session, by design) files under the empty
	// scope instead of refusing. That keeps a script's one-off delegation working — it does get
	// the result — while `RemoteTask(action="list")` there shows only what such runs delegated:
	// a sessionless run can never see a conversation's tasks, and a conversation never sees its.
	conversation := LogicalConversation(ctx)

	info, err := t.delegator.Delegate(ctx, DelegationRequest{
		Peer:         node,
		ContinueFrom: from,
		Prompt:       in.Prompt,
		Title:        in.Title,
		LogicalID:    conversation,
	})
	if err != nil {
		// A failure that still knows something (a refusal that names the task, a connection that
		// left the outcome unknown) is reported as data: the model needs the id to ask again, and
		// an error string alone would make it delegate a second time.
		if info.ID == "" {
			return "", err
		}
		return renderTaskResult(info, err.Error())
	}
	return renderTaskResult(info, "")
}

// renderTaskResult is the one shape both delegation tools return: the task as data, plus a
// sentence when there is something the model must not misread (a refusal, an unknown outcome).
func renderTaskResult(info RemoteTaskInfo, note string) (string, error) {
	if note != "" && info.Note == "" {
		info.Note = note
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
