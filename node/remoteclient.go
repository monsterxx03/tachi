package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/errordetails"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

// remoteClient is this machine's side of a delegation: it submits work to a peer, reads back
// what that peer says about it, answers a question, cancels, and lists what this conversation
// asked for.
//
// It speaks the protocol ITSELF rather than going through the SDK's client, and that is a
// deliberate, load-bearing choice: the SDK's REST client discards any google.rpc.ErrorInfo
// whose domain is not `a2a-protocol.org` (internal/rest.ConvertErrorBody does the filtering),
// while this node's own refusals are filed under `tachi` on purpose (§9.1.1). Through the SDK
// client a refusal would arrive as "internal error" plus our human sentence — the REASON, which
// is the entire point of having one, would be gone, and the caller could not tell "not accepted,
// safe to retry" from "this task is over". Three endpoints and one response envelope is a small
// price for keeping that.
//
// What it hands back is in Tachi's terms (TaskView): the model never sees an address, a
// credential or an HTTP request (§八).
type remoteClient struct {
	peers       *peerDirectory
	delegations *delegationStore
	// known is what each peer proved the first time it was reached (TOFU). It is consulted by the
	// TLS verification, which runs per handshake, so it is a field rather than a local.
	known *knownPeers
	// ourCert is THIS node's certificate, presented on every call: it is what the peer reads the
	// caller's identity out of. It is this machine's identity, not a per-peer credential — the same
	// certificate answers in both directions (see node/tls.go).
	ourCert tls.Certificate
	// ourName is what this node calls itself (node.name). It travels with every call so the peer's
	// records can say who asked — as a LABEL: the peer files it under `self_reported_name`, because
	// any key can claim any name (node/auth.go).
	ourName string
	// spillDir is where an answer too long for the model is kept WHOLE, beside the other oversized
	// tool results (config.ToolResultsDir): the pointer in the shortened text has to be a path this
	// machine can actually read (boundAnswer).
	spillDir string
	// sessionsDir is where THIS process keeps the conversations a call belongs to — the entry
	// point's own store root, not a global lookup. A file a peer sends back belongs to a session,
	// and a session's files live beside its records (storeFile), so resolving the root here would
	// scatter them into a directory nothing reads. Empty means this process has no conversations
	// at all, and then a returned file goes to spillDir.
	sessionsDir string
	http        *http.Client
	// tailnet, when non-nil, is the embedded Tailscale network (node/tailnet.go): an
	// EXTRA road for dialling peers whose address the host network cannot reach.
	tailnet Tailnet

	// store is the discovery side's ledger, when this process has one: a connection this client
	// completes SUCCESSFULLY is a contact with that machine, and the store is where "who has this
	// machine reached recently" lives (node/sightings.go touch). Nil on a sending side built without
	// discovery, which is the default — and then nothing here is recorded anywhere, which is correct:
	// a process with no discovery side has no vouching set to keep fresh.
	store *sightingsStore

	// clients caches one HTTP client per peer: a TLS configuration belongs to ONE peer (its pin,
	// its address), and a client is the object that carries one. Built lazily so a peer this
	// machine never calls costs nothing.
	mu      sync.Mutex
	clients map[string]*http.Client

	// requestTimeout bounds ONE request. It is not the wait budget: the wait polls, so a long
	// wait is many short requests, and a peer that accepts work and then answers slowly is
	// normal (that is what the task handle is for).
	requestTimeout time.Duration
	// waitBudget bounds one local wait, and pollInterval how often the wait asks again.
	waitBudget   time.Duration
	pollInterval time.Duration
}

const (
	// The REST binding's paths, spelled here the way the receiving side spells them (§11.3, and
	// node/admission.go's restSendMessagePath). No prefix: this listener carries the protocol at
	// its root.
	restSendPath  = "/message:send"
	restTasksPath = "/tasks/"
	cancelSuffix  = ":cancel"
	a2aMediaType  = "application/a2a+json"
	a2aVersionHdr = a2a.SvcParamVersion

	defaultRequestTimeout = 10 * time.Second
	defaultWaitBudget     = 30 * time.Second
	defaultPollInterval   = 300 * time.Millisecond

	// tailnetDialBudget bounds ONE dial attempt over the embedded tailnet, so a node
	// that has not finished joining cannot turn a peer attempt into a wait for the
	// whole request budget.
	tailnetDialBudget = 5 * time.Second

	// cardBodyLimit bounds how much of an Agent Card this client will read. A card is a small
	// JSON document; anything enormous is a misconfigured or hostile endpoint, and reading it
	// whole would be paying for that misconfiguration in memory.
	cardBodyLimit = 1 << 20

	// answerExcerptLen bounds how much of a remote answer travels into a tool result or a
	// reminder. The result is for the model to read, not to archive: a long answer belongs in
	// the peer's task record, which stays queryable (§7.3 大结果做上限控制).
	//
	// It counts CHARACTERS, and that is a decision rather than an accident: the budget is an
	// amount of text for a model to read, so measuring it in bytes would make it worth a third as
	// much to a Chinese answer as to an English one (see excerpt).
	answerExcerptLen = 4000

	// excerptNote travels with an answer that had to be shortened AND could not be kept whole (a
	// spill that failed: no configured directory, a full disk, permissions). It says BOTH halves of
	// what a reader needs — the rest is not lost, and this handle cannot read it.
	excerptNote = "\n（答复过长，已截断；完整答复留在对端的任务记录里，工具这边拿不到更多，需要就分块索取）"
)

// SubmitRequest is one thing to ask a peer for.
type SubmitRequest struct {
	// Peer names the machine the work is for: a node id, or an unambiguous prefix of one. NOT a
	// label — a label is a display string that its owner chooses, and this one decides where work
	// goes (node/peers.go Lookup).
	Peer string
	// Prompt is the request text. It is what the peer's agent sees, and it is stored with the
	// record so a retry can send the SAME content (§9.2).
	Prompt string
	// Title is what the model will show for this work. Empty means "derive it from the prompt".
	Title string
	// LogicalID is the local conversation this belongs to. The record is filed under it, which
	// is what keeps `list` from showing another conversation's work.
	LogicalID string
	// ContinueFrom continues an existing local delegation: the peer resolves to the same remote
	// conversation, and the previous remote task is referenced rather than adopted (§8.1).
	ContinueFrom string
	// Wait bounds the local wait for an outcome. Zero means the default.
	Wait time.Duration
}

// Get asks the peer (or the record, when the peer cannot be reached) about one delegated task.
func (c *remoteClient) Get(ctx context.Context, id string) (*Delegation, error) {
	d, err := c.delegations.find(id)
	if err != nil {
		return nil, err
	}
	if d.RemoteTaskID == "" {
		// No remote task to ask about, for one of two reasons that both end here: the submission
		// was never accepted (the record is the only answer we can give), or the peer answered it
		// with a direct Message (the record already HOLDS the answer — see DirectAnswer).
		return d, nil
	}
	task, err := c.fetch(ctx, d)
	if err != nil {
		// The record is the answer we CAN give: it says what we last saw and when. §8.2 requires
		// exactly this distinction — a cached state, not a failure that hides it.
		return d, nil
	}
	return c.record(ctx, d, task)
}

// Wait polls until the task reaches a state that ends the wait, or the budget runs out.
//
// A timeout does NOT cancel the task (§8.2): the peer keeps working, and the caller may ask
// again. That is the whole reason the handle is stored before the wait starts.
func (c *remoteClient) Wait(ctx context.Context, id string, budget time.Duration) (*Delegation, error) {
	d, err := c.delegations.find(id)
	if err != nil {
		return nil, err
	}
	if budget <= 0 {
		budget = c.waitBudget
	}
	if d.RemoteTaskID == "" {
		// Nothing to poll: either the submission's fate is unknown, or the peer answered it
		// directly and the answer is already in the record. Waiting would not change either.
		return d, nil
	}
	deadline := time.Now().Add(budget)
	for {
		task, err := c.fetch(ctx, d)
		if err != nil {
			return d, err
		}
		d, err = c.record(ctx, d, task)
		if err != nil {
			return d, err
		}
		if settlesWait(task.Status.State) || !time.Now().Before(deadline) {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return d, ctx.Err()
		case <-time.After(c.pollInterval):
		}
	}
}

// Reply answers the question a peer is waiting on.
//
// The answer must name the question: the receiving side refuses one that does not, because the
// agent's answer channel cannot say which question a value belongs to (§7.4).
//
// It then WAITS, exactly as a submission does. Answering resumes the peer's turn, and a handle
// that comes back saying WORKING means the work just started — handing that back to the model as
// if the answer were done would be reporting a state nobody has reached yet (§6.2, §8.2).
func (c *remoteClient) Reply(ctx context.Context, id, questionID string, answer map[string]string, budget time.Duration) (*Delegation, error) {
	d, err := c.delegations.find(id)
	if err != nil {
		return nil, err
	}
	if d.RemoteTaskID == "" {
		return nil, noHandle(d, "no question to answer")
	}
	// The record is the authority on whether a question is open: it is what the peer's last
	// answer said, and an answer to a task that asks nothing would buy a round trip only to be
	// refused (§7.4). A caller that names a DIFFERENT question is refused here too, for the same
	// reason the receiving side refuses it: an answer must go to the question it answers.
	if d.QuestionID == "" {
		return nil, fmt.Errorf("node: delegation %s is not waiting for an answer (it is %s)",
			id, viewState(d.LastKnown.State))
	}
	if questionID != "" && questionID != d.QuestionID {
		return nil, fmt.Errorf("node: delegation %s is waiting for question %q, not %q", id, d.QuestionID, questionID)
	}
	questionID = d.QuestionID

	msg := a2a.NewMessage(a2a.MessageRoleUser, answerParts(answer)...)
	msg.TaskID = a2a.TaskID(d.RemoteTaskID)
	msg.Metadata = map[string]any{QuestionIDMetadataKey: questionID}
	msg.ContextID = d.RemoteContextID

	res, err := c.send(ctx, d, msg)
	if err != nil {
		return d, err
	}
	d, err = c.recordSend(ctx, d, res)
	if err != nil {
		return d, err
	}
	// Same two shapes as a submission: a direct Message ends it, a terminal task does.
	if res.Message != nil {
		return d, nil
	}
	if settlesWait(res.Task.Status.State) {
		return d, nil
	}
	return c.Wait(ctx, d.ID, budget)
}

// Cancel asks the peer to stop a task, and reports what the peer actually resolved to — not
// that a request was sent (§7.3). Side effects already performed are not rolled back.
func (c *remoteClient) Cancel(ctx context.Context, id string) (*Delegation, error) {
	d, err := c.delegations.find(id)
	if err != nil {
		return nil, err
	}
	if d.RemoteTaskID == "" {
		return nil, noHandle(d, "nothing to cancel")
	}

	body, err := c.do(ctx, d, http.MethodPost, restTasksPath+d.RemoteTaskID+cancelSuffix, nil)
	if err != nil {
		return d, err
	}
	task, err := decodeTask(body)
	if err != nil {
		return d, fmt.Errorf("node: %s answered a cancel with something this node cannot read: %w", d.Peer, err)
	}
	return c.record(ctx, d, task)
}

// Submit sends the request and records it — BEFORE the request leaves, so "we do not know
// whether it was accepted" is a state the record can be in rather than a guess (§9.2).
func (c *remoteClient) Submit(ctx context.Context, req SubmitRequest) (*Delegation, error) {
	// A follow-up may name NO peer at all, and that is the normal shape of one (§8.1's own example
	// is `{"continue_from": "d_7f3a", "prompt": …}`): the record says which machine it belongs to,
	// and §8.1 puts the resolution on this side ("服务端由它解析远端 nodeId/contextId"). The tool's
	// contract — exactly one of node / continue_from (tools.DelegateTask) — is written against that,
	// so a continuation that arrives here without an alias is doing what it was told.
	if req.ContinueFrom != "" && strings.TrimSpace(req.Peer) == "" {
		peer, err := c.peerForContinuation(ctx, req.ContinueFrom)
		if err != nil {
			return nil, err
		}
		req.Peer = peer
	}

	// The identity is the only thing checked here: a peer whose CARD could not be read is not
	// necessarily unable to work (the card is how this machine describes a node, not how it reaches
	// one), and refusing on it would turn a slow well-known fetch into "cannot delegate". Whether the
	// peer is there is decided by the request itself — and if it is not, the record says the outcome
	// is unknown rather than inventing a refusal (§9.2).
	// The prompt is checked FIRST, because an empty one is the caller's own mistake: refusing it
	// after resolving a machine would make the answer depend on which machine was named, and this
	// one is true whatever was named.
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("node: a delegation needs a prompt")
	}
	p, err := c.peers.Lookup(ctx, req.Peer)
	if err != nil {
		return nil, err
	}

	contextID, reference := "", ""
	if req.ContinueFrom != "" {
		prev, err := c.delegations.find(req.ContinueFrom)
		if err != nil {
			return nil, err
		}
		// A follow-up continues the conversation it belongs to: sending it to another MACHINE would
		// be a different conversation wearing the same words (§8.5). The comparison is on identities —
		// the one thing a record and a request can both be certain of — and it costs nothing, because
		// the request's peer was resolved BY identity in the first place (design §4.1).
		if prev.PeerNodeID == "" {
			return nil, fmt.Errorf("node: %s was delegated to %s before this machine named peers by "+
				"identity, so there is no record of which machine holds that conversation; a record made "+
				"now would have one", prev.ID, peerWords(prev.Peer, ""))
		}
		if prev.PeerNodeID != p.Identity {
			return nil, fmt.Errorf("node: %s belongs to node %s, but %s is node %s",
				prev.ID, prev.PeerNodeID, p.Display(), p.Identity)
		}
		if prev.RemoteContextID == "" {
			// Either the submission's fate is unknown, or the peer answered it directly without
			// naming a conversation. Both mean "there is nothing here to continue" — and neither
			// may be turned into a fresh conversation behind the caller's back (§8.5).
			why := "its submission was never accepted"
			if prev.DirectAnswer {
				why = "it was answered directly, and the peer named no conversation"
			}
			return nil, fmt.Errorf("node: %s has no remote conversation yet (%s), so it cannot be continued",
				prev.ID, why)
		}
		contextID = prev.RemoteContextID
		// The PREVIOUS remote task is a reference, not this message's task: §8.1 is explicit
		// that a follow-up is new work in the same conversation.
		reference = prev.RemoteTaskID
	}

	title := req.Title
	if title == "" {
		title = deriveTitle(req.Prompt)
	}
	d := newDelegation(p.Name(), req.LogicalID, title, req.Prompt, a2a.NewMessageID())
	// The record is bound to a MACHINE, not to a name, and the binding is written here because it is
	// already known: the request named a peer by identity, so nothing has to be discovered later. A
	// rename, a re-pointed config line or a takeover of the old name cannot move this record (§4.1).
	d.PeerNodeID = p.Identity
	d.RemoteContextID = contextID
	if err := c.delegations.put(d); err != nil {
		return nil, err
	}

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(req.Prompt))
	msg.ContextID = contextID
	if reference != "" {
		msg.ReferenceTasks = []a2a.TaskID{a2a.TaskID(reference)}
	}

	res, err := c.send(ctx, d, msg)
	if err != nil {
		return d, err
	}
	d, err = c.recordSend(ctx, d, res)
	if err != nil {
		return d, err
	}

	// A direct Message IS the outcome — there is no task to wait on.
	if res.Message != nil {
		return d, nil
	}
	// A task that is already finished carries its answer; one that is running or waiting is
	// handed back with what we know (§6.2, §8.1). The wait is bounded either way.
	if settlesWait(res.Task.Status.State) {
		return d, nil
	}
	return c.Wait(ctx, d.ID, req.Wait)
}

// peerForContinuation is which machine a follow-up belongs to, asked of the RECORD rather than the
// caller — the whole reason a continuation does not have to name a peer (Submit).
//
// It is ONE step now, not three, and that is what keying the directory on identity bought: the record
// holds the identity it was bound to, and the directory is keyed by identity, so "where is that
// conversation" is a lookup rather than a search. The version before this one had to walk aliases and
// ask peers who they were, because a name was all a record could hold.
//
// A machine that is neither configured nor announcing itself any more is a REFUSAL rather than a
// guess: there is no fallback to a name, because a name is not what a record binds (design §4.1 —
// 别名变化不能改变任务归属, and a name pointed at another machine must not adopt the work).
func (c *remoteClient) peerForContinuation(ctx context.Context, id string) (string, error) {
	prev, err := c.delegations.find(id)
	if err != nil {
		return "", err
	}
	if prev.PeerNodeID == "" {
		return "", fmt.Errorf("node: %s predates this machine naming peers by identity, so there is no "+
			"record of which machine holds it; it cannot be continued", id)
	}
	if _, ok := c.peers.byIdentity(prev.PeerNodeID); !ok {
		return "", fmt.Errorf("node: %s belongs to node %s, which this machine cannot reach any more: it is "+
			"neither configured nor announcing itself. Configure that node again to continue it",
			id, prev.PeerNodeID)
	}
	return prev.PeerNodeID, nil
}

// sendResult is what one message:send answered with: the task the peer created, OR a direct
// Message that means no task exists at all (design §6.1 — the spec's SendMessageResponse is a
// oneOf of exactly one of these).
//
// The two are not variants of one thing and must not be flattened into one. A Task is a HANDLE:
// queryable, waitable, cancellable, continuable. A Message is an ANSWER that is simply over. The
// spec lets a peer pick either ("the agent MAY create a new Task ... or MAY return a direct
// Message response for simple interactions"), so a client that knows only the first turns a
// perfectly good answer into an error — which is exactly what this node used to do.
type sendResult struct {
	Task    *a2a.Task
	Message *a2a.Message
}

// send is one message:send and the Task or Message it answered with.
func (c *remoteClient) send(ctx context.Context, d *Delegation, msg *a2a.Message) (*sendResult, error) {
	payload := map[string]any{
		"message": msg,
		// Read the handle, then wait locally: the design's rule for every delegation (§6.2).
		"configuration": map[string]any{"returnImmediately": true},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	body, err := c.do(ctx, d, http.MethodPost, restSendPath, raw)
	if err != nil {
		return nil, err
	}

	// The envelope is the spec's StreamResponse: a task for work, a message for a reply. The spec
	// requires EXACTLY one, so "both" is as unreadable as "neither" and neither may be guessed at.
	var envelope struct {
		Task    *a2a.Task    `json:"task"`
		Message *a2a.Message `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("node: %s answered with something this node cannot read: %w", d.Peer, err)
	}
	switch {
	case envelope.Task != nil && envelope.Message != nil:
		return nil, fmt.Errorf("node: %s answered with a task and a message at once; the protocol allows exactly one", d.Peer)
	case envelope.Task != nil:
		return &sendResult{Task: envelope.Task}, nil
	case envelope.Message != nil:
		return &sendResult{Message: envelope.Message}, nil
	default:
		return nil, fmt.Errorf("node: %s answered with neither a task nor a message", d.Peer)
	}
}

// recordSend files what a message:send answered with, in whichever of the two shapes it came.
func (c *remoteClient) recordSend(ctx context.Context, d *Delegation, res *sendResult) (*Delegation, error) {
	if res.Task != nil {
		return c.record(ctx, d, res.Task)
	}
	return c.recordDirectAnswer(ctx, d, res.Message)
}

// recordDirectAnswer files a peer's direct Message.
//
// There is no task, no state to poll and nothing to cancel, so the record must neither pretend one
// exists nor leave the outcome looking UNKNOWN: the answer is right here, in the caller's hands.
//
// The contextId travels when the peer sent one (the spec REQUIRES it if the agent generated one),
// and that is what keeps `continue_from` able to continue the CONVERSATION even though this
// particular ask produced no task: the next message goes out on the same context, where the peer's
// own history can pick it up.
func (c *remoteClient) recordDirectAnswer(ctx context.Context, d *Delegation, msg *a2a.Message) (*Delegation, error) {
	now := time.Now().UTC()
	next := *d
	next.DirectAnswer = true
	next.LastKnown = lastKnown{
		// COMPLETED is the honest state for "this IS the answer": the interaction is over. Leaving
		// it UNSPECIFIED would read as "we do not know whether it was accepted", which is a
		// different fact — and the one the record reports when nothing came back at all.
		State: a2a.TaskStateCompleted,
		Text:  c.boundAnswer(d.ID, messageText(msg)),
		At:    now,
	}
	// A direct Message cannot carry an answer back into the node's question slot, so whatever
	// question this machine was holding is over with it: there is no task left to answer into.
	next.QuestionID = ""
	if msg.ContextID != "" {
		next.RemoteContextID = msg.ContextID
	}
	if err := c.delegations.put(&next); err != nil {
		return d, err
	}
	return &next, nil
}

// noHandle explains why an action has nothing to act on, and the TWO reasons are different facts:
// a submission whose fate is unknown (nothing came back) versus a peer that ANSWERED with a
// Message (no task was ever going to come back). A caller that read one as the other would either
// retry work that already succeeded or give up on work the peer may still be running.
func noHandle(d *Delegation, what string) error {
	if d.DirectAnswer {
		return fmt.Errorf("node: delegation %s was answered directly by %s (no task was created), so there is %s",
			d.ID, d.Peer, what)
	}
	return fmt.Errorf("node: delegation %s was never accepted by %s (its outcome is unknown), so there is %s",
		d.ID, d.Peer, what)
}

// fetch reads the peer's current view of a task.
func (c *remoteClient) fetch(ctx context.Context, d *Delegation) (*a2a.Task, error) {
	body, err := c.do(ctx, d, http.MethodGet, restTasksPath+d.RemoteTaskID, nil)
	if err != nil {
		return nil, err
	}
	task, err := decodeTask(body)
	if err != nil {
		return nil, fmt.Errorf("node: %s answered a task query with something this node cannot read: %w", d.Peer, err)
	}
	return task, nil
}

// record writes what the peer just said into the local record, and returns the snapshot.
func (c *remoteClient) record(ctx context.Context, d *Delegation, task *a2a.Task) (*Delegation, error) {
	now := time.Now().UTC()
	next := *d
	if task.ID != "" {
		next.RemoteTaskID = string(task.ID)
	}
	if task.ContextID != "" {
		next.RemoteContextID = task.ContextID
	}
	text := taskText(task)
	if task.Status.State.Terminal() && !d.FilesTaken {
		// The files are read ONCE, when the task is over — this function runs on every get, wait
		// and poll, and reading them each time would write the same artifact again and again under
		// a new name. They are taken on a FAILED task too: "the reason plus whatever partial result
		// exists" is what a failure is supposed to leave (§7.3).
		text += c.takeFiles(ctx, d, task)
		next.FilesTaken = true
	}
	next.LastKnown = lastKnown{
		State: task.Status.State,
		Text:  c.boundAnswer(d.ID, text),
		At:    now,
	}
	if task.Status.State == a2a.TaskStateInputRequired {
		if q := QuestionID(task.Status.Message); q != "" {
			next.QuestionID = q
		}
	} else {
		// The question is over: an answer was taken, the task failed, or it was cancelled.
		next.QuestionID = ""
	}
	if err := c.delegations.put(&next); err != nil {
		return d, err
	}
	return &next, nil
}

// takeFiles writes the files a finished task's artifacts carried into THIS machine's storage, and
// returns the lines that tell the model where they are (or why one was not taken).
//
// A file that arrived is a file this machine has: it is stored where the conversation's own files
// live, so the desktop can open it from the recorded tool call and a later `SendFile` can hand it
// on. What is NEVER handed over is a path from the other machine (§6.4): the line names a path
// here, and the peer's own naming travels only as the file's name.
func (c *remoteClient) takeFiles(ctx context.Context, d *Delegation, task *a2a.Task) string {
	var lines []string
	for _, artifact := range task.Artifacts {
		files, refused := filePartsOf(artifact.Parts)
		for _, r := range refused {
			// Refused parts are SAID rather than dropped: a model that is told "there was a file
			// and it was too large" can ask for another form, and a reader can see why the answer
			// has no attachment.
			lines = append(lines, "- "+r.Detail)
		}
		for _, f := range files {
			path, err := c.storeFile(ctx, d, f)
			if err != nil {
				lines = append(lines, fmt.Sprintf("- %s (%s, %s) — NOT saved here: %v",
					f.Name, f.MediaType, strutil.HumanBytes(f.Size()), err))
				continue
			}
			lines = append(lines, fmt.Sprintf("- %s (%s, %s) — saved on this machine at: %s",
				f.Name, f.MediaType, strutil.HumanBytes(f.Size()), path))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\nFiles the peer sent back:\n" + strings.Join(lines, "\n")
}

// storeFile puts one file the peer produced where this machine can read it.
//
// With a session it goes where the conversation's own files live (session.SaveReceivedFile), which
// gives a name that is already taken a new suffix — so the record's FilesTaken flag is what keeps
// one observation from becoming two copies. A run with NO session — `-p`, a one-off — has no
// conversation to hang it on, so it goes beside the other oversized tool results under a
// deterministic name (see spillAnswer): there a second write overwrites its own file, which is the
// same idempotence reached the other way round. Both are copies on THIS machine.
func (c *remoteClient) storeFile(ctx context.Context, d *Delegation, f filePart) (string, error) {
	if sessionID := tools.SessionIDFromCtx(ctx); sessionID != "" {
		return session.SaveReceivedFile(c.sessionsDir, sessionID, f.Name, f.Bytes)
	}
	if c.spillDir == "" {
		return "", errors.New("no session and no directory configured for files a peer sends back")
	}
	if err := os.MkdirAll(c.spillDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(c.spillDir, "remote_"+d.ID+"_"+f.Name)
	if err := fileutil.WriteFilePrivate(path, f.Bytes); err != nil {
		return "", err
	}
	return path, nil
}

// peerOf is the machine a RECORD belongs to, looked up by the identity the record was bound to.
//
// The record is the reason the sending side never needs a name to reach a peer: the identity it
// holds cannot be re-pointed, and it is what `continue_from` really continues (§4.1).
func (c *remoteClient) peerOf(d *Delegation) (peerEntry, error) {
	if d == nil || d.PeerNodeID == "" {
		return peerEntry{}, fmt.Errorf("node: delegation %s predates this machine naming peers by identity, "+
			"so there is no record of which machine holds it; it cannot be reached", d.ID)
	}
	e, ok := c.peers.byIdentity(d.PeerNodeID)
	if !ok {
		return peerEntry{}, fmt.Errorf("node: %s is node %s, which this machine cannot reach any more: it is "+
			"neither configured nor announcing itself. Configure that node again to reach it", d.ID, d.PeerNodeID)
	}
	return e, nil
}

// firstAttemptTimeout bounds one attempt at an address that is NOT the last one worth trying.
//
// The addresses are ordered with what a peer says about itself first and the configured address
// last (node/peerdir.go prependAddrs), which is right for a machine that moved and costly for one that did
// not: a laptop away from home tries its peer's LAN address and waits for a connection that cannot
// work. This is how much of that wait is spent — and it is a small number on purpose, because the
// fallback is one attempt away. How much of it an address actually gets is attemptBudget's answer:
// inside a caller's deadline it is also capped by that deadline, so the addresses in front cannot spend
// the whole of a short budget and leave the last one — the configured entry — nothing.
const firstAttemptTimeout = 2 * time.Second

// do performs one request and classifies what came back.
//
// Every non-2xx is turned into a PeerRefusal carrying whatever reason the peer's answer had — our
// own domain included, which is the reason this client exists at all.
func (c *remoteClient) do(ctx context.Context, d *Delegation, method, path string, body []byte) ([]byte, error) {
	e, err := c.peerOf(d)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, e, method, path, body)
}

// request sends one request to a peer, trying each address it is known by until one answers.
func (c *remoteClient) request(ctx context.Context, e peerEntry, method, path string, body []byte) ([]byte, error) {
	payload, _, err := c.requestAt(ctx, e, method, path, body)
	return payload, err
}

// requestAt is request with the address that ANSWERED kept beside the answer: which one it was is a
// fact about this machine's own evidence (the same fact fetchCard answers with), and it is what a
// contact is recorded against — the identity alone would leave this machine unable to say where it
// had actually been (node/remoteclient.go contact).
//
// Falling through to the next address happens ONLY when nothing was reached: a refusal means the
// request arrived at a machine and that machine said no, so the remaining addresses are not
// candidates for the same request — they would be other machines.
func (c *remoteClient) requestAt(ctx context.Context, e peerEntry, method, path string, body []byte) ([]byte, string, error) {
	addrs := e.dialAddrs()
	if len(addrs) == 0 {
		return nil, "", &PeerRefusal{Transport: true, Peer: e.Display(),
			Message: "this machine holds no address for it that can prove an identity (a peer must be https)"}
	}
	deadline, hasDeadline := ctx.Deadline()
	var last error
	for i, addr := range addrs {
		left := time.Duration(0)
		if hasDeadline {
			left = time.Until(deadline)
		}
		payload, err := c.attempt(ctx, e, addr, method, path, body,
			c.attemptBudget(left, hasDeadline, i, len(addrs)))
		if err == nil {
			return payload, addr, nil
		}
		last = err
		var refusal *PeerRefusal
		if errors.As(err, &refusal) && !refusal.Transport {
			return nil, "", err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, "", last
}

// attemptBudget is how long ONE address gets: the full budget for the last one (there is nothing
// behind it to fall back on), a short probe for the ones that have somewhere else to go.
//
// The third rule is what a SHORT outer budget needs, and it is why this is a function rather than two
// lines in the loop: an address may never spend more than what is left after leaving one short
// attempt's worth for every address still to come. A caller with a five-second budget and a peer with
// three addresses would otherwise spend it proving the first two are dead and leave the last (the
// configured address, and the one most likely to answer) nothing at all — and a round that fails on
// that is a neighbour muted for gossipMute. When the addresses cannot even be covered that way it
// splits what is left evenly rather than starving whoever is last. No deadline means no sharing: the
// two numbers above, which is what every non-gossip caller has always got.
func (c *remoteClient) attemptBudget(left time.Duration, hasDeadline bool, index, total int) time.Duration {
	budget := c.requestTimeout
	if index < total-1 {
		budget = firstAttemptTimeout
	}
	if !hasDeadline {
		return budget
	}
	remaining := total - index
	reserve := time.Duration(remaining-1) * firstAttemptTimeout
	allowed := left - reserve
	if allowed < 0 {
		allowed = left / time.Duration(remaining)
	}
	if allowed < budget {
		budget = allowed
	}
	if budget < 0 {
		return 0
	}
	return budget
}

// Exchange runs one gossip round trip with a peer: the payload out, the peer's own list back.
//
// It is `request` with its own budget, and that is the whole of it: the gossip route is on the same
// surface as everything else here, so the TLS pin, the address order and the per-attempt deadlines are
// the ones this client already applies (node/gossip.go says what the exchange is for; attemptBudget is
// how a budget this short is shared out among a peer's addresses). What is different is the SIZE of
// the budget — a round is a heartbeat that happens every few minutes for as long as this process runs,
// so it must not borrow the delegation request timeout: one neighbour that is switched off would then
// hold the round.
//
// A round that came back is a CONTACT with that machine, and it is recorded as one (contact): the
// design's "一次成功的交换必须算作一次接触" (§三). It is what keeps a machine known only through gossip —
// with no mDNS on its network to re-announce it — fresh enough to be vouched for, and in anybody's
// directory at all.
//
// A failure is returned as-is rather than retried elsewhere: the caller decides what a failed round
// means (a mute, in practice), and it is the one place that knows. Nothing about it is stored here.
func (c *remoteClient) Exchange(ctx context.Context, e peerEntry, payload []byte, budget time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	raw, served, err := c.requestAt(ctx, e, http.MethodPost, gossipPath, payload)
	if err != nil {
		return nil, err
	}
	c.contact(e, served)
	return raw, nil
}

// contact records that this machine reached a peer, for the one consumer of that fact: vouching
// (node/sightings.go touch). A card this machine read counts as much as a round it asked — both are
// this machine's own evidence, and both are what the design's two windows are refreshed by.
//
// The identity comes out of the PIN the handshake has just filed rather than out of the entry: a
// configured line has no identity until this moment, and what the peer PROVED is the only thing worth
// recording. The pin is looked up the way it was filed — under the configured address when the entry
// has one (pinAddr), under the address that answered otherwise — and the entry's own identity is the
// fallback for a record that cannot be read back, which a successful request makes impossible: the
// certificate was checked against that very pin.
//
// Nothing happens without a store: a sending side built with discovery off has no vouching set to keep
// fresh (node/sender.go OpenSender).
func (c *remoteClient) contact(e peerEntry, served string) {
	if c == nil || c.store == nil || served == "" {
		return
	}
	identity := e.Identity
	if pinned, ok := c.known.pinnedIdentityAt(pinAddr(e, served)); ok {
		identity = pinned
	}
	c.store.touch(identity, served)
}

// attempt is one request to one address.
func (c *remoteClient) attempt(ctx context.Context, e peerEntry, addr, method, path string, body []byte, budget time.Duration) ([]byte, error) {
	base, err := url.Parse(addr)
	if err != nil {
		return nil, fmt.Errorf("node: %s has an unusable address %q: %w", e.Display(), addr, err)
	}
	base.Path = strings.TrimSuffix(base.Path, "/") + path

	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", a2aMediaType)
	}
	req.Header.Set(a2aVersionHdr, string(a2a.Version))
	if c.ourName != "" {
		// See node/auth.go: a label, not a credential.
		req.Header.Set(nodeNameHeader, c.ourName)
	}

	resp, err := c.clientFor(e, addr).Do(req)
	if err != nil {
		// Nothing about the request was considered: "we do not know", not a refusal.
		return nil, &PeerRefusal{Transport: true, Message: err.Error(), Peer: e.Display()}
	}
	defer resp.Body.Close()

	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &PeerRefusal{Transport: true, Message: err.Error(), Peer: e.Display()}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return payload, nil
	}
	return nil, parseRefusal(resp.StatusCode, payload, e.Display())
}

// PeerRefusal is a refusal a peer made, in the peer's own terms.
//
// `Domain == "tachi"` means the peer's admission layer refused (busy, finished, a mismatched
// answer); a protocol domain (or a transport failure) means something else happened — and the
// two must not be confused, because only our own refusals carry an action.
type PeerRefusal struct {
	Peer       string
	Status     int
	StatusText string
	Reason     string
	Domain     string
	Message    string
	Metadata   map[string]string
	// Transport is true when the peer never considered the request (dial failure, timeout,
	// unreadable body). "We do not know" is not "it said no".
	Transport bool
}

func (r *PeerRefusal) Error() string {
	if r.Transport {
		return fmt.Sprintf("node: %s could not be reached: %s", r.Peer, r.Message)
	}
	what := r.Message
	if what == "" {
		what = r.StatusText
	}
	if r.Reason == "" {
		return fmt.Sprintf("node: %s refused (%d): %s", r.Peer, r.Status, what)
	}
	return fmt.Sprintf("node: %s refused (%s): %s", r.Peer, r.Reason, what)
}

// NotAccepted reports whether the peer did NOT accept the request, which is the only case in
// which retrying with the same message id and content is safe (§9.2).
//
// A transport failure is exactly the case where it is NOT known, so it is not accepted-and-safe
// either: the caller keeps the record and reports "unknown".
func (r *PeerRefusal) NotAccepted() bool {
	if r.Transport {
		return false
	}
	switch r.Reason {
	case reasonContextBusy, reasonMessageIDReused:
		return true
	}
	return r.Status == http.StatusServiceUnavailable || r.Status == http.StatusConflict
}

// parseRefusal reads the spec's google.rpc.Status body (§11.6), keeping our own ErrorInfo.
func parseRefusal(status int, body []byte, peer string) *PeerRefusal {
	refusal := &PeerRefusal{Peer: peer, Status: status}
	var envelope struct {
		Error struct {
			Code    int               `json:"code"`
			Status  string            `json:"status"`
			Message string            `json:"message"`
			Details []json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		refusal.Message = strings.TrimSpace(string(body))
		return refusal
	}
	refusal.StatusText = envelope.Error.Status
	refusal.Message = envelope.Error.Message
	for _, raw := range envelope.Error.Details {
		var info struct {
			Type     string            `json:"@type"`
			Reason   string            `json:"reason"`
			Domain   string            `json:"domain"`
			Metadata map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal(raw, &info); err != nil {
			continue
		}
		if info.Type != errordetails.ErrorInfoType {
			continue
		}
		// Any domain is kept — that is the difference from the SDK's client, which drops
		// everything that is not the protocol's own.
		refusal.Reason, refusal.Domain, refusal.Metadata = info.Reason, info.Domain, info.Metadata
		break
	}
	return refusal
}

// decodeTask reads a task out of a response body, accepting both shapes the binding uses: the
// send envelope (`{"task": …}`) and the bare task a query or a cancel answers with.
func decodeTask(body []byte) (*a2a.Task, error) {
	var envelope struct {
		Task *a2a.Task `json:"task"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Task != nil {
		return envelope.Task, nil
	}
	var task a2a.Task
	if err := json.Unmarshal(body, &task); err != nil {
		return nil, err
	}
	if task.ID == "" {
		return nil, errors.New("the body carries no task")
	}
	return &task, nil
}

// settlesWait reports whether a state ends a local wait: a task that finished, failed or was
// cancelled will not change again, and one waiting for input will not move until the caller
// answers (§7.3).
func settlesWait(state a2a.TaskState) bool {
	return state.Terminal() || state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}

// taskText is the part of a task that travels to the model: the question it is waiting on, or
// the answer it produced. It extracts, and does NOT bound: bounding either shrinks the text or
// keeps the whole thing on this machine first, and that decision belongs to boundAnswer.
func taskText(task *a2a.Task) string {
	if task == nil {
		return ""
	}
	if task.Status.State == a2a.TaskStateInputRequired || task.Status.State == a2a.TaskStateAuthRequired {
		return messageText(task.Status.Message)
	}
	for _, artifact := range task.Artifacts {
		if text := messageText(&a2a.Message{Parts: artifact.Parts}); text != "" {
			return text
		}
	}
	// A failed or cancelled task has nothing else: the status message says what happened.
	if task.Status.State.Terminal() {
		return messageText(task.Status.Message)
	}
	return ""
}

// excerpt bounds a peer's answer for the model's benefit. It reports whether it had to cut, because
// the caller still holds the whole text and may be able to keep it (boundAnswer).
//
// The budget is CHARACTERS (strutil owns the mechanics, by house rule; Bash, WebFetch and SubAgent
// spill on the same unit). A byte cap — which this was — means two things at once and neither is
// intended: a Chinese answer is worth a third as much as an English one, and the cut can land
// inside a multi-byte character — an invalid UTF-8 tail, which the json on the way out turns into a
// replacement character, so the last thing a reader sees is corruption rather than a truncation.
func excerpt(s string) (string, bool) {
	kept := strutil.TruncatePlain(s, answerExcerptLen)
	return kept, kept != s
}

// boundAnswer keeps an answer inside the budget the model reads — and, when it does not fit, keeps
// the WHOLE thing on this machine before shortening it.
//
// Shortening in place used to be the end of the text. The full answer is here for one instant (it
// was just decoded off the wire) and, once the record holds an excerpt, NOTHING on this machine has
// the rest again: the peer keeps its own copy, and every route back to us (get, wait, list) bounds
// it the same way. So the model could not reach the remainder at any price, which is what "ask the
// peer for less next time" was really saying.
//
// Spilling is the house's shape for this (Bash, WebFetch, SubAgent), with one deliberate
// difference: unlike theirs, the head is KEPT. The first characters of an answer are usually the
// answer, and this same text is what a reminder shows — a pointer alone would make every long
// answer cost a ReadFile, and turn a summary into a file path.
func (c *remoteClient) boundAnswer(localID, text string) string {
	kept, cut := excerpt(text)
	if !cut {
		return text
	}
	path, err := c.spillAnswer(localID, text)
	if err != nil {
		// A spill that cannot happen (no directory, a full disk, permissions) must not cost the
		// answer its first characters as well: the excerpt still beats a failed tool call.
		return kept + excerptNote
	}
	return kept + fmt.Sprintf("\n（答复过长，已截断；完整答复就在本机：%s —— 用 ReadFile 分页读，或向对端分块索取）", path)
}

// spillAnswer writes the full text beside the other oversized tool results and returns its path.
//
// The NAME comes from the local record instead of a timestamp, and that is about more than tidiness:
// this text travels into the reminder, so the path is part of a rendered prompt — and a reminder
// whose rendering changes for no reason is one the prompt prefix pays for on every turn
// (docs/agents/prompt-cache.md）。A stable name also makes a re-spill — the same answer seen again
// by a `get` — overwrite its own file instead of filling the directory with near-copies.
//
// The file is a COPY of what the peer said, on THIS machine: it is deliberately not a remote path,
// which is the thing the design forbids handing the model as if it were locally readable (§6.4).
func (c *remoteClient) spillAnswer(localID, text string) (string, error) {
	if c.spillDir == "" {
		return "", errors.New("node: no directory is configured for oversized answers")
	}
	path := filepath.Join(c.spillDir, "remote_"+localID+".txt")
	if err := fileutil.WriteFilePrivate(path, []byte(text)); err != nil {
		return "", err
	}
	return path, nil
}

// answerParts renders an answer the way the receiving side reads one: one text part for a
// single question, and NAMED parts when several were asked (§7.4).
func answerParts(answer map[string]string) []*a2a.Part {
	if len(answer) == 1 {
		for _, v := range answer {
			return []*a2a.Part{a2a.NewTextPart(v)}
		}
	}
	named := make(map[string]any, len(answer))
	for k, v := range answer {
		named[k] = v
	}
	return []*a2a.Part{a2a.NewDataPart(named)}
}

// deriveTitle is the text a model and a reminder will show for this work.
func deriveTitle(prompt string) string {
	line := strings.TrimSpace(prompt)
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	const maxRunes = 60
	runes := []rune(line)
	if len(runes) > maxRunes {
		line = string(runes[:maxRunes]) + "…"
	}
	if line == "" {
		line = "远程任务"
	}
	return line
}

// verifierOf answers the one question discovery has about a candidate: which identity does the
// machine at this address prove — and, because the answer is only true AT an address, which address
// answered.
//
// It is a card read, because that is the cheapest authenticated request there is, and the answer does
// not come from the card: it comes from the TLS handshake underneath it, out of the pin record the
// handshake writes (node/tls.go). A candidate that presents no certificate, or whose card cannot be
// read, is a candidate that proves nothing — which is an ordinary outcome for a machine still
// starting up, and the browser retries rather than believing the packet.
//
// The address comes back with the identity because the two are what a sighting IS (node/sightings.go
// confirm): one machine may have several addresses and only one of them has been reached.
func (c *remoteClient) verifierOf() func(ctx context.Context, addrs []string) (proved, served string, err error) {
	return func(ctx context.Context, addrs []string) (string, string, error) {
		e := peerEntry{Addrs: append([]string(nil), addrs...)}
		_, served, err := c.fetchCard(ctx, e)
		if err != nil {
			return "", "", err
		}
		// The pin is filed under the address that ANSWERED, which is not necessarily the first one
		// tried — so the identity is read back from there rather than assumed.
		id, _ := c.known.pinnedIdentityAt(served)
		return id, served, nil
	}
}

// fetchCard reads one peer's Agent Card, and answers with the address that served it.
//
// It is a hand-written GET rather than agentcard.DefaultResolver for the reason in OpenSender: the
// resolver verifies the peer's certificate the way the system does, which a self-signed node
// certificate never passes, and it presents no client certificate either. Both of those are the
// POINT of this node's TLS, so the card has to travel over the same connection a delegation does.
//
// The address is answered rather than assumed because the card is CACHED under it: a peer that
// answered from an address it did not have to be told about must be remembered that way, or the
// next turn asks the address that just failed.
//
// Reading a card successfully is also a CONTACT, and it is recorded as one (contact): the design
// counts it exactly like a completed exchange, and it is the half that keeps a configured peer — one
// nobody has to announce, because a person wrote it down — in the set this machine may vouch for.
func (c *remoteClient) fetchCard(ctx context.Context, e peerEntry) (*a2a.AgentCard, string, error) {
	addrs := e.dialAddrs()
	if len(addrs) == 0 {
		return nil, "", fmt.Errorf("node: %s has no address this machine can ask over TLS", e.Display())
	}
	deadline, hasDeadline := ctx.Deadline()
	var last error
	for i, addr := range addrs {
		left := time.Duration(0)
		if hasDeadline {
			left = time.Until(deadline)
		}
		card, err := c.cardAt(ctx, e, addr, c.attemptBudget(left, hasDeadline, i, len(addrs)))
		if err == nil {
			c.contact(e, addr)
			return card, addr, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, "", last
}

// cardAt is one card request to one address.
func (c *remoteClient) cardAt(ctx context.Context, e peerEntry, addr string, budget time.Duration) (*a2a.AgentCard, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(addr, "/")+a2asrv.WellKnownAgentCardPath, nil)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	req.Header.Set(a2aVersionHdr, string(a2a.Version))

	resp, err := c.clientFor(e, addr).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, cardBodyLimit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("node: %s answered the card request with %d", e.Display(), resp.StatusCode)
	}
	var card a2a.AgentCard
	if err := json.Unmarshal(body, &card); err != nil {
		return nil, fmt.Errorf("node: %s answered the card request with something unreadable: %w", e.Display(), err)
	}
	if card.Name == "" {
		return nil, fmt.Errorf("node: %s served an empty card", e.Display())
	}
	return &card, nil
}

// clientFor returns the HTTP client for one peer at one address: the shared one for plaintext
// loopback, and a per-address client carrying its TLS pin for anything else.
//
// The key is the identity AND the address, because the TLS configuration is about both: a
// certificate pin is a statement about who answers at an address, and the label and address the
// handshake files its first contact under (node/tls.go) belong to the pair rather than to either
// half. Two entries reaching one address — which is what a machine that moved looks like from here —
// therefore get their own clients rather than sharing the first one's idea of who is there.
//
// The pin is read ONCE per client per process. A peer's KEY changing at runtime is not a case worth
// handling (the sender is rebuilt when the peer set changes — node/delegatorcache.go, and a re-keyed
// peer is a mismatch the pin refuses by design), and re-reading it per request would put a lock and a
// map lookup in front of every poll.
func (c *remoteClient) clientFor(e peerEntry, addr string) *http.Client {
	u, err := url.Parse(addr)
	if err != nil || u.Scheme != "https" {
		return c.http
	}
	key := e.Identity + "@" + addr
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients == nil {
		c.clients = make(map[string]*http.Client, 1)
	}
	if cl, ok := c.clients[key]; ok {
		return cl
	}
	cl := &http.Client{Transport: &http.Transport{
		TLSClientConfig: peerTLSConfig(c.ourCert, c.known, e.Name(), pinAddr(e, addr)),
		DialContext:     c.dialContext,
	}}
	c.clients[key] = cl
	return cl
}

// dialContext is the transport's dialer, and it makes the embedded tailnet an EXTRA
// road rather than a replacement:
//
//   - an address that IS a tailnet address (100.64/10, Tailscale's IPv6 prefix,
//     *.ts.net) tries the tailnet first, then the host network (a system Tailscale client
//     on this machine carries the same range, and may still be the route that works);
//   - any other address goes over the host network first — LAN and public addresses keep
//     working exactly as before, with or without a tailnet — and the tailnet is only a
//     fallback for a NAME the host resolver cannot resolve (a MagicDNS short name looks
//     like any other hostname).
func (c *remoteClient) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	direct := &net.Dialer{}
	if c.tailnet != nil && isTailnetHost(host) {
		if conn, terr := c.dialTailnet(ctx, network, addr); terr == nil {
			return conn, nil
		}
		return direct.DialContext(ctx, network, addr)
	}
	conn, derr := direct.DialContext(ctx, network, addr)
	if derr == nil || c.tailnet == nil {
		return conn, derr
	}
	var dnsErr *net.DNSError
	if !errors.As(derr, &dnsErr) {
		return nil, derr
	}
	if tconn, terr := c.dialTailnet(ctx, network, addr); terr == nil {
		return tconn, nil
	}
	return nil, derr
}

// dialTailnet bounds one tailnet dial attempt by tailnetDialBudget.
func (c *remoteClient) dialTailnet(ctx context.Context, network, addr string) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, tailnetDialBudget)
	defer cancel()
	return c.tailnet.DialContext(dctx, network, addr)
}
