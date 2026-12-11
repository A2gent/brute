package chromenano

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/A2gent/brute/internal/llm"
)

const (
	outputReserveTokens = 800
	maxToolDescription  = 100
)

var (
	// Nano often swallows the opening "<" into a code fence (```tool_call name=..),
	// so the bracket is optional and surrounding backticks belong to the call.
	toolCallPattern  = regexp.MustCompile("(?s)`*<?tool_call\\s+name=\"([^\"]+)\"\\s*>(.*?)</tool_call>`*")
	toolStartPattern = regexp.MustCompile("<|`+tool_call")
	toolHoldPattern  = regexp.MustCompile("`+\\w*$")
	argPattern       = regexp.MustCompile(`(?s)<arg\s+name="([^"]+)"\s*>(.*?)</arg>`)
	finalPattern     = regexp.MustCompile(`(?s)<final>(.*?)</final>`)
	fencePattern     = regexp.MustCompile("(?s)```[A-Za-z_]*[ \t]*\n?(.*?)```")
	pyCallPattern    = regexp.MustCompile(`^(?:[A-Za-z_]\w*\.)*([A-Za-z_]\w*)\(\s*`)
	pyArgPattern     = regexp.MustCompile(`^([A-Za-z_]\w*)\s*=\s*('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|[^,)\s'"]+)\s*(?:,\s*|\)\s*)`)
	pyEscapePattern  = regexp.MustCompile(`(?s)\\(.)`)
)

func ParseToolReply(text string, tools []llm.ToolDefinition) (string, []llm.ToolCall) {
	schemas := toolSchemas(tools)
	calls := parseXMLToolCalls(text, schemas)
	if len(calls) > 0 {
		return strings.TrimSpace(finalPattern.ReplaceAllString(toolCallPattern.ReplaceAllString(text, ""), "")), calls
	}
	for _, decode := range []toolCallDecoder{decodePythonToolCalls, decodeJSONToolCalls} {
		if content, calls := parseFencedToolCalls(text, schemas, decode); len(calls) > 0 {
			return content, calls
		}
	}
	if match := finalPattern.FindStringSubmatch(text); match != nil {
		return strings.TrimSpace(match[1]), nil
	}
	return strings.TrimSpace(text), nil
}

func toolSchemas(tools []llm.ToolDefinition) map[string]map[string]any {
	schemas := make(map[string]map[string]any, len(tools))
	for _, tool := range tools {
		schemas[tool.Name] = propertySchemas(tool.InputSchema)
	}
	return schemas
}

func parseXMLToolCalls(text string, schemas map[string]map[string]any) []llm.ToolCall {
	var calls []llm.ToolCall
	for i, match := range toolCallPattern.FindAllStringSubmatch(text, -1) {
		props, known := schemas[match[1]]
		if !known {
			continue
		}
		args := map[string]any{}
		for _, arg := range argPattern.FindAllStringSubmatch(match[2], -1) {
			args[arg[1]] = coerceArg(arg[2], props[arg[1]])
		}
		input, err := json.Marshal(args)
		if err != nil {
			continue
		}
		calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("nano_call_%d", i+1), Name: match[1], Input: string(input)})
	}
	return calls
}

type toolStream struct {
	schemas map[string]map[string]any
	emit    func(llm.StreamEvent) error
	text    string
	tagged  bool
	shown   int
	sent    int
}

func (s *toolStream) push(delta string) error {
	s.text += delta
	if !s.tagged {
		end := len(s.text)
		if loc := toolStartPattern.FindStringIndex(s.text[s.shown:]); loc != nil {
			end, s.tagged = s.shown+loc[0], true
		} else if loc := toolHoldPattern.FindStringIndex(s.text[s.shown:]); loc != nil {
			end = s.shown + loc[0]
		}
		if end > s.shown {
			if err := s.emit(llm.StreamEvent{Type: llm.StreamEventContentDelta, ContentDelta: s.text[s.shown:end]}); err != nil {
				return err
			}
			s.shown = end
		}
	}
	calls := parseXMLToolCalls(s.text, s.schemas)
	if len(calls) == 0 {
		_, calls = parseFencedToolCalls(s.text, s.schemas, decodePythonToolCalls)
	}
	for ; s.sent < len(calls); s.sent++ {
		call := calls[s.sent]
		event := llm.StreamEvent{Type: llm.StreamEventToolStarted, ToolCallIndex: s.sent, ToolCallID: call.ID, ToolCallName: call.Name}
		if err := s.emit(event); err != nil {
			return err
		}
		event.Type, event.ToolInputDelta = llm.StreamEventToolInputCompleted, call.Input
		if err := s.emit(event); err != nil {
			return err
		}
	}
	return nil
}

// Nano sometimes ignores the XML format and answers with JSON, fenced
// (```tool_call {"name":..,"arg":{..}}```) or bare, so accept that too.
func parseFencedToolCalls(text string, schemas map[string]map[string]any, decode toolCallDecoder) (string, []llm.ToolCall) {
	var calls []llm.ToolCall
	content := fencePattern.ReplaceAllStringFunc(text, func(block string) string {
		found := decode(fencePattern.FindStringSubmatch(block)[1], schemas, len(calls))
		if len(found) == 0 {
			return block
		}
		calls = append(calls, found...)
		return ""
	})
	if len(calls) == 0 {
		calls = decode(text, schemas, 0)
		if len(calls) > 0 {
			content = ""
		}
	}
	return strings.TrimSpace(content), calls
}

type toolCallDecoder func(raw string, schemas map[string]map[string]any, offset int) []llm.ToolCall

func decodePythonToolCalls(raw string, schemas map[string]map[string]any, offset int) []llm.ToolCall {
	rest := strings.TrimSpace(raw)
	var calls []llm.ToolCall
	for rest != "" {
		head := pyCallPattern.FindStringSubmatch(rest)
		if head == nil {
			return nil
		}
		rest = rest[len(head[0]):]
		props, known := schemas[head[1]]
		args := map[string]any{}
		closed := strings.HasPrefix(rest, ")")
		if closed {
			rest = rest[1:]
		}
		for !closed {
			arg := pyArgPattern.FindStringSubmatch(rest)
			if arg == nil {
				return nil
			}
			value, ok := pythonValue(arg[2], props[arg[1]])
			if !ok {
				return nil
			}
			args[arg[1]] = value
			rest = rest[len(arg[0]):]
			closed = strings.HasSuffix(strings.TrimSpace(arg[0]), ")")
			if !closed && strings.HasPrefix(rest, ")") {
				closed, rest = true, rest[1:]
			}
		}
		rest = strings.TrimSpace(rest)
		if !known {
			continue
		}
		input, err := json.Marshal(args)
		if err != nil {
			continue
		}
		calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("nano_call_%d", offset+len(calls)+1), Name: head[1], Input: string(input)})
	}
	return calls
}

func pythonValue(token string, schema any) (any, bool) {
	if token[0] == '\'' || token[0] == '"' {
		text := pyEscapePattern.ReplaceAllStringFunc(token[1:len(token)-1], func(escape string) string {
			switch escape[1] {
			case 'n':
				return "\n"
			case 't':
				return "\t"
			}
			return escape[1:]
		})
		return coerceArg(text, schema), true
	}
	switch token {
	case "True":
		token = "true"
	case "False":
		token = "false"
	case "None":
		token = "null"
	}
	var literal any
	if json.Unmarshal([]byte(token), &literal) != nil {
		return nil, false
	}
	if value := coerceArg(token, schema); value != any(token) {
		return value, true
	}
	return literal, true
}

func decodeJSONToolCalls(raw string, schemas map[string]map[string]any, offset int) []llm.ToolCall {
	raw = strings.TrimSpace(raw)
	var items []jsonToolCall
	if strings.HasPrefix(raw, "[") {
		if json.Unmarshal([]byte(raw), &items) != nil {
			return nil
		}
	} else {
		var item jsonToolCall
		if json.Unmarshal([]byte(raw), &item) != nil {
			return nil
		}
		items = []jsonToolCall{item}
	}
	var calls []llm.ToolCall
	for _, item := range items {
		props, known := schemas[item.Name]
		if !known {
			continue
		}
		args := item.args()
		for name, value := range args {
			if s, ok := value.(string); ok {
				args[name] = coerceArg(s, props[name])
			}
		}
		input, err := json.Marshal(args)
		if err != nil {
			continue
		}
		calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("nano_call_%d", offset+len(calls)+1), Name: item.Name, Input: string(input)})
	}
	return calls
}

type jsonToolCall struct {
	Name       string         `json:"name"`
	Arg        map[string]any `json:"arg"`
	Args       map[string]any `json:"args"`
	Arguments  map[string]any `json:"arguments"`
	Parameters map[string]any `json:"parameters"`
	Input      map[string]any `json:"input"`
}

func (c jsonToolCall) args() map[string]any {
	for _, candidate := range []map[string]any{c.Arguments, c.Args, c.Arg, c.Parameters, c.Input} {
		if candidate != nil {
			return candidate
		}
	}
	return map[string]any{}
}

func propertySchemas(schema map[string]any) map[string]any {
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	return props
}

func coerceArg(raw string, schema any) any {
	value := strings.TrimSpace(raw)
	prop, _ := schema.(map[string]any)
	switch prop["type"] {
	case "integer":
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return n
		}
	case "number":
		if n, err := strconv.ParseFloat(value, 64); err == nil {
			return n
		}
	case "boolean":
		if b, err := strconv.ParseBool(value); err == nil {
			return b
		}
	case "array", "object":
		var parsed any
		if json.Unmarshal([]byte(value), &parsed) == nil {
			return parsed
		}
	}
	return raw
}

func toolInstructions(tools []llm.ToolDefinition) string {
	var b strings.Builder
	b.WriteString("You can call tools. To call one, reply only with:\n")
	b.WriteString("<tool_call name=\"TOOL\"><arg name=\"ARG\">VALUE</arg></tool_call>\n")
	b.WriteString("Never wrap tool_call in backticks or code fences. ")
	b.WriteString("You may emit several tool_call blocks. Call a tool only if the task needs it. ")
	b.WriteString("When no tool is needed or you are done, write your reply to the user as plain text without any tags.\nTools:\n")
	for _, tool := range tools {
		b.WriteString("- ")
		b.WriteString(tool.Name)
		b.WriteString("(")
		b.WriteString(toolSignature(tool.InputSchema))
		b.WriteString(")")
		if desc := shortDescription(tool.Description); desc != "" {
			b.WriteString(": ")
			b.WriteString(desc)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

func toolSignature(schema map[string]any) string {
	props := propertySchemas(schema)
	required := map[string]bool{}
	switch list := schema["required"].(type) {
	case []string:
		for _, name := range list {
			required[name] = true
		}
	case []any:
		for _, item := range list {
			if name, ok := item.(string); ok {
				required[name] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		kind := "string"
		if prop, ok := props[name].(map[string]any); ok {
			if t, ok := prop["type"].(string); ok {
				kind = t
			}
		}
		suffix := "?"
		if required[name] {
			suffix = ""
		}
		parts = append(parts, name+suffix+":"+kind)
	}
	return strings.Join(parts, ", ")
}

func shortDescription(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if i := strings.Index(text, ". "); i >= 0 {
		text = text[:i+1]
	}
	if len(text) > maxToolDescription {
		text = strings.TrimSpace(text[:maxToolDescription]) + "..."
	}
	return text
}

func renderToolHistory(msg llm.Message) (string, string) {
	if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
		var b strings.Builder
		if text := strings.TrimSpace(msg.Content); text != "" {
			b.WriteString(text)
			b.WriteString("\n")
		}
		for _, call := range msg.ToolCalls {
			b.WriteString(renderToolCall(call))
		}
		return "assistant", strings.TrimSpace(b.String())
	}
	if msg.Role == "tool" {
		var parts []string
		if text := strings.TrimSpace(msg.Content); text != "" {
			parts = append(parts, text)
		}
		for _, result := range msg.ToolResults {
			text := strings.TrimSpace(result.Content)
			if text == "" {
				continue
			}
			label := "Tool result"
			if result.Name != "" {
				label += " (" + result.Name + ")"
			}
			parts = append(parts, label+":\n"+text)
		}
		return "user", strings.Join(parts, "\n\n")
	}
	return "", ""
}

func renderToolCall(call llm.ToolCall) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(call.Input), &args)
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(`<tool_call name="` + call.Name + `">`)
	for _, name := range names {
		value, ok := args[name].(string)
		if !ok {
			encoded, _ := json.Marshal(args[name])
			value = string(encoded)
		}
		b.WriteString(`<arg name="` + name + `">` + value + `</arg>`)
	}
	b.WriteString("</tool_call>")
	return b.String()
}

func fitToBudget(messages []PromptMessage, budget int) []PromptMessage {
	total := func() int {
		sum := 0
		for _, m := range messages {
			sum += approxTokens(m.Content)
		}
		return sum
	}
	for len(messages) > 2 && total() > budget {
		messages = append(messages[:1:1], messages[2:]...)
		for len(messages) > 2 && messages[1].Role != "user" {
			messages = append(messages[:1:1], messages[2:]...)
		}
	}
	if over := total() - budget; over > 0 && len(messages) > 0 {
		first := &messages[0]
		if first.Role == "system" && len(messages) > 1 {
			cut := over * 4
			if cut >= len(first.Content) {
				cut = len(first.Content) / 2
			}
			first.Content = first.Content[:len(first.Content)-cut]
		}
	}
	if over := total() - budget; over > 0 {
		last := &messages[len(messages)-1]
		cut := over * 4
		if cut < len(last.Content) {
			last.Content = last.Content[cut:]
		}
	}
	return messages
}
