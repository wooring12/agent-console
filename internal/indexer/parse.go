// Package indexer extracts tool calls, session links, ACP sessions, and orchestration trees
// from LiteLLM SpendLogs, ~/.acpx, ~/.claude/projects, and ~/.hermes/state.db.
package indexer

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

const truncMark = "litellm_truncated"

var (
	exitRe          = regexp.MustCompile(`(?:Process exited with code|[Ee]xit code[: ]+)\s*(-?\d+)`)
	shPrefixRe      = regexp.MustCompile(`(?s)^(?:/bin/)?(?:ba|z)?sh -l?c (.*)$`)
	sessionIDRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:\-]{7,127}$`)
	claudeSessionRe = regexp.MustCompile(`_session_([0-9a-fA-F][0-9a-fA-F\-]{15,63})$`)
	sessionHeaders  = []string{"session-id", "session_id", "x-session-id"}

	respCallTypes = map[string]bool{
		"function_call": true, "custom_tool_call": true, "local_shell_call": true,
		"web_search_call": true, "mcp_call": true, "file_search_call": true,
		"computer_call": true, "image_generation_call": true,
		"code_interpreter_call": true, "tool_search_call": true,
	}
	respOutputTypes = map[string]bool{
		"function_call_output": true, "custom_tool_call_output": true, "local_shell_call_output": true,
		"computer_call_output": true, "mcp_call_output": true, "tool_search_output": true,
	}
	notShellText = map[string]bool{
		"write_stdin": true, "BashOutput": true, "KillShell": true,
	}
)

// ToolCall represents an extracted model tool invocation.
type ToolCall struct {
	CallID   string
	ToolType string
	ToolName string
	Raw      string
	HasRaw   bool
	Args     any
}

// ToolOutput represents an extracted tool output returned to the model.
type ToolOutput struct {
	CallID  string `json:"call_id"`
	Output  string `json:"output"`
	IsError *bool  `json:"is_error"`
}

// FoundItem represents a matched object path in raw JSON.
type FoundItem struct {
	Path string `json:"path"`
	Item any    `json:"item"`
}

// FmtOf maps LiteLLM call_type to one of responses, anthropic, gemini, or chat.
func FmtOf(callType string) string {
	ct := strings.ToLower(callType)
	if strings.Contains(ct, "responses") {
		return "responses"
	}
	if strings.Contains(ct, "anthropic") {
		return "anthropic"
	}
	if strings.Contains(ct, "generate_content") || strings.Contains(ct, "gemini") {
		return "gemini"
	}
	return "chat"
}

// APIFormatOf normalizes LiteLLM call_type for UI protocol badges.
func APIFormatOf(callType string) string {
	ct := strings.ToLower(strings.TrimSpace(callType))
	if strings.Contains(ct, "responses") {
		return "openai_responses"
	}
	if strings.Contains(ct, "anthropic") || strings.Contains(ct, "/messages") || ct == "amessages" {
		return "anthropic"
	}
	if strings.Contains(ct, "generate_content") || strings.Contains(ct, "generatecontent") || strings.Contains(ct, "gemini") {
		return "gemini"
	}
	if strings.Contains(ct, "embedding") {
		return "embedding"
	}
	if ct == "/v1/models" || ct == "/models" || ct == "/model/info" || ct == "models" || strings.Contains(ct, "/models") {
		return "models"
	}
	if ct == "acompletion" || ct == "completion" || ct == "chat.completion" || ct == "chat_completion" || strings.Contains(ct, "chat/completions") {
		return "openai_chat"
	}
	return "other"
}

// PayloadShapeOf summarizes request payload format (JSON, SSE, JSON Schema, +Tools, GET).
func PayloadShapeOf(callType string, req any) string {
	if APIFormatOf(callType) == "models" {
		return "GET"
	}
	obj, ok := AsObj(req).(map[string]any)
	if !ok || obj == nil {
		return "JSON"
	}
	rfType := ""
	if rf, ok := obj["response_format"].(map[string]any); ok {
		if t, ok := rf["type"].(string); ok {
			rfType = t
		}
	}
	base := "JSON"
	switch rfType {
	case "json_schema":
		base = "JSON Schema"
	case "json_object":
		base = "JSON Object"
	default:
		stream := false
		if b, ok := obj["stream"].(bool); ok {
			stream = b
		} else if obj["stream"] != nil && strings.EqualFold(fmt.Sprint(obj["stream"]), "true") {
			stream = true
		}
		if stream {
			base = "SSE"
		}
	}
	if tools, ok := obj["tools"].([]any); ok && len(tools) > 0 {
		return base + "+Tools"
	}
	return base
}

// AsObj parses JSON strings/bytes starting with '{' or '[' into Go objects.
func AsObj(v any) any {
	switch x := v.(type) {
	case map[string]any, []any:
		return x
	case []byte:
		if len(x) > 0 && (x[0] == '{' || x[0] == '[') {
			var out any
			if err := json.Unmarshal(x, &out); err == nil {
				return out
			}
		}
	case string:
		if len(x) > 0 && (x[0] == '{' || x[0] == '[') {
			var out any
			if err := json.Unmarshal([]byte(x), &out); err == nil {
				return out
			}
		}
	}
	return nil
}

func jsonNoEscape(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func formatScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(v)
	}
}

// TextOf converts message content blocks or strings into readable text.
func TextOf(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, p := range x {
			if m, ok := p.(map[string]any); ok {
				if t, has := m["text"]; has {
					parts = append(parts, formatScalar(t))
				} else if tp, _ := m["type"].(string); tp == "image" || tp == "input_image" || tp == "image_url" {
					parts = append(parts, "[이미지]")
				} else {
					parts = append(parts, jsonNoEscape(m))
				}
			} else {
				parts = append(parts, formatScalar(p))
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if t, ok := x["text"].(string); ok {
			return t
		}
		return jsonNoEscape(x)
	default:
		return formatScalar(v)
	}
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func pyRepr(v any) string {
	if v == nil {
		return "None"
	}
	s, ok := v.(string)
	if !ok {
		return formatScalar(v)
	}
	var b strings.Builder
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if byte(r) == quote && r < 128 {
				b.WriteByte('\\')
				b.WriteByte(quote)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func nonEmptyString(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return s, s != ""
	}
	return "", false
}

// SummarizeArgs extracts representative command and workdir from tool call arguments.
func SummarizeArgs(name string, args any, raw *string) (*string, *string) {
	m, ok := args.(map[string]any)
	if !ok || m == nil {
		var s string
		if raw != nil {
			s = *raw
		} else if args != nil {
			s = TextOf(args)
		}
		if s == "" {
			return nil, nil
		}
		c := clipRunes(s, 4000)
		return &c, nil
	}

	var wd *string
	for _, wk := range []string{"workdir", "cwd", "working_directory"} {
		if s, ok := nonEmptyString(m[wk]); ok {
			wd = &s
			break
		}
	}

	if cmds, ok := m["commands"].([]any); ok && len(cmds) > 0 {
		allStr := true
		lines := make([]string, 0, len(cmds))
		for _, c := range cmds {
			s, ok := c.(string)
			if !ok {
				allStr = false
				break
			}
			lines = append(lines, s)
		}
		if allStr {
			res := clipRunes(strings.Join(lines, "\n"), 4000)
			return &res, wd
		}
	}

	for _, k := range []string{"cmd", "command", "script", "code"} {
		v, exists := m[k]
		if !exists || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if x != "" {
				res := clipRunes(x, 4000)
				return &res, wd
			}
		case []any:
			if len(x) > 0 {
				parts := make([]string, 0, len(x))
				for _, el := range x {
					parts = append(parts, formatScalar(el))
				}
				joined := strings.Join(parts, " ")
				if sub := shPrefixRe.FindStringSubmatch(joined); sub != nil {
					joined = sub[1]
				}
				res := clipRunes(joined, 4000)
				return &res, wd
			}
		default:
			s := formatScalar(v)
			if s != "" && s != "False" && s != "0" {
				res := clipRunes(s, 4000)
				return &res, wd
			}
		}
	}

	if name == "write_stdin" {
		sid := m["session_id"]
		ch := m["chars"]
		res := clipRunes(fmt.Sprintf("[입력 → 세션 %v] %s", sid, pyRepr(ch)), 4000)
		return &res, wd
	}

	for _, k := range []string{"file_path", "path", "pattern", "query", "url", "prompt", "description", "input"} {
		if v, exists := m[k]; exists && isTruthy(v) {
			res := clipRunes(fmt.Sprintf("%s: %s", k, TextOf(v)), 4000)
			return &res, wd
		}
	}

	res := clipRunes(jsonNoEscape(m), 4000)
	return &res, wd
}

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return x != ""
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// ClientSession extracts agent session ID and source from request metadata/headers.
func ClientSession(req any) (string, string, bool) {
	m, ok := req.(map[string]any)
	if !ok || m == nil {
		return "", "", false
	}
	validID := func(v any) (string, bool) {
		s, ok := v.(string)
		return s, ok && sessionIDRe.MatchString(s)
	}
	if cm, ok := m["client_metadata"].(map[string]any); ok {
		for _, k := range []string{"session_id", "thread_id"} {
			if sid, ok := validID(cm[k]); ok {
				return sid, "client_metadata." + k, true
			}
		}
	}
	if md, ok := m["metadata"].(map[string]any); ok {
		if uid, ok := md["user_id"].(string); ok {
			if match := claudeSessionRe.FindStringSubmatch(uid); match != nil {
				return match[1], "metadata.user_id", true
			}
			if obj, ok := AsObj(uid).(map[string]any); ok {
				if sid, ok := validID(obj["session_id"]); ok {
					return sid, "metadata.user_id", true
				}
			}
		}
	}
	if lm, ok := m["litellm_metadata"].(map[string]any); ok {
		if hdrs, ok := lm["headers"].(map[string]any); ok {
			for _, k := range sessionHeaders {
				if sid, ok := validID(hdrs[k]); ok {
					return sid, "header." + k, true
				}
			}
		}
	}
	return "", "", false
}

// StableID generates a deterministic synthetic ID for formats without native call IDs (e.g. Gemini).
func StableID(parts ...any) string {
	strs := make([]string, len(parts))
	for i, p := range parts {
		strs[i] = formatScalar(p)
	}
	sum := sha1.Sum([]byte(strings.Join(strs, "\x1f")))
	return "syn_" + hex.EncodeToString(sum[:])[:20]
}

func respCall(item map[string]any) (ToolCall, bool) {
	t, _ := item["type"].(string)
	cid, _ := nonEmptyString(item["call_id"])
	if cid == "" {
		cid, _ = nonEmptyString(item["id"])
	}
	if cid == "" {
		return ToolCall{}, false
	}
	switch t {
	case "function_call":
		raw, hasRaw := strOrJSON(item["arguments"])
		name, _ := nonEmptyString(item["name"])
		if name == "" {
			name = "?"
		}
		return ToolCall{CallID: cid, ToolType: t, ToolName: name, Raw: raw, HasRaw: hasRaw, Args: AsObj(item["arguments"])}, true
	case "custom_tool_call":
		raw, hasRaw := strOrJSON(item["input"])
		name, _ := nonEmptyString(item["name"])
		if name == "" {
			name = "?"
		}
		return ToolCall{CallID: cid, ToolType: t, ToolName: name, Raw: raw, HasRaw: hasRaw, Args: map[string]any{"input": item["input"]}}, true
	case "local_shell_call":
		act, _ := item["action"].(map[string]any)
		if act == nil {
			act = map[string]any{}
		}
		return ToolCall{
			CallID:   cid,
			ToolType: t,
			ToolName: "local_shell",
			Raw:      jsonNoEscape(act),
			HasRaw:   true,
			Args:     map[string]any{"command": act["command"], "workdir": act["working_directory"]},
		}, true
	case "mcp_call":
		raw, hasRaw := strOrJSON(item["arguments"])
		srv, _ := nonEmptyString(item["server_label"])
		if srv == "" {
			srv = "mcp"
		}
		nm, _ := nonEmptyString(item["name"])
		if nm == "" {
			nm = "?"
		}
		return ToolCall{CallID: cid, ToolType: t, ToolName: srv + "." + nm, Raw: raw, HasRaw: hasRaw, Args: AsObj(item["arguments"])}, true
	default:
		var act any
		if a, ok := item["action"]; ok && a != nil {
			act = a
		} else {
			m := make(map[string]any)
			for k, v := range item {
				if k != "type" && k != "id" && k != "status" {
					m[k] = v
				}
			}
			act = m
		}
		actMap, _ := act.(map[string]any)
		return ToolCall{
			CallID:   cid,
			ToolType: t,
			ToolName: strings.TrimSuffix(t, "_call"),
			Raw:      jsonNoEscape(act),
			HasRaw:   true,
			Args:     actMap,
		}, true
	}
}

func strOrJSON(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return s, true
	}
	return jsonNoEscape(v), true
}

func chatCalls(msg map[string]any) []ToolCall {
	tcs, ok := msg["tool_calls"].([]any)
	if !ok {
		return nil
	}
	var out []ToolCall
	for _, rawTC := range tcs {
		tc, ok := rawTC.(map[string]any)
		if !ok || tc == nil {
			continue
		}
		id, ok := nonEmptyString(tc["id"])
		if !ok {
			continue
		}
		fn, _ := tc["function"].(map[string]any)
		if fn == nil {
			fn = map[string]any{}
		}
		tt, _ := nonEmptyString(tc["type"])
		if tt == "" {
			tt = "function"
		}
		name, _ := nonEmptyString(fn["name"])
		if name == "" {
			name = "?"
		}
		rawArgs := fn["arguments"]
		rawStr, hasRaw := strOrJSON(rawArgs)
		out = append(out, ToolCall{
			CallID:   id,
			ToolType: tt,
			ToolName: name,
			Raw:      rawStr,
			HasRaw:   hasRaw,
			Args:     AsObj(rawArgs),
		})
	}
	return out
}

// Extract extracts response calls, history calls, and tool outputs across all 4 API formats.
func Extract(fmtStr string, req, resp map[string]any, scope string) ([]ToolCall, []ToolCall, []ToolOutput) {
	_ = fmtStr
	respCalls := make([]ToolCall, 0)
	histCalls := make([]ToolCall, 0)
	outputs := make([]ToolOutput, 0)

	if resp != nil {
		if outList, ok := resp["output"].([]any); ok {
			for _, rawIt := range outList {
				it, ok := rawIt.(map[string]any)
				if !ok || it == nil {
					continue
				}
				tp, _ := it["type"].(string)
				if respCallTypes[tp] {
					if c, ok := respCall(it); ok {
						respCalls = append(respCalls, c)
					}
				}
			}
		}
		if choices, ok := resp["choices"].([]any); ok {
			for _, rawCh := range choices {
				ch, ok := rawCh.(map[string]any)
				if !ok || ch == nil {
					continue
				}
				if msg, ok := ch["message"].(map[string]any); ok && msg != nil {
					respCalls = append(respCalls, chatCalls(msg)...)
				}
			}
		}
		if blocks, ok := resp["content"].([]any); ok {
			for _, rawB := range blocks {
				b, ok := rawB.(map[string]any)
				if !ok || b == nil {
					continue
				}
				tp, _ := b["type"].(string)
				id, hasID := nonEmptyString(b["id"])
				if (tp == "tool_use" || tp == "server_tool_use") && hasID {
					name, _ := nonEmptyString(b["name"])
					if name == "" {
						name = "?"
					}
					inp := b["input"]
					respCalls = append(respCalls, ToolCall{
						CallID:   id,
						ToolType: tp,
						ToolName: name,
						Raw:      jsonNoEscape(inp),
						HasRaw:   true,
						Args:     inp,
					})
				}
			}
		}
		if cands, ok := resp["candidates"].([]any); ok {
			for _, rawCand := range cands {
				cand, ok := rawCand.(map[string]any)
				if !ok || cand == nil {
					continue
				}
				content, _ := cand["content"].(map[string]any)
				parts, _ := content["parts"].([]any)
				for _, rawP := range parts {
					p, ok := rawP.(map[string]any)
					if !ok || p == nil {
						continue
					}
					fc, ok := p["functionCall"].(map[string]any)
					if !ok || fc == nil {
						continue
					}
					cid, _ := nonEmptyString(fc["id"])
					if cid == "" {
						cid = StableID(scope, fc["name"], jsonNoEscape(fc["args"]))
					}
					name, _ := nonEmptyString(fc["name"])
					if name == "" {
						name = "?"
					}
					respCalls = append(respCalls, ToolCall{
						CallID:   cid,
						ToolType: "functionCall",
						ToolName: name,
						Raw:      jsonNoEscape(fc["args"]),
						HasRaw:   true,
						Args:     fc["args"],
					})
				}
			}
		}
	}

	if req != nil {
		if inpList, ok := req["input"].([]any); ok {
			for _, rawIt := range inpList {
				it, ok := rawIt.(map[string]any)
				if !ok || it == nil {
					continue
				}
				tp, _ := it["type"].(string)
				if respCallTypes[tp] {
					if c, ok := respCall(it); ok {
						histCalls = append(histCalls, c)
					}
				} else if respOutputTypes[tp] {
					if cid, ok := nonEmptyString(it["call_id"]); ok {
						outputs = append(outputs, ToolOutput{
							CallID:  cid,
							Output:  TextOf(it["output"]),
							IsError: nil,
						})
					}
				}
			}
		}
		if msgs, ok := req["messages"].([]any); ok {
			for _, rawM := range msgs {
				m, ok := rawM.(map[string]any)
				if !ok || m == nil {
					continue
				}
				role, _ := m["role"].(string)
				if role == "assistant" {
					histCalls = append(histCalls, chatCalls(m)...)
				}
				if role == "tool" {
					if cid, ok := nonEmptyString(m["tool_call_id"]); ok {
						outputs = append(outputs, ToolOutput{
							CallID:  cid,
							Output:  TextOf(m["content"]),
							IsError: nil,
						})
					}
				}
				if blocks, ok := m["content"].([]any); ok {
					for _, rawB := range blocks {
						b, ok := rawB.(map[string]any)
						if !ok || b == nil {
							continue
						}
						tp, _ := b["type"].(string)
						if tp == "tool_use" {
							if id, ok := nonEmptyString(b["id"]); ok {
								name, _ := nonEmptyString(b["name"])
								if name == "" {
									name = "?"
								}
								inp := b["input"]
								histCalls = append(histCalls, ToolCall{
									CallID:   id,
									ToolType: "tool_use",
									ToolName: name,
									Raw:      jsonNoEscape(inp),
									HasRaw:   true,
									Args:     inp,
								})
							}
						} else if tp == "tool_result" {
							if tuid, ok := nonEmptyString(b["tool_use_id"]); ok {
								var isErr *bool
								if rawErr, exists := b["is_error"]; exists {
									ev := isTruthy(rawErr)
									isErr = &ev
								}
								outputs = append(outputs, ToolOutput{
									CallID:  tuid,
									Output:  TextOf(b["content"]),
									IsError: isErr,
								})
							}
						}
					}
				}
			}
		}
		if contents, ok := req["contents"].([]any); ok {
			for _, rawC := range contents {
				c, ok := rawC.(map[string]any)
				if !ok || c == nil {
					continue
				}
				parts, _ := c["parts"].([]any)
				for _, rawP := range parts {
					p, ok := rawP.(map[string]any)
					if !ok || p == nil {
						continue
					}
					if fc, ok := p["functionCall"].(map[string]any); ok && fc != nil {
						cid, _ := nonEmptyString(fc["id"])
						if cid == "" {
							cid = StableID(scope, fc["name"], jsonNoEscape(fc["args"]))
						}
						name, _ := nonEmptyString(fc["name"])
						if name == "" {
							name = "?"
						}
						histCalls = append(histCalls, ToolCall{
							CallID:   cid,
							ToolType: "functionCall",
							ToolName: name,
							Raw:      jsonNoEscape(fc["args"]),
							HasRaw:   true,
							Args:     fc["args"],
						})
					}
					if fr, ok := p["functionResponse"].(map[string]any); ok && fr != nil {
						body := jsonNoEscape(fr["response"])
						cid, _ := nonEmptyString(fr["id"])
						if cid == "" {
							cid = StableID(scope, fr["name"], "out", body)
						}
						outputs = append(outputs, ToolOutput{
							CallID:  cid,
							Output:  body,
							IsError: nil,
						})
					}
				}
			}
		}
	}
	return respCalls, histCalls, outputs
}

// FindItems searches raw JSON objects for dicts containing callID.
func FindItems(obj any, callID string) []FoundItem {
	var found []FoundItem
	findItemsRec(obj, callID, "$", &found, 0)
	return found
}

func findItemsRec(obj any, callID, path string, found *[]FoundItem, depth int) {
	if depth > 12 || len(*found) > 20 {
		return
	}
	switch x := obj.(type) {
	case map[string]any:
		for _, k := range []string{"call_id", "id", "tool_use_id", "tool_call_id"} {
			if v, ok := x[k].(string); ok && v == callID {
				*found = append(*found, FoundItem{Path: path, Item: x})
				break
			}
		}
		for k, v := range x {
			switch v.(type) {
			case map[string]any, []any:
				findItemsRec(v, callID, path+"."+k, found, depth+1)
			}
		}
	case []any:
		for i, v := range x {
			switch v.(type) {
			case map[string]any, []any:
				findItemsRec(v, callID, fmt.Sprintf("%s[%d]", path, i), found, depth+1)
			}
		}
	}
}

// RiskRuleDef defines one risk rule row.
type RiskRuleDef struct {
	ID       int32
	Severity string
	Pattern  string
}

type compiledRiskRule struct {
	id       int32
	severity string
	rx       *regexp2.Regexp
}

// RiskRules evaluates compiled regex rules against command/argument text.
type RiskRules struct {
	rules []compiledRiskRule
}

// NewRiskRules compiles enabled risk rules, skipping invalid regex patterns.
func NewRiskRules(rows []RiskRuleDef) *RiskRules {
	rr := &RiskRules{}
	for _, r := range rows {
		rx, err := regexp2.Compile(r.Pattern, regexp2.IgnoreCase)
		if err != nil {
			log.Printf("risk rule %d invalid: %v", r.ID, err)
			continue
		}
		rr.rules = append(rr.rules, compiledRiskRule{id: r.ID, severity: r.Severity, rx: rx})
	}
	return rr
}

// Eval evaluates all rules against the concatenated non-empty texts.
func (rr *RiskRules) Eval(texts ...string) (*string, []int32) {
	var parts []string
	for _, t := range texts {
		if t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	blob := strings.Join(parts, "\n")
	var bestSev string
	bestOrder := 0
	var ids []int32
	sevOrder := map[string]int{"high": 3, "medium": 2, "low": 1}
	for _, r := range rr.rules {
		ok, err := r.rx.MatchString(blob)
		if err != nil || !ok {
			continue
		}
		ids = append(ids, r.id)
		if sevOrder[r.severity] > bestOrder {
			bestOrder = sevOrder[r.severity]
			bestSev = r.severity
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return &bestSev, ids
}

// ToolCategoryDef defines one tool classification rule.
type ToolCategoryDef struct {
	ID       int32
	Pattern  string
	Category string
	Kind     string
}

type compiledCatRule struct {
	rx       *regexp2.Regexp
	category string
	kind     string
}

// Categories classifies tool names in priority order using fullmatch semantics.
type Categories struct {
	rules []compiledCatRule
}

// NewCategories compiles enabled tool category rules.
func NewCategories(rows []ToolCategoryDef) *Categories {
	c := &Categories{}
	for _, r := range rows {
		rx, err := regexp2.Compile(`\A(?:`+r.Pattern+`)\z`, regexp2.IgnoreCase)
		if err != nil {
			log.Printf("tool category %d invalid: %v", r.ID, err)
			continue
		}
		c.rules = append(c.rules, compiledCatRule{rx: rx, category: r.Category, kind: r.Kind})
	}
	return c
}

// Of returns (category, kind) for toolName, defaulting to ("other", "tool").
func (c *Categories) Of(toolName string) (string, string) {
	for _, r := range c.rules {
		ok, err := r.rx.MatchString(toolName)
		if err == nil && ok {
			return r.category, r.kind
		}
	}
	return "other", "tool"
}
