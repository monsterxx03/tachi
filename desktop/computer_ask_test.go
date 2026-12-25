package main

import (
	"context"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/session"
)

type computerAskOutcome struct {
	dec agent.ComputerApproval
	err error
}

const computerAskPreview = "请求操作【备忘录】\n\n应用：备忘录（com.apple.Notes）\n窗口：我的笔记"

// startComputerAsk parks askComputerApp in the background and waits until its pending row
// is registered — the same shape as startAsk.
func startComputerAsk(t *testing.T, d *desktopApp, ctx context.Context) chan computerAskOutcome {
	t.Helper()
	out := make(chan computerAskOutcome, 1)
	go func() {
		dec, err := d.askComputerApp(ctx, "s1", "ComputerSnapshot", "call_1", "com.apple.Notes", computerAskPreview)
		out <- computerAskOutcome{dec: dec, err: err}
	}()
	waitAskRegistered(t, d, "s1", "call_1", true)
	return out
}

func awaitComputerAsk(t *testing.T, out chan computerAskOutcome) computerAskOutcome {
	t.Helper()
	select {
	case o := <-out:
		return o
	case <-time.After(3 * time.Second):
		t.Fatal("askComputerApp never returned")
		return computerAskOutcome{}
	}
}

// The three card answers map to the three ComputerApproval values; 「本会话都允许」 means
// this app for this session, so it comes back as ComputerAllowSession (the gate records
// it) and must NOT be turned into the session-wide 无需审批 switch here.
func TestAskComputerAppDecisions(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   agent.ComputerApproval
	}{
		{permAllowOnce, agent.ComputerAllowOnce},
		{permAllowSession, agent.ComputerAllowSession},
		{permDeny, agent.ComputerDeny},
	} {
		d := newDesktopApp()
		svc := &AgentService{desk: d}
		out := startComputerAsk(t, d, context.Background())
		// The preview on the card is the agent's text, verbatim.
		d.mu.Lock()
		ask := d.asks[permKey("s1", "call_1")]
		preview := ""
		if ask != nil {
			preview = ask.preview
		}
		d.mu.Unlock()
		if preview != computerAskPreview {
			t.Errorf("pending preview = %q", preview)
		}
		if got := svc.AnswerPermission("s1", "call_1", tc.answer); got != "ok" {
			t.Fatalf("answer %q refused: %q", tc.answer, got)
		}
		if o := awaitComputerAsk(t, out); o.dec != tc.want || o.err != nil {
			t.Errorf("answer %q → (%v, %v), want %v", tc.answer, o.dec, o.err, tc.want)
		}
	}
}

func TestAskComputerAppCancelRefuses(t *testing.T) {
	d := newDesktopApp()
	ctx, cancel := context.WithCancel(context.Background())
	out := startComputerAsk(t, d, ctx)
	cancel()
	o := awaitComputerAsk(t, out)
	if o.dec != agent.ComputerDeny || o.err == nil {
		t.Errorf("cancelled ask = (%v, %v), want a deny with an error", o.dec, o.err)
	}
	// The row must be gone once the wait ended (a stale row would take a late answer).
	waitAskRegistered(t, d, "s1", "call_1", false)
}

func TestComputerModeDefaultsToSkipApprovalAndRestoresOnExit(t *testing.T) {
	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	sm := session.NewManagerWithStore(store, nil)
	sess, err := sm.New("c1", t.TempDir())
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	d := newDesktopApp()
	d.setConfig(config.DefaultConfig())
	d.sm = sm
	d.mu.Lock()
	r := d.getRun(sess.ID)
	r.sm = sm
	d.mu.Unlock()

	if d.skipApprovalFor(sess.ID) {
		t.Fatal("fresh session should start with SkipApproval=false")
	}

	// 进入电脑模式：默认打开无需审批，且交互式审批器直接放行非红线软件。
	d.enterComputerMode(sess.ID)
	t.Cleanup(func() { d.exitComputerMode() })
	if !d.skipApprovalFor(sess.ID) {
		t.Fatal("enterComputerMode should default session to SkipApproval=true")
	}
	approver := d.computerApprover(sm)
	dec, err := approver(context.Background(), "ComputerAct", "call_1", "com.apple.Notes", computerAskPreview)
	if err != nil || dec != agent.ComputerAllowOnce {
		t.Fatalf("computerApprover in computer mode = (%v, %v), want (AllowOnce, nil)", dec, err)
	}

	// 无人值守（no-ask ctx）依然不得放行。
	if dec, err := approver(withoutAsk(context.Background()), "ComputerAct", "call_2", "com.apple.Notes", computerAskPreview); err == nil || dec != agent.ComputerDeny {
		t.Fatalf("no-ask ctx must still refuse: (%v, %v)", dec, err)
	}

	// 退出电脑模式：原本是「需要审批」的会话自动还原。
	d.exitComputerMode()
	if d.skipApprovalFor(sess.ID) {
		t.Fatal("exitComputerMode should restore SkipApproval=false when auto-enabled")
	}

	// 若进入电脑模式前用户已经手动开启了无需审批，退出后保留原状。
	if err := d.setSkipApprovalFor(sess.ID, true); err != nil {
		t.Fatalf("setSkipApprovalFor: %v", err)
	}
	d.enterComputerMode(sess.ID)
	d.exitComputerMode()
	if !d.skipApprovalFor(sess.ID) {
		t.Fatal("exitComputerMode should keep SkipApproval=true when user enabled it beforehand")
	}
}
