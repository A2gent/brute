package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	sessionActionFenceLanguage             = "a2gent-session"
	DefaultMaxOpenSuggestionsPerSession    = 5
	SessionActionCardSource                = "session_action_card"
	SessionActionCardKeyMetadataKey        = "session_action_card_key"
	DismissedSessionActionCardsMetadataKey = "dismissed_session_action_cards"
)

var sessionActionFenceRe = regexp.MustCompile("(?s)```([^\\n`]*)\\n(.*?)```")

type SuggestSessionParams struct {
	Title     string   `json:"title"`
	Label     string   `json:"label,omitempty"`
	Severity  string   `json:"severity,omitempty"`
	Files     []string `json:"files,omitempty"`
	Prompt    string   `json:"prompt"`
	AgentID   string   `json:"agent_id,omitempty"`
	Completed bool     `json:"completed,omitempty"`
}

type OpenSuggestionLimiter interface {
	CheckAndTrackSuggestion(ctx context.Context, card SuggestSessionParams, cardKey string) (openCount int, limit int, allowed bool)
}

type SuggestSessionTool struct {
	limiter         OpenSuggestionLimiter
	ValidateAgentID func(context.Context, string) error
}

func NewSuggestSessionTool() *SuggestSessionTool {
	return &SuggestSessionTool{}
}

func NewSuggestSessionToolWithLimiter(limiter OpenSuggestionLimiter) *SuggestSessionTool {
	return &SuggestSessionTool{limiter: limiter}
}

func (t *SuggestSessionTool) Name() string {
	return "suggest_session"
}

func (t *SuggestSessionTool) Description() string {
	return "Suggest a follow-up as a Create Session card (a2gent-session block) for actionable work the user may want to do in a separate session. Open suggestions per parent session are limited (default 5); combine or prioritize when nearing the limit. See man suggest_session for card guidelines."
}

func (t *SuggestSessionTool) Manual() string {
	return `- Create at most one card per distinct follow-up, keeping total open suggestions per parent session within the configured limit (default 5).
- Place each returned fenced block immediately after the specific finding it belongs to; do not collect all cards at the end.
- If you have more findings than the open suggestion limit, combine closely related findings into fewer high-impact cards or prioritize only the most important follow-ups.
- Assign the follow-up to a specialist via agent_id (a configured agent ID) when one fits the work; the new session then runs as that agent. Leave it empty only for general work.
- Skip the tool for tiny inline suggestions, purely informational notes, duplicates, or findings that should be fixed together with another card.

The tool returns a fenced block that must be included verbatim in your assistant message near the relevant finding. The UI renders that block as a Create Session button/card. Keep the prompt self-contained with the issue summary, files to inspect, expected behavior, and verification steps.`
}

func (t *SuggestSessionTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"title": map[string]interface{}{
				"type":        "string",
				"description": "Short title for the new follow-up session card.",
			},
			"label": map[string]interface{}{
				"type":        "string",
				"description": "Button label. Defaults to 'Create session'. Use labels like 'Create fix session' or 'Investigate separately'.",
			},
			"severity": map[string]interface{}{
				"type":        "string",
				"enum":        []string{"high", "medium", "low"},
				"description": "Optional severity for styling the card.",
			},
			"files": map[string]interface{}{
				"type":        "array",
				"description": "Relevant file paths to show on the card.",
				"items": map[string]interface{}{
					"type": "string",
				},
			},
			"prompt": map[string]interface{}{
				"type":        "string",
				"description": "Self-contained prompt for the new session. Include the summary, files to inspect, expected behavior, and verification steps.",
			},
			"agent_id": map[string]interface{}{
				"type":        "string",
				"description": "ID of the configured agent that should run the new session (from the agents list in your system prompt or list_agents), e.g. a designer or reviewer agent. Always set it when a specialist fits; do not write 'Agent: x' inside the prompt instead.",
			},
			"completed": map[string]interface{}{
				"type":        "boolean",
				"description": "Set true when this follow-up is already finished in the current session. Hides the Add to TODO action in Caesar.",
			},
		},
		"required": []string{"title", "prompt"},
	}
}

func (t *SuggestSessionTool) Execute(ctx context.Context, params json.RawMessage) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var p SuggestSessionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}

	card, errMessage := normalizeSuggestSessionParams(p)
	if errMessage != "" {
		return &Result{Success: false, Error: errMessage}, nil
	}

	if card.AgentID != "" && t.ValidateAgentID != nil {
		if err := t.ValidateAgentID(ctx, card.AgentID); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
	}

	cardKey := SessionActionCardKey(card)
	if t.limiter != nil && !card.Completed {
		openCount, limit, allowed := t.limiter.CheckAndTrackSuggestion(ctx, card, cardKey)
		if !allowed {
			return &Result{
				Success: false,
				Error: fmt.Sprintf(
					"Open suggestion limit reached (%d/%d open suggestions for this session). Combine related items into fewer suggestions or prioritize only the highest-impact follow-ups instead of adding another.",
					openCount,
					limit,
				),
				Metadata: map[string]interface{}{
					"kind":             "session_action_limit_reached",
					"open_suggestions": openCount,
					"limit":            limit,
				},
			}, nil
		}
	}

	payload, err := json.MarshalIndent(card, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal session suggestion: %w", err)
	}

	fencedBlock := fmt.Sprintf("```%s\n%s\n```", sessionActionFenceLanguage, payload)
	return &Result{
		Success: true,
		Output:  fencedBlock,
		Metadata: map[string]interface{}{
			"kind":     "session_action_card",
			"language": sessionActionFenceLanguage,
			"card":     card,
			"card_key": cardKey,
		},
	}, nil
}

func normalizeSuggestSessionParams(p SuggestSessionParams) (SuggestSessionParams, string) {
	card := SuggestSessionParams{
		Title:     strings.TrimSpace(p.Title),
		Label:     strings.TrimSpace(p.Label),
		Severity:  strings.ToLower(strings.TrimSpace(p.Severity)),
		Prompt:    strings.TrimSpace(p.Prompt),
		AgentID:   strings.TrimSpace(p.AgentID),
		Completed: p.Completed,
	}

	if card.Title == "" {
		return SuggestSessionParams{}, "title is required"
	}
	if card.Prompt == "" {
		return SuggestSessionParams{}, "prompt is required"
	}

	if card.Severity != "" {
		switch card.Severity {
		case "high", "medium", "low":
		default:
			return SuggestSessionParams{}, "severity must be one of: high, medium, low"
		}
	}

	seenFiles := make(map[string]struct{}, len(p.Files))
	for _, file := range p.Files {
		trimmed := strings.TrimSpace(file)
		if trimmed == "" {
			continue
		}
		if _, seen := seenFiles[trimmed]; seen {
			continue
		}
		seenFiles[trimmed] = struct{}{}
		card.Files = append(card.Files, trimmed)
	}

	return card, ""
}

type sessionActionCardKeyPayload struct {
	Title    string   `json:"title"`
	Label    string   `json:"label"`
	Severity string   `json:"severity"`
	Files    []string `json:"files"`
	Prompt   string   `json:"prompt"`
	AgentID  string   `json:"agent_id,omitempty"`
}

func SessionActionCardKey(card SuggestSessionParams) string {
	files := make([]string, 0, len(card.Files))
	seen := make(map[string]struct{}, len(card.Files))
	for _, f := range card.Files {
		trimmed := strings.TrimSpace(f)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		files = append(files, trimmed)
	}
	sort.Strings(files)

	payload := sessionActionCardKeyPayload{
		Title:    strings.TrimSpace(card.Title),
		Label:    strings.TrimSpace(card.Label),
		Severity: strings.ToLower(strings.TrimSpace(card.Severity)),
		Files:    files,
		Prompt:   strings.TrimSpace(card.Prompt),
		AgentID:  strings.TrimSpace(card.AgentID),
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	encoded := strings.TrimSuffix(buf.String(), "\n")
	return "sac_" + fnv1aUTF16Hex(encoded)
}

func fnv1aUTF16Hex(input string) string {
	var hash uint32 = 0x811c9dc5
	for _, codeUnit := range utf16.Encode([]rune(input)) {
		hash ^= uint32(codeUnit)
		hash *= 0x01000193
	}
	return fmt.Sprintf("%08x", hash)
}

func ExtractSessionActionCardFromAny(raw interface{}) (SuggestSessionParams, bool) {
	if raw == nil {
		return SuggestSessionParams{}, false
	}
	switch v := raw.(type) {
	case SuggestSessionParams:
		card, errMsg := normalizeSuggestSessionParams(v)
		return card, errMsg == ""
	case *SuggestSessionParams:
		if v == nil {
			return SuggestSessionParams{}, false
		}
		card, errMsg := normalizeSuggestSessionParams(*v)
		return card, errMsg == ""
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return SuggestSessionParams{}, false
	}
	var parsed SuggestSessionParams
	if err := json.Unmarshal(encoded, &parsed); err != nil {
		return SuggestSessionParams{}, false
	}
	card, errMsg := normalizeSuggestSessionParams(parsed)
	return card, errMsg == ""
}

func ExtractSessionActionCardsFromContent(content string) []SuggestSessionParams {
	if !strings.Contains(content, "```") {
		return nil
	}
	matches := sessionActionFenceRe.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	var cards []SuggestSessionParams
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		lang := strings.ToLower(strings.TrimSpace(m[1]))
		if lang != sessionActionFenceLanguage {
			continue
		}
		var parsed SuggestSessionParams
		if err := json.Unmarshal([]byte(m[2]), &parsed); err != nil {
			continue
		}
		card, errMsg := normalizeSuggestSessionParams(parsed)
		if errMsg != "" {
			continue
		}
		cards = append(cards, card)
	}
	return cards
}

var _ Tool = (*SuggestSessionTool)(nil)
