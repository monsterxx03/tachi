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
	c.feed(prefix, ch)
	var aborted int
	for i := 0; i < len(unclosed); i += 19 {
		end := i + 19
		if end > len(unclosed) {
			end = len(unclosed)
		}
		if n := c.feed(unclosed[i:end], ch); n > 0 {
			aborted = n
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
}
