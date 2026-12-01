package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var (
	modelAliasRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	cleanOpenAIPre = regexp.MustCompile(`(?i)^openai/[^/]+/.+`)
	cleanHostPre   = regexp.MustCompile(`(?i)^(?:hosted_vllm|openrouter)/`)

	orcarouterSafeLPKeys = []string{
		"allow_client_keepalive_override",
		"use_in_pass_through",
		"use_litellm_proxy",
		"use_xai_oauth",
		"merge_reasoning_content_in_choices",
		"timeout",
		"max_retries",
		"rpm",
		"tpm",
	}

	managedOptionalLPKeys = []string{
		"reasoning_effort", "thinking", "merge_reasoning_content_in_choices",
		"temperature", "top_p", "max_tokens", "max_completion_tokens", "seed",
		"timeout", "max_retries", "rpm", "tpm", "drop_params", "extra_body",
	}

	vendorLabels = map[string]string{
		"deepseek":         "DeepSeek (딥시크)",
		"qwen":             "Qwen (알리바바)",
		"anthropic":        "Anthropic (Claude)",
		"openai":           "OpenAI (GPT)",
		"google":           "Google (Gemini)",
		"z-ai":             "Z.ai (GLM)",
		"thinkingmachines": "Thinking Machines",
		"kimi":             "Moonshot (Kimi)",
		"minimax":          "MiniMax",
		"grok":             "xAI (Grok)",
		"meta":             "Meta (Llama)",
		"tencent":          "Tencent (Hunyuan)",
		"xiaomi":           "Xiaomi (MiMo)",
		"kling":            "Kling",
		"mistral":          "Mistral",
		"orcarouter":       "OrcaRouter",
		"baai":             "BAAI (BGE)",
		"litellm":          "LiteLLM 자동 라우터",
		"other":            "기타",
	}

	validModes            = []string{"chat", "embedding", "rerank", "completion", "image_generation", "audio_transcription", "audio_speech"}
	validReasoningEfforts = []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"}
	validThinkingTypes    = []string{"", "enabled", "disabled"}
	fallbackTypes         = []string{"general", "context_window", "content_policy"}
	fallbackSettingKeys   = map[string]string{
		"general":        "fallbacks",
		"context_window": "context_window_fallbacks",
		"content_policy": "content_policy_fallbacks",
	}
)

type builtinClaudeModel struct {
	upstream string
	display  string
	ctxLen   int
	maxOut   int
	pCost    float64
	cCost    float64
}

var claudeBuiltinModels = []builtinClaudeModel{
	{"anthropic/claude-opus-5-5", "Claude Opus 5.5", 1000000, 128000, 4e-6, 2e-5},
	{"anthropic/claude-sonnet-5-5", "Claude Sonnet 5.5", 1000000, 64000, 3e-6, 1.5e-5},
	{"anthropic/claude-haiku-5-5", "Claude Haiku 5.5", 200000, 64000, 8e-7, 4e-6},
}

var vendorPatterns = []struct {
	rx     *regexp.Regexp
	vendor string
}{
	{regexp.MustCompile(`claude|anthropic`), "anthropic"},
	{regexp.MustCompile(`deepseek`), "deepseek"},
	{regexp.MustCompile(`qwen`), "qwen"},
	{regexp.MustCompile(`glm|z-ai`), "z-ai"},
	{regexp.MustCompile(`thinkingmachines|inkling`), "thinkingmachines"},
	{regexp.MustCompile(`grok|xai`), "grok"},
	{regexp.MustCompile(`kimi|moonshot`), "kimi"},
	{regexp.MustCompile(`minimax`), "minimax"},
	{regexp.MustCompile(`llama|meta`), "meta"},
	{regexp.MustCompile(`mistral|mixtral|codestral`), "mistral"},
	{regexp.MustCompile(`hy\d|hunyuan|tencent`), "tencent"},
	{regexp.MustCompile(`xiaomi|mimo`), "xiaomi"},
	{regexp.MustCompile(`kling`), "kling"},
	{regexp.MustCompile(`bge|baai`), "baai"},
	{regexp.MustCompile(`orcarouter|^orca(?:\b|[-/])`), "orcarouter"},
	{regexp.MustCompile(`gemini|gemma|lyria|nano-banana|google`), "google"},
	{regexp.MustCompile(`gpt|^o\d`), "openai"},
	{regexp.MustCompile(`^auto$`), "litellm"},
}

func (s *Server) providerSpecs() map[string][2]string {
	return map[string][2]string{
		"claude-api":     {"anthropic", s.cfg.AnthropicKeyRef},
		"google-gemini":  {"gemini", s.cfg.GeminiKeyRef},
		"openrouter":     {"openrouter", "os.environ/OPENROUTER_API_KEY"},
		"openai-api":     {"openai", "os.environ/OPENAI_API_KEY"},
		"xai-api":        {"xai", "os.environ/XAI_API_KEY"},
		"deepseek-api":   {"deepseek", "os.environ/DEEPSEEK_API_KEY"},
		"mistral-api":    {"mistral", "os.environ/MISTRAL_API_KEY"},
		"groq-api":       {"groq", "os.environ/GROQ_API_KEY"},
		"together-api":   {"together_ai", "os.environ/TOGETHERAI_API_KEY"},
		"perplexity-api": {"perplexity", "os.environ/PERPLEXITYAI_API_KEY"},
		"cohere-api":     {"cohere_chat", "os.environ/COHERE_API_KEY"},
		"moonshot-api":   {"moonshot", "os.environ/MOONSHOT_API_KEY"},
		"dashscope-api":  {"dashscope", "os.environ/DASHSCOPE_API_KEY"},
	}
}

func toFloatPtr(v any) *float64 {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case bool:
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		return &x
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return &f
	case int:
		f := float64(x)
		return &f
	case int64:
		f := float64(x)
		return &f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return &f
		}
	}
	return nil
}

func toIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case bool:
		return nil
	case int:
		if x >= 0 {
			return &x
		}
	case int64:
		if x >= 0 {
			iv := int(x)
			return &iv
		}
	case int32:
		if x >= 0 {
			iv := int(x)
			return &iv
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0 {
			iv := int(x)
			return &iv
		}
	case string:
		iv, err := strconv.Atoi(strings.TrimSpace(x))
		if err == nil && iv >= 0 {
			return &iv
		}
	}
	return nil
}

func round6(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func cleanModelID(upstream string) string {
	s := strings.TrimSpace(upstream)
	if s == "" {
		return ""
	}
	if cleanOpenAIPre.MatchString(s) {
		return s[7:]
	}
	if cleanHostPre.MatchString(s) {
		return cleanHostPre.ReplaceAllString(s, "")
	}
	return s
}

func inferVendor(upstream, modelName string) string {
	c := cleanModelID(upstream)
	if c == "" {
		c = strings.TrimSpace(modelName)
	}
	low := strings.ToLower(c)
	if head, _, ok := strings.Cut(low, "/"); ok {
		switch head {
		case "auto_router":
			return "litellm"
		case "x-ai", "xai":
			return "grok"
		case "moonshot", "moonshotai":
			return "kimi"
		case "zai":
			return "z-ai"
		case "alibaba", "alibabacloud":
			return "qwen"
		case "gemini", "google", "vertex_ai":
			return "google"
		}
		if _, exists := vendorLabels[head]; exists {
			return head
		}
		if head != "" {
			return head
		}
		return "other"
	}
	for _, vp := range vendorPatterns {
		if vp.rx.MatchString(low) {
			return vp.vendor
		}
	}
	return "other"
}

func vendorLabel(v string) string {
	if lbl, ok := vendorLabels[v]; ok {
		return lbl
	}
	return v
}

func (s *Server) modelCatalog(ctx context.Context) ([]map[string]any, []map[string]any, any, error) {
	code, info := s.litellmAPI(ctx, http.MethodGet, "/model/info", nil)
	var models []map[string]any
	if code == 200 {
		if m, ok := info.(map[string]any); ok {
			if rawList, ok := m["data"].([]any); ok {
				for _, item := range rawList {
					if mm, ok := item.(map[string]any); ok && mm != nil {
						models = append(models, mm)
					}
				}
			}
		}
	}
	sources, err := s.store.QueryRows(ctx, "SELECT * FROM console.model_source ORDER BY sort, id")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, m := range models {
		mi, _ := m["model_info"].(map[string]any)
		lp, _ := m["litellm_params"].(map[string]any)
		prov := strOf(mi["litellm_provider"])
		base := strOf(lp["api_base"])
		if base == "" {
			base = strOf(mi["api_base"])
		}
		var matched any
		for _, src := range sources {
			mp := strOf(src["match_provider"])
			mab := strOf(src["match_api_base"])
			hasCheck := false
			ok := true
			if mp != "" {
				hasCheck = true
				rx, rxErr := regexp2.Compile(mp, 0)
				if rxErr != nil {
					ok = false
				} else if m, _ := rx.MatchString(prov); !m {
					ok = false
				}
			}
			if ok && mab != "" {
				hasCheck = true
				rx, rxErr := regexp2.Compile(mab, 0)
				if rxErr != nil {
					ok = false
				} else if m, _ := rx.MatchString(base); !m {
					ok = false
				}
			}
			if hasCheck && ok {
				matched = src["id"]
				break
			}
		}
		m["_source"] = matched
	}
	var errOut any
	if code != 200 {
		errOut = info
	}
	return models, sources, errOut, nil
}

func parseOrcaRouterModel(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	fullID := strings.TrimSpace(strOf(item["id"]))
	if fullID == "" {
		return nil
	}
	var provider, modelSlug string
	if p, sl, ok := strings.Cut(fullID, "/"); ok {
		provider, modelSlug = p, sl
	} else {
		owned := strings.ToLower(strings.TrimSpace(strOf(item["owned_by"])))
		if owned == "" {
			owned = "other"
		}
		provider = owned
		modelSlug = fullID
	}
	top, _ := item["top_provider"].(map[string]any)
	ctxVal := item["context_length"]
	if ctxVal == nil && top != nil {
		ctxVal = top["context_length"]
	}
	ctxLen := toIntPtr(ctxVal)
	maxOutVal := item["max_completion_tokens"]
	if maxOutVal == nil && top != nil {
		maxOutVal = top["max_completion_tokens"]
	}
	maxOut := toIntPtr(maxOutVal)

	pricing, _ := item["pricing"].(map[string]any)
	pCost := toFloatPtr(pricing["prompt"])
	cCost := toFloatPtr(pricing["completion"])
	pPM := toFloatPtr(pricing["prompt_per_million"])
	cPM := toFloatPtr(pricing["completion_per_million"])
	if pPM == nil && pCost != nil {
		v := round6(*pCost * 1_000_000)
		pPM = &v
	}
	if cPM == nil && cCost != nil {
		v := round6(*cCost * 1_000_000)
		cPM = &v
	}
	isFree := (pCost != nil && cCost != nil && *pCost == 0 && *cCost == 0) ||
		strings.HasSuffix(fullID, "-free") || fullID == "orcarouter/free"
	disp := strings.TrimSpace(strOf(item["name"]))
	if disp == "" {
		disp = fullID
	}
	return map[string]any{
		"full_id":                fullID,
		"provider":               provider,
		"model_slug":             modelSlug,
		"display_name":           disp,
		"context_length":         ctxLen,
		"max_completion_tokens":  maxOut,
		"prompt_cost":            pCost,
		"completion_cost":        cCost,
		"prompt_per_million":     pPM,
		"completion_per_million": cPM,
		"is_free":                isFree,
		"raw":                    item,
	}
}

func defaultFetchOrcaRouterRemote(ctx context.Context, base string, client *http.Client) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "agent-console/1.0")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	items, ok := payload["data"].([]any)
	if !ok {
		return nil, fmt.Errorf("카탈로그 응답 형식 오류(data 목록 없음)")
	}
	seen := make(map[string]map[string]any)
	order := make([]string, 0, len(items))
	for _, rawIt := range items {
		it, _ := rawIt.(map[string]any)
		parsed := parseOrcaRouterModel(it)
		if parsed != nil {
			fid := parsed["full_id"].(string)
			if _, exists := seen[fid]; !exists {
				order = append(order, fid)
			}
			seen[fid] = parsed
		}
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("카탈로그 모델 목록 비어 있음")
	}
	out := make([]map[string]any, 0, len(order))
	for _, k := range order {
		out = append(out, seen[k])
	}
	return out, nil
}

func (s *Server) catalogRowsFromDB(ctx context.Context) ([]map[string]any, error) {
	return s.store.QueryRows(ctx,
		`SELECT full_id, provider, model_slug, display_name, context_length, max_completion_tokens,
		 prompt_cost, completion_cost, prompt_per_million, completion_per_million, is_free, fetched_at
		 FROM console.orcarouter_catalog ORDER BY provider, model_slug`,
	)
}

func catalogSummary(rows []map[string]any, fetchedAt any, stale bool, warning *string) map[string]any {
	provMap := make(map[string]map[string]any)
	for _, r := range rows {
		p := strOf(r["provider"])
		entry, ok := provMap[p]
		if !ok {
			entry = map[string]any{"provider": p, "count": 0, "free_count": 0}
			provMap[p] = entry
		}
		entry["count"] = entry["count"].(int) + 1
		if isTruthyAny(r["is_free"]) {
			entry["free_count"] = entry["free_count"].(int) + 1
		}
	}
	providers := make([]map[string]any, 0, len(provMap))
	for _, v := range provMap {
		providers = append(providers, v)
	}
	sort.Slice(providers, func(i, j int) bool {
		return providers[i]["provider"].(string) < providers[j]["provider"].(string)
	})
	return map[string]any{
		"providers":  providers,
		"models":     rows,
		"fetched_at": fetchedAt,
		"stale":      stale,
		"warning":    warning,
	}
}

func (s *Server) fetchOrcaRouterCatalog(ctx context.Context, force bool) (map[string]any, error) {
	s.orcaLock.Lock()
	defer s.orcaLock.Unlock()

	meta, err := s.store.QueryRow(ctx, "SELECT max(fetched_at) AS latest, count(*) AS cnt FROM console.orcarouter_catalog")
	if err != nil {
		return nil, err
	}
	var latest time.Time
	var hasLatest bool
	if meta != nil {
		if t, ok := meta["latest"].(time.Time); ok {
			latest = t.UTC()
			hasLatest = true
		}
	}
	cnt := int64(0)
	if meta != nil {
		cnt = toInt64(meta["cnt"])
	}
	now := time.Now().UTC()
	if !force && cnt > 0 && hasLatest {
		if now.Sub(latest).Seconds() < float64(s.cfg.OrcaRouterCacheTTLSec) {
			rows, err := s.catalogRowsFromDB(ctx)
			if err != nil {
				return nil, err
			}
			return catalogSummary(rows, latest, false, nil), nil
		}
	}

	parsed, err := s.fetchRemoteCatalog(ctx)
	if err != nil {
		log.Printf("orcarouter catalog fetch failed: %v", err)
		var rows []map[string]any
		if cnt > 0 {
			rows, _ = s.catalogRowsFromDB(ctx)
		} else {
			rows = []map[string]any{}
		}
		var latestAny any
		if hasLatest {
			latestAny = latest
		}
		warn := fmt.Sprintf("원격 카탈로그 조회 실패(캐시 사용): %v", err)
		return catalogSummary(rows, latestAny, true, &warn), nil
	}

	fetchedAt := time.Now().UTC()
	fullIDs := make([]string, 0, len(parsed))
	for _, r := range parsed {
		fullIDs = append(fullIDs, strOf(r["full_id"]))
	}
	if err := s.store.WithTx(ctx, func(tx Tx) error {
		for _, row := range parsed {
			if err := tx.Exec(ctx,
				`INSERT INTO console.orcarouter_catalog
				 (full_id, provider, model_slug, display_name, context_length, max_completion_tokens,
				  prompt_cost, completion_cost, prompt_per_million, completion_per_million, is_free, raw, fetched_at)
				 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13)
				 ON CONFLICT (full_id) DO UPDATE SET
				   provider=EXCLUDED.provider,
				   model_slug=EXCLUDED.model_slug,
				   display_name=EXCLUDED.display_name,
				   context_length=EXCLUDED.context_length,
				   max_completion_tokens=EXCLUDED.max_completion_tokens,
				   prompt_cost=EXCLUDED.prompt_cost,
				   completion_cost=EXCLUDED.completion_cost,
				   prompt_per_million=EXCLUDED.prompt_per_million,
				   completion_per_million=EXCLUDED.completion_per_million,
				   is_free=EXCLUDED.is_free,
				   raw=EXCLUDED.raw,
				   fetched_at=EXCLUDED.fetched_at`,
				row["full_id"], row["provider"], row["model_slug"], row["display_name"],
				row["context_length"], row["max_completion_tokens"], row["prompt_cost"],
				row["completion_cost"], row["prompt_per_million"], row["completion_per_million"],
				row["is_free"], mustMarshalJSON(row["raw"]), fetchedAt,
			); err != nil {
				return err
			}
		}
		return tx.Exec(ctx, "DELETE FROM console.orcarouter_catalog WHERE NOT (full_id = ANY($1))", fullIDs)
	}); err != nil {
		return nil, err
	}
	rows, err := s.catalogRowsFromDB(ctx)
	if err != nil {
		return nil, err
	}
	return catalogSummary(rows, fetchedAt, false, nil), nil
}

func (s *Server) getOrcaRouterCatalogEntry(ctx context.Context, fullID string) (map[string]any, error) {
	row, err := s.store.QueryRow(ctx,
		`SELECT full_id, provider, model_slug, display_name, context_length, max_completion_tokens,
		 prompt_cost, completion_cost, prompt_per_million, completion_per_million, is_free
		 FROM console.orcarouter_catalog WHERE full_id = $1`, fullID)
	if err != nil {
		return nil, err
	}
	if row != nil {
		return row, nil
	}
	hasAny, err := s.store.QueryRow(ctx, "SELECT 1 AS ok FROM console.orcarouter_catalog LIMIT 1")
	if err != nil {
		return nil, err
	}
	if hasAny == nil {
		if _, err := s.fetchOrcaRouterCatalog(ctx, true); err != nil {
			return nil, err
		}
		return s.store.QueryRow(ctx,
			`SELECT full_id, provider, model_slug, display_name, context_length, max_completion_tokens,
			 prompt_cost, completion_cost, prompt_per_million, completion_per_million, is_free
			 FROM console.orcarouter_catalog WHERE full_id = $1`, fullID)
	}
	return nil, nil
}

func (s *Server) buildOrcaRouterDeployment(fullID string, cat map[string]any, existingLP map[string]any, modelID string) (map[string]any, map[string]any) {
	lp := make(map[string]any)
	if existingLP != nil {
		for _, k := range orcarouterSafeLPKeys {
			if v, ok := existingLP[k]; ok && v != nil {
				lp[k] = v
			}
		}
	}
	lp["model"] = "openai/" + fullID
	lp["api_base"] = s.cfg.OrcaRouterAPIBase
	lp["api_key"] = s.cfg.OrcaRouterKeyRef

	if pCost := toFloatPtr(cat["prompt_cost"]); pCost != nil {
		lp["input_cost_per_token"] = *pCost
	} else if isTruthyAny(cat["is_free"]) {
		lp["input_cost_per_token"] = 0.0
	}
	if cCost := toFloatPtr(cat["completion_cost"]); cCost != nil {
		lp["output_cost_per_token"] = *cCost
	} else if isTruthyAny(cat["is_free"]) {
		lp["output_cost_per_token"] = 0.0
	}

	if modelID == "" {
		modelID = newUUID()
	}
	mi := map[string]any{"id": modelID}
	if ctxLen := toIntPtr(cat["context_length"]); ctxLen != nil {
		mi["max_input_tokens"] = *ctxLen
	}
	if maxOut := toIntPtr(cat["max_completion_tokens"]); maxOut != nil {
		mi["max_output_tokens"] = *maxOut
	}
	if v, ok := lp["input_cost_per_token"]; ok {
		mi["input_cost_per_token"] = v
	}
	if v, ok := lp["output_cost_per_token"]; ok {
		mi["output_cost_per_token"] = v
	}
	return lp, mi
}

func (s *Server) routerFallbacksMap(ctx context.Context) (map[string]map[string][]string, any) {
	code, rs := s.litellmAPI(ctx, http.MethodGet, "/router/settings", nil)
	rsMap, _ := rs.(map[string]any)
	var cv map[string]any
	if code == 200 && rsMap != nil {
		cv, _ = rsMap["current_values"].(map[string]any)
	}
	out := make(map[string]map[string][]string)
	for _, ftype := range fallbackTypes {
		key := fallbackSettingKeys[ftype]
		entries, _ := cv[key].([]any)
		for _, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			for srcModel, rawTargets := range entry {
				targets, ok := rawTargets.([]any)
				if !ok {
					continue
				}
				slot, exists := out[srcModel]
				if !exists {
					slot = map[string][]string{"general": {}, "context_window": {}, "content_policy": {}}
					out[srcModel] = slot
				}
				list := make([]string, 0, len(targets))
				for _, t := range targets {
					ts := strOf(t)
					if ts != "" {
						list = append(list, ts)
					}
				}
				slot[ftype] = list
			}
		}
	}
	if code == 200 {
		return out, rs
	}
	return out, map[string]any{"status": code, "body": rs}
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	normalizeJSONNumbers(out)
	return out
}

func extractAliasRecord(m map[string]any, srcNames map[string]map[string]any, fbMap map[string]map[string][]string,
	stats, health map[string]map[string]any) map[string]any {
	name := strOf(m["model_name"])
	lp, _ := m["litellm_params"].(map[string]any)
	if lp == nil {
		lp = map[string]any{}
	}
	mi, _ := m["model_info"].(map[string]any)
	if mi == nil {
		mi = map[string]any{}
	}
	upstream := strOf(lp["model"])
	clean := cleanModelID(upstream)
	vendor := inferVendor(upstream, name)
	sourceID := m["_source"]
	src := srcNames[strOf(sourceID)]

	rawExtra, _ := lp["extra_body"].(map[string]any)
	extraCopy := deepCopyMap(rawExtra)
	if extraCopy == nil {
		extraCopy = map[string]any{}
	}
	var enableThinking any
	if ctk, ok := extraCopy["chat_template_kwargs"].(map[string]any); ok {
		if et, exists := ctk["enable_thinking"]; exists {
			enableThinking = isTruthyAny(et)
			delete(ctk, "enable_thinking")
			if len(ctk) == 0 {
				delete(extraCopy, "chat_template_kwargs")
			}
		}
	}
	var extraOut any
	if len(extraCopy) > 0 {
		extraOut = extraCopy
	}

	thinking, _ := lp["thinking"].(map[string]any)
	reasoning := map[string]any{
		"effort":          strOf(lp["reasoning_effort"]),
		"thinking_type":   strOf(thinking["type"]),
		"thinking_budget": thinking["budget_tokens"],
		"enable_thinking": enableThinking,
		"merge_reasoning": isTruthyAny(lp["merge_reasoning_content_in_choices"]),
	}
	params := map[string]any{
		"temperature":           lp["temperature"],
		"top_p":                 lp["top_p"],
		"max_tokens":            lp["max_tokens"],
		"max_completion_tokens": lp["max_completion_tokens"],
		"seed":                  lp["seed"],
		"timeout":               lp["timeout"],
		"max_retries":           lp["max_retries"],
		"rpm":                   lp["rpm"],
		"tpm":                   lp["tpm"],
		"drop_params":           lp["drop_params"],
		"extra_body":            extraOut,
	}
	fbs, ok := fbMap[name]
	if !ok {
		fbs = map[string][]string{"general": {}, "context_window": {}, "content_policy": {}}
	}
	srcName := strOf(src["name"])
	if srcName == "" {
		srcName = "미분류"
	}
	mode := strOf(mi["mode"])
	if mode == "" {
		mode = "chat"
	}
	dbModel := true
	if v, exists := mi["db_model"]; exists {
		dbModel = isTruthyAny(v)
	}
	var statVal any
	if st, ok := stats[name]; ok {
		statVal = st
	}
	var healthVal any
	if h, ok := health[name]; ok {
		healthVal = h
	}
	return map[string]any{
		"model_id":     mi["id"],
		"alias":        name,
		"source_id":    sourceID,
		"source_name":  srcName,
		"source_kind":  src["kind"],
		"upstream":     upstream,
		"clean_model":  clean,
		"vendor":       vendor,
		"vendor_label": vendorLabel(vendor),
		"api_base":     lp["api_base"],
		"mode":         mode,
		"description":  strOf(mi["description"]),
		"blocked":      isTruthyAny(mi["blocked"]),
		"db_model":     dbModel,
		"reasoning":    reasoning,
		"params":       params,
		"limits": map[string]any{
			"max_input_tokens":      mi["max_input_tokens"],
			"max_output_tokens":     mi["max_output_tokens"],
			"input_cost_per_token":  mi["input_cost_per_token"],
			"output_cost_per_token": mi["output_cost_per_token"],
		},
		"fallbacks": fbs,
		"stats":     statVal,
		"health":    healthVal,
	}
}

func (s *Server) buildUnifiedCatalog(ctx context.Context, refresh bool) (map[string]any, error) {
	orca, err := s.fetchOrcaRouterCatalog(ctx, refresh)
	if err != nil {
		return nil, err
	}
	liveModels, sources, _, err := s.modelCatalog(ctx)
	if err != nil {
		return nil, err
	}
	srcByID := make(map[string]map[string]any, len(sources))
	for _, src := range sources {
		srcByID[strOf(src["id"])] = src
	}

	items := make([]map[string]any, 0)
	type srcUpKey struct{ sid, up string }
	seen := make(map[srcUpKey]bool)

	orcaSrc := srcByID["orca-router"]
	if orcaSrc == nil {
		orcaSrc = map[string]any{"id": "orca-router", "name": "Orca Router", "kind": "router"}
	}
	orcaKind := strOf(orcaSrc["kind"])
	if orcaKind == "" {
		orcaKind = "router"
	}
	if orcaModels, ok := orca["models"].([]map[string]any); ok {
		for _, r := range orcaModels {
			fid := strOf(r["full_id"])
			upstream := "openai/" + fid
			vendor := inferVendor(upstream, fid)
			seen[srcUpKey{"orca-router", upstream}] = true
			disp := strOf(r["display_name"])
			if disp == "" {
				disp = fid
			}
			items = append(items, map[string]any{
				"catalog_id":             "orca-router::" + upstream,
				"source_id":              "orca-router",
				"source_name":            orcaSrc["name"],
				"source_kind":            orcaKind,
				"vendor":                 vendor,
				"vendor_label":           vendorLabel(vendor),
				"full_id":                fid,
				"model_slug":             r["model_slug"],
				"display_name":           disp,
				"upstream":               upstream,
				"api_base":               s.cfg.OrcaRouterAPIBase,
				"mode":                   "chat",
				"context_length":         r["context_length"],
				"max_completion_tokens":  r["max_completion_tokens"],
				"prompt_cost":            r["prompt_cost"],
				"completion_cost":        r["completion_cost"],
				"prompt_per_million":     r["prompt_per_million"],
				"completion_per_million": r["completion_per_million"],
				"is_free":                isTruthyAny(r["is_free"]),
			})
		}
	}

	for _, m := range liveModels {
		lp, _ := m["litellm_params"].(map[string]any)
		mi, _ := m["model_info"].(map[string]any)
		upstream := strings.TrimSpace(strOf(lp["model"]))
		if upstream == "" {
			continue
		}
		sid := strOf(m["_source"])
		src := srcByID[sid]
		if sid == "" || strOf(src["kind"]) == "virtual" {
			continue
		}
		k := srcUpKey{sid, upstream}
		if seen[k] {
			continue
		}
		seen[k] = true
		clean := cleanModelID(upstream)
		vendor := inferVendor(upstream, strOf(m["model_name"]))
		slug := clean
		if _, after, ok := strings.Cut(clean, "/"); ok {
			slug = after
		}
		pVal := mi["input_cost_per_token"]
		if pVal == nil {
			pVal = lp["input_cost_per_token"]
		}
		cVal := mi["output_cost_per_token"]
		if cVal == nil {
			cVal = lp["output_cost_per_token"]
		}
		pCost := toFloatPtr(pVal)
		cCost := toFloatPtr(cVal)
		isFree := strOf(src["kind"]) == "onprem" || (pCost != nil && cCost != nil && *pCost == 0 && *cCost == 0)
		var pPM, cPM *float64
		if pCost != nil {
			v := round6(*pCost * 1_000_000)
			pPM = &v
		}
		if cCost != nil {
			v := round6(*cCost * 1_000_000)
			cPM = &v
		}
		srcName := strOf(src["name"])
		if srcName == "" {
			srcName = sid
		}
		srcKind := strOf(src["kind"])
		if srcKind == "" {
			srcKind = "other"
		}
		mode := strOf(mi["mode"])
		if mode == "" {
			mode = "chat"
		}
		items = append(items, map[string]any{
			"catalog_id":             sid + "::" + upstream,
			"source_id":              sid,
			"source_name":            srcName,
			"source_kind":            srcKind,
			"vendor":                 vendor,
			"vendor_label":           vendorLabel(vendor),
			"full_id":                clean,
			"model_slug":             slug,
			"display_name":           clean,
			"upstream":               upstream,
			"api_base":               lp["api_base"],
			"mode":                   mode,
			"context_length":         toIntPtr(mi["max_input_tokens"]),
			"max_completion_tokens":  toIntPtr(mi["max_output_tokens"]),
			"prompt_cost":            pCost,
			"completion_cost":        cCost,
			"prompt_per_million":     pPM,
			"completion_per_million": cPM,
			"is_free":                isFree,
		})
	}

	if claudeSrc := srcByID["claude-api"]; claudeSrc != nil {
		srcKind := strOf(claudeSrc["kind"])
		if srcKind == "" {
			srcKind = "cloud_api"
		}
		for _, bm := range claudeBuiltinModels {
			k := srcUpKey{"claude-api", bm.upstream}
			if seen[k] {
				continue
			}
			seen[k] = true
			_, slug, _ := strings.Cut(bm.upstream, "/")
			items = append(items, map[string]any{
				"catalog_id":             "claude-api::" + bm.upstream,
				"source_id":              "claude-api",
				"source_name":            claudeSrc["name"],
				"source_kind":            srcKind,
				"vendor":                 "anthropic",
				"vendor_label":           vendorLabel("anthropic"),
				"full_id":                bm.upstream,
				"model_slug":             slug,
				"display_name":           bm.display,
				"upstream":               bm.upstream,
				"api_base":               nil,
				"mode":                   "chat",
				"context_length":         bm.ctxLen,
				"max_completion_tokens":  bm.maxOut,
				"prompt_cost":            bm.pCost,
				"completion_cost":        bm.cCost,
				"prompt_per_million":     round6(bm.pCost * 1_000_000),
				"completion_per_million": round6(bm.cCost * 1_000_000),
				"is_free":                false,
			})
		}
	}

	srcOrder := make([]string, 0, len(sources))
	srcCounts := make(map[string]map[string]any)
	for _, src := range sources {
		if strOf(src["kind"]) == "virtual" {
			continue
		}
		sid := strOf(src["id"])
		srcOrder = append(srcOrder, sid)
		srcCounts[sid] = map[string]any{
			"id": sid, "name": src["name"], "kind": src["kind"], "count": 0, "free_count": 0,
		}
	}
	vendorCounts := make(map[string]map[string]any)
	for _, it := range items {
		sid := strOf(it["source_id"])
		sc, ok := srcCounts[sid]
		if !ok {
			srcOrder = append(srcOrder, sid)
			sc = map[string]any{
				"id": sid, "name": it["source_name"], "kind": it["source_kind"], "count": 0, "free_count": 0,
			}
			srcCounts[sid] = sc
		}
		sc["count"] = sc["count"].(int) + 1
		if isTruthyAny(it["is_free"]) {
			sc["free_count"] = sc["free_count"].(int) + 1
		}

		v := strOf(it["vendor"])
		vc, ok := vendorCounts[v]
		if !ok {
			vc = map[string]any{
				"vendor": v, "label": it["vendor_label"], "count": 0, "free_count": 0,
			}
			vendorCounts[v] = vc
		}
		vc["count"] = vc["count"].(int) + 1
		if isTruthyAny(it["is_free"]) {
			vc["free_count"] = vc["free_count"].(int) + 1
		}
	}

	sort.Slice(items, func(i, j int) bool {
		si, sj := strOf(items[i]["source_id"]), strOf(items[j]["source_id"])
		if si != sj {
			return si < sj
		}
		vi, vj := strOf(items[i]["vendor"]), strOf(items[j]["vendor"])
		if vi != vj {
			return vi < vj
		}
		return strOf(items[i]["model_slug"]) < strOf(items[j]["model_slug"])
	})
	srcList := make([]map[string]any, 0, len(srcOrder))
	for _, sid := range srcOrder {
		srcList = append(srcList, srcCounts[sid])
	}
	vendorList := make([]map[string]any, 0, len(vendorCounts))
	for _, vc := range vendorCounts {
		vendorList = append(vendorList, vc)
	}
	sort.Slice(vendorList, func(i, j int) bool {
		ci, cj := vendorList[i]["count"].(int), vendorList[j]["count"].(int)
		if ci != cj {
			return ci > cj
		}
		return vendorList[i]["vendor"].(string) < vendorList[j]["vendor"].(string)
	})
	return map[string]any{
		"sources":    srcList,
		"vendors":    vendorList,
		"models":     items,
		"fetched_at": orca["fetched_at"],
		"stale":      isTruthyAny(orca["stale"]),
		"warning":    orca["warning"],
	}, nil
}

func validateFallbacksInput(rawFB any, selfAlias string) (map[string][]string, *APIError) {
	if rawFB == nil {
		return map[string][]string{}, nil
	}
	m, ok := rawFB.(map[string]any)
	if !ok {
		return nil, newAPIError(http.StatusBadRequest, "fallbacks는 객체(general·context_window·content_policy) 형식 필수")
	}
	out := make(map[string][]string)
	for _, ftype := range fallbackTypes {
		vals, exists := m[ftype]
		if !exists {
			continue
		}
		if vals == nil {
			out[ftype] = []string{}
			continue
		}
		list, ok := vals.([]any)
		if !ok {
			if strList, okStr := vals.([]string); okStr {
				list = make([]any, len(strList))
				for i, s := range strList {
					list[i] = s
				}
			} else {
				return nil, newAPIError(http.StatusBadRequest, fmt.Sprintf("fallbacks.%s는 문자열 목록 필수", ftype))
			}
		}
		cleaned := make([]string, 0, len(list))
		seen := make(map[string]bool)
		for _, v := range list {
			s, ok := v.(string)
			if !ok {
				return nil, newAPIError(http.StatusBadRequest, fmt.Sprintf("fallbacks.%s 항목은 문자열 필수", ftype))
			}
			t := strings.TrimSpace(s)
			if t == "" || t == selfAlias || seen[t] {
				continue
			}
			seen[t] = true
			cleaned = append(cleaned, t)
		}
		out[ftype] = cleaned
	}
	return out, nil
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func (s *Server) buildAliasDeployment(body, catalog, existing map[string]any, modelID string) (string, map[string]any, map[string]any, *APIError) {
	rawAlias, hasAlias := body["alias"]
	if !hasAlias || rawAlias == nil {
		rawAlias = body["model_name"]
	}
	var alias string
	if rawAlias == nil {
		if existing == nil {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "별칭(alias) 필수")
		}
		alias = strOf(existing["model_name"])
	} else {
		strAlias, ok := rawAlias.(string)
		if !ok {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "별칭은 문자열 필수")
		}
		alias = strings.TrimSpace(strAlias)
		if alias == "" || !modelAliasRe.MatchString(alias) {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "별칭 형식 오류(영문·숫자 시작, 영문·숫자·._- 64자 이하)")
		}
	}

	existingLP, _ := existing["litellm_params"].(map[string]any)
	if existingLP == nil {
		existingLP = map[string]any{}
	}
	existingMI, _ := existing["model_info"].(map[string]any)
	if existingMI == nil {
		existingMI = map[string]any{}
	}

	catalogID := ""
	if cid, ok := body["catalog_id"].(string); ok {
		catalogID = strings.TrimSpace(cid)
	}
	var catModels []map[string]any
	switch cm := catalog["models"].(type) {
	case []map[string]any:
		catModels = cm
	case []any:
		for _, el := range cm {
			if mm, ok := el.(map[string]any); ok {
				catModels = append(catModels, mm)
			}
		}
	}

	var catEntry map[string]any
	if catalogID != "" {
		for _, m := range catModels {
			if strOf(m["catalog_id"]) == catalogID {
				catEntry = m
				break
			}
		}
	}

	sourceID := strings.TrimSpace(strOf(body["source_id"]))
	if sourceID == "" {
		sourceID = strings.TrimSpace(strOf(catEntry["source_id"]))
	}
	if sourceID == "" && existing != nil {
		sourceID = strings.TrimSpace(strOf(existing["_source"]))
	}

	upstream := strings.TrimSpace(strOf(body["upstream"]))
	if upstream == "" {
		upstream = strings.TrimSpace(strOf(catEntry["upstream"]))
	}
	if upstream == "" {
		upstream = strings.TrimSpace(strOf(existingLP["model"]))
	}
	if upstream == "" {
		return "", nil, nil, newAPIError(http.StatusBadRequest, "원 모델(upstream 또는 catalog_id) 필수")
	}
	if hasWhitespace(upstream) || len(upstream) > 200 {
		return "", nil, nil, newAPIError(http.StatusBadRequest, "원 모델 ID 형식 오류")
	}

	if catEntry == nil {
		for _, m := range catModels {
			if strOf(m["upstream"]) == upstream && (sourceID == "" || strOf(m["source_id"]) == sourceID) {
				catEntry = m
				break
			}
		}
		if catEntry == nil && sourceID == "orca-router" && !strings.HasPrefix(upstream, "openai/") {
			for _, m := range catModels {
				if strOf(m["source_id"]) == "orca-router" && strOf(m["full_id"]) == upstream {
					catEntry = m
					upstream = strOf(m["upstream"])
					break
				}
			}
		}
	}

	specs := s.providerSpecs()
	if sourceID == "orca-router" && !strings.HasPrefix(upstream, "openai/") {
		upstream = "openai/" + upstream
	} else if spec, ok := specs[sourceID]; ok && !strings.Contains(upstream, "/") {
		upstream = spec[0] + "/" + upstream
	}

	lp := make(map[string]any)
	for _, k := range []string{"allow_client_keepalive_override", "use_in_pass_through", "use_litellm_proxy",
		"use_xai_oauth", "complexity_router_config", "auto_router_config"} {
		if v, ok := existingLP[k]; ok && v != nil {
			lp[k] = v
		}
	}
	lp["model"] = upstream

	var reqAPIBase *string
	if rawAB, exists := body["api_base"]; exists && rawAB != nil {
		abStr, ok := rawAB.(string)
		if !ok {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "api_base는 문자열 필수")
		}
		trimmed := strings.TrimSpace(abStr)
		reqAPIBase = &trimmed
	}

	if sourceID == "orca-router" {
		lp["api_base"] = s.cfg.OrcaRouterAPIBase
		lp["api_key"] = s.cfg.OrcaRouterKeyRef
	} else if spec, ok := specs[sourceID]; ok {
		lp["api_key"] = spec[1]
		if reqAPIBase != nil && *reqAPIBase != "" {
			lp["api_base"] = *reqAPIBase
		}
	} else {
		if reqAPIBase != nil && *reqAPIBase != "" {
			lp["api_base"] = *reqAPIBase
		} else if existingLP["api_base"] != nil && strOf(existingLP["api_base"]) != "" {
			lp["api_base"] = existingLP["api_base"]
		}
		if existingLP["api_key"] != nil && strOf(existingLP["api_key"]) != "" {
			lp["api_key"] = existingLP["api_key"]
		}
	}

	if catEntry != nil {
		if p := toFloatPtr(catEntry["prompt_cost"]); p != nil {
			lp["input_cost_per_token"] = *p
		} else if isTruthyAny(catEntry["is_free"]) {
			lp["input_cost_per_token"] = 0.0
		}
		if c := toFloatPtr(catEntry["completion_cost"]); c != nil {
			lp["output_cost_per_token"] = *c
		} else if isTruthyAny(catEntry["is_free"]) {
			lp["output_cost_per_token"] = 0.0
		}
	} else {
		for _, k := range []string{"input_cost_per_token", "output_cost_per_token"} {
			if existingLP[k] != nil {
				lp[k] = existingLP[k]
			}
		}
	}

	_, hasReasoning := body["reasoning"]
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning == nil {
		reasoning = map[string]any{}
	}
	if !hasReasoning && existing != nil {
		if eff := strOf(existingLP["reasoning_effort"]); eff != "" {
			lp["reasoning_effort"] = eff
		}
		if th, ok := existingLP["thinking"].(map[string]any); ok {
			lp["thinking"] = th
		}
		lp["merge_reasoning_content_in_choices"] = isTruthyAny(existingLP["merge_reasoning_content_in_choices"])
	} else {
		effort := ""
		if eStr, ok := reasoning["effort"].(string); ok {
			effort = strings.TrimSpace(eStr)
		}
		if !containsStr(validReasoningEfforts, effort) {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "reasoning.effort 허용값: (기본), none, minimal, low, medium, high, xhigh, max")
		}
		if effort != "" {
			lp["reasoning_effort"] = effort
		}
		thinkingType := ""
		if tt, ok := reasoning["thinking_type"].(string); ok {
			thinkingType = strings.TrimSpace(tt)
		}
		if !containsStr(validThinkingTypes, thinkingType) {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "reasoning.thinking_type 허용값: enabled, disabled 또는 비움")
		}
		if thinkingType == "enabled" {
			th := map[string]any{"type": "enabled"}
			if budget := toIntPtr(reasoning["thinking_budget"]); budget != nil {
				if *budget < 1024 {
					return "", nil, nil, newAPIError(http.StatusBadRequest, "thinking_budget는 1024 이상 정수 필수")
				}
				th["budget_tokens"] = *budget
			}
			lp["thinking"] = th
		} else if thinkingType == "disabled" {
			lp["thinking"] = map[string]any{"type": "disabled"}
		}
		if mr, exists := reasoning["merge_reasoning"]; exists {
			lp["merge_reasoning_content_in_choices"] = isTruthyAny(mr)
		} else {
			lp["merge_reasoning_content_in_choices"] = isTruthyAny(existingLP["merge_reasoning_content_in_choices"])
		}
	}

	_, hasParams := body["params"]
	params, _ := body["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	var eb map[string]any
	if !hasParams && existing != nil {
		for _, k := range []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "seed",
			"timeout", "max_retries", "rpm", "tpm", "drop_params"} {
			if existingLP[k] != nil {
				lp[k] = existingLP[k]
			}
		}
		if exEB, ok := existingLP["extra_body"].(map[string]any); ok && len(exEB) > 0 {
			eb = deepCopyMap(exEB)
		} else {
			eb = map[string]any{}
		}
	} else {
		if temp := toFloatPtr(params["temperature"]); temp != nil {
			if *temp < 0.0 || *temp > 2.0 {
				return "", nil, nil, newAPIError(http.StatusBadRequest, "temperature 범위는 0~2")
			}
			lp["temperature"] = *temp
		}
		if topP := toFloatPtr(params["top_p"]); topP != nil {
			if *topP < 0.0 || *topP > 1.0 {
				return "", nil, nil, newAPIError(http.StatusBadRequest, "top_p 범위는 0~1")
			}
			lp["top_p"] = *topP
		}
		for _, intKey := range []string{"max_tokens", "max_completion_tokens", "seed", "max_retries", "rpm", "tpm"} {
			if val := toIntPtr(params[intKey]); val != nil {
				lp[intKey] = *val
			}
		}
		if timeout := toFloatPtr(params["timeout"]); timeout != nil {
			if *timeout <= 0 {
				return "", nil, nil, newAPIError(http.StatusBadRequest, "timeout은 0보다 큰 값 필수")
			}
			lp["timeout"] = *timeout
		}
		if dp, exists := params["drop_params"]; exists && dp != nil {
			lp["drop_params"] = isTruthyAny(dp)
		}
		if rawEB, exists := params["extra_body"]; exists && rawEB != nil {
			ebMap, ok := rawEB.(map[string]any)
			if !ok {
				return "", nil, nil, newAPIError(http.StatusBadRequest, "extra_body는 JSON 객체 필수")
			}
			eb = deepCopyMap(ebMap)
		} else {
			eb = map[string]any{}
		}
	}

	if hasReasoning {
		if et, exists := reasoning["enable_thinking"]; exists && et != nil {
			etBool, ok := et.(bool)
			if !ok {
				return "", nil, nil, newAPIError(http.StatusBadRequest, "reasoning.enable_thinking은 boolean 또는 null 필수")
			}
			ctk, _ := eb["chat_template_kwargs"].(map[string]any)
			if ctk == nil {
				ctk = map[string]any{}
			}
			ctk["enable_thinking"] = etBool
			eb["chat_template_kwargs"] = ctk
		} else if ctk, ok := eb["chat_template_kwargs"].(map[string]any); ok {
			delete(ctk, "enable_thinking")
			if len(ctk) == 0 {
				delete(eb, "chat_template_kwargs")
			}
		}
	}
	if len(eb) > 0 {
		lp["extra_body"] = eb
	}

	mode := strings.TrimSpace(strOf(body["mode"]))
	if mode == "" {
		mode = strings.TrimSpace(strOf(catEntry["mode"]))
	}
	if mode == "" {
		mode = strings.TrimSpace(strOf(existingMI["mode"]))
	}
	if mode == "" {
		mode = "chat"
	}
	if !containsStr(validModes, mode) {
		return "", nil, nil, newAPIError(http.StatusBadRequest, "mode 허용값: "+strings.Join(validModes, ", "))
	}
	if modelID == "" {
		modelID = newUUID()
	}
	mi := map[string]any{"id": modelID, "mode": mode}
	if desc, exists := body["description"]; exists && desc != nil {
		descStr, ok := desc.(string)
		if !ok {
			return "", nil, nil, newAPIError(http.StatusBadRequest, "description은 문자열 필수")
		}
		if trimmed := strings.TrimSpace(descStr); trimmed != "" {
			mi["description"] = clipStrRunes(trimmed, 300)
		}
	} else if exDesc := strOf(existingMI["description"]); exDesc != "" {
		mi["description"] = exDesc
	}

	if catEntry != nil {
		if ctxLen := toIntPtr(catEntry["context_length"]); ctxLen != nil {
			mi["max_input_tokens"] = *ctxLen
		}
		if maxOut := toIntPtr(catEntry["max_completion_tokens"]); maxOut != nil {
			mi["max_output_tokens"] = *maxOut
		}
	} else {
		for _, k := range []string{"max_input_tokens", "max_output_tokens"} {
			if existingMI[k] != nil {
				mi[k] = existingMI[k]
			}
		}
	}
	if v, ok := lp["input_cost_per_token"]; ok {
		mi["input_cost_per_token"] = v
	}
	if v, ok := lp["output_cost_per_token"]; ok {
		mi["output_cost_per_token"] = v
	}
	return alias, lp, mi, nil
}

func (s *Server) syncAliasFallbacks(ctx context.Context, alias string, desired map[string][]string,
	prevAlias string, prevFBs map[string][]string) ([]map[string]any, *APIError) {
	var results []map[string]any
	if prevAlias != "" && prevAlias != alias {
		for _, ftype := range fallbackTypes {
			if len(prevFBs[ftype]) > 0 {
				code, _ := s.litellmAPI(ctx, http.MethodDelete,
					fmt.Sprintf("/fallback/%s?fallback_type=%s", url.PathEscape(prevAlias), ftype), nil)
				results = append(results, map[string]any{"op": "delete_old", "model": prevAlias, "type": ftype, "status": code})
			}
		}
	}
	for ftype, targets := range desired {
		if len(targets) > 0 {
			code, res := s.litellmAPI(ctx, http.MethodPost, "/fallback", map[string]any{
				"model":           alias,
				"fallback_models": targets,
				"fallback_type":   ftype,
			})
			results = append(results, map[string]any{"op": "set", "model": alias, "type": ftype, "targets": targets, "status": code})
			if code < 200 || code >= 300 {
				st := http.StatusBadGateway
				if code >= 400 {
					st = code
				}
				return results, newAPIError(st, fmt.Sprintf("폴백 설정 실패(%s): %v", ftype, res))
			}
		} else if len(prevFBs[ftype]) > 0 {
			code, res := s.litellmAPI(ctx, http.MethodDelete,
				fmt.Sprintf("/fallback/%s?fallback_type=%s", url.PathEscape(alias), ftype), nil)
			results = append(results, map[string]any{"op": "delete", "model": alias, "type": ftype, "status": code})
			if code != 200 && code != 204 && code != 404 {
				st := http.StatusBadGateway
				if code >= 400 {
					st = code
				}
				return results, newAPIError(st, fmt.Sprintf("폴백 해제 실패(%s): %v", ftype, res))
			}
		}
	}
	return results, nil
}

func hasWhitespace(s string) bool {
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
			return true
		}
	}
	return false
}

func clipStrRunes(s string, max int) string {
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func isTruthyAny(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	default:
		return true
	}
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		n, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
		return n
	}
}
