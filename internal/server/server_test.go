package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---- Mock Store & Helpers ----

type recordedQuery struct {
	sql  string
	args []any
}

type mockStore struct {
	mu       sync.Mutex
	queries  []recordedQuery
	execs    []recordedQuery
	queryFn  func(sql string, args []any) ([]map[string]any, error)
	execFn   func(sql string, args []any) error
	withTxFn func(fn func(tx Tx) error) error
}

func (m *mockStore) Pool() *pgxpool.Pool { return nil }

func (m *mockStore) QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	m.mu.Lock()
	m.queries = append(m.queries, recordedQuery{sql: sql, args: args})
	fn := m.queryFn
	m.mu.Unlock()
	if fn != nil {
		return fn(sql, args)
	}
	return []map[string]any{}, nil
}

func (m *mockStore) QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error) {
	rows, err := m.QueryRows(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func (m *mockStore) Exec(ctx context.Context, sql string, args ...any) error {
	m.mu.Lock()
	m.execs = append(m.execs, recordedQuery{sql: sql, args: args})
	fn := m.execFn
	m.mu.Unlock()
	if fn != nil {
		return fn(sql, args)
	}
	return nil
}

func (m *mockStore) WithTx(ctx context.Context, fn func(tx Tx) error) error {
	if m.withTxFn != nil {
		return m.withTxFn(fn)
	}
	return fn(&mockTx{store: m})
}

type mockTx struct {
	store *mockStore
}

func (t *mockTx) QueryRows(ctx context.Context, sql string, args ...any) ([]map[string]any, error) {
	return t.store.QueryRows(ctx, sql, args...)
}
func (t *mockTx) QueryRow(ctx context.Context, sql string, args ...any) (map[string]any, error) {
	return t.store.QueryRow(ctx, sql, args...)
}
func (t *mockTx) Exec(ctx context.Context, sql string, args ...any) error {
	return t.store.Exec(ctx, sql, args...)
}

type fakeSpendIx struct {
	rebuilt int
	risked  int
	derived int
}

func (f *fakeSpendIx) Stats() map[string]any                    { return map[string]any{"indexed": 5} }
func (f *fakeSpendIx) IntervalSeconds() int                     { return 10 }
func (f *fakeSpendIx) OverlapMinutes() int                      { return 30 }
func (f *fakeSpendIx) Rebuild(ctx context.Context) (int, error) { f.rebuilt++; return 42, nil }
func (f *fakeSpendIx) RecomputeRisk(ctx context.Context) (int, error) {
	f.risked++
	return 1, nil
}
func (f *fakeSpendIx) RecomputeDerived(ctx context.Context) (int, error) {
	f.derived++
	return 2, nil
}

type fakeSubIx struct {
	name string
}

func (f *fakeSubIx) Stats() map[string]any { return map[string]any{"ok": true, "name": f.name} }

func testConfig(litellmURL string) Config {
	return Config{
		ListenAddr:            "127.0.0.1:0",
		LiteLLMBase:           strings.TrimRight(litellmURL, "/"),
		LiteLLMAdminKey:       "test-admin-key",
		OrcaRouterAPIBase:     "https://api.orcarouter.ai/v1",
		OrcaRouterKeyRef:      "os.environ/ORCAROUTER_API_KEY",
		OrcaRouterCacheTTLSec: 600,
		ConsoleAPIToken:       "unit-secret",
		AdminUsers:            map[string]bool{"adminuser": true, "ops@example.com": true},
		IndexerEnabled:        true,
		ACPXSessionsDir:       "/acpx/sessions",
		ACPXCallersDir:        "/acpx/callers",
		ClaudeProjectsDir:     "/claude/projects",
		HermesDBPath:          "/hermes/state.db",
		ACPHost:               "test-host",
		DisplayTZ:             "Asia/Seoul",
		AnthropicKeyRef:       "os.environ/ANTHROPIC_API_KEY",
		GeminiKeyRef:          "os.environ/GEMINI_API_KEY",
	}
}

func doReq(t *testing.T, srv *Server, method, target string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var br io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			br = strings.NewReader(s)
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			br = bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(method, target, br)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func decodeBodyMap(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("unmarshal response (%d %s): %v", rr.Code, rr.Body.String(), err)
	}
	return m
}

// ---- MaskTest (from tests/test_main.py) ----

func TestMaskNamedSecretFields(t *testing.T) {
	out := Mask(map[string]any{
		"Authorization": "Bearer abcdefghijklmnop",
		"x-api-key":     "short",
		"model":         "gpt",
	}, "").(map[string]any)
	if out["Authorization"] != "Bearer…[가림 23자]" {
		t.Fatalf("Authorization = %v", out["Authorization"])
	}
	if out["x-api-key"] != "[가림 5자]" {
		t.Fatalf("x-api-key = %v", out["x-api-key"])
	}
	if out["model"] != "gpt" {
		t.Fatalf("model = %v", out["model"])
	}
}

func TestMaskWholeValueKey(t *testing.T) {
	key := "sk-" + strings.Repeat("A1b2C3d4", 4)
	want := fmt.Sprintf("sk-A1…[가림 %d자]", len(key))
	if got := Mask(key, ""); got != want {
		t.Fatalf("Mask(key) = %v, want %v", got, want)
	}
	if got := Mask("sk-...AbCd", ""); got != "sk-...AbCd" {
		t.Fatalf("Mask(pre-masked) = %v", got)
	}
}

func TestMaskKeyInsideText(t *testing.T) {
	key := "sk-" + strings.Repeat("A1b2C3d4", 4)
	text := fmt.Sprintf("export OPENAI_API_KEY=%s\ncurl -H 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345' https://h", key)
	out := Mask(map[string]any{"output": text, "list": []any{text}}, "").(map[string]any)
	vals := []string{out["output"].(string), out["list"].([]any)[0].(string)}
	for _, v := range vals {
		if strings.Contains(v, key) {
			t.Fatalf("unmasked sk key leaked: %s", v)
		}
		if strings.Contains(v, "abcdefghijklmnopqrstuvwxyz012345") {
			t.Fatalf("unmasked bearer leaked: %s", v)
		}
		if !strings.Contains(v, "export OPENAI_API_KEY=sk-A1…[가림") {
			t.Fatalf("expected masked export line in %s", v)
		}
		if !strings.Contains(v, "https://h") {
			t.Fatalf("expected trailing url preserved in %s", v)
		}
	}
}

func TestMaskOtherTokenShapes(t *testing.T) {
	ghp := "ghp_" + strings.Repeat("a", 36)
	gotGhp := MaskText("token " + ghp + " end")
	if strings.Contains(gotGhp, ghp) || !strings.Contains(gotGhp, "end") {
		t.Fatalf("MaskText(ghp) = %s", gotGhp)
	}
	pem := "-----BEGIN PRI" + "VATE KEY-----\nMIIEvQ\n-----END PRI" + "VATE KEY-----\nnext"
	gotPem := MaskText(pem)
	if strings.Contains(gotPem, "MIIEvQ") || !strings.Contains(gotPem, "next") {
		t.Fatalf("MaskText(pem) = %s", gotPem)
	}
	kv := MaskText("API_KEY=\"my_super_secret_token_value_1234\"")
	if strings.Contains(kv, "my_super_secret_token_value_1234") || !strings.Contains(kv, "[가림") {
		t.Fatalf("MaskText(kv) = %s", kv)
	}
	kvSuffix := MaskText("MASTER_KEY=another_secret_token_value_5678")
	if strings.Contains(kvSuffix, "another_secret_token_value_5678") {
		t.Fatalf("MaskText(MASTER_KEY) = %s", kvSuffix)
	}
}

func TestMaskOrdinaryTextAndJsonableDatetime(t *testing.T) {
	samples := []string{"task-sk-12", strings.Repeat("a", 64), "risk-level high", "https://example.com/a/b?c=d", "mask-token"}
	for _, s := range samples {
		if got := Mask(s, ""); got != s {
			t.Fatalf("ordinary text modified: %q -> %v", s, got)
		}
	}
	ts := time.Date(2026, 11, 14, 1, 2, 3, 0, time.UTC)
	got := Jsonable(map[string]any{"t": ts, "n": 1}).(map[string]any)
	if got["t"] != "2026-11-14T01:02:03+00:00" || got["n"] != 1 {
		t.Fatalf("Jsonable(datetime) = %#v", got)
	}
}

// ---- InputTest ----

func TestLikeEscapesWildcards(t *testing.T) {
	if got := Like(`50%_a\b`); got == nil || *got != `%50\%\_a\\b%` {
		t.Fatalf("Like = %v", got)
	}
	if got := Like(""); got != nil {
		t.Fatalf("Like(\"\") = %v", *got)
	}
}

func TestTimeWindowDefaultRangeAndErrors(t *testing.T) {
	h24 := 24.0
	t0, t1, err := TimeWindow(&h24, "", "")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if t1.Sub(t0) != 24*time.Hour {
		t.Fatalf("diff = %v", t1.Sub(t0))
	}
	if t1.Location() != time.UTC {
		t.Fatalf("location = %v", t1.Location())
	}

	t0, t1, err = TimeWindow(nil, "2026-11-01T00:00:00", "2026-11-02T00:00:00Z")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !t0.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !t1.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("got (%v, %v)", t0, t1)
	}

	t0, _, err = TimeWindow(nil, "2026-11-01T09:00:00+09:00", "")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !t0.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("tz normalize got %v", t0)
	}

	nan := 0.0
	nan = nan / nan
	badCases := []struct {
		h     float64
		start string
		end   string
	}{
		{nan, "", ""},
		{1e12, "", ""},
		{-1, "", ""},
		{24, "xx", ""},
		{24, "", "2026-13-40"},
	}
	for _, bc := range badCases {
		h := bc.h
		if _, _, apiErr := TimeWindow(&h, bc.start, bc.end); apiErr == nil || apiErr.Status != 400 {
			t.Fatalf("expected 400 for %+v, got %v", bc, apiErr)
		}
	}
}

func TestBucketHelpers(t *testing.T) {
	if got := BucketOf(48); got != "hour" {
		t.Fatalf("BucketOf(48) = %s", got)
	}
	if got := BucketOf(49); got != "day" {
		t.Fatalf("BucketOf(49) = %s", got)
	}
	if got := BucketSQL(`"startTime"`, "day", true); got != `date_trunc('day', ("startTime" AT TIME ZONE 'UTC'), @tz)` {
		t.Fatalf("BucketSQL day naive = %s", got)
	}
	if got := BucketSQL("t.called_at", "hour", false); got != "date_trunc('hour', t.called_at)" {
		t.Fatalf("BucketSQL hour = %s", got)
	}
}

// ---- AdminTest ----

func TestAdminExactMatchAndRequireAdmin(t *testing.T) {
	srv := NewServer(testConfig("http://127.0.0.1:1"), &mockStore{}, "Asia/Seoul", nil, nil, nil)
	makeReq := func(hdrs map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/me", nil)
		for k, v := range hdrs {
			r.Header.Set(k, v)
		}
		return r
	}

	sec := "unit-secret"
	if !srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-Preferred-Username": "adminuser", "X-Edge-Console-Secret": sec})) {
		t.Fatal("adminuser with secret should be admin")
	}
	if !srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-Email": "ops@example.com", "X-Edge-Console-Secret": sec})) {
		t.Fatal("ops email with secret should be admin")
	}
	if !srv.IsAdmin(makeReq(map[string]string{"Authorization": "Bearer " + sec})) {
		t.Fatal("bearer token should be admin")
	}
	if srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-Preferred-Username": "adminuser"})) {
		t.Fatal("missing edge secret must not be admin")
	}
	if srv.IsAdmin(makeReq(nil)) {
		t.Fatal("empty headers must not be admin")
	}
	if srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-Preferred-Username": "guest", "X-Forwarded-Email": "guest@example.com", "X-Edge-Console-Secret": sec})) {
		t.Fatal("guest must not be admin")
	}
	if srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-Preferred-Username": "guest", "X-Forwarded-Email": "adminuser@evil.example", "X-Edge-Console-Secret": sec})) {
		t.Fatal("prefix match must not grant admin")
	}
	if srv.IsAdmin(makeReq(map[string]string{"X-Forwarded-User": "ops@evil.example", "X-Edge-Console-Secret": sec})) {
		t.Fatal("wrong domain must not grant admin")
	}

	who, apiErr := srv.RequireAdmin(makeReq(map[string]string{"X-Forwarded-Preferred-Username": "adminuser", "X-Edge-Console-Secret": sec}))
	if apiErr != nil || who != "adminuser" {
		t.Fatalf("RequireAdmin = (%q, %v)", who, apiErr)
	}
	_, apiErr = srv.RequireAdmin(makeReq(map[string]string{"X-Forwarded-User": "guest", "X-Edge-Console-Secret": sec}))
	if apiErr == nil || apiErr.Status != 403 {
		t.Fatalf("expected 403, got %v", apiErr)
	}
}

// ---- BodyCheckTest ----

func TestBodyChecks(t *testing.T) {
	if err := checkRuleBody(map[string]any{"name": "n", "pattern": `\brm\s`, "severity": "high", "enabled": true, "note": nil}); err != nil {
		t.Fatalf("valid rule failed: %v", err)
	}
	if err := checkRuleBody(map[string]any{"enabled": false}); err != nil {
		t.Fatalf("enabled toggle failed: %v", err)
	}
	badRules := []map[string]any{
		{"pattern": "("},
		{"pattern": 3},
		{"severity": "urgent"},
		{"enabled": "yes"},
		{"name": []any{"a"}},
	}
	for _, b := range badRules {
		if err := checkRuleBody(b); err == nil || err.Status != 400 {
			t.Fatalf("expected 400 for rule %#v, got %v", b, err)
		}
	}

	if err := checkCategoryBody(map[string]any{"priority": 10, "pattern": "(a|b)", "category": "shell", "label": "셸", "kind": "tool", "enabled": true}); err != nil {
		t.Fatalf("valid category failed: %v", err)
	}
	badCats := []map[string]any{
		{"pattern": "[a"},
		{"kind": "robot"},
		{"priority": "10"},
		{"priority": true},
		{"label": 1},
		{"enabled": 1},
	}
	for _, b := range badCats {
		if err := checkCategoryBody(b); err == nil || err.Status != 400 {
			t.Fatalf("expected 400 for cat %#v, got %v", b, err)
		}
	}

	sid, prompt, err := checkInterveneBody(map[string]any{"session_id": "s1", "prompt": "추가 검증 진행", "role": "qa", "node_id": "ch1"})
	if err != nil || sid != "s1" || prompt != "추가 검증 진행" {
		t.Fatalf("valid intervene failed: %q %q %v", sid, prompt, err)
	}
	badInterv := []map[string]any{
		{"session_id": "", "prompt": "x"},
		{"session_id": "s1", "prompt": "  "},
		{"session_id": 123, "prompt": "x"},
		{"session_id": "s1", "prompt": []any{"x"}},
	}
	for _, b := range badInterv {
		if _, _, err := checkInterveneBody(b); err == nil || err.Status != 400 {
			t.Fatalf("expected 400 for intervene %#v, got %v", b, err)
		}
	}
}

// ---- OrcaRouterCatalogTest ----

func TestOrcaRouterParseAndCache(t *testing.T) {
	m1 := parseOrcaRouterModel(map[string]any{
		"id":                    "deepseek/deepseek-v4.1-flash-free",
		"name":                  "DeepSeek V4.1 Flash (Free)",
		"context_length":        1000000,
		"max_completion_tokens": 384000,
		"pricing":               map[string]any{"prompt": "0.0", "completion": "0.0", "prompt_per_million": "0.0", "completion_per_million": "0.0"},
	})
	if m1["provider"] != "deepseek" || m1["model_slug"] != "deepseek-v4.1-flash-free" || m1["is_free"] != true {
		t.Fatalf("m1 = %#v", m1)
	}
	if *m1["context_length"].(*int) != 1000000 || *m1["max_completion_tokens"].(*int) != 384000 {
		t.Fatalf("m1 limits = %#v", m1)
	}

	m2 := parseOrcaRouterModel(map[string]any{"id": "orcarouter/free", "owned_by": "orcarouter"})
	if m2["is_free"] != true || m2["provider"] != "orcarouter" {
		t.Fatalf("m2 = %#v", m2)
	}

	m3 := parseOrcaRouterModel(map[string]any{
		"id":       "gpt-5.6-luna",
		"owned_by": "OpenAI",
		"pricing":  map[string]any{"prompt": "0.000001", "completion": "0.000002"},
	})
	if m3["provider"] != "openai" || m3["model_slug"] != "gpt-5.6-luna" || m3["is_free"] != false {
		t.Fatalf("m3 = %#v", m3)
	}
	if *m3["prompt_per_million"].(*float64) != 1.0 || *m3["completion_per_million"].(*float64) != 2.0 {
		t.Fatalf("m3 pricing = %#v", m3)
	}

	// Cache hit skips remote
	now := time.Now().UTC()
	cachedRows := []map[string]any{{
		"full_id": "orcarouter/free", "provider": "orcarouter", "model_slug": "free",
		"display_name": "orcarouter/free", "is_free": true, "fetched_at": now,
	}}
	st1 := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if strings.Contains(sql, "count(*)") {
				return []map[string]any{{"latest": now, "cnt": int64(1)}}, nil
			}
			return cachedRows, nil
		},
	}
	srv := NewServer(testConfig("http://127.0.0.1:1"), st1, "Asia/Seoul", nil, nil, nil)
	remoteCalled := 0
	srv.fetchRemoteCatalog = func(ctx context.Context) ([]map[string]any, error) {
		remoteCalled++
		return nil, errors.New("should not call")
	}
	out, err := srv.fetchOrcaRouterCatalog(context.Background(), false)
	if err != nil {
		t.Fatalf("cache hit error: %v", err)
	}
	if remoteCalled != 0 || out["stale"] != false {
		t.Fatalf("unexpected remoteCalled=%d stale=%v", remoteCalled, out["stale"])
	}
	provs := out["providers"].([]map[string]any)
	if len(provs) != 1 || provs[0]["provider"] != "orcarouter" || provs[0]["free_count"] != 1 {
		t.Fatalf("providers = %#v", provs)
	}

	// Stale fallback on remote error
	old := now.Add(-2 * time.Hour)
	st2 := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if strings.Contains(sql, "count(*)") {
				return []map[string]any{{"latest": old, "cnt": int64(1)}}, nil
			}
			return cachedRows, nil
		},
	}
	srv2 := NewServer(testConfig("http://127.0.0.1:1"), st2, "Asia/Seoul", nil, nil, nil)
	srv2.fetchRemoteCatalog = func(ctx context.Context) ([]map[string]any, error) {
		return nil, errors.New("timeout")
	}
	out2, err := srv2.fetchOrcaRouterCatalog(context.Background(), false)
	if err != nil || out2["stale"] != true {
		t.Fatalf("stale fallback = (%#v, %v)", out2, err)
	}
	warnPtr, _ := out2["warning"].(*string)
	if warnPtr == nil || !strings.Contains(*warnPtr, "timeout") {
		t.Fatalf("warning = %#v", out2["warning"])
	}

	// Force refresh upserts + deletes removed in transaction
	parsed := []map[string]any{parseOrcaRouterModel(map[string]any{"id": "orcarouter/free"})}
	txCommitted := false
	st3 := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if strings.Contains(sql, "count(*)") {
				return []map[string]any{{"latest": nil, "cnt": int64(0)}}, nil
			}
			return cachedRows, nil
		},
	}
	st3.withTxFn = func(fn func(tx Tx) error) error {
		err := fn(&mockTx{store: st3})
		if err == nil {
			txCommitted = true
		}
		return err
	}
	srv3 := NewServer(testConfig("http://127.0.0.1:1"), st3, "Asia/Seoul", nil, nil, nil)
	srv3.fetchRemoteCatalog = func(ctx context.Context) ([]map[string]any, error) {
		return parsed, nil
	}
	out3, err := srv3.fetchOrcaRouterCatalog(context.Background(), true)
	if err != nil || out3["stale"] != false || !txCommitted {
		t.Fatalf("force refresh failed: out=%#v err=%v committed=%v", out3, err, txCommitted)
	}
	if len(st3.execs) != 2 {
		t.Fatalf("expected 2 execs (1 upsert + 1 delete), got %d", len(st3.execs))
	}
}

// ---- OrcaRouterModelApiTest ----

func sampleLiteLLMAndSourcesServer(t *testing.T, onReq func(method, path string, body map[string]any) (int, any)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			if len(bytes.TrimSpace(b)) > 0 {
				_ = json.Unmarshal(b, &body)
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/model/info" {
			writeJSON(w, 200, map[string]any{
				"data": []any{
					map[string]any{
						"model_name": "orca",
						"litellm_params": map[string]any{
							"model": "openai/orcarouter/free", "api_base": "https://api.orcarouter.ai/v1",
							"merge_reasoning_content_in_choices": false,
						},
						"model_info": map[string]any{"id": "id-orca-1", "litellm_provider": "openai"},
					},
					map[string]any{
						"model_name":     "claude-sonnet",
						"litellm_params": map[string]any{"model": "anthropic/claude-sonnet"},
						"model_info":     map[string]any{"id": "id-claude-1", "litellm_provider": "anthropic"},
					},
					map[string]any{
						"model_name":     "cybersc",
						"litellm_params": map[string]any{"model": "openai/thinkingmachines/inkling-2-mini", "api_base": "https://api.orcarouter.ai/v1", "reasoning_effort": "high"},
						"model_info":     map[string]any{"id": "id-cyber-1", "mode": "chat", "litellm_provider": "openai"},
					},
					map[string]any{
						"model_name":     "deepseek-v4.1-flash",
						"litellm_params": map[string]any{"model": "openai/deepseek/deepseek-v4.1-flash", "api_base": "https://api.orcarouter.ai/v1"},
						"model_info":     map[string]any{"id": "id-ds-1", "mode": "chat", "litellm_provider": "openai"},
					},
				},
			})
			return
		}
		if onReq != nil {
			code, resp := onReq(r.Method, r.URL.RequestURI(), body)
			if code != 0 {
				writeJSON(w, code, resp)
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	}))
}

func defaultMockSourcesAndCat(sql string) ([]map[string]any, bool) {
	if strings.Contains(sql, "FROM console.model_source") {
		return []map[string]any{
			{"id": "orca-router", "name": "Orca Router", "kind": "router", "match_api_base": `orcarouter\.ai`},
			{"id": "claude-api", "name": "Claude API", "kind": "cloud_api", "match_provider": `anthropic`},
			{"id": "google-gemini", "name": "Google Gemini API", "kind": "cloud_api", "match_provider": `gemini`},
		}, true
	}
	if strings.Contains(sql, "FROM console.orcarouter_catalog") {
		if strings.Contains(sql, "count(*)") {
			return []map[string]any{{"latest": time.Now().UTC(), "cnt": int64(1)}}, true
		}
		if strings.Contains(sql, "SELECT 1 AS ok") {
			return []map[string]any{{"ok": 1}}, true
		}
		if strings.Contains(sql, "WHERE full_id = $1") {
			return []map[string]any{{
				"full_id":               "deepseek/deepseek-v4.1-flash-free",
				"provider":              "deepseek",
				"model_slug":            "deepseek-v4.1-flash-free",
				"display_name":          "DeepSeek V4.1 Flash (Free)",
				"context_length":        int64(1000000),
				"max_completion_tokens": int64(384000),
				"prompt_cost":           0.0,
				"completion_cost":       0.0,
				"is_free":               true,
			}}, true
		}
		return []map[string]any{{
			"full_id":               "deepseek/deepseek-v4.1-flash",
			"provider":              "deepseek",
			"model_slug":            "deepseek-v4.1-flash",
			"display_name":          "DeepSeek V4.1 Flash",
			"context_length":        int64(1000000),
			"max_completion_tokens": int64(65536),
			"prompt_cost":           1.5e-7,
			"completion_cost":       6e-7,
			"is_free":               false,
			"fetched_at":            time.Now().UTC(),
		}}, true
	}
	return nil, false
}

func TestSourceModelCRUDContracts(t *testing.T) {
	type lcall struct {
		method string
		path   string
		body   map[string]any
	}
	var lcalls []lcall
	allowCatalogLookup := true

	lsrv := sampleLiteLLMAndSourcesServer(t, func(method, path string, body map[string]any) (int, any) {
		lcalls = append(lcalls, lcall{method, path, body})
		if path == "/model/new" {
			return 200, map[string]any{"model_info": map[string]any{"id": "new-uuid-1"}}
		}
		if path == "/model/id-orca-1/update" {
			return 200, map[string]any{
				"model_info":     map[string]any{"id": "id-orca-1"},
				"litellm_params": map[string]any{"api_key": "os.environ/ORCAROUTER_API_KEY"},
			}
		}
		return 200, map[string]any{"message": "deleted"}
	})
	defer lsrv.Close()

	st := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if strings.Contains(sql, "WHERE full_id = $1") && !allowCatalogLookup {
				return []map[string]any{}, nil
			}
			if rows, ok := defaultMockSourcesAndCat(sql); ok {
				return rows, nil
			}
			return []map[string]any{}, nil
		},
	}
	srv := NewServer(testConfig(lsrv.URL), st, "Asia/Seoul", nil, nil, nil)
	adminHdr := map[string]string{"Authorization": "Bearer unit-secret"}
	userHdr := map[string]string{"X-Edge-Console-Secret": "unit-secret", "X-Forwarded-User": "guest"}

	// PATCH requires admin
	if rr := doReq(t, srv, http.MethodPatch, "/api/sources/models/id-orca-1", map[string]any{"full_id": "orcarouter/free"}, userHdr); rr.Code != 403 {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
	// PATCH blocks non-orca source
	if rr := doReq(t, srv, http.MethodPatch, "/api/sources/models/id-claude-1", map[string]any{"full_id": "deepseek/deepseek-v4.1-flash-free"}, adminHdr); rr.Code != 400 {
		t.Fatalf("expected 400 for non-orca, got %d", rr.Code)
	}
	// PATCH rejects unknown catalog id
	allowCatalogLookup = false
	if rr := doReq(t, srv, http.MethodPatch, "/api/sources/models/id-orca-1", map[string]any{"full_id": "nope/missing"}, adminHdr); rr.Code != 400 {
		t.Fatalf("expected 400 for unknown catalog id, got %d", rr.Code)
	}
	allowCatalogLookup = true

	// Valid PATCH updates litellm and audits without api_key
	lcalls = nil
	st.execs = nil
	rr := doReq(t, srv, http.MethodPatch, "/api/sources/models/id-orca-1", map[string]any{"full_id": "deepseek/deepseek-v4.1-flash-free"}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("PATCH status=%d body=%s", rr.Code, rr.Body.String())
	}
	res := decodeBodyMap(t, rr)
	if res["ok"] != true || res["upstream"] != "openai/deepseek/deepseek-v4.1-flash-free" {
		t.Fatalf("unexpected PATCH res: %#v", res)
	}
	if len(lcalls) != 1 || lcalls[0].method != "PATCH" || lcalls[0].path != "/model/id-orca-1/update" {
		t.Fatalf("unexpected litellm calls: %#v", lcalls)
	}
	if len(st.execs) != 1 || st.execs[0].args[1] != "model.repoint" {
		t.Fatalf("expected model.repoint audit, got %#v", st.execs)
	}
	if strings.Contains(fmt.Sprint(st.execs[0].args[4]), "api_key") || strings.Contains(fmt.Sprint(st.execs[0].args[5]), "api_key") {
		t.Fatalf("api_key leaked into audit log: %#v", st.execs[0].args)
	}

	// POST validates alias regex & duplicate & creates
	if rr := doReq(t, srv, http.MethodPost, "/api/sources/models", map[string]any{"model_name": "-bad alias", "full_id": "deepseek/deepseek-v4.1-flash-free"}, adminHdr); rr.Code != 400 {
		t.Fatalf("expected 400 bad alias, got %d", rr.Code)
	}
	if rr := doReq(t, srv, http.MethodPost, "/api/sources/models", map[string]any{"model_name": "orca", "full_id": "deepseek/deepseek-v4.1-flash-free"}, adminHdr); rr.Code != 409 {
		t.Fatalf("expected 409 duplicate alias, got %d", rr.Code)
	}
	lcalls = nil
	rr = doReq(t, srv, http.MethodPost, "/api/sources/models", map[string]any{"model_name": "slot-A", "full_id": "deepseek/deepseek-v4.1-flash-free"}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("POST status=%d body=%s", rr.Code, rr.Body.String())
	}
	postRes := decodeBodyMap(t, rr)
	if postRes["model_id"] != "new-uuid-1" || postRes["model_name"] != "slot-A" {
		t.Fatalf("unexpected POST res: %#v", postRes)
	}

	// DELETE blocks non-orca and deletes orca
	if rr := doReq(t, srv, http.MethodDelete, "/api/sources/models/id-claude-1", nil, adminHdr); rr.Code != 400 {
		t.Fatalf("expected 400 non-orca delete, got %d", rr.Code)
	}
	lcalls = nil
	rr = doReq(t, srv, http.MethodDelete, "/api/sources/models/id-orca-1", nil, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("DELETE status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(lcalls) != 1 || lcalls[0].method != "POST" || lcalls[0].path != "/model/delete" || lcalls[0].body["id"] != "id-orca-1" {
		t.Fatalf("unexpected delete calls: %#v", lcalls)
	}
}

// ---- AliasCrudTest ----

func TestCleanModelAndInferVendor(t *testing.T) {
	if got := cleanModelID("openai/thinkingmachines/inkling-2-mini"); got != "thinkingmachines/inkling-2-mini" {
		t.Fatalf("cleanModelID 1 = %q", got)
	}
	if got := cleanModelID("hosted_vllm/Qwen3.8-27B"); got != "Qwen3.8-27B" {
		t.Fatalf("cleanModelID 2 = %q", got)
	}
	if got := cleanModelID("anthropic/claude-opus-5-5"); got != "anthropic/claude-opus-5-5" {
		t.Fatalf("cleanModelID 3 = %q", got)
	}

	cases := [][2]string{
		{"openai/deepseek/deepseek-v4.1-flash", "deepseek"},
		{"hosted_vllm/Qwen3.8-27B", "qwen"},
		{"openai/thinkingmachines/inkling-2-mini", "thinkingmachines"},
		{"hosted_vllm/bge-reranker-v2-m3", "baai"},
		{"gemini/gemini-3.5-flash", "google"},
		{"gemini/gemma-4-31b-it", "google"},
	}
	for _, c := range cases {
		if got := inferVendor(c[0], ""); got != c[1] {
			t.Fatalf("inferVendor(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

func TestAliasDeploymentExtractionAndFallbacks(t *testing.T) {
	srv := NewServer(testConfig("http://127.0.0.1:1"), &mockStore{}, "Asia/Seoul", nil, nil, nil)
	catalog := map[string]any{
		"sources": []map[string]any{
			{"id": "orca-router", "name": "Orca Router", "kind": "router"},
			{"id": "google-gemini", "name": "Google Gemini API", "kind": "cloud_api"},
		},
		"models": []map[string]any{
			{
				"catalog_id": "orca-router::openai/deepseek/deepseek-v4.1-flash",
				"source_id":  "orca-router", "source_name": "Orca Router", "source_kind": "router",
				"vendor": "deepseek", "vendor_label": "DeepSeek (딥시크)",
				"full_id": "deepseek/deepseek-v4.1-flash", "model_slug": "deepseek-v4.1-flash",
				"display_name": "DeepSeek V4.1 Flash", "upstream": "openai/deepseek/deepseek-v4.1-flash",
				"api_base": srv.cfg.OrcaRouterAPIBase, "mode": "chat",
				"context_length": 1000000, "max_completion_tokens": 65536,
				"prompt_cost": 1.5e-7, "completion_cost": 6e-7, "is_free": false,
			},
			{
				"catalog_id": "google-gemini::gemini/gemini-3.5-flash",
				"source_id":  "google-gemini", "source_name": "Google Gemini API", "source_kind": "cloud_api",
				"vendor": "google", "vendor_label": "Google (Gemini)",
				"full_id": "gemini/gemini-3.5-flash", "model_slug": "gemini-3.5-flash",
				"display_name": "Gemini 3.5 Flash", "upstream": "gemini/gemini-3.5-flash",
				"api_base": nil, "mode": "chat",
				"context_length": 1048576, "max_completion_tokens": 65536,
			},
		},
	}

	alias, lp, mi, apiErr := srv.buildAliasDeployment(map[string]any{
		"alias":      "gemini-custom",
		"catalog_id": "google-gemini::gemini/gemini-3.5-flash",
		"reasoning": map[string]any{
			"effort": "high", "thinking_type": "enabled", "thinking_budget": 8192,
			"enable_thinking": false, "merge_reasoning": true,
		},
		"params": map[string]any{
			"temperature": 0.3, "top_p": 0.9, "max_tokens": 4096, "timeout": 90,
			"drop_params": true, "extra_body": map[string]any{"top_k": 20},
		},
		"description": "제미나이 고속 테스트",
	}, catalog, nil, "")
	if apiErr != nil {
		t.Fatalf("buildAliasDeployment err: %v", apiErr)
	}
	if alias != "gemini-custom" || lp["model"] != "gemini/gemini-3.5-flash" || lp["api_key"] != srv.cfg.GeminiKeyRef {
		t.Fatalf("unexpected alias/lp: %s %#v", alias, lp)
	}
	if lp["reasoning_effort"] != "high" || lp["merge_reasoning_content_in_choices"] != true || mi["description"] != "제미나이 고속 테스트" {
		t.Fatalf("unexpected reasoning/desc: %#v %#v", lp, mi)
	}
	th := lp["thinking"].(map[string]any)
	if th["type"] != "enabled" || th["budget_tokens"] != 8192 {
		t.Fatalf("thinking = %#v", th)
	}
	eb := lp["extra_body"].(map[string]any)
	ctk := eb["chat_template_kwargs"].(map[string]any)
	if eb["top_k"] != 20 || ctk["enable_thinking"] != false {
		t.Fatalf("extra_body = %#v", eb)
	}

	rec := extractAliasRecord(
		map[string]any{
			"model_name": "gemini-off", "_source": "google-gemini",
			"litellm_params": map[string]any{
				"model": "gemini/gemini-3.5-flash", "reasoning_effort": "low", "temperature": 0.2,
				"extra_body": map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}, "top_k": 32},
			},
			"model_info": map[string]any{"id": "id-g1", "mode": "chat", "description": "메모"},
		},
		map[string]map[string]any{"google-gemini": {"name": "Google Gemini API", "kind": "cloud_api"}},
		map[string]map[string][]string{"gemini-off": {"general": {"deepseek-v4.1-flash"}, "context_window": {}, "content_policy": {}}},
		nil, nil,
	)
	if rec["vendor"] != "google" {
		t.Fatalf("vendor = %v", rec["vendor"])
	}
	rMap := rec["reasoning"].(map[string]any)
	if rMap["effort"] != "low" || rMap["enable_thinking"] != false {
		t.Fatalf("reasoning = %#v", rMap)
	}
	pMap := rec["params"].(map[string]any)
	pEB := pMap["extra_body"].(map[string]any)
	if len(pEB) != 1 || pEB["top_k"] != 32 {
		t.Fatalf("params.extra_body = %#v", pEB)
	}

	fbOut, fbErr := validateFallbacksInput(map[string]any{
		"general": []any{"cybersc", "deepseek-v4.1-flash", "deepseek-v4.1-flash", ""},
	}, "cybersc")
	if fbErr != nil || len(fbOut["general"]) != 1 || fbOut["general"][0] != "deepseek-v4.1-flash" {
		t.Fatalf("validateFallbacksInput = (%#v, %v)", fbOut, fbErr)
	}

	// Partial model swap preserves existing reasoning_effort
	_, lp2, _, err2 := srv.buildAliasDeployment(
		map[string]any{"catalog_id": "orca-router::openai/deepseek/deepseek-v4.1-flash"},
		catalog,
		map[string]any{
			"model_name":     "cybersc",
			"_source":        "orca-router",
			"litellm_params": map[string]any{"model": "openai/thinkingmachines/inkling-2-mini", "reasoning_effort": "high"},
			"model_info":     map[string]any{"id": "id-cyber-1", "mode": "chat"},
		},
		"id-cyber-1",
	)
	if err2 != nil || lp2["model"] != "openai/deepseek/deepseek-v4.1-flash" || lp2["reasoning_effort"] != "high" {
		t.Fatalf("partial swap failed: %#v %v", lp2, err2)
	}
}

func TestAliasCreateDeleteAndFallbackFastPathHTTP(t *testing.T) {
	type callRec struct {
		method string
		path   string
		body   map[string]any
	}
	var calls []callRec
	lsrv := sampleLiteLLMAndSourcesServer(t, func(method, path string, body map[string]any) (int, any) {
		calls = append(calls, callRec{method, path, body})
		if path == "/router/settings" {
			return 200, map[string]any{
				"current_values": map[string]any{
					"fallbacks": []any{map[string]any{"cybersc": []any{"deepseek-v4.1-flash"}}},
				},
			}
		}
		if path == "/model/new" {
			return 200, map[string]any{"model_info": map[string]any{"id": "new-alias-id"}}
		}
		return 200, map[string]any{"ok": true}
	})
	defer lsrv.Close()

	st := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if rows, ok := defaultMockSourcesAndCat(sql); ok {
				return rows, nil
			}
			return []map[string]any{}, nil
		},
	}
	srv := NewServer(testConfig(lsrv.URL), st, "Asia/Seoul", nil, nil, nil)
	adminHdr := map[string]string{"X-Forwarded-Preferred-Username": "adminuser", "X-Edge-Console-Secret": "unit-secret"}
	userHdr := map[string]string{"X-Forwarded-Preferred-Username": "guest", "X-Edge-Console-Secret": "unit-secret"}

	// Non-admin rejected
	if rr := doReq(t, srv, http.MethodPost, "/api/aliases", map[string]any{
		"alias": "x", "catalog_id": "orca-router::openai/deepseek/deepseek-v4.1-flash",
	}, userHdr); rr.Code != 403 {
		t.Fatalf("expected 403, got %d", rr.Code)
	}

	// Alias create syncs /model/new + /fallback
	calls = nil
	rr := doReq(t, srv, http.MethodPost, "/api/aliases", map[string]any{
		"alias":      "my-fast",
		"catalog_id": "orca-router::openai/deepseek/deepseek-v4.1-flash",
		"reasoning":  map[string]any{"effort": "medium"},
		"fallbacks":  map[string]any{"general": []string{"deepseek-v4.1-flash"}},
	}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("alias create failed: %d %s", rr.Code, rr.Body.String())
	}
	res := decodeBodyMap(t, rr)
	if res["ok"] != true || res["alias"] != "my-fast" {
		t.Fatalf("unexpected res: %#v", res)
	}
	if len(calls) != 2 || calls[0].method != "POST" || calls[0].path != "/model/new" || calls[1].method != "POST" || calls[1].path != "/fallback" {
		t.Fatalf("unexpected calls: %#v", calls)
	}

	// Fallbacks-only PATCH skips /model/update
	calls = nil
	rr = doReq(t, srv, http.MethodPatch, "/api/aliases/id-cyber-1", map[string]any{
		"fallbacks": map[string]any{"general": []string{"deepseek-v4.1-flash"}},
	}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("fallbacks fast path failed: %d %s", rr.Code, rr.Body.String())
	}
	var fallbackCalls int
	for _, c := range calls {
		if strings.Contains(c.path, "/model/update") {
			t.Fatalf("fallback-only PATCH must not call /model/update: %#v", calls)
		}
		if c.method == "POST" && c.path == "/fallback" {
			fallbackCalls++
		}
	}
	if fallbackCalls != 1 {
		t.Fatalf("expected 1 POST /fallback, got %#v", calls)
	}

	// Alias DELETE removes fallback too
	calls = nil
	rr = doReq(t, srv, http.MethodDelete, "/api/aliases/id-cyber-1", nil, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("alias delete failed: %d %s", rr.Code, rr.Body.String())
	}
	var sawDeleteModel, sawDeleteFB bool
	for _, c := range calls {
		if c.method == "POST" && c.path == "/model/delete" {
			sawDeleteModel = true
		}
		if c.method == "DELETE" && c.path == "/fallback/cybersc?fallback_type=general" {
			sawDeleteFB = true
		}
	}
	if !sawDeleteModel || !sawDeleteFB {
		t.Fatalf("expected delete model and delete fallback, got %#v", calls)
	}
}

// ---- HTTP Middleware, Auth, Static & Core Route Integration Tests ----

func TestMiddlewareAuthCSRFHeadersAndStatic(t *testing.T) {
	now := time.Now().UTC()
	st := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if strings.Contains(sql, "console.indexer_state") {
				return []map[string]any{{
					"name":        "spendlogs",
					"last_run_at": now,
					"lag_seconds": 1.5,
					"newest_log":  now,
					"watermark":   now,
				}}, nil
			}
			return []map[string]any{}, nil
		},
	}
	srv := NewServer(testConfig("http://127.0.0.1:1"), st, "Asia/Seoul", &fakeSpendIx{}, &fakeSubIx{"acp"}, &fakeSubIx{"orch"})

	// Protected routes reject unauthenticated requests with 401
	for _, p := range []string{"/api/me", "/api/overview", "/docs", "/redoc", "/openapi.json"} {
		rr := doReq(t, srv, http.MethodGet, p, nil, nil)
		if rr.Code != 401 {
			t.Fatalf("%s unauth status=%d", p, rr.Code)
		}
		if rr.Header().Get("WWW-Authenticate") != `Bearer realm="agent-console"` {
			t.Fatalf("%s missing WWW-Authenticate", p)
		}
	}

	// /api/health unauth returns minimal {ok:true} while authed returns db + indexer details
	rr := doReq(t, srv, http.MethodGet, "/api/health", nil, nil)
	if rr.Code != 200 {
		t.Fatalf("/api/health unauth=%d %s", rr.Code, rr.Body.String())
	}
	m := decodeBodyMap(t, rr)
	if m["ok"] != true || m["db"] != nil {
		t.Fatalf("unauth /api/health leaked fields: %#v", m)
	}
	rr = doReq(t, srv, http.MethodGet, "/api/health", nil, map[string]string{"Authorization": "Bearer unit-secret"})
	if rr.Code != 200 {
		t.Fatalf("/api/health auth=%d", rr.Code)
	}
	m = decodeBodyMap(t, rr)
	if m["ok"] != true || m["db"] != true || m["indexer"] == nil {
		t.Fatalf("authed /api/health = %#v", m)
	}
	if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("API headers mismatch: %#v", rr.Header())
	}

	// Cross-site mutating request rejected with 403
	rr = doReq(t, srv, http.MethodPost, "/api/keys", map[string]any{"key_alias": "k1"}, map[string]string{
		"Authorization":  "Bearer unit-secret",
		"Sec-Fetch-Site": "cross-site",
	})
	if rr.Code != 403 {
		t.Fatalf("cross-site POST expected 403, got %d", rr.Code)
	}

	// Root & static embedded files + security headers + directory listing blocked
	rr = doReq(t, srv, http.MethodGet, "/", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "Agent Console") {
		t.Fatalf("GET / = %d", rr.Code)
	}
	if rr.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(rr.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("HTML headers mismatch: %#v", rr.Header())
	}
	for _, asset := range []string{"/static/app.js", "/static/style.css", "/static/logos/anthropic.svg"} {
		rr = doReq(t, srv, http.MethodGet, asset, nil, nil)
		if rr.Code != 200 || rr.Body.Len() == 0 {
			t.Fatalf("GET %s failed: %d len=%d", asset, rr.Code, rr.Body.Len())
		}
	}
	for _, dirPath := range []string{"/static/", "/static/logos/"} {
		rr = doReq(t, srv, http.MethodGet, dirPath, nil, nil)
		if rr.Code != 404 {
			t.Fatalf("directory %s should return 404, got %d", dirPath, rr.Code)
		}
	}
}

func TestRepresentativeEndpointsAndLiveHTTP(t *testing.T) {
	now := time.Now().UTC()
	var lserver *httptest.Server
	lserver = sampleLiteLLMAndSourcesServer(t, func(method, path string, body map[string]any) (int, any) {
		switch {
		case path == "/key/generate":
			return 200, map[string]any{"key": "sk-new-secret-key-0123456789abcdef", "token": "tok-1"}
		case path == "/key/block":
			return 200, map[string]any{"blocked": true}
		case path == "/health/readiness":
			return 200, map[string]any{"status": "connected"}
		case path == "/router/settings":
			return 200, map[string]any{"current_values": map[string]any{"fallbacks": []any{}}}
		default:
			return 200, map[string]any{"ok": true}
		}
	})
	defer lserver.Close()

	spendIx := &fakeSpendIx{}
	st := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if rows, ok := defaultMockSourcesAndCat(sql); ok {
				return rows, nil
			}
			switch {
			case strings.Contains(sql, "console.indexer_state"):
				return []map[string]any{{"name": "spendlogs", "last_run_at": now, "lag_seconds": 1.0, "newest_log": now, "watermark": now}}, nil
			case strings.Contains(sql, "array_agg(DISTINCT metadata->>'user_api_key_alias')"):
				return []map[string]any{{"aliases": []any{"b", "a"}, "models": []any{"m1"}, "call_types": []any{"chat"}, "tools": []any{"bash"}}}, nil
			case strings.Contains(sql, "FROM console.tool_call t LEFT JOIN console.tool_output") && strings.Contains(sql, "WHERE t.fmt=$1"):
				return []map[string]any{{
					"fmt": "responses", "call_id": "c1", "command": "cat ~/.config/app/token",
					"arguments_raw": `{"cmd":"cat ~/.config/app/token"}`, "output": "secret_value_should_redact",
					"risk_rules": []any{int64(1)},
				}}, nil
			case strings.Contains(sql, "FROM console.acp_turn"):
				return []map[string]any{{"host": "test-host", "record_id": "r1", "request_id": "req1", "at": now.Add(-time.Minute)}}, nil
			case strings.Contains(sql, "FROM console.acp_invocation"):
				return []map[string]any{{"host": "test-host", "record_id": "", "request_id": "exec1", "at": now}}, nil
			case strings.Contains(sql, "FROM console.orch_node"):
				return []map[string]any{{"host": "test-host", "session_id": "os1", "node_id": "ch1", "label": "ch1", "transcript_path": ""}}, nil
			case strings.Contains(sql, "FROM console.orch_session"):
				return []map[string]any{{"host": "test-host", "session_id": "os1", "agent": "claude", "node_count": int64(1)}}, nil
			case strings.Contains(sql, "INSERT INTO console.risk_rule"), strings.Contains(sql, "INSERT INTO console.tool_category"):
				return []map[string]any{{"id": int64(7)}}, nil
			}
			return []map[string]any{}, nil
		},
	}

	srv := NewServer(testConfig(lserver.URL), st, "Asia/Seoul", spendIx, &fakeSubIx{"acp"}, &fakeSubIx{"orch"})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// Real HTTP call to /api/filters & /api/tool-calls/{fmt}/{call_id} redaction & /api/keys unmasked once
	client := ts.Client()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/filters", nil)
	req.Header.Set("Authorization", "Bearer unit-secret")
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("live HTTP GET /api/filters err=%v resp=%v", err, resp)
	}
	var fBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&fBody)
	resp.Body.Close()
	if aliases := fBody["aliases"].([]any); len(aliases) != 2 || aliases[0] != "a" || aliases[1] != "b" {
		t.Fatalf("filters aliases not sorted: %#v", aliases)
	}

	adminHdr := map[string]string{"Authorization": "Bearer unit-secret"}

	// Sensitive tool-call detail must redact output and skip raw lookups
	rr := doReq(t, srv, http.MethodGet, "/api/tool-calls/responses/c1", nil, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("tool call detail=%d %s", rr.Code, rr.Body.String())
	}
	tcBody := decodeBodyMap(t, rr)
	callObj := tcBody["call"].(map[string]any)
	if callObj["output"] != redactedOutputText {
		t.Fatalf("sensitive output was not redacted: %#v", callObj["output"])
	}

	// POST /api/keys returns issued secret unmasked once, while audit_log masks it
	st.execs = nil
	rr = doReq(t, srv, http.MethodPost, "/api/keys", map[string]any{"key_alias": "ci-key"}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("POST /api/keys=%d %s", rr.Code, rr.Body.String())
	}
	kBody := decodeBodyMap(t, rr)
	if kBody["key"] != "sk-new-secret-key-0123456789abcdef" {
		t.Fatalf("expected unmasked issued key once, got %#v", kBody)
	}
	if strings.Contains(fmt.Sprint(st.execs[0].args), "sk-new-secret-key-0123456789abcdef") {
		t.Fatalf("issued key leaked in audit log: %#v", st.execs[0].args)
	}

	// ACP turns merges and sorts newest first (exec1 at `now` before req1 at `now-1m`)
	rr = doReq(t, srv, http.MethodGet, "/api/acp/turns?hours=24&limit=10", nil, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("GET /api/acp/turns=%d", rr.Code)
	}
	acpBody := decodeBodyMap(t, rr)
	acpRows := acpBody["rows"].([]any)
	if len(acpRows) != 2 || acpRows[0].(map[string]any)["request_id"] != "exec1" {
		t.Fatalf("ACP turns merge/sort mismatch: %#v", acpRows)
	}

	// System reindex triggers SpendIndexerOps.Rebuild
	rr = doReq(t, srv, http.MethodPost, "/api/system/reindex", nil, adminHdr)
	if rr.Code != 200 || spendIx.rebuilt != 1 {
		t.Fatalf("reindex=%d rebuilt=%d", rr.Code, spendIx.rebuilt)
	}

	// Orchestration intervene transaction
	rr = doReq(t, srv, http.MethodPost, "/api/orchestration/intervene", map[string]any{
		"session_id": "os1", "prompt": "검증 시작", "role": "reviewer", "node_id": "ch1",
	}, adminHdr)
	if rr.Code != 200 {
		t.Fatalf("intervene=%d %s", rr.Code, rr.Body.String())
	}
	if decodeBodyMap(t, rr)["ok"] != true {
		t.Fatalf("intervene body=%s", rr.Body.String())
	}

	// Additional read endpoints return 200 cleanly
	for _, ep := range []string{
		"/api/me", "/api/overview", "/api/sessions", "/api/tool-calls", "/api/activity",
		"/api/agent-calls", "/api/installs", "/api/tool-categories", "/api/model-usage",
		"/api/sources", "/api/orcarouter/catalog", "/api/aliases/catalog", "/api/aliases",
		"/api/fallbacks", "/api/fallbacks/live", "/api/acp/overview", "/api/acp/sessions",
		"/api/a2a/overview", "/api/a2a/tasks", "/api/orchestration/overview",
		"/api/orchestration/sessions", "/api/orchestration/nodes/test-host/os1/ch1/tui",
		"/api/requests", "/api/errors", "/api/risk-rules", "/api/keys", "/api/teams",
		"/api/users", "/api/models", "/api/usage", "/api/audit", "/api/system",
	} {
		if r := doReq(t, srv, http.MethodGet, ep, nil, adminHdr); r.Code != 200 {
			t.Fatalf("GET %s = %d %s", ep, r.Code, r.Body.String())
		}
	}
}

func TestRemainingRoutesCRUDDetailValidationAndDBErrors(t *testing.T) {
	now := time.Now().UTC()
	var lcalls []string
	lsrv := sampleLiteLLMAndSourcesServer(t, func(method, path string, body map[string]any) (int, any) {
		lcalls = append(lcalls, method+" "+path)
		if strings.HasPrefix(path, "/health?model=") {
			return 200, map[string]any{"healthy_count": 1, "unhealthy_count": 0}
		}
		if strings.HasPrefix(path, "/key/info") {
			return 200, map[string]any{"key": "tok-1"}
		}
		if path == "/team/new" {
			return 200, map[string]any{"team_id": "team-1", "team_alias": "devs"}
		}
		return 200, map[string]any{"ok": true}
	})
	defer lsrv.Close()

	spendIx := &fakeSpendIx{}
	st := &mockStore{
		queryFn: func(sql string, args []any) ([]map[string]any, error) {
			if rows, ok := defaultMockSourcesAndCat(sql); ok {
				return rows, nil
			}
			switch {
			case strings.Contains(sql, `FROM "LiteLLM_SpendLogs" s WHERE`) && strings.Contains(sql, "HAVING count(*) > 0"):
				if args != nil {
					return []map[string]any{{"session_id": "s1", "started": now, "requests": int64(1)}}, nil
				}
			case strings.Contains(sql, `SELECT s.request_id, s.call_type`) && strings.Contains(sql, `FROM "LiteLLM_SpendLogs" s WHERE`):
				return []map[string]any{{
					"request_id": "r1", "call_type": "responses", "startTime": now, "model": "m1", "status": "success",
					"req":  map[string]any{"input": "hello"},
					"resp": map[string]any{"output": []any{map[string]any{"type": "message", "content": "world"}}},
				}}, nil
			case strings.Contains(sql, `FROM console.tool_call t LEFT JOIN console.tool_output o`) && strings.Contains(sql, `WHERE t.session_id = $1`):
				return []map[string]any{{"fmt": "responses", "call_id": "c1", "request_id": "r1"}}, nil
			case strings.Contains(sql, `FROM "LiteLLM_SpendLogs" WHERE request_id=$1`):
				return []map[string]any{{"request_id": "r1", "session_id": "raw-s"}}, nil
			case strings.Contains(sql, "FROM console.acp_session WHERE host=$1 AND record_id=$2"):
				return []map[string]any{{"host": "h1", "record_id": "rec1"}}, nil
			case strings.Contains(sql, "FROM console.a2a_task WHERE task_id = $1"):
				return []map[string]any{{"host": "h1", "task_id": "t1", "status": "completed"}}, nil
			case strings.Contains(sql, "FROM console.orch_session WHERE host=$1 AND session_id=$2"):
				return []map[string]any{{"host": "h1", "session_id": "os1"}}, nil
			case strings.Contains(sql, `FROM "LiteLLM_VerificationToken" WHERE token=$1`):
				return []map[string]any{{"token": "tok-1", "key_alias": "k1"}}, nil
			case strings.Contains(sql, `FROM "LiteLLM_TeamTable" WHERE team_id=$1`):
				return []map[string]any{{"team_id": "team-1", "team_alias": "devs"}}, nil
			case strings.Contains(sql, "console.tool_category"),
				strings.Contains(sql, "console.risk_rule"),
				strings.Contains(sql, "console.model_source"):
				return []map[string]any{{"id": int64(9), "category": "shell"}}, nil
			}
			return []map[string]any{}, nil
		},
	}
	srv := NewServer(testConfig(lsrv.URL), st, "Asia/Seoul", spendIx, &fakeSubIx{"acp"}, &fakeSubIx{"orch"})
	adminHdr := map[string]string{"Authorization": "Bearer unit-secret"}

	// Detail endpoints 200
	for _, ep := range []string{
		"/api/sessions/s1",
		"/api/requests/r1",
		"/api/acp/sessions/h1/rec1",
		"/api/a2a/tasks/t1",
		"/api/orchestration/sessions/h1/os1",
		"/api/keys/tok-1",
		"/api/teams/team-1",
	} {
		if r := doReq(t, srv, http.MethodGet, ep, nil, adminHdr); r.Code != 200 {
			t.Fatalf("GET %s = %d %s", ep, r.Code, r.Body.String())
		}
	}

	// Tool categories CRUD + recompute derived
	if r := doReq(t, srv, http.MethodPost, "/api/tool-categories", map[string]any{
		"pattern": "^bash$", "category": "shell", "label": "셸", "kind": "tool", "priority": 5,
	}, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/tool-categories = %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodPatch, "/api/tool-categories/9", map[string]any{"label": "Shell"}, adminHdr); r.Code != 200 {
		t.Fatalf("PATCH /api/tool-categories/9 = %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodDelete, "/api/tool-categories/9", nil, adminHdr); r.Code != 200 {
		t.Fatalf("DELETE /api/tool-categories/9 = %d %s", r.Code, r.Body.String())
	}
	if spendIx.derived != 3 {
		t.Fatalf("expected 3 RecomputeDerived calls, got %d", spendIx.derived)
	}

	// Risk rules CRUD + recompute risk
	if r := doReq(t, srv, http.MethodPost, "/api/risk-rules", map[string]any{
		"name": "rm", "pattern": `\brm\s`, "severity": "high",
	}, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/risk-rules = %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodPatch, "/api/risk-rules/9", map[string]any{"enabled": false}, adminHdr); r.Code != 200 {
		t.Fatalf("PATCH /api/risk-rules/9 = %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodDelete, "/api/risk-rules/9", nil, adminHdr); r.Code != 200 {
		t.Fatalf("DELETE /api/risk-rules/9 = %d %s", r.Code, r.Body.String())
	}
	if spendIx.risked != 3 {
		t.Fatalf("expected 3 RecomputeRisk calls, got %d", spendIx.risked)
	}

	// Sources check & PATCH /api/sources/{sid}
	if r := doReq(t, srv, http.MethodPost, "/api/sources/check", map[string]any{"models": []string{"orca"}}, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/sources/check = %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodPatch, "/api/sources/orca-router", map[string]any{"note": "ok", "sort": 1}, adminHdr); r.Code != 200 {
		t.Fatalf("PATCH /api/sources/orca-router = %d %s", r.Code, r.Body.String())
	}

	// Keys & Teams mutations
	if r := doReq(t, srv, http.MethodPatch, "/api/keys/tok-1", map[string]any{"max_budget": 10}, adminHdr); r.Code != 200 {
		t.Fatalf("PATCH /api/keys/tok-1 = %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodPost, "/api/keys/tok-1/block", nil, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/keys/tok-1/block = %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodPost, "/api/keys/tok-1/unblock", nil, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/keys/tok-1/unblock = %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodPost, "/api/keys/tok-1/unknown", nil, adminHdr); r.Code != 404 {
		t.Fatalf("POST /api/keys/tok-1/unknown expected 404, got %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodDelete, "/api/keys/tok-1", nil, adminHdr); r.Code != 200 {
		t.Fatalf("DELETE /api/keys/tok-1 = %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodPost, "/api/teams", map[string]any{"team_alias": "devs"}, adminHdr); r.Code != 200 {
		t.Fatalf("POST /api/teams = %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodPatch, "/api/teams/team-1", map[string]any{"blocked": false}, adminHdr); r.Code != 200 {
		t.Fatalf("PATCH /api/teams/team-1 = %d", r.Code)
	}

	// Validation & MapDBError checks
	if r := doReq(t, srv, http.MethodGet, "/api/overview?hours=999999", nil, adminHdr); r.Code != 422 {
		t.Fatalf("invalid hours expected 422, got %d", r.Code)
	}
	if r := doReq(t, srv, http.MethodGet, "/api/usage?group=bad", nil, adminHdr); r.Code != 400 {
		t.Fatalf("invalid group expected 400, got %d", r.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	if apiErr := MapDBError(req, &pgconn.PgError{Code: "57014"}); apiErr.Status != 504 {
		t.Fatalf("57014 expected 504, got %d", apiErr.Status)
	}
	if apiErr := MapDBError(req, &pgconn.PgError{Code: "23505"}); apiErr.Status != 400 {
		t.Fatalf("23505 expected 400, got %d", apiErr.Status)
	}
	if apiErr := MapDBError(req, errors.New("boom")); apiErr.Status != 500 {
		t.Fatalf("generic DB error expected 500, got %d", apiErr.Status)
	}
}
