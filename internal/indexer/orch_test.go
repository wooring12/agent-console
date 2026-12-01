package indexer

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseACPXCommands(t *testing.T) {
	cmd := "cd /tmp/work && timeout 120 acpx --approve-all --format quiet codex exec '7+8은? 숫자만' ; acpx --agent 'hermes acp' prompt -s id-hermes '안녕'"
	res := ParseACPXInline(cmd)
	if len(res) != 2 {
		t.Fatalf("len = %d, want 2 (%+v)", len(res), res)
	}
	if res[0].Agent != "codex" || res[0].Action != "exec" || res[0].Prompt != "7+8은? 숫자만" {
		t.Fatalf("res[0] = %+v", res[0])
	}
	if res[1].Agent != "hermes" || res[1].Action != "prompt" || res[1].Session != "id-hermes" || res[1].Prompt != "안녕" {
		t.Fatalf("res[1] = %+v", res[1])
	}
}

func TestParseACPXHelpIgnored(t *testing.T) {
	if res := ParseACPXInline("acpx --help"); len(res) != 0 {
		t.Fatalf("expected empty, got %+v", res)
	}
}

func writeJSONLines(t *testing.T, path string, items []any) {
	t.Helper()
	var lines []string
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJSONFile(t *testing.T, path string, obj any) {
	t.Helper()
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFullOrchestrationTreeEventsAndTUI(t *testing.T) {
	root := t.TempDir()
	sid := "11111111-2222-3333-4444-555555555555"
	sessDir := filepath.Join(root, sid)
	subDir := filepath.Join(sessDir, "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	parentLines := []any{
		map[string]any{"type": "attachment", "timestamp": "2026-11-19T02:00:00Z", "attachment": map[string]any{"type": "model", "identity": map[string]any{"modelId": "claude-opus-5-5"}}},
		map[string]any{"type": "attachment", "timestamp": "2026-11-19T02:00:01Z", "attachment": map[string]any{"type": "environment", "snapshot": map[string]any{"workingDirectory": "/srv/services/app"}}},
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:00:02Z", "message": map[string]any{"role": "user", "content": "하위 에이전트들로 모듈 제작 및 검증 진행해"}},
		map[string]any{"type": "assistant", "timestamp": "2026-11-19T02:01:00Z", "message": map[string]any{"model": "claude-opus-5-5", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_spawn_1", "name": "Agent", "input": map[string]any{"subagent_type": "general-purpose", "description": "백엔드 API 구축", "prompt": "백엔드 API를 만들고 스모크 시험해"}},
			map[string]any{"type": "tool_use", "id": "toolu_spawn_2", "name": "Agent", "input": map[string]any{"subagent_type": "Explore", "description": "기존 코드 구조 조사", "prompt": "폴더 구조를 조사해"}},
		}}},
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:01:01Z", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_spawn_1", "content": []any{map[string]any{"type": "text", "text": "Async agent launched.\nagentId: a1111111111111111"}}},
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_spawn_2", "content": []any{map[string]any{"type": "text", "text": "Async agent launched.\nagentId: a2222222222222222"}}},
		}}},
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:05:00Z", "message": map[string]any{"role": "user", "content": "<task-notification>\n<task-id>a1111111111111111</task-id>\n<tool-use-id>toolu_spawn_1</tool-use-id>\n<status>completed</status>\n<summary>Agent \"백엔드 API 구축\" finished</summary>\n<result>1차 API 구축 및 스모크 시험 통과했어요.</result>\n</task-notification>"}},
		map[string]any{"type": "assistant", "timestamp": "2026-11-19T02:06:00Z", "message": map[string]any{"model": "claude-opus-5-5", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_send_1", "name": "SendMessage", "input": map[string]any{"to": "a1111111111111111", "summary": "경계값 단위 시험 추가 지시", "message": "이제 QA 검증 역할로 바꿔서 경계값 시험 10개를 추가해"}},
		}}},
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:10:00Z", "message": map[string]any{"role": "user", "content": "<task-notification>\n<task-id>a1111111111111111</task-id>\n<tool-use-id>toolu_send_1</tool-use-id>\n<status>completed</status>\n<summary>Agent \"백엔드 API 구축\" finished</summary>\n<result>경계값 시험 10개 모두 통과했어요.</result>\n</task-notification>"}},
	}
	writeJSONLines(t, filepath.Join(root, sid+".jsonl"), parentLines)

	writeJSONFile(t, filepath.Join(subDir, "agent-a1111111111111111.meta.json"), map[string]any{
		"agentType": "general-purpose", "description": "백엔드 API 구축",
		"toolUseId": "toolu_spawn_1", "spawnDepth": 1, "pickedEffortModel": "claude-opus-5-5", "finished": true,
	})
	ch1Lines := []any{
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:01:02Z", "message": map[string]any{"role": "user", "content": "백엔드 API를 만들고 스모크 시험해"}},
		map[string]any{"type": "assistant", "timestamp": "2026-11-19T02:02:00Z", "message": map[string]any{"model": "claude-opus-5-5", "role": "assistant", "usage": map[string]any{"input_tokens": 100, "output_tokens": 50}, "content": []any{
			map[string]any{"type": "thinking", "thinking": "먼저 테스트를 실행하자"},
			map[string]any{"type": "tool_use", "id": "tu_bash_1", "name": "Bash", "input": map[string]any{"command": "pytest -q && acpx --approve-all codex exec '검증 확인'"}},
		}}},
		map[string]any{"type": "user", "timestamp": "2026-11-19T02:02:10Z", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu_bash_1", "is_error": false, "content": "10 passed in 0.2s\nOK"},
		}}},
		map[string]any{"type": "assistant", "timestamp": "2026-11-19T02:04:50Z", "message": map[string]any{"model": "claude-opus-5-5", "role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "1차 API 구축 및 스모크 시험 통과했어요."},
		}}},
	}
	writeJSONLines(t, filepath.Join(subDir, "agent-a1111111111111111.jsonl"), ch1Lines)

	writeJSONFile(t, filepath.Join(subDir, "agent-a2222222222222222.meta.json"), map[string]any{
		"agentType": "Explore", "description": "기존 코드 구조 조사",
		"toolUseId": "toolu_spawn_2", "spawnDepth": 1, "pickedEffortModel": "claude-fable-5-2", "finished": true,
	})
	writeJSONFile(t, filepath.Join(subDir, "agent-a2222222222222222.jsonl"), map[string]any{
		"type": "assistant", "timestamp": "2026-11-19T02:03:00Z",
		"message": map[string]any{"model": "claude-fable-5-2", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "구조 조사 완료"}}},
	})

	writeJSONFile(t, filepath.Join(subDir, "agent-a3333333333333333.meta.json"), map[string]any{
		"agentType": "fork", "isFork": true, "description": "DB 마이그레이션 검증",
		"parentAgentId": "a1111111111111111", "spawnDepth": 2, "pickedEffortModel": "claude-opus-5-5", "finished": true,
	})
	writeJSONFile(t, filepath.Join(subDir, "agent-a3333333333333333.jsonl"), map[string]any{
		"type": "assistant", "timestamp": "2026-11-19T02:03:30Z",
		"message": map[string]any{"model": "claude-opus-5-5", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "마이그레이션 검증 완료"}}},
	})

	bundle := ParseClaudeOrchestration(sessDir, nil)
	if bundle == nil {
		t.Fatal("expected non-nil bundle")
	}
	s := bundle.Session
	nodes := bundle.Nodes
	events := bundle.Events

	if s.SessionID != sid || s.ParentModel != "claude-opus-5-5" || s.Title != "하위 에이전트들로 모듈 제작 및 검증 진행해" {
		t.Fatalf("unexpected session: %+v", s)
	}
	if len(nodes) != 4 {
		t.Fatalf("expected 4 nodes, got %d (%+v)", len(nodes), nodes)
	}
	var labels []string
	for _, n := range nodes {
		labels = append(labels, n.Label)
	}
	if !reflect.DeepEqual(labels, []string{"ch1", "ch2", "ch3", "ch4"}) {
		t.Fatalf("labels = %v", labels)
	}
	if nodes[0].Role != "general-purpose" || nodes[0].ReportCount != 2 || nodes[0].InstructCount != 1 {
		t.Fatalf("nodes[0] = %+v", nodes[0])
	}
	if nodes[2].ParentNodeID == nil || *nodes[2].ParentNodeID != "a1111111111111111" || nodes[2].Depth != 2 {
		t.Fatalf("nodes[2] = %+v", nodes[2])
	}
	if nodes[3].Kind != "acp_exec" || nodes[3].Agent != "codex" || nodes[3].ParentNodeID == nil || *nodes[3].ParentNodeID != "a1111111111111111" {
		t.Fatalf("nodes[3] = %+v", nodes[3])
	}

	evKinds := make(map[string]bool)
	var node0Events []map[string]any
	for _, e := range events {
		evKinds[e.Kind] = true
		if e.NodeID == nodes[0].NodeID {
			node0Events = append(node0Events, map[string]any{"kind": e.Kind, "at": e.At, "from_actor": e.FromActor, "to_actor": e.ToActor, "summary": e.Summary, "content": e.Content})
		}
	}
	for _, k := range []string{"spawn", "report", "instruct", "acp_call"} {
		if !evKinds[k] {
			t.Fatalf("missing event kind %q", k)
		}
	}

	steps := ExtractTUISteps(nodes[0].TranscriptPath, map[string]any{
		"label": nodes[0].Label, "role": nodes[0].Role, "task": nodes[0].Task, "prompt": nodes[0].Prompt, "reply": nodes[0].Reply,
	}, node0Events)
	var stepKinds []string
	for _, st := range steps {
		stepKinds = append(stepKinds, st["kind"].(string))
	}
	if !reflect.DeepEqual(stepKinds, []string{"prompt", "thinking", "tool_call", "reply"}) {
		t.Fatalf("stepKinds = %v", stepKinds)
	}
	if steps[2]["tool"] != "Bash" || !strings.Contains(steps[2]["output"].(string), "10 passed") {
		t.Fatalf("steps[2] = %+v", steps[2])
	}
}

func TestTUIFallbackWhenOnlyTaskExists(t *testing.T) {
	node := map[string]any{
		"label": "ch1", "role": "general-purpose", "task": "단독 과제 설명", "prompt": nil, "reply": nil, "error": nil,
	}
	steps := ExtractTUISteps("", node, nil)
	if len(steps) != 1 || steps[0]["kind"] != "prompt" || steps[0]["text"] != "단독 과제 설명" {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestACPJournalParsingAndHermesSQLiteImmutable(t *testing.T) {
	dir := t.TempDir()
	j1 := filepath.Join(dir, "rec1.stream.1.ndjson")
	j0 := filepath.Join(dir, "rec1.stream.ndjson")
	if err := os.WriteFile(j1, []byte(`{"schema":"acpx.session.journal.v1","type":"turn_started","request_id":"r1"}
{"method":"session/prompt","id":1,"params":{"prompt":[{"type":"text","text":"hello"}]}}
{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","name":"Bash"}}}
{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"world"}}}}
{"schema":"acpx.session.journal.v1","type":"turn_result","request_id":"r1","result":{"status":"completed","stopReason":"end_turn","usage":{"totalTokens":42}}}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(j0, []byte(`{"schema":"acpx.session.journal.v1","type":"turn_started","request_id":"r2"}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	files := JournalFiles(dir, "rec1")
	if len(files) != 2 || filepath.Base(files[0]) != "rec1.stream.1.ndjson" || filepath.Base(files[1]) != "rec1.stream.ndjson" {
		t.Fatalf("files = %v", files)
	}
	turns := ParseTurns(files)
	if len(turns) != 2 || turns[0].Prompt != "hello" || turns[0].Reply != "world" || turns[0].ToolCalls != 1 || *turns[0].Tokens != 42 || turns[1].Status != "running" {
		t.Fatalf("turns = %+v", turns)
	}

	// Verify WAL SQLite database opened read-only via file:...?immutable=1 works cleanly.
	dbPath := filepath.Join(dir, "state.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT, model TEXT, cwd TEXT, started_at REAL, ended_at REAL);
		CREATE TABLE async_delegations (delegation_id TEXT PRIMARY KEY, parent_session_id TEXT, origin_session TEXT, state TEXT, task_json TEXT, result_json TEXT, event_json TEXT, dispatched_at REAL, completed_at REAL, updated_at REAL);
		INSERT INTO async_delegations VALUES ('d1','s1','s1','completed','{"goal":"g1"}','{"summary":"ok"}',NULL,1700000000,1700000010,1700000010);`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_ = os.Chmod(dbPath, 0o444)

	roDB, err := sql.Open("sqlite", "file:"+dbPath+"?immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	rows, err := querySQLiteRows(roDB, "SELECT * FROM async_delegations ORDER BY dispatched_at")
	if err != nil || len(rows) != 1 || rows[0]["delegation_id"] != "d1" {
		t.Fatalf("immutable sqlite query failed: rows=%v err=%v", rows, err)
	}
}
