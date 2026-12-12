package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/monsterxx03/tachi/agent/tools"
)

type elicitationField struct {
	propKey      string
	otherPropKey string
	questionText string
	schemaType   string
	multiSelect  bool
	valueByLabel map[string]any
}

type rawElicitationField struct {
	propKey      string
	otherPropKey string
	title        string
	desc         string
	qText        string
	schemaType   string
	opts         []tools.QuestionOption
	multi        bool
	valByLabel   map[string]any
	absorbed     bool
}

type elicitationFormSpec struct {
	questions []tools.Question
	fields    []elicitationField
}

// buildQuestionsFromElicitationForm translates an ACP form-based elicitation schema
// into Tachi's interactive Question list while retaining field metadata needed to
// reconstruct typed JSON content from the user's answers.
func buildQuestionsFromElicitationForm(form *acp.UnstableCreateElicitationForm) elicitationFormSpec {
	if form == nil || len(form.RequestedSchema.Properties) == 0 {
		msg := ""
		header := "Input"
		if form != nil {
			msg = strings.TrimSpace(form.Message)
			if form.RequestedSchema.Title != nil && strings.TrimSpace(*form.RequestedSchema.Title) != "" {
				header = strings.TrimSpace(*form.RequestedSchema.Title)
			}
		}
		if msg == "" {
			msg = "Please provide input"
		}
		return elicitationFormSpec{
			questions: []tools.Question{{
				Question: msg,
				Header:   header,
			}},
		}
	}

	keys := orderedSchemaKeys(form.RequestedSchema.Properties, form.RequestedSchema.Required)
	rawFields := make([]rawElicitationField, 0, len(keys))
	formMsg := strings.TrimSpace(form.Message)

	for _, key := range keys {
		propMap, _ := form.RequestedSchema.Properties[key].(map[string]any)
		title := stringProp(propMap, "title")
		desc := stringProp(propMap, "description")
		schemaType := stringProp(propMap, "type")

		qText := desc
		if qText == "" {
			qText = title
		}
		if qText == "" && len(keys) == 1 && formMsg != "" {
			qText = formMsg
		}
		if qText == "" {
			qText = key
		}

		opts, multi, valByLabel := extractElicitationOptions(propMap, schemaType)
		rawFields = append(rawFields, rawElicitationField{
			propKey:    key,
			title:      title,
			desc:       desc,
			qText:      qText,
			schemaType: schemaType,
			opts:       opts,
			multi:      multi,
			valByLabel: valByLabel,
		})
	}

	absorbCompanionOtherFields(rawFields)

	questions := make([]tools.Question, 0, len(rawFields))
	fields := make([]elicitationField, 0, len(rawFields))
	seenQuestions := make(map[string]int, len(rawFields))

	for _, rf := range rawFields {
		if rf.absorbed {
			continue
		}
		qText := uniqueQuestionText(rf.qText, rf.propKey, seenQuestions)
		header := rf.title
		if header == "" {
			header = rf.propKey
		}
		// Avoid repeating the entire long question in the header chip.
		if header == qText || (len([]rune(header)) > 20 && strings.Contains(qText, header)) {
			header = fmt.Sprintf("Q%d", len(questions)+1)
		}

		questions = append(questions, tools.Question{
			Question:    qText,
			Header:      header,
			Options:     rf.opts,
			MultiSelect: rf.multi,
		})
		fields = append(fields, elicitationField{
			propKey:      rf.propKey,
			otherPropKey: rf.otherPropKey,
			questionText: qText,
			schemaType:   rf.schemaType,
			multiSelect:  rf.multi,
			valueByLabel: rf.valByLabel,
		})
	}

	return elicitationFormSpec{
		questions: questions,
		fields:    fields,
	}
}

// absorbCompanionOtherFields folds external agents' per-question "Other"
// free-text fields (e.g. "Optional free-form answer to: <question>") into
// the corresponding choice question, because Tachi's UI already renders a
// built-in free-text input on every question.
func absorbCompanionOtherFields(fields []rawElicitationField) {
	for i := range fields {
		target, ok := companionOtherTarget(fields[i])
		if !ok {
			continue
		}
		for j := range fields {
			if i == j || fields[j].absorbed || len(fields[j].opts) == 0 || fields[j].otherPropKey != "" {
				continue
			}
			if fields[j].qText == target || fields[j].title == target || fields[j].desc == target || fields[j].propKey == target {
				fields[j].otherPropKey = fields[i].propKey
				fields[i].absorbed = true
				break
			}
		}
	}
}

func companionOtherTarget(f rawElicitationField) (string, bool) {
	if len(f.opts) > 0 || (f.schemaType != "" && f.schemaType != "string") {
		return "", false
	}
	if !strings.EqualFold(f.title, "Other") && !strings.EqualFold(f.propKey, "other") {
		return "", false
	}
	const prefix = "optional free-form answer to:"
	if !strings.HasPrefix(strings.ToLower(f.desc), prefix) {
		return "", false
	}
	target := strings.TrimSpace(f.desc[len(prefix):])
	return target, target != ""
}

func orderedSchemaKeys(props map[string]any, required []string) []string {
	keys := make([]string, 0, len(props))
	seen := make(map[string]bool, len(props))
	for _, k := range required {
		if _, ok := props[k]; ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	var rest []string
	for k := range props {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

func uniqueQuestionText(base, key string, seen map[string]int) string {
	if _, exists := seen[base]; !exists {
		seen[base] = 1
		return base
	}
	candidate := fmt.Sprintf("%s (%s)", base, key)
	if _, exists := seen[candidate]; !exists {
		seen[candidate] = 1
		return candidate
	}
	seen[base]++
	return fmt.Sprintf("%s (#%d)", base, seen[base])
}

func extractElicitationOptions(propMap map[string]any, schemaType string) ([]tools.QuestionOption, bool, map[string]any) {
	if len(propMap) == 0 {
		return nil, false, nil
	}
	if oneOf, ok := sliceProp(propMap, "oneOf"); ok {
		opts, valMap := optionsFromConstEntries(oneOf)
		return opts, false, valMap
	}
	if anyOf, ok := sliceProp(propMap, "anyOf"); ok {
		opts, valMap := optionsFromConstEntries(anyOf)
		return opts, true, valMap
	}
	if enumVals, ok := sliceProp(propMap, "enum"); ok {
		names, _ := sliceProp(propMap, "enumNames")
		opts, valMap := optionsFromEnum(enumVals, names)
		return opts, false, valMap
	}
	if schemaType == "array" {
		if items, ok := propMap["items"].(map[string]any); ok {
			itemType := stringProp(items, "type")
			opts, _, valMap := extractElicitationOptions(items, itemType)
			return opts, true, valMap
		}
		return nil, true, nil
	}
	if schemaType == "boolean" {
		opts := []tools.QuestionOption{
			{Label: "Yes", Description: "true"},
			{Label: "No", Description: "false"},
		}
		valMap := map[string]any{
			"Yes":   true,
			"No":    false,
			"true":  true,
			"false": false,
		}
		return opts, false, valMap
	}
	return nil, false, nil
}

func optionsFromConstEntries(entries []any) ([]tools.QuestionOption, map[string]any) {
	opts := make([]tools.QuestionOption, 0, len(entries))
	valMap := make(map[string]any, len(entries))
	for _, raw := range entries {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		val, hasConst := m["const"]
		label := stringProp(m, "title")
		if label == "" && hasConst {
			label = fmt.Sprint(val)
		}
		if label == "" {
			continue
		}
		if !hasConst {
			val = label
		}
		opts = append(opts, tools.QuestionOption{
			Label:       label,
			Description: stringProp(m, "description"),
		})
		if _, exists := valMap[label]; !exists {
			valMap[label] = val
		}
	}
	return opts, valMap
}

func optionsFromEnum(vals, names []any) ([]tools.QuestionOption, map[string]any) {
	opts := make([]tools.QuestionOption, 0, len(vals))
	valMap := make(map[string]any, len(vals))
	for i, val := range vals {
		label := fmt.Sprint(val)
		desc := ""
		if i < len(names) {
			if s, ok := names[i].(string); ok && s != "" {
				desc = label
				label = s
				if desc == label {
					desc = ""
				}
			}
		}
		opts = append(opts, tools.QuestionOption{
			Label:       label,
			Description: desc,
		})
		if _, exists := valMap[label]; !exists {
			valMap[label] = val
		}
	}
	return opts, valMap
}

func stringProp(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func sliceProp(m map[string]any, key string) ([]any, bool) {
	if m == nil {
		return nil, false
	}
	switch v := m[key].(type) {
	case []any:
		return v, len(v) > 0
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, len(out) > 0
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, len(out) > 0
	default:
		return nil, false
	}
}

// buildElicitationContent maps Tachi's question-keyed string answers back into
// the JSON object expected by ACP's requestedSchema.
func buildElicitationContent(spec elicitationFormSpec, answers map[string]string) map[string]any {
	content := make(map[string]any, len(spec.fields))
	for _, f := range spec.fields {
		raw, ok := answers[f.questionText]
		if !ok {
			raw, ok = answers[f.propKey]
		}
		if !ok {
			continue
		}
		if f.otherPropKey != "" {
			matched, freeText := splitMatchedOptionsAndFreeText(f, raw)
			if len(matched) > 0 {
				if f.multiSelect {
					content[f.propKey] = matched
				} else {
					content[f.propKey] = matched[0]
				}
			}
			if freeText != "" {
				content[f.otherPropKey] = freeText
			}
			continue
		}
		content[f.propKey] = convertElicitationAnswer(f, raw)
	}
	return content
}

func splitMatchedOptionsAndFreeText(f elicitationField, raw string) ([]any, string) {
	if len(f.valueByLabel) == 0 {
		return nil, raw
	}
	if val, ok := f.valueByLabel[raw]; ok {
		return []any{val}, ""
	}
	labels := make([]string, 0, len(f.valueByLabel))
	for lbl := range f.valueByLabel {
		labels = append(labels, lbl)
	}
	sort.Slice(labels, func(i, j int) bool {
		if len(labels[i]) != len(labels[j]) {
			return len(labels[i]) > len(labels[j])
		}
		return labels[i] < labels[j]
	})

	var matched []any
	rest := strings.TrimSpace(raw)
	for rest != "" {
		found := false
		for _, lbl := range labels {
			if rest == lbl || strings.HasPrefix(rest, lbl+",") {
				matched = append(matched, f.valueByLabel[lbl])
				rest = strings.TrimSpace(strings.TrimPrefix(rest, lbl))
				rest = strings.TrimSpace(strings.TrimPrefix(rest, ","))
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	return matched, rest
}

func convertElicitationAnswer(f elicitationField, raw string) any {
	if f.multiSelect {
		if val, ok := f.valueByLabel[raw]; ok {
			return []any{val}
		}
		parts := strings.Split(raw, ", ")
		out := make([]any, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if val, ok := f.valueByLabel[p]; ok {
				out = append(out, val)
			} else {
				out = append(out, p)
			}
		}
		return out
	}
	if len(f.valueByLabel) > 0 {
		if val, ok := f.valueByLabel[raw]; ok {
			return val
		}
	}
	switch f.schemaType {
	case "boolean":
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "true", "yes", "1", "是":
			return true
		case "false", "no", "0", "否":
			return false
		}
	case "integer":
		if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil {
			return n
		}
	case "number":
		if num, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
			return num
		}
	}
	return raw
}

// elicitFor forwards an external ACP agent's form elicitation request to Tachi's
// interactive frontend as an AskUserQuestion card and converts the answer back.
func (a *AIAgent) elicitFor(
	ctx context.Context,
	turn *acpTurn,
	ch chan<- AgentEvent,
	req acp.UnstableCreateElicitationRequest,
) (acp.UnstableCreateElicitationResponse, error) {
	if ctx.Err() != nil || req.Form == nil {
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}

	turn.mu.Lock()
	if turn.closed || ctx.Err() != nil {
		turn.mu.Unlock()
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}
	turn.permWG.Add(1)
	turn.mu.Unlock()
	defer turn.permWG.Done()

	a.PermState.askMu.Lock()
	defer a.PermState.askMu.Unlock()

	if ctx.Err() != nil {
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}

	spec := buildQuestionsFromElicitationForm(req.Form)
	argsBytes, _ := json.Marshal(map[string]any{"questions": spec.questions})
	toolID := fmt.Sprintf("acp-elicit-%d", turn.elicitSeq.Add(1))

	a.Config.Logger.Info(ctx, "Agent: external ACP agent requested user elicitation", "questions", len(spec.questions))
	a.DiscardPendingAskUserAnswer()

	res, err := a.askUserFrontend(ctx, toolID, string(argsBytes), spec.questions, ch)
	if err != nil {
		if errors.Is(err, errAskUserTimeout) {
			a.Config.Logger.Info(ctx, "Agent: external ACP elicitation timed out", "tool_id", toolID)
			return acp.NewUnstableCreateElicitationResponseDecline(), nil
		}
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}
	if len(res.Answers) == 0 {
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}

	return acp.UnstableCreateElicitationResponse{
		Accept: &acp.UnstableCreateElicitationAccept{
			Action:  "accept",
			Content: buildElicitationContent(spec, res.Answers),
		},
	}, nil
}
