package indexer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type idPair struct {
	id   string
	name string
}

func callIDs(calls []ToolCall) []idPair {
	out := make([]idPair, 0, len(calls))
	for _, c := range calls {
		out = append(out, idPair{c.CallID, c.ToolName})
	}
	return out
}

func TestFmtOf(t *testing.T) {
	if FmtOf("aresponses") != "responses" {
		t.Fatal("expected responses")
	}
	if FmtOf("anthropic_messages") != "anthropic" {
		t.Fatal("expected anthropic")
	}
	if FmtOf("agenerate_content_stream") != "gemini" {
		t.Fatal("expected gemini")
	}
	if FmtOf("acompletion") != "chat" {
		t.Fatal("expected chat")
	}
	if FmtOf("") != "chat" {
		t.Fatal("expected chat")
	}
}

func TestExtractResponses(t *testing.T) {
	req := map[string]any{
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "hi"},
			map[string]any{"type": "function_call", "call_id": "c1", "name": "exec_command", "arguments": `{"cmd":"ls"}`},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": "Process exited with code 0\nok"},
			map[string]any{"type": "custom_tool_call", "call_id": "c2", "name": "apply_patch", "input": "*** Begin Patch"},
			"잘못된 항목",
		},
	}
	resp := map[string]any{
		"output": []any{
			map[string]any{"type": "reasoning", "summary": []any{}},
			map[string]any{"type": "function_call", "call_id": "c3", "name": "exec_command", "arguments": `{"cmd":["bash","-lc","git status"]}`},
			map[string]any{"type": "web_search_call", "id": "ws1", "action": map[string]any{"query": "q"}},
			map[string]any{"type": "local_shell_call", "call_id": "c4", "action": map[string]any{"command": []any{"ls", "-la"}, "working_directory": "/w"}},
			map[string]any{"type": "function_call", "name": "id 없음"},
		},
	}
	rc, hc, out := Extract("responses", req, resp, "s")
	if !reflect.DeepEqual(callIDs(rc), []idPair{{"c3", "exec_command"}, {"ws1", "web_search"}, {"c4", "local_shell"}}) {
		t.Fatalf("rc = %v", callIDs(rc))
	}
	if !reflect.DeepEqual(callIDs(hc), []idPair{{"c1", "exec_command"}, {"c2", "apply_patch"}}) {
		t.Fatalf("hc = %v", callIDs(hc))
	}
	if len(out) != 1 || out[0].CallID != "c1" || !strings.HasPrefix(out[0].Output, "Process") {
		t.Fatalf("out = %+v", out)
	}
	cmd0, wd0 := SummarizeArgs("exec_command", rc[0].Args, &rc[0].Raw)
	if cmd0 == nil || *cmd0 != "git status" || wd0 != nil {
		t.Fatalf("summarize rc[0]: cmd=%v wd=%v", cmd0, wd0)
	}
	cmd2, wd2 := SummarizeArgs("local_shell", rc[2].Args, &rc[2].Raw)
	if cmd2 == nil || *cmd2 != "ls -la" || wd2 == nil || *wd2 != "/w" {
		t.Fatalf("summarize rc[2]: cmd=%v wd=%v", cmd2, wd2)
	}
}

func TestExtractChat(t *testing.T) {
	req := map[string]any{
		"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "t1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"pwd"}`}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "t1", "content": "/home"},
		},
	}
	resp := map[string]any{
		"choices": []any{
			map[string]any{"message": map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{"id": "t2", "function": map[string]any{"name": "read_file", "arguments": map[string]any{"path": "a.txt"}}},
					map[string]any{"function": map[string]any{"name": "id 없음"}},
				},
			}},
		},
	}
	rc, hc, out := Extract("chat", req, resp, "s")
	if !reflect.DeepEqual(callIDs(rc), []idPair{{"t2", "read_file"}}) {
		t.Fatalf("rc = %v", callIDs(rc))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rc[0].Raw), &parsed); err != nil || parsed["path"] != "a.txt" {
		t.Fatalf("raw = %q", rc[0].Raw)
	}
	if !reflect.DeepEqual(callIDs(hc), []idPair{{"t1", "bash"}}) {
		t.Fatalf("hc = %v", callIDs(hc))
	}
	if len(out) != 1 || out[0].CallID != "t1" || out[0].Output != "/home" || out[0].IsError != nil {
		t.Fatalf("out = %+v", out)
	}
}

func TestExtractAnthropic(t *testing.T) {
	req := map[string]any{
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "text", "text": "확인"},
				map[string]any{"type": "tool_use", "id": "tu1", "name": "Bash", "input": map[string]any{"command": "ls"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{
					"type": "tool_result", "tool_use_id": "tu1", "is_error": true,
					"content": []any{map[string]any{"type": "text", "text": "실패"}, map[string]any{"type": "image", "source": map[string]any{}}},
				},
			}},
		},
	}
	resp := map[string]any{
		"content": []any{
			map[string]any{"type": "tool_use", "id": "tu2", "name": "Read", "input": map[string]any{"file_path": "/a"}},
		},
	}
	rc, hc, out := Extract("anthropic", req, resp, "s")
	if !reflect.DeepEqual(callIDs(rc), []idPair{{"tu2", "Read"}}) {
		t.Fatalf("rc = %v", callIDs(rc))
	}
	if !reflect.DeepEqual(callIDs(hc), []idPair{{"tu1", "Bash"}}) {
		t.Fatalf("hc = %v", callIDs(hc))
	}
	if len(out) != 1 || out[0].CallID != "tu1" || out[0].Output != "실패\n[이미지]" || out[0].IsError == nil || !*out[0].IsError {
		t.Fatalf("out = %+v", out)
	}
}

func TestExtractGeminiSyntheticIDsAreStable(t *testing.T) {
	req := map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "run", "args": map[string]any{"a": 1}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run", "response": map[string]any{"ok": true}}}}},
		},
	}
	resp := map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{
			map[string]any{"functionCall": map[string]any{"name": "run", "args": map[string]any{"a": 2}}},
			map[string]any{"text": "x"},
		}}}},
	}
	rcA, hcA, outA := Extract("gemini", req, resp, "session-1")
	rcB, _, _ := Extract("gemini", req, resp, "session-1")
	rcC, _, _ := Extract("gemini", req, resp, "session-2")
	if !reflect.DeepEqual(callIDs(rcA), callIDs(rcB)) {
		t.Fatalf("not stable: %v vs %v", callIDs(rcA), callIDs(rcB))
	}
	if reflect.DeepEqual(callIDs(rcA), callIDs(rcC)) {
		t.Fatalf("expected different IDs across sessions")
	}
	if !strings.HasPrefix(rcA[0].CallID, "syn_") || hcA[0].CallID == rcA[0].CallID || len(outA) != 1 {
		t.Fatalf("unexpected synthetic outputs: rcA=%v hcA=%v outA=%v", rcA, hcA, outA)
	}
}

func TestExtractGarbageIgnored(t *testing.T) {
	rc, hc, out := Extract("chat", nil, nil, "s")
	if len(rc) != 0 || len(hc) != 0 || len(out) != 0 {
		t.Fatal("expected empty")
	}
	req := map[string]any{"input": "문자열 입력", "messages": []any{1, nil}}
	resp := map[string]any{"output": nil, "choices": []any{nil}}
	rc, hc, out = Extract("responses", req, resp, "s")
	if len(rc) != 0 || len(hc) != 0 || len(out) != 0 {
		t.Fatal("expected empty")
	}
}

func TestSummarizeArgs(t *testing.T) {
	c, w := SummarizeArgs("x", map[string]any{"cmd": "ls", "workdir": "/w"}, nil)
	if *c != "ls" || *w != "/w" {
		t.Fatalf("got %v %v", *c, *w)
	}
	c, w = SummarizeArgs("x", map[string]any{"command": []any{"/bin/bash", "-lc", "echo a && echo b"}}, nil)
	if *c != "echo a && echo b" || w != nil {
		t.Fatalf("got %v %v", c, w)
	}
	c, w = SummarizeArgs("Read", map[string]any{"file_path": "/a/b"}, nil)
	if *c != "file_path: /a/b" || w != nil {
		t.Fatalf("got %v %v", c, w)
	}
	trunc := `{"잘린 원문`
	c, w = SummarizeArgs("x", nil, &trunc)
	if *c != trunc || w != nil {
		t.Fatalf("got %v %v", c, w)
	}
	c, w = SummarizeArgs("x", nil, nil)
	if c != nil || w != nil {
		t.Fatalf("got %v %v", c, w)
	}
	c, _ = SummarizeArgs("write_stdin", map[string]any{"session_id": 3, "chars": "y\n"}, nil)
	if *c != `[입력 → 세션 3] 'y\n'` {
		t.Fatalf("got %q", *c)
	}
}

func TestCommandsList(t *testing.T) {
	c, w := SummarizeArgs("run_commands", map[string]any{"commands": []any{"ipconfig", "dir"}}, nil)
	if *c != "ipconfig\ndir" || w != nil {
		t.Fatalf("got %v %v", c, w)
	}
}

func TestTextOfAndFindItems(t *testing.T) {
	gotText := TextOf([]any{map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "image_url"}, 3})
	if gotText != "a\n[이미지]\n3" {
		t.Fatalf("TextOf = %q", gotText)
	}
	doc := map[string]any{
		"output": []any{
			map[string]any{"type": "function_call", "call_id": "c1"},
			map[string]any{"x": []any{map[string]any{"tool_use_id": "c1"}}},
		},
	}
	found := FindItems(doc, "c1")
	if len(found) != 2 || found[0].Path != "$.output[0]" || found[1].Path != "$.output[1].x[0]" {
		t.Fatalf("found = %+v", found)
	}
}

func TestClientSession(t *testing.T) {
	sid := "019a1d25-9425-7012-9a5a-31cd7c4dc7e3"

	if gotSID, src, ok := ClientSession(map[string]any{"client_metadata": map[string]any{"session_id": sid, "thread_id": "t-12345678"}}); !ok || gotSID != sid || src != "client_metadata.session_id" {
		t.Fatalf("got %s %s %v", gotSID, src, ok)
	}
	if gotSID, src, ok := ClientSession(map[string]any{"client_metadata": map[string]any{"thread_id": "thread-12345678"}}); !ok || gotSID != "thread-12345678" || src != "client_metadata.thread_id" {
		t.Fatalf("got %s %s %v", gotSID, src, ok)
	}

	uid := "user_0123abcd_account_1111-2222_session_" + sid
	if gotSID, src, ok := ClientSession(map[string]any{"metadata": map[string]any{"user_id": uid}}); !ok || gotSID != sid || src != "metadata.user_id" {
		t.Fatalf("got %s %s %v", gotSID, src, ok)
	}
	if gotSID, src, ok := ClientSession(map[string]any{"metadata": map[string]any{"user_id": `{"device_id":"d","session_id":"` + sid + `"}`}}); !ok || gotSID != sid || src != "metadata.user_id" {
		t.Fatalf("got %s %s %v", gotSID, src, ok)
	}

	if gotSID, src, ok := ClientSession(map[string]any{"litellm_metadata": map[string]any{"headers": map[string]any{"session-id": sid}}}); !ok || gotSID != sid || src != "header.session-id" {
		t.Fatalf("got %s %s %v", gotSID, src, ok)
	}

	invalid := []any{
		nil,
		[]any{},
		map[string]any{},
		map[string]any{"client_metadata": "x"},
		map[string]any{"client_metadata": map[string]any{"session_id": "short"}},
		map[string]any{"client_metadata": map[string]any{"session_id": "has space in id"}},
		map[string]any{"metadata": map[string]any{"user_id": "plain-user"}},
		map[string]any{"client_metadata": map[string]any{"session_id": 12345678901}},
		map[string]any{"litellm_metadata": map[string]any{"headers": nil}},
	}
	for _, r := range invalid {
		if gotSID, _, ok := ClientSession(r); ok {
			t.Fatalf("expected none for %#v, got %q", r, gotSID)
		}
	}
}

func TestRiskRulesAndCategories(t *testing.T) {
	rules := NewRiskRules([]RiskRuleDef{
		{ID: 1, Severity: "high", Pattern: `\brm\s+-rf`},
		{ID: 2, Severity: "low", Pattern: `chmod`},
		{ID: 3, Severity: "medium", Pattern: `(`},
	})
	sev, ids := rules.Eval("sudo RM -rf / && chmod 777 x", "")
	if sev == nil || *sev != "high" || !reflect.DeepEqual(ids, []int32{1, 2}) {
		t.Fatalf("got sev=%v ids=%v", sev, ids)
	}
	sev, ids = rules.Eval("chmod +x a")
	if sev == nil || *sev != "low" || !reflect.DeepEqual(ids, []int32{2}) {
		t.Fatalf("got sev=%v ids=%v", sev, ids)
	}
	if sev, ids = rules.Eval("ls"); sev != nil || ids != nil {
		t.Fatalf("expected nil, got %v %v", sev, ids)
	}
	if sev, ids = rules.Eval("", ""); sev != nil || ids != nil {
		t.Fatalf("expected nil, got %v %v", sev, ids)
	}

	cats := NewCategories([]ToolCategoryDef{
		{ID: 1, Pattern: `(Bash|exec_command)`, Category: "shell", Kind: "tool"},
		{ID: 2, Pattern: `(Agent|Task)`, Category: "agent", Kind: "agent"},
		{ID: 3, Pattern: `.+\..+`, Category: "mcp", Kind: "tool"},
	})
	if c, k := cats.Of("bash"); c != "shell" || k != "tool" {
		t.Fatalf("got %s %s", c, k)
	}
	if c, k := cats.Of("Task"); c != "agent" || k != "agent" {
		t.Fatalf("got %s %s", c, k)
	}
	if c, k := cats.Of("server.tool"); c != "mcp" || k != "tool" {
		t.Fatalf("got %s %s", c, k)
	}
	if c, k := cats.Of("BashOutput"); c != "other" || k != "tool" {
		t.Fatalf("got %s %s", c, k)
	}
	if c, k := cats.Of(""); c != "other" || k != "tool" {
		t.Fatalf("got %s %s", c, k)
	}
}

func TestAPIFormatAndPayloadShape(t *testing.T) {
	cases := [][2]string{
		{"acompletion", "openai_chat"},
		{"aresponses", "openai_responses"},
		{"anthropic_messages", "anthropic"},
		{"generate_content", "gemini"},
		{"aembedding", "embedding"},
		{"/v1/models", "models"},
		{"custom_call", "other"},
		{"", "other"},
	}
	for _, tc := range cases {
		if got := APIFormatOf(tc[0]); got != tc[1] {
			t.Fatalf("APIFormatOf(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}

	if got := PayloadShapeOf("/v1/models", nil); got != "GET" {
		t.Fatalf("got %q", got)
	}
	if got := PayloadShapeOf("acompletion", map[string]any{"stream": false, "messages": []any{}}); got != "JSON" {
		t.Fatalf("got %q", got)
	}
	if got := PayloadShapeOf("acompletion", map[string]any{"stream": true, "tools": []any{map[string]any{"type": "function"}}}); got != "SSE+Tools" {
		t.Fatalf("got %q", got)
	}
	if got := PayloadShapeOf("acompletion", map[string]any{"response_format": map[string]any{"type": "json_schema"}, "tools": []any{map[string]any{"name": "a"}}}); got != "JSON Schema+Tools" {
		t.Fatalf("got %q", got)
	}
	if got := PayloadShapeOf("acompletion", map[string]any{"response_format": map[string]any{"type": "json_object"}}); got != "JSON Object" {
		t.Fatalf("got %q", got)
	}
	if got := PayloadShapeOf("aresponses", nil); got != "JSON" {
		t.Fatalf("got %q", got)
	}
}
