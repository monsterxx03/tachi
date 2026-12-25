package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseDSMLToolCalls_ValidCases(t *testing.T) {
	allowed := map[string]bool{
		"Bash":            true,
		"ReadFile":        true,
		"EditFile":        true,
		"BrowserWait":     true,
		"AskUserQuestion": true,
		"Ping":            true,
	}

	t.Run("single invoke with shell operators and multiline string", func(t *testing.T) {
		raw := "<｜DSML｜ calls>\n" +
			"<｜DSML｜ invoke name=\"Bash\">\n" +
			"<｜DSML｜ parameter name=\"command\" string=\"true\">  echo \"a\" && ls 2>/dev/null | head -5\n</｜DSML｜ parameter>\n" +
			"<｜DSML｜ parameter name=\"timeout\" string=\"false\">60000</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"</｜DSML｜ calls>"

		calls, reason, ok := parseDSMLToolCalls(raw, allowed)
		if !ok {
			t.Fatalf("expected parseDSMLToolCalls to succeed, got reason=%q", reason)
		}
		if len(calls) != 1 {
			t.Fatalf("len(calls) = %d, want 1", len(calls))
		}
		if calls[0].Function.Name != "Bash" {
			t.Errorf("name = %q, want Bash", calls[0].Function.Name)
		}
		if !strings.HasPrefix(calls[0].ID, "call_dsml_") {
			t.Errorf("unexpected id %q", calls[0].ID)
		}
		var args map[string]any
		if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
			t.Fatalf("unmarshal args: %v (%s)", err, calls[0].Function.Arguments)
		}
		wantCmd := "  echo \"a\" && ls 2>/dev/null | head -5\n"
		if args["command"] != wantCmd {
			t.Errorf("command = %q, want %q", args["command"], wantCmd)
		}
		if args["timeout"] != float64(60000) {
			t.Errorf("timeout = %v (%T), want 60000", args["timeout"], args["timeout"])
		}
	})

	t.Run("path parameter and indented EditFile strings preserved verbatim", func(t *testing.T) {
		raw := "<｜DSML｜ calls>\n" +
			"<｜DSML｜ invoke name=\"ReadFile\">\n" +
			"<｜DSML｜ parameter name=\"path\" string=\"true\">llm/dsml.go</｜DSML｜ parameter>\n" +
			"<｜DSML｜ parameter name=\"offset\" string=\"false\"> 10 </｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"<｜DSML｜ invoke name=\"EditFile\">\n" +
			"<｜DSML｜ parameter name=\"path\" string=\"true\">llm/dsml.go</｜DSML｜ parameter>\n" +
			"<｜DSML｜ parameter name=\"old_string\" string=\"true\">  // keep leading indent\n</｜DSML｜ parameter>\n" +
			"<｜DSML｜ parameter name=\"new_string\" string=\"true\">  // updated indent\n</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"</｜DSML｜ calls>"

		calls, reason, ok := parseDSMLToolCalls(raw, allowed)
		if !ok || len(calls) != 2 {
			t.Fatalf("ok=%v reason=%q len(calls)=%d", ok, reason, len(calls))
		}
		var readArgs map[string]any
		if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &readArgs); err != nil {
			t.Fatalf("unmarshal readArgs: %v", err)
		}
		if readArgs["path"] != "llm/dsml.go" || readArgs["offset"] != float64(10) {
			t.Errorf("readArgs = %v", readArgs)
		}
		var editArgs map[string]any
		if err := json.Unmarshal([]byte(calls[1].Function.Arguments), &editArgs); err != nil {
			t.Fatalf("unmarshal editArgs: %v", err)
		}
		if editArgs["path"] != "llm/dsml.go" {
			t.Errorf("edit path = %q", editArgs["path"])
		}
		if editArgs["old_string"] != "  // keep leading indent\n" {
			t.Errorf("old_string = %q", editArgs["old_string"])
		}
		if editArgs["new_string"] != "  // updated indent\n" {
			t.Errorf("new_string = %q", editArgs["new_string"])
		}
	})

	t.Run("multiple invokes with bool and array JSON params", func(t *testing.T) {
		raw := "<｜DSML｜ calls>\n" +
			"<｜DSML｜ invoke name=\"BrowserWait\">\n" +
			"<｜DSML｜ parameter name=\"quiet\" string=\"false\">true</｜DSML｜ parameter>\n" +
			"<｜DSML｜ parameter name=\"timeout\" string=\"false\">30</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"<｜DSML｜ invoke name=\"AskUserQuestion\">\n" +
			"<｜DSML｜ parameter name=\"questions\" string=\"false\">[{\"question\":\"pick one\",\"multiSelect\":false}]</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"</｜DSML｜ calls>"

		calls, reason, ok := parseDSMLToolCalls(raw, allowed)
		if !ok {
			t.Fatalf("expected parseDSMLToolCalls to succeed, got reason=%q", reason)
		}
		if len(calls) != 2 {
			t.Fatalf("len(calls) = %d, want 2", len(calls))
		}
		if calls[0].ID == calls[1].ID {
			t.Errorf("call IDs must be distinct: %q", calls[0].ID)
		}
		if calls[0].Function.Name != "BrowserWait" || calls[1].Function.Name != "AskUserQuestion" {
			t.Errorf("names = [%s, %s]", calls[0].Function.Name, calls[1].Function.Name)
		}
		var args0 map[string]any
		if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args0); err != nil {
			t.Fatalf("unmarshal args0: %v", err)
		}
		if args0["quiet"] != true || args0["timeout"] != float64(30) {
			t.Errorf("args0 = %v", args0)
		}
		var args1 map[string]any
		if err := json.Unmarshal([]byte(calls[1].Function.Arguments), &args1); err != nil {
			t.Fatalf("unmarshal args1: %v", err)
		}
		qs, ok := args1["questions"].([]any)
		if !ok || len(qs) != 1 {
			t.Errorf("questions = %v", args1["questions"])
		}
	})

	t.Run("function_calls variant and zero-param invoke", func(t *testing.T) {
		raw := "<｜DSML｜function_calls><｜DSML｜invoke name=\"Ping\"></｜DSML｜invoke></｜DSML｜function_calls>"
		calls, reason, ok := parseDSMLToolCalls(raw, allowed)
		if !ok {
			t.Fatalf("expected function_calls variant to parse, got reason=%q", reason)
		}
		if len(calls) != 1 || calls[0].Function.Name != "Ping" || calls[0].Function.Arguments != "{}" {
			t.Errorf("got %+v", calls)
		}
	})
}

func TestParseDSMLToolCalls_Rejections(t *testing.T) {
	allowed := map[string]bool{"Bash": true}
	tests := []struct {
		name       string
		raw        string
		wantReason string
	}{
		{
			name:       "unknown tool name",
			raw:        `<｜DSML｜ calls><｜DSML｜ invoke name="UnknownTool"></｜DSML｜ invoke></｜DSML｜ calls>`,
			wantReason: dsmlReasonUnknownTool,
		},
		{
			name:       "trailing prose after close",
			raw:        `<｜DSML｜ calls><｜DSML｜ invoke name="Bash"></｜DSML｜ invoke></｜DSML｜ calls> extra text`,
			wantReason: dsmlReasonTrailingText,
		},
		{
			name:       "invalid JSON for string=false",
			raw:        `<｜DSML｜ calls><｜DSML｜ invoke name="Bash"><｜DSML｜ parameter name="n" string="false">{bad</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>`,
			wantReason: dsmlReasonInvalidJSON,
		},
		{
			name:       "truncated unclosed block",
			raw:        `<｜DSML｜ calls><｜DSML｜ invoke name="Bash"><｜DSML｜ parameter name="command" string="true">ls`,
			wantReason: dsmlReasonUnclosedParam,
		},
		{
			name:       "unclosed calls block after invoke",
			raw:        `<｜DSML｜ calls><｜DSML｜ invoke name="Bash"></｜DSML｜ invoke>`,
			wantReason: dsmlReasonUnclosedBlock,
		},
		{
			name:       "empty calls block",
			raw:        `<｜DSML｜ calls></｜DSML｜ calls>`,
			wantReason: dsmlReasonNoInvokes,
		},
		{
			name:       "stray text between invokes",
			raw:        `<｜DSML｜ calls>oops<｜DSML｜ invoke name="Bash"></｜DSML｜ invoke></｜DSML｜ calls>`,
			wantReason: dsmlReasonMalformedInvoke,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls, reason, ok := parseDSMLToolCalls(tt.raw, allowed)
			if ok || len(calls) > 0 {
				t.Errorf("expected rejection for %s, got ok=%v calls=%+v", tt.name, ok, calls)
			}
			if reason != tt.wantReason {
				t.Errorf("reason = %q, want %q", reason, tt.wantReason)
			}
		})
	}
}

func TestDSMLChannel_CaptureSizeCapAbortsAndFlushes(t *testing.T) {
	ch := make(chan StreamEvent, 64)
	c := dsmlChannel{
		eventType:  StreamEventThinkingDelta,
		maxCapture: 128,
	}

	prefix := "Thinking...\n"
	unclosed := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\">" + strings.Repeat("x", 200)
	c.feed(prefix, nil, false, ch)
	var aborted int
	for i := 0; i < len(unclosed); i += 19 {
		end := i + 19
		if end > len(unclosed) {
			end = len(unclosed)
		}
		if res := c.feed(unclosed[i:end], nil, false, ch); res.abortedBytes > 0 {
			aborted = res.abortedBytes
		}
	}
	c.flushAll(ch)
	close(ch)

	if aborted == 0 {
		t.Error("expected feed to report aborted byte count when maxCapture was exceeded")
	}
	if c.capturing {
		t.Error("expected capture to abort once maxCapture was exceeded")
	}
	var got strings.Builder
	for ev := range ch {
		got.WriteString(ev.ThinkingDelta)
	}
	if got.String() != prefix+unclosed {
		t.Errorf("flushed output mismatch: got len=%d want len=%d", got.Len(), len(prefix+unclosed))
	}
}

func sseChunkJSON(t *testing.T, delta map[string]any, finishReason string) string {
	t.Helper()
	choice := map[string]any{"index": 0, "delta": delta}
	if finishReason != "" {
		choice["finish_reason"] = finishReason
	}
	payload := map[string]any{"choices": []any{choice}}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal sse chunk: %v", err)
	}
	return fmt.Sprintf("data: %s\n\n", b)
}

type collectedStream struct {
	thinking          string
	text              string
	calls             []ToolCall
	finishReason      string
	messageDeltaCount int
	usage             *Usage
	streamErr         error
}

func collectStream(t *testing.T, ch <-chan StreamEvent) collectedStream {
	t.Helper()
	var res collectedStream
	var thinkBuf, textBuf strings.Builder
	var argsBuf []strings.Builder
	indexMap := map[int]int{}

	for ev := range ch {
		switch ev.Type {
		case StreamEventThinkingDelta:
			thinkBuf.WriteString(ev.ThinkingDelta)
		case StreamEventTextDelta:
			textBuf.WriteString(ev.TextDelta)
		case StreamEventToolUseStart:
			idx := len(res.calls)
			indexMap[ev.ToolIndex] = idx
			res.calls = append(res.calls, *ev.ToolCall)
			argsBuf = append(argsBuf, strings.Builder{})
		case StreamEventInputJSONDelta:
			argsBuf[indexMap[ev.ToolIndex]].WriteString(ev.InputDelta)
		case StreamEventMessageDelta:
			res.messageDeltaCount++
			res.finishReason = ev.FinishReason
		case StreamEventDone:
			res.finishReason = ev.FinishReason
			res.usage = ev.Usage
		case StreamEventError:
			res.streamErr = ev.Error
		}
	}
	for i := range res.calls {
		res.calls[i].Function.Arguments = argsBuf[i].String()
	}
	res.thinking = thinkBuf.String()
	res.text = textBuf.String()
	return res
}

func TestOpenAIStream_DSMLRecoveryFromThinking(t *testing.T) {
	fullReasoning := "Need to wait for network idle.\n\n" +
		"<｜DSML｜ calls>\n" +
		"<｜DSML｜ invoke name=\"BrowserWait\">\n" +
		"<｜DSML｜ parameter name=\"quiet\" string=\"false\">true</｜DSML｜ parameter>\n" +
		"<｜DSML｜ parameter name=\"timeout\" string=\"false\">30</｜DSML｜ parameter>\n" +
		"</｜DSML｜ invoke>\n" +
		"</｜DSML｜ calls>"

	// Split rune-by-rune to exercise cross-chunk marker boundary handling.
	runes := []rune(fullReasoning)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, rn := range runes {
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
		}
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{}, "stop")))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":275178,\"completion_tokens\":117,\"prompt_tokens_details\":{\"cached_tokens\":273408}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	tools := []Tool{{Name: "BrowserWait"}, {Name: "Bash"}}
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, tools, ChatOptions{MaxTokens: 1000})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)

	if strings.Contains(res.thinking, "DSML") {
		t.Errorf("thinking must not contain leaked DSML markup: %q", res.thinking)
	}
	if res.thinking != "Need to wait for network idle.\n\n" {
		t.Errorf("thinking = %q", res.thinking)
	}
	if res.text != "" {
		t.Errorf("text = %q, want empty", res.text)
	}
	if res.finishReason != "tool_calls" {
		t.Errorf("finishReason = %q, want tool_calls", res.finishReason)
	}
	if res.messageDeltaCount != 1 {
		t.Errorf("messageDeltaCount = %d, want 1", res.messageDeltaCount)
	}
	if len(res.calls) != 1 || res.calls[0].Function.Name != "BrowserWait" {
		t.Fatalf("calls = %+v", res.calls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(res.calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid arguments JSON: %v", err)
	}
	if args["quiet"] != true || args["timeout"] != float64(30) {
		t.Errorf("args = %v", args)
	}
	if res.usage == nil || res.usage.InputTokens != 275178 || res.usage.CacheReadInputTokens != 273408 {
		t.Errorf("usage = %+v", res.usage)
	}
}

func TestOpenAIStream_DSMLDeduplicatesWhenInBothThinkingAndContent(t *testing.T) {
	dsml := "<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"Bash\">\n<｜DSML｜ parameter name=\"command\" string=\"true\">ls</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"
	body := "Checking files.\n\n" + dsml

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": body}, "")))
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": body}, "stop")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "ls"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)
	if len(res.calls) != 1 {
		t.Fatalf("len(calls) = %d, want 1 (must not duplicate)", len(res.calls))
	}
	if strings.Contains(res.thinking, "DSML") || strings.Contains(res.text, "DSML") {
		t.Errorf("DSML leaked: thinking=%q text=%q", res.thinking, res.text)
	}
	if res.finishReason != "tool_calls" {
		t.Errorf("finishReason = %q, want tool_calls", res.finishReason)
	}
}

func TestOpenAIStream_DSMLAsymmetricDualChannelLeavesUnrecoverableSibling(t *testing.T) {
	validDSML := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">ls</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"
	truncatedDSML := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">ls"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "plan\n" + truncatedDSML}, "")))
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "running\n" + validDSML}, "stop")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "ls"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)
	if len(res.calls) != 1 || res.finishReason != "tool_calls" {
		t.Fatalf("expected recovery from content: finish=%q calls=%+v", res.finishReason, res.calls)
	}
	if strings.Contains(res.text, "DSML") {
		t.Errorf("recovered content DSML must be stripped: %q", res.text)
	}
	if !strings.Contains(res.thinking, truncatedDSML) {
		t.Errorf("unrecoverable sibling thinking DSML should be flushed verbatim: %q", res.thinking)
	}
}

func TestOpenAIStream_DSMLQuotedInProseThenRealTrailingCall(t *testing.T) {
	quoted := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">echo fake</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"
	realCall := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">git status</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"
	reasoning := "The bug shows " + quoted + " inside thinking. Let me inspect git.\n\n" + realCall

	// Split rune-by-rune so even the closing tag of the quoted block is split.
	runes := []rune(reasoning)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, rn := range runes {
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
		}
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{}, "stop")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)
	if !strings.Contains(res.thinking, "echo fake") {
		t.Errorf("quoted DSML example should remain in thinking: %q", res.thinking)
	}
	if strings.Contains(res.thinking, "git status") {
		t.Errorf("trailing real DSML should be stripped from thinking: %q", res.thinking)
	}
	if res.finishReason != "tool_calls" || len(res.calls) != 1 {
		t.Fatalf("finishReason=%q calls=%+v", res.finishReason, res.calls)
	}
	if !strings.Contains(res.calls[0].Function.Arguments, "git status") {
		t.Errorf("recovered args = %q, want git status", res.calls[0].Function.Arguments)
	}
}

func TestOpenAIStream_DSMLFinishReasonBeforeDSMLChunkEmitsSingleMessageDelta(t *testing.T) {
	dsml := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">pwd</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "checking dir\n"}, "stop")))
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": dsml}, "")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "pwd"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)
	if res.messageDeltaCount != 1 {
		t.Errorf("messageDeltaCount = %d, want 1", res.messageDeltaCount)
	}
	if res.finishReason != "tool_calls" || len(res.calls) != 1 || res.calls[0].Function.Name != "Bash" {
		t.Fatalf("finishReason=%q calls=%+v", res.finishReason, res.calls)
	}
}

func TestOpenAIStream_DSMLUnclosedBlockFlushedVerbatim(t *testing.T) {
	unclosed := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">ls"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "plan\n" + unclosed}, "stop")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "ls"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	requireNoError(t, res.streamErr)
	if len(res.calls) != 0 || res.finishReason != "stop" {
		t.Fatalf("unclosed block must not recover: finish=%q calls=%+v", res.finishReason, res.calls)
	}
	if res.thinking != "plan\n"+unclosed {
		t.Errorf("thinking = %q, want %q", res.thinking, "plan\n"+unclosed)
	}
}

func TestOpenAIStream_DSMLMidStreamErrorFlushesBufferedContent(t *testing.T) {
	partialDSML := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\">"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Declare a larger Content-Length than we write, then close without [DONE]
		// so the HTTP body fails with io.ErrUnexpectedEOF mid-stream.
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "10000")
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "before\n" + partialDSML}, "")))
		_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "partial <"}, "")))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer server.Close()

	p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
	ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
	requireNoError(t, err)

	res := collectStream(t, ch)
	if res.streamErr == nil {
		t.Fatal("expected StreamEventError on truncated HTTP response")
	}
	if res.thinking != "before\n"+partialDSML {
		t.Errorf("buffered thinking was lost on error: got %q", res.thinking)
	}
	if res.text != "partial <" {
		t.Errorf("buffered text was lost on error: got %q", res.text)
	}
	if len(res.calls) != 0 {
		t.Errorf("expected no tool calls on error, got %+v", res.calls)
	}
}

func TestOpenAIStream_DSMLNotTriggeredWhenDisabledOrUnsafe(t *testing.T) {
	dsml := "<｜DSML｜ calls><｜DSML｜ invoke name=\"Bash\"><｜DSML｜ parameter name=\"command\" string=\"true\">ls</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"

	t.Run("non-DeepSeek model passes through untouched", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Example format:\n" + dsml}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "gpt-4o")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "show format"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "stop" || !strings.Contains(res.text, dsml) {
			t.Errorf("non-DeepSeek model must not intercept DSML: calls=%v finish=%q text=%q", res.calls, res.finishReason, res.text)
		}
	})

	t.Run("no tools offered", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "plan\n" + dsml}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "stop" || !strings.Contains(res.thinking, dsml) {
			t.Errorf("no-tools run must pass through untouched: calls=%v finish=%q thinking=%q", res.calls, res.finishReason, res.thinking)
		}
	})

	t.Run("truncated by length", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "plan\n" + dsml}, "length")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "length" || !strings.Contains(res.thinking, dsml) {
			t.Errorf("truncated stream must not execute DSML: calls=%v finish=%q thinking=%q", res.calls, res.finishReason, res.thinking)
		}
	})

	t.Run("structured tool_calls already present", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": "quoted:\n" + dsml}, "")))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_real\",\"type\":\"function\",\"function\":{\"name\":\"Bash\",\"arguments\":\"{\\\"command\\\":\\\"pwd\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 1 || res.calls[0].ID != "call_real" || res.finishReason != "tool_calls" {
			t.Fatalf("expected only real tool call: finish=%q calls=%+v", res.finishReason, res.calls)
		}
		if !strings.Contains(res.thinking, dsml) {
			t.Errorf("thinking should be flushed verbatim when structured tool_calls arrive: %q", res.thinking)
		}
	})

	t.Run("angle brackets across chunk boundaries stay intact", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "a <"}, "")))
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": " b and trailing <"}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "hi"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.text != "a < b and trailing <" || len(res.calls) != 0 || res.finishReason != "stop" {
			t.Errorf("text=%q calls=%v finish=%q", res.text, res.calls, res.finishReason)
		}
	})
}

func TestOpenAICreateChat_DSMLRecovery(t *testing.T) {
	dsml := "<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"Bash\">\n<｜DSML｜ parameter name=\"command\" string=\"true\">uname -a</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"

	t.Run("from reasoning_content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "",
							"reasoning_content": "Let me check OS.\n\n" + dsml,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "os?"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "tool_calls" {
			t.Errorf("FinishReason = %q, want tool_calls", resp.FinishReason)
		}
		if resp.Reasoning != "Let me check OS." {
			t.Errorf("Reasoning = %q, want %q", resp.Reasoning, "Let me check OS.")
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "Bash" {
			t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
		}
		if resp.ToolCalls[0].Function.Arguments != `{"command":"uname -a"}` {
			t.Errorf("Arguments = %q", resp.ToolCalls[0].Function.Arguments)
		}
	})

	t.Run("from content leaving reasoning untouched", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "Running now.\n\n" + dsml,
							"reasoning_content": "Clean thought.",
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "os?"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "tool_calls" {
			t.Errorf("FinishReason = %q, want tool_calls", resp.FinishReason)
		}
		if resp.Content != "Running now." {
			t.Errorf("Content = %q, want %q", resp.Content, "Running now.")
		}
		if resp.Reasoning != "Clean thought." {
			t.Errorf("Reasoning = %q, want %q", resp.Reasoning, "Clean thought.")
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "Bash" {
			t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
		}
	})

	t.Run("non-DeepSeek model untouched", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":    "assistant",
							"content": "Example:\n" + dsml,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "gpt-4o")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "example?"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "stop" || len(resp.ToolCalls) != 0 || !strings.Contains(resp.Content, dsml) {
			t.Errorf("non-DeepSeek CreateChat must not intercept DSML: finish=%q calls=%v content=%q", resp.FinishReason, resp.ToolCalls, resp.Content)
		}
	})

	t.Run("mid-reasoning runaway retries and fallback content", func(t *testing.T) {
		retryDSML := "<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"Bash\">\n<｜DSML｜ parameter name=\"command\" string=\"true\">ls</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"
		reasoning := "Check OS.\n\n" + dsml + "<｜begin▁of▁sentence｜>, no result. Retry.\n\n" + retryDSML + "  I give up."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "Tool calls failed.",
							"reasoning_content": reasoning,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "os?"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "tool_calls" {
			t.Errorf("FinishReason = %q, want tool_calls", resp.FinishReason)
		}
		if resp.Reasoning != "Check OS." {
			t.Errorf("Reasoning = %q, want %q", resp.Reasoning, "Check OS.")
		}
		if resp.Content != "" {
			t.Errorf("fallback Content should be cleared on mid-reasoning recovery, got %q", resp.Content)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"command":"uname -a"}` {
			t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
		}
	})

	t.Run("mid-reasoning runaway retry spiral without BOS", func(t *testing.T) {
		retryDSML := "<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"Bash\">\n<｜DSML｜ parameter name=\"command\" string=\"true\">ls</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"
		reasoning := "Check OS.\n\n" + dsml + "  Hmm tools glitching, retry.\n\n" + retryDSML + "  I give up."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "Tool calls failed.",
							"reasoning_content": reasoning,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "os?"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "tool_calls" || resp.Reasoning != "Check OS." || resp.Content != "" {
			t.Fatalf("unexpected resp: finish=%q reasoning=%q content=%q", resp.FinishReason, resp.Reasoning, resp.Content)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"command":"uname -a"}` {
			t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
		}
	})

	t.Run("single unfenced DSML example inside reasoning followed by normal prose is not recovered", func(t *testing.T) {
		reasoning := "User asked for an example:\n\n" + dsml + "\n\nI will wrap this in a code block in my reply."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "Here is an example.",
							"reasoning_content": reasoning,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "show example"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "stop" || len(resp.ToolCalls) != 0 || resp.Content != "Here is an example." || resp.Reasoning != reasoning {
			t.Errorf("healthy model drafting DSML example must not trigger recovery: finish=%q calls=%v content=%q", resp.FinishReason, resp.ToolCalls, resp.Content)
		}
	})

	t.Run("fenced DSML example inside reasoning is not recovered", func(t *testing.T) {
		reasoning := "Format reference:\n```xml\n" + dsml + "\n```\nNo call needed."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"choices": []any{
					map[string]any{
						"message": map[string]any{
							"role":              "assistant",
							"content":           "Done.",
							"reasoning_content": reasoning,
						},
						"finish_reason": "stop",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "explain"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		if resp.FinishReason != "stop" || len(resp.ToolCalls) != 0 || resp.Content != "Done." {
			t.Errorf("fenced example must not trigger recovery: finish=%q calls=%v content=%q", resp.FinishReason, resp.ToolCalls, resp.Content)
		}
	})
}

func TestOpenAIStream_DSMLMidThinkingRunawayRecovery(t *testing.T) {
	firstDSML := "<｜DSML｜ calls>\n" +
		"<｜DSML｜ invoke name=\"Bash\">\n" +
		"<｜DSML｜ parameter name=\"command\" string=\"true\">ls -la /tmp</｜DSML｜ parameter>\n" +
		"</｜DSML｜ invoke>\n" +
		"</｜DSML｜ calls>"
	retryDSML := "<｜DSML｜ calls>\n" +
		"<｜DSML｜ invoke name=\"Bash\">\n" +
		"<｜DSML｜ parameter name=\"command\" string=\"true\">echo retry</｜DSML｜ parameter>\n" +
		"</｜DSML｜ invoke>\n" +
		"</｜DSML｜ calls>"

	t.Run("BOS token immediately after DSML in thinking aborts stream and recovers first call", func(t *testing.T) {
		// Includes closed Go code fences before the DSML block (matching real
		// session logs where code blocks precede the leaked call).
		prefix := "Look at code:\n\n```go\nfunc Pause() {}\n```\n\nLet me inspect.\n\n"
		runaway := prefix + firstDSML + "<｜begin▁of▁sentence｜># hallucinated prompt\n" + retryDSML + "  I give up."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			for _, rn := range []rune(runaway) {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				if _, err := w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, ""))); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Tools failed."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.thinking != prefix {
			t.Errorf("thinking = %q, want %q", res.thinking, prefix)
		}
		if res.text != "" {
			t.Errorf("text = %q, want empty", res.text)
		}
		if res.finishReason != "tool_calls" || res.messageDeltaCount != 1 {
			t.Errorf("finishReason=%q messageDeltaCount=%d", res.finishReason, res.messageDeltaCount)
		}
		if len(res.calls) != 1 || res.calls[0].Function.Name != "Bash" || res.calls[0].Function.Arguments != `{"command":"ls -la /tmp"}` {
			t.Fatalf("calls = %+v", res.calls)
		}
	})

	t.Run("prose continuation and retries after standalone DSML in thinking", func(t *testing.T) {
		multiDSML := "<｜DSML｜ calls>\n" +
			"<｜DSML｜ invoke name=\"Bash\">\n" +
			"<｜DSML｜ parameter name=\"command\" string=\"true\">pwd</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"<｜DSML｜ invoke name=\"Bash\">\n" +
			"<｜DSML｜ parameter name=\"command\" string=\"true\">whoami</｜DSML｜ parameter>\n" +
			"</｜DSML｜ invoke>\n" +
			"</｜DSML｜ calls>"
		prefix := "Let's check dir and user.\n\n"
		runaway := prefix + multiDSML + "  Hmm tools glitching again. Let me retry.\n\n" + retryDSML + "  I'll produce final text now."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(runaway) {
				if _, err := w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, ""))); err != nil {
					return
				}
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "I started a background scan."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.thinking != prefix {
			t.Errorf("thinking = %q, want %q", res.thinking, prefix)
		}
		if res.text != "" {
			t.Errorf("text = %q, want empty", res.text)
		}
		if res.finishReason != "tool_calls" || res.messageDeltaCount != 1 {
			t.Errorf("finishReason=%q messageDeltaCount=%d", res.finishReason, res.messageDeltaCount)
		}
		if len(res.calls) != 2 || res.calls[0].Function.Arguments != `{"command":"pwd"}` || res.calls[1].Function.Arguments != `{"command":"whoami"}` {
			t.Fatalf("calls = %+v", res.calls)
		}
	})

	t.Run("fenced DSML inside thinking is flushed verbatim", func(t *testing.T) {
		body := "Example:\n```xml\n" + firstDSML + "\n```\nEnd of example."
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(body) {
				_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Explained."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "explain"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "stop" {
			t.Fatalf("fenced DSML must not recover: finish=%q calls=%+v", res.finishReason, res.calls)
		}
		if res.thinking != body || res.text != "Explained." {
			t.Errorf("thinking=%q text=%q", res.thinking, res.text)
		}
	})

	t.Run("invalid first standalone block flushes and recovers second valid block", func(t *testing.T) {
		badDSML := "<｜DSML｜ calls><｜DSML｜ invoke name=\"UnknownTool\"></｜DSML｜ invoke></｜DSML｜ calls>"
		body := "First try.\n\n" + badDSML + "\n\nSecond try.\n\n" + firstDSML + "  Still nothing?\n\n" + retryDSML

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": body}, "")))
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "failed"}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 1 || res.calls[0].Function.Arguments != `{"command":"ls -la /tmp"}` {
			t.Fatalf("calls = %+v", res.calls)
		}
		if !strings.Contains(res.thinking, "UnknownTool") || strings.Contains(res.thinking, "ls -la /tmp") {
			t.Errorf("thinking = %q", res.thinking)
		}
	})

	t.Run("healthy DeepSeek drafting single unfenced DSML example in thinking is never intercepted", func(t *testing.T) {
		// Short prose after example followed by normal answer content:
		shortBody := "Drafting an example:\n\n" + firstDSML + "\n\nLooks right, now wrap it in markdown."
		server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(shortBody) {
				_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Here is the format."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server1.Close()

		p1 := NewOpenAIProvider("key", server1.URL, "deepseek/deepseek-v4.1-flash")
		ch1, err := p1.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "show example"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)
		res1 := collectStream(t, ch1)
		requireNoError(t, res1.streamErr)
		if len(res1.calls) != 0 || res1.finishReason != "stop" || res1.thinking != shortBody || res1.text != "Here is the format." {
			t.Fatalf("short prose after single DSML example must pass through untouched: finish=%q calls=%+v thinking=%q text=%q", res1.finishReason, res1.calls, res1.thinking, res1.text)
		}

		// Long prose (>512 bytes) after example with no retry DSML:
		longTail := "\n\n" + strings.Repeat("Normal discussion of syntax without retrying tool calls. ", 12)
		longBody := "Drafting:\n\n" + firstDSML + longTail
		server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": longBody}, "")))
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Done."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server2.Close()

		p2 := NewOpenAIProvider("key", server2.URL, "deepseek/deepseek-v4.1-flash")
		ch2, err := p2.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "explain"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)
		res2 := collectStream(t, ch2)
		requireNoError(t, res2.streamErr)
		if len(res2.calls) != 0 || res2.finishReason != "stop" || res2.thinking != longBody || res2.text != "Done." {
			t.Fatalf("long prose after single DSML example must pass through untouched: finish=%q calls=%+v text=%q", res2.finishReason, res2.calls, res2.text)
		}
	})

	t.Run("content channel recovers only on BOS token, preserves normal prose", func(t *testing.T) {
		bosBody := "Running:\n\n" + firstDSML + "<｜begin▁of▁sentence｜>hallucinated"
		server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(bosBody) {
				if _, err := w.Write([]byte(sseChunkJSON(t, map[string]any{"content": string(rn)}, ""))); err != nil {
					return
				}
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server1.Close()

		p1 := NewOpenAIProvider("key", server1.URL, "deepseek/deepseek-v4.1-flash")
		ch1, err := p1.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "run"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)
		res1 := collectStream(t, ch1)
		requireNoError(t, res1.streamErr)
		if len(res1.calls) != 1 || res1.finishReason != "tool_calls" || res1.text != "Running:\n\n" {
			t.Fatalf("BOS content recovery failed: finish=%q text=%q calls=%+v", res1.finishReason, res1.text, res1.calls)
		}

		proseBody := "Format example:\n\n" + firstDSML + "\n\nThat is how DSML looks."
		server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": proseBody}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server2.Close()

		p2 := NewOpenAIProvider("key", server2.URL, "deepseek/deepseek-v4.1-flash")
		ch2, err := p2.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "show"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)
		res2 := collectStream(t, ch2)
		requireNoError(t, res2.streamErr)
		if len(res2.calls) != 0 || res2.finishReason != "stop" || res2.text != proseBody {
			t.Fatalf("prose content example must not trigger recovery: finish=%q text=%q calls=%+v", res2.finishReason, res2.text, res2.calls)
		}
	})

	t.Run("mid-thinking DSML with length finish_reason in same chunk is not recovered", func(t *testing.T) {
		body := "Plan.\n\n" + firstDSML + "  trailing"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": body}, "length")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "length" || res.thinking != body {
			t.Fatalf("truncated chunk must not recover: finish=%q calls=%+v thinking=%q", res.finishReason, res.calls, res.thinking)
		}
	})

	t.Run("closing-tag spam after standalone DSML in thinking aborts mid-stream and recovers", func(t *testing.T) {
		prefix := "Let me check taskwake_test.\n\n"
		spam := "\r\n</br>\r\n</details>\r\n</output>\r\n</task>\r\n</result>\r\n" +
			strings.Repeat("</function_results>\r\n", 10)
		body := prefix + firstDSML + spam

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			for _, rn := range []rune(body) {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				if _, err := w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, ""))); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.thinking != prefix {
			t.Errorf("thinking = %q, want %q", res.thinking, prefix)
		}
		if res.text != "" {
			t.Errorf("text = %q, want empty", res.text)
		}
		if res.finishReason != "tool_calls" || res.messageDeltaCount != 1 {
			t.Errorf("finishReason=%q messageDeltaCount=%d", res.finishReason, res.messageDeltaCount)
		}
		if len(res.calls) != 1 || res.calls[0].Function.Name != "Bash" || res.calls[0].Function.Arguments != `{"command":"ls -la /tmp"}` {
			t.Fatalf("calls = %+v", res.calls)
		}
	})

	t.Run("orphan DSML closing tag after standalone block recovers mid-stream", func(t *testing.T) {
		prefix := "Checking.\n\n"
		body := prefix + firstDSML + "\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(body) {
				if _, err := w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, ""))); err != nil {
					return
				}
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.thinking != prefix || res.finishReason != "tool_calls" || len(res.calls) != 1 {
			t.Fatalf("thinking=%q finish=%q calls=%+v", res.thinking, res.finishReason, res.calls)
		}
	})

	t.Run("single closing tag followed by normal prose and answer content is not intercepted", func(t *testing.T) {
		body := "<details>\n" + firstDSML + "\n</details>\nNow I will answer the user."

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(body) {
				_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
			}
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": "Here is the example."}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "show"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if len(res.calls) != 0 || res.finishReason != "stop" || res.thinking != body || res.text != "Here is the example." {
			t.Fatalf("single closing tag with normal answer must not recover: finish=%q calls=%+v thinking=%q text=%q", res.finishReason, res.calls, res.thinking, res.text)
		}
	})

	t.Run("empty-content EOF fallback recovers standalone DSML with trailing garbage in thinking", func(t *testing.T) {
		prefix := "Need to inspect.\n\n"
		body := prefix + firstDSML + "\r\n</function_results"

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, rn := range []rune(body) {
				_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"reasoning_content": string(rn)}, "")))
			}
			// Whitespace-only content must not block the empty-content EOF fallback.
			_, _ = w.Write([]byte(sseChunkJSON(t, map[string]any{"content": " \n"}, "stop")))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer server.Close()

		p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
		ch, err := p.CreateChatStream(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 1000})
		requireNoError(t, err)

		res := collectStream(t, ch)
		requireNoError(t, res.streamErr)
		if res.thinking != prefix {
			t.Errorf("thinking = %q, want %q", res.thinking, prefix)
		}
		if res.finishReason != "tool_calls" || res.messageDeltaCount != 1 {
			t.Errorf("finishReason=%q messageDeltaCount=%d", res.finishReason, res.messageDeltaCount)
		}
		if len(res.calls) != 1 || res.calls[0].Function.Arguments != `{"command":"ls -la /tmp"}` {
			t.Fatalf("calls = %+v", res.calls)
		}
	})

	t.Run("non-streaming CreateChat recovers closing-tag spam and empty-content trailing junk", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			reasoning string
			content   string
		}{
			{
				name:      "closing-tag spam with empty content",
				reasoning: "Inspect.\n\n" + firstDSML + "\r\n</br>\r\n</details>\r\n</output>\r\n</function_results>",
				content:   "",
			},
			{
				name:      "short stray trailing text with empty content",
				reasoning: "Inspect.\n\n" + firstDSML + "\r\n</function_results",
				content:   "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					resp := map[string]any{
						"choices": []any{
							map[string]any{
								"message": map[string]any{
									"role":              "assistant",
									"content":           tc.content,
									"reasoning_content": tc.reasoning,
								},
								"finish_reason": "stop",
							},
						},
					}
					_ = json.NewEncoder(w).Encode(resp)
				}))
				defer server.Close()

				p := NewOpenAIProvider("key", server.URL, "deepseek/deepseek-v4.1-flash")
				resp, err := p.CreateChat(t.Context(), []Message{{Role: "user", Content: "check"}}, []Tool{{Name: "Bash"}}, ChatOptions{MaxTokens: 100})
				requireNoError(t, err)
				if resp.FinishReason != "tool_calls" || resp.Reasoning != "Inspect." || resp.Content != "" {
					t.Fatalf("unexpected resp: finish=%q reasoning=%q content=%q", resp.FinishReason, resp.Reasoning, resp.Content)
				}
				if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"command":"ls -la /tmp"}` {
					t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
				}
			})
		}
	})
}
