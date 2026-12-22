package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	maxEvalResultRunes = 20000
	evalReleaseTimeout = 2 * time.Second
)

// Eval runs script as a JavaScript expression in the scope's active page
// (promises are awaited, the result returned by value when serializable) and
// returns the formatted result. It is the escape hatch for things the
// snapshot/act tools cannot express; like every other browser tool it is gated
// only by config.browser.enabled and the desktop panel being available.
//
// opMu is only held while resolving the active page — NOT across the
// Runtime.evaluate call — so slow promises or synchronous JS dialogs never
// freeze the browser panel or other sessions.
func (m *Manager) Eval(ctx context.Context, script string) (string, error) {
	script = strings.TrimSpace(script)
	if script == "" {
		return "", fmt.Errorf("script is required")
	}
	if _, err := m.waitIfTakenOver(ctx); err != nil {
		return "", err
	}
	scope := ScopeFromContext(ctx)
	m.opMu.Lock()
	page, err := m.ensurePageForScopeLocked(scope)
	var c *cdpConn
	var dlg *DialogInfo
	if err == nil {
		c = m.conn.Load()
		if c == nil {
			err = errBrowserNotRunning
		} else {
			dlg = page.getPendingDialog()
		}
	}
	m.opMu.Unlock()
	if err != nil {
		return "", err
	}
	if dlg != nil {
		return formatPendingDialog(dlg), nil
	}

	evalCtx, cancel := page.withDialogCancel(ctx)
	defer cancel()

	// Evaluate with returnByValue=false first so a non-JSON-serializable return
	// value (DOM element, Window, circular object) does not fail the entire
	// call or require re-running a script with side effects.
	var res struct {
		Result struct {
			Type                string          `json:"type"`
			Subtype             string          `json:"subtype"`
			ClassName           string          `json:"className"`
			ObjectID            string          `json:"objectId"`
			Value               json.RawMessage `json:"value"`
			Description         string          `json:"description"`
			UnserializableValue string          `json:"unserializableValue"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := c.callContext(evalCtx, page.SessionID, "Runtime.evaluate", map[string]any{
		"expression":    script,
		"awaitPromise":  true,
		"returnByValue": false,
	}, &res); err != nil {
		if pending := page.getPendingDialog(); pending != nil {
			return formatPendingDialog(pending), nil
		}
		return "", err
	}
	if res.Result.ObjectID != "" {
		oid := res.Result.ObjectID
		defer func() {
			rctx, rcancel := context.WithTimeout(context.Background(), evalReleaseTimeout)
			defer rcancel()
			_ = c.callContext(rctx, page.SessionID, "Runtime.releaseObject", map[string]any{"objectId": oid}, nil)
		}()
	}
	if res.ExceptionDetails != nil {
		desc := res.ExceptionDetails.Text
		if res.ExceptionDetails.Exception != nil && res.ExceptionDetails.Exception.Description != "" {
			desc = res.ExceptionDetails.Exception.Description
		}
		if desc == "" {
			desc = "unknown script error"
		}
		return "", fmt.Errorf("script error: %s", truncRunes(desc, 2000))
	}

	out := ""
	switch {
	case res.Result.ObjectID != "" && res.Result.Type == "object" && (res.Result.Subtype == "" || res.Result.Subtype == "array"):
		var valRes struct {
			Result struct {
				Type                string          `json:"type"`
				Value               json.RawMessage `json:"value"`
				Description         string          `json:"description"`
				UnserializableValue string          `json:"unserializableValue"`
			} `json:"result"`
		}
		if err := c.callContext(evalCtx, page.SessionID, "Runtime.callFunctionOn", map[string]any{
			"objectId":            res.Result.ObjectID,
			"functionDeclaration": "function() { return this; }",
			"returnByValue":       true,
		}, &valRes); err == nil && (len(valRes.Result.Value) > 0 || valRes.Result.UnserializableValue != "") {
			out = formatEvalResult(valRes.Result.Type, valRes.Result.Value, valRes.Result.Description, valRes.Result.UnserializableValue)
		} else {
			label := res.Result.Description
			if label == "" {
				label = res.Result.ClassName
			}
			if label == "" {
				label = res.Result.Type
			}
			out = fmt.Sprintf("%s (not JSON-serializable; return a primitive, array or plain object)", label)
		}
	case res.Result.ObjectID != "" && res.Result.Subtype == "node":
		label := res.Result.Description
		if label == "" {
			label = res.Result.ClassName
		}
		if label == "" {
			label = "Node"
		}
		out = fmt.Sprintf("%s (DOM node, not JSON-serializable; return text/attributes or a plain object)", label)
	default:
		out = formatEvalResult(res.Result.Type, res.Result.Value, res.Result.Description, res.Result.UnserializableValue)
	}
	if len([]rune(out)) > maxEvalResultRunes {
		out = truncRunes(out, maxEvalResultRunes) + "\n… (result truncated)"
	}
	if notes := page.drainDialogNotes(); notes != "" {
		out = notes + "\n" + out
	}
	return out, nil
}

func formatEvalResult(typ string, value json.RawMessage, description, unserializable string) string {
	if unserializable != "" {
		return unserializable
	}
	if len(value) > 0 {
		if typ == "string" {
			var s string
			if json.Unmarshal(value, &s) == nil {
				return s
			}
		}
		return string(value)
	}
	if description != "" {
		return description
	}
	if typ != "" {
		return typ
	}
	return "(no result)"
}
