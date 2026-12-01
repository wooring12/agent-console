package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dlclark/regexp2"

	appassets "agent-console/app"
)

const (
	slTable   = `"LiteLLM_SpendLogs"`
	slsJoin   = `"LiteLLM_SpendLogs" s LEFT JOIN console.request_session rs ON rs.request_id = s.request_id`
	sidExpr   = "coalesce(rs.session_id, s.session_id)"
	sessMatch = `s.request_id IN (
    SELECT request_id FROM console.request_session WHERE session_id = @session
    UNION ALL
    SELECT l.request_id FROM "LiteLLM_SpendLogs" l WHERE l.session_id = @session
       AND NOT EXISTS (SELECT 1 FROM console.request_session x WHERE x.request_id = l.request_id))`
	failSQL = "(o.is_error OR coalesce(o.exit_code,0) <> 0)"
)

// Config holds runtime settings parsed from environment variables.
type Config struct {
	ListenAddr            string
	DatabaseURL           string
	LiteLLMBase           string
	LiteLLMAdminKey       string
	OrcaRouterAPIBase     string
	OrcaRouterKeyRef      string
	OrcaRouterCacheTTLSec int
	ConsoleAPIToken       string
	AdminUsers            map[string]bool
	IndexerEnabled        bool
	ACPXSessionsDir       string
	ACPXCallersDir        string
	ClaudeProjectsDir     string
	HermesDBPath          string
	ACPHost               string
	DisplayTZ             string
	AnthropicKeyRef       string
	GeminiKeyRef          string
	StaticDir             string
	SQLDir                string
}

// ConfigFromEnv populates Config from environment variables with Python-compatible defaults.
func ConfigFromEnv() Config {
	host, _ := os.Hostname()
	acpHost := os.Getenv("ACP_HOST")
	if acpHost == "" {
		acpHost = host
	}
	adminUsers := make(map[string]bool)
	for _, u := range strings.Split(os.Getenv("ADMIN_USERS"), ",") {
		if t := strings.TrimSpace(u); t != "" {
			adminUsers[t] = true
		}
	}
	ttl := 600
	if raw := strings.TrimSpace(os.Getenv("ORCAROUTER_CACHE_TTL_SEC")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			ttl = v
		}
	}
	return Config{
		ListenAddr:            envOr("CONSOLE_LISTEN", "127.0.0.1:4520"),
		DatabaseURL:           os.Getenv("DATABASE_URL"),
		LiteLLMBase:           strings.TrimRight(envOr("LITELLM_BASE", "http://127.0.0.1:4001"), "/"),
		LiteLLMAdminKey:       os.Getenv("LITELLM_ADMIN_KEY"),
		OrcaRouterAPIBase:     strings.TrimRight(envOr("ORCAROUTER_API_BASE", "https://api.orcarouter.ai/v1"), "/"),
		OrcaRouterKeyRef:      envOr("ORCAROUTER_KEY_REF", "os.environ/ORCAROUTER_API_KEY"),
		OrcaRouterCacheTTLSec: ttl,
		ConsoleAPIToken:       strings.TrimSpace(os.Getenv("CONSOLE_API_TOKEN")),
		AdminUsers:            adminUsers,
		IndexerEnabled:        os.Getenv("INDEXER_ENABLED") != "0",
		ACPXSessionsDir:       envOr("ACPX_SESSIONS_DIR", "/acpx/sessions"),
		ACPXCallersDir:        envOr("ACPX_CALLERS_DIR", "/acpx/callers"),
		ClaudeProjectsDir:     envOr("CLAUDE_PROJECTS_DIR", "/claude/projects"),
		HermesDBPath:          envOr("HERMES_DB_PATH", "/hermes/state.db"),
		ACPHost:               acpHost,
		DisplayTZ:             envOr("DISPLAY_TZ", "Asia/Seoul"),
		AnthropicKeyRef:       envOr("ANTHROPIC_KEY_REF", "os.environ/ANTHROPIC_API_KEY"),
		GeminiKeyRef:          envOr("GEMINI_KEY_REF", "os.environ/GEMINI_API_KEY"),
		StaticDir:             os.Getenv("CONSOLE_STATIC_DIR"),
		SQLDir:                os.Getenv("CONSOLE_SQL_DIR"),
	}
}

func envOr(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

// SpendIndexerOps exposes the SpendLogs indexer methods used by HTTP handlers.
type SpendIndexerOps interface {
	Stats() map[string]any
	IntervalSeconds() int
	OverlapMinutes() int
	Rebuild(ctx context.Context) (int, error)
	RecomputeRisk(ctx context.Context) (int, error)
	RecomputeDerived(ctx context.Context) (int, error)
}

// SubIndexerOps exposes ACP and Orchestration indexer stats.
type SubIndexerOps interface {
	Stats() map[string]any
}

// Server serves the Agent Console HTTP API and static UI.
type Server struct {
	cfg        Config
	store      Store
	displayTZ  string
	httpClient *http.Client

	spendIx SpendIndexerOps
	acpIx   SubIndexerOps
	orchIx  SubIndexerOps

	filtersMu   sync.Mutex
	filtersAt   time.Time
	filtersData map[string]any

	orcaLock           sync.Mutex
	fetchRemoteCatalog func(ctx context.Context) ([]map[string]any, error)

	// Optional test/custom hooks; default to real methods when nil.
	extractTUIFn func(transcriptPath string, node map[string]any, events []map[string]any) []map[string]any

	handler http.Handler
}

// NewServer constructs a configured Server with all routes mounted.
func NewServer(cfg Config, store Store, displayTZ string, spendIx SpendIndexerOps, acpIx, orchIx SubIndexerOps) *Server {
	if displayTZ == "" {
		displayTZ = cfg.DisplayTZ
	}
	if displayTZ == "" {
		displayTZ = "UTC"
	}
	s := &Server{
		cfg:       cfg,
		store:     store,
		displayTZ: displayTZ,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		spendIx: spendIx,
		acpIx:   acpIx,
		orchIx:  orchIx,
	}
	s.fetchRemoteCatalog = func(ctx context.Context) ([]map[string]any, error) {
		c := &http.Client{Timeout: 10 * time.Second}
		return defaultFetchOrcaRouterRemote(ctx, s.cfg.OrcaRouterAPIBase, c)
	}
	s.handler = s.guardMiddleware(s.routes())
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

type appHandler func(http.ResponseWriter, *http.Request) error

func (s *Server) wrap(fn appHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			apiErr := MapDBError(r, err)
			writeJSON(w, apiErr.Status, map[string]any{"error": apiErr.Detail})
		}
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Core / System
	mux.HandleFunc("GET /api/me", s.wrap(s.handleMe))
	mux.HandleFunc("GET /api/health", s.wrap(s.handleHealth))
	mux.HandleFunc("GET /api/filters", s.wrap(s.handleFilters))
	mux.HandleFunc("GET /api/overview", s.wrap(s.handleOverview))
	mux.HandleFunc("GET /api/sessions", s.wrap(s.handleSessions))
	mux.HandleFunc("GET /api/sessions/{sid}", s.wrap(s.handleSessionDetail))
	mux.HandleFunc("GET /api/tool-calls", s.wrap(s.handleToolCalls))
	mux.HandleFunc("GET /api/tool-calls/{fmt}/{call_id}", s.wrap(s.handleToolCallDetail))
	mux.HandleFunc("GET /api/activity", s.wrap(s.handleActivity))
	mux.HandleFunc("GET /api/agent-calls", s.wrap(s.handleAgentCalls))
	mux.HandleFunc("GET /api/installs", s.wrap(s.handleInstalls))

	// Tool categories
	mux.HandleFunc("GET /api/tool-categories", s.wrap(s.handleToolCategories))
	mux.HandleFunc("POST /api/tool-categories", s.wrap(s.handleToolCategoryCreate))
	mux.HandleFunc("PATCH /api/tool-categories/{cid}", s.wrap(s.handleToolCategoryUpdate))
	mux.HandleFunc("DELETE /api/tool-categories/{cid}", s.wrap(s.handleToolCategoryDelete))

	// Models, Sources, OrcaRouter, Aliases, Fallbacks
	mux.HandleFunc("GET /api/model-usage", s.wrap(s.handleModelUsage))
	mux.HandleFunc("GET /api/sources", s.wrap(s.handleSources))
	mux.HandleFunc("POST /api/sources/check", s.wrap(s.handleSourcesCheck))
	mux.HandleFunc("GET /api/orcarouter/catalog", s.wrap(s.handleOrcaRouterCatalog))
	mux.HandleFunc("POST /api/sources/models", s.wrap(s.handleSourceModelCreate))
	mux.HandleFunc("PATCH /api/sources/models/{model_id}", s.wrap(s.handleSourceModelUpdate))
	mux.HandleFunc("DELETE /api/sources/models/{model_id}", s.wrap(s.handleSourceModelDelete))
	mux.HandleFunc("GET /api/aliases/catalog", s.wrap(s.handleAliasesCatalog))
	mux.HandleFunc("GET /api/aliases", s.wrap(s.handleAliasesList))
	mux.HandleFunc("POST /api/aliases", s.wrap(s.handleAliasCreate))
	mux.HandleFunc("PATCH /api/aliases/{model_id}", s.wrap(s.handleAliasUpdate))
	mux.HandleFunc("DELETE /api/aliases/{model_id}", s.wrap(s.handleAliasDelete))
	mux.HandleFunc("PATCH /api/sources/{sid}", s.wrap(s.handleSourceUpdate))
	mux.HandleFunc("GET /api/fallbacks", s.wrap(s.handleFallbacks))
	mux.HandleFunc("GET /api/fallbacks/live", s.wrap(s.handleFallbacksLive))

	// ACP, A2A, Orchestration
	mux.HandleFunc("GET /api/acp/overview", s.wrap(s.handleACPOverview))
	mux.HandleFunc("GET /api/acp/turns", s.wrap(s.handleACPTurns))
	mux.HandleFunc("GET /api/acp/sessions", s.wrap(s.handleACPSessions))
	mux.HandleFunc("GET /api/acp/sessions/{host}/{record_id}", s.wrap(s.handleACPSessionDetail))
	mux.HandleFunc("GET /api/a2a/overview", s.wrap(s.handleA2AOverview))
	mux.HandleFunc("GET /api/a2a/tasks", s.wrap(s.handleA2ATasks))
	mux.HandleFunc("GET /api/a2a/tasks/{task_id}", s.wrap(s.handleA2ATaskDetail))
	mux.HandleFunc("GET /api/orchestration/overview", s.wrap(s.handleOrchOverview))
	mux.HandleFunc("GET /api/orchestration/sessions", s.wrap(s.handleOrchSessions))
	mux.HandleFunc("GET /api/orchestration/sessions/{host}/{session_id}", s.wrap(s.handleOrchSessionDetail))
	mux.HandleFunc("GET /api/orchestration/nodes/{host}/{session_id}/{node_id}/tui", s.wrap(s.handleOrchNodeTUI))
	mux.HandleFunc("POST /api/orchestration/intervene", s.wrap(s.handleOrchIntervene))

	// Requests, Errors, Risk Rules
	mux.HandleFunc("GET /api/requests", s.wrap(s.handleRequests))
	mux.HandleFunc("GET /api/requests/{rid}", s.wrap(s.handleRequestDetail))
	mux.HandleFunc("GET /api/errors", s.wrap(s.handleErrors))
	mux.HandleFunc("GET /api/risk-rules", s.wrap(s.handleRiskRules))
	mux.HandleFunc("POST /api/risk-rules", s.wrap(s.handleRiskRuleCreate))
	mux.HandleFunc("PATCH /api/risk-rules/{rid}", s.wrap(s.handleRiskRuleUpdate))
	mux.HandleFunc("DELETE /api/risk-rules/{rid}", s.wrap(s.handleRiskRuleDelete))

	// Keys, Teams, Users, Models, Usage, Audit, System
	mux.HandleFunc("GET /api/keys", s.wrap(s.handleKeys))
	mux.HandleFunc("GET /api/keys/{token}", s.wrap(s.handleKeyDetail))
	mux.HandleFunc("POST /api/keys", s.wrap(s.handleKeyCreate))
	mux.HandleFunc("PATCH /api/keys/{token}", s.wrap(s.handleKeyUpdate))
	mux.HandleFunc("POST /api/keys/{token}/{action}", s.wrap(s.handleKeyAction))
	mux.HandleFunc("DELETE /api/keys/{token}", s.wrap(s.handleKeyDelete))
	mux.HandleFunc("GET /api/teams", s.wrap(s.handleTeams))
	mux.HandleFunc("GET /api/teams/{tid}", s.wrap(s.handleTeamDetail))
	mux.HandleFunc("POST /api/teams", s.wrap(s.handleTeamCreate))
	mux.HandleFunc("PATCH /api/teams/{tid}", s.wrap(s.handleTeamUpdate))
	mux.HandleFunc("GET /api/users", s.wrap(s.handleUsers))
	mux.HandleFunc("GET /api/models", s.wrap(s.handleModels))
	mux.HandleFunc("GET /api/usage", s.wrap(s.handleUsage))
	mux.HandleFunc("GET /api/audit", s.wrap(s.handleAudit))
	mux.HandleFunc("GET /api/system", s.wrap(s.handleSystem))
	mux.HandleFunc("POST /api/system/reindex", s.wrap(s.handleSystemReindex))

	// Static files & root SPA
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.Handle("GET /static/", s.staticHandler())

	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if s.cfg.StaticDir != "" {
		p := filepath.Join(s.cfg.StaticDir, "index.html")
		if _, err := os.Stat(p); err == nil {
			http.ServeFile(w, r, p)
			return
		}
	}
	b, err := fs.ReadFile(appassets.StaticFS, "static/index.html")
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "index.html 없음"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) staticHandler() http.Handler {
	var diskFS http.FileSystem
	if s.cfg.StaticDir != "" {
		if fi, err := os.Stat(s.cfg.StaticDir); err == nil && fi.IsDir() {
			diskFS = http.Dir(s.cfg.StaticDir)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, "/static/")
		clean := pathpkg.Clean("/" + rel)
		trimmed := strings.TrimPrefix(clean, "/")
		if trimmed == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		if diskFS != nil {
			if f, err := diskFS.Open("/" + trimmed); err == nil {
				defer f.Close()
				if fi, err := f.Stat(); err == nil && !fi.IsDir() {
					http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
					return
				}
			}
		}
		embPath := "static/" + trimmed
		f, err := appassets.StaticFS.Open(embPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		if rs, ok := f.(io.ReadSeeker); ok {
			http.ServeContent(w, r, fi.Name(), fi.ModTime(), rs)
			return
		}
		b, err := io.ReadAll(f)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), bytes.NewReader(b))
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"error":"직렬화 오류"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

func writeJsonable(w http.ResponseWriter, code int, v any) {
	writeJSON(w, code, Jsonable(v))
}

// ---- Query & body validation helpers ----

func queryStr(r *http.Request, name string) *string {
	q := r.URL.Query()
	if !q.Has(name) {
		return nil
	}
	v := q.Get(name)
	if v == "" {
		return nil
	}
	return &v
}

func queryStrDefault(r *http.Request, name, def string) string {
	q := r.URL.Query()
	if !q.Has(name) {
		return def
	}
	return q.Get(name)
}

func parseHoursQuery(r *http.Request, def float64) (float64, *APIError) {
	q := r.URL.Query()
	if !q.Has("hours") || q.Get("hours") == "" {
		return def, nil
	}
	v, err := strconv.ParseFloat(q.Get("hours"), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > MaxHours {
		return 0, newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — hours: 유효 범위 숫자 필요")
	}
	return v, nil
}

func parseIntBoundQuery(r *http.Request, name string, def, minV, maxV int) (int, *APIError) {
	q := r.URL.Query()
	if !q.Has(name) || q.Get(name) == "" {
		return def, nil
	}
	v, err := strconv.Atoi(q.Get(name))
	if err != nil || v < minV || v > maxV {
		return 0, newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — "+name+": 허용 범위 정수 필요")
	}
	return v, nil
}

func parseBoolQuery(r *http.Request, name string, def bool) (bool, *APIError) {
	q := r.URL.Query()
	if !q.Has(name) || q.Get(name) == "" {
		return def, nil
	}
	switch strings.ToLower(strings.TrimSpace(q.Get(name))) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — "+name+": boolean 필요")
	}
}

func decodeJSONBody(r *http.Request) (map[string]any, *APIError) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		return nil, newAPIError(http.StatusBadRequest, "본문 읽기 실패")
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — 본문: JSON 객체 필요")
	}
	normalizeJSONNumbers(m)
	return m, nil
}

func normalizeJSONNumbers(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if n, ok := val.(json.Number); ok {
				if iv, err := n.Int64(); err == nil {
					x[k] = int(iv)
				} else if fv, err := n.Float64(); err == nil {
					x[k] = fv
				}
			} else {
				normalizeJSONNumbers(val)
			}
		}
	case []any:
		for i, val := range x {
			if n, ok := val.(json.Number); ok {
				if iv, err := n.Int64(); err == nil {
					x[i] = int(iv)
				} else if fv, err := n.Float64(); err == nil {
					x[i] = fv
				}
			} else {
				normalizeJSONNumbers(val)
			}
		}
	}
}

func checkTypes(body map[string]any, textKeys, intKeys, boolKeys []string) *APIError {
	for _, k := range textKeys {
		v, exists := body[k]
		if !exists || v == nil {
			continue
		}
		if _, ok := v.(string); !ok {
			return newAPIError(http.StatusBadRequest, k+"는 문자열")
		}
	}
	for _, k := range intKeys {
		v, exists := body[k]
		if !exists {
			continue
		}
		switch x := v.(type) {
		case int, int64, int32:
		case float64:
			if x != float64(int64(x)) {
				return newAPIError(http.StatusBadRequest, k+"는 정수")
			}
		default:
			return newAPIError(http.StatusBadRequest, k+"는 정수")
		}
	}
	for _, k := range boolKeys {
		v, exists := body[k]
		if !exists {
			continue
		}
		if _, ok := v.(bool); !ok {
			return newAPIError(http.StatusBadRequest, k+"는 true·false")
		}
	}
	return nil
}

func checkRegex(body map[string]any, keys ...string) *APIError {
	for _, k := range keys {
		pat := strOf(body[k])
		if pat == "" {
			continue
		}
		if _, err := regexp2.Compile(pat, 0); err != nil {
			return newAPIError(http.StatusBadRequest, k+" 정규식 오류: "+err.Error())
		}
	}
	return nil
}

func checkCategoryBody(body map[string]any) *APIError {
	if err := checkTypes(body,
		[]string{"pattern", "category", "label", "kind"},
		[]string{"priority"},
		[]string{"enabled"},
	); err != nil {
		return err
	}
	if err := checkRegex(body, "pattern"); err != nil {
		return err
	}
	if v, exists := body["kind"]; exists && v != nil {
		ks, _ := v.(string)
		if ks != "tool" && ks != "agent" {
			return newAPIError(http.StatusBadRequest, "kind는 tool·agent")
		}
	}
	return nil
}

func checkRuleBody(body map[string]any) *APIError {
	if err := checkTypes(body,
		[]string{"name", "pattern", "severity", "note"},
		nil,
		[]string{"enabled"},
	); err != nil {
		return err
	}
	if v, exists := body["severity"]; exists && v != nil {
		sv, _ := v.(string)
		if sv != "high" && sv != "medium" && sv != "low" {
			return newAPIError(http.StatusBadRequest, "severity는 high·medium·low")
		}
	}
	return checkRegex(body, "pattern")
}

func checkInterveneBody(body map[string]any) (string, string, *APIError) {
	if err := checkTypes(body, []string{"host", "session_id", "node_id", "agent", "role", "prompt"}, nil, nil); err != nil {
		return "", "", err
	}
	sid := strings.TrimSpace(strOf(body["session_id"]))
	prompt := strings.TrimSpace(strOf(body["prompt"]))
	if sid == "" || prompt == "" {
		return "", "", newAPIError(http.StatusBadRequest, "session_id·prompt 필수")
	}
	return sid, prompt, nil
}
