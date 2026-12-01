package server

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent-console/internal/indexer"
)

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{
		"actor": s.Actor(r),
		"admin": s.IsAdmin(r),
		"tz":    s.displayTZ,
	})
	return nil
}

func (s *Server) indexerStatus(ctx context.Context) (map[string]any, error) {
	st, err := s.store.QueryRow(ctx, `SELECT s.*, extract(epoch FROM now() - s.last_run_at) AS lag_seconds,
		(SELECT max("startTime") FROM "LiteLLM_SpendLogs") AT TIME ZONE 'UTC' AS newest_log
		FROM console.indexer_state s WHERE s.name='spendlogs'`)
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = map[string]any{}
	}
	lagPtr := toFloatPtr(st["lag_seconds"])
	if lagPtr != nil {
		st["lag_seconds"] = *lagPtr
	} else {
		st["lag_seconds"] = nil
	}

	intervalSec := 10
	overlapMin := 30
	var lastRun map[string]any = map[string]any{}
	if s.spendIx != nil {
		intervalSec = s.spendIx.IntervalSeconds()
		overlapMin = s.spendIx.OverlapMinutes()
		lastRun = s.spendIx.Stats()
	}
	limit := intervalSec * 6
	if limit < 60 {
		limit = 60
	}
	stale := lagPtr == nil || *lagPtr > float64(limit)
	var backlog any
	if nl, ok1 := st["newest_log"].(time.Time); ok1 {
		if wm, ok2 := st["watermark"].(time.Time); ok2 {
			diff := nl.Sub(wm).Seconds()
			if diff < 0 {
				diff = 0
			}
			backlog = diff
		}
	}
	ok := !stale && isEmptyVal(st["last_error"])

	st["stale_after_seconds"] = limit
	st["stale"] = stale
	st["backlog_seconds"] = backlog
	st["ok"] = ok
	st["enabled"] = s.cfg.IndexerEnabled
	st["interval_seconds"] = intervalSec
	st["overlap_minutes"] = overlapMin
	st["last_run"] = lastRun
	return st, nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	authed := s.hasBearerToken(r) || s.hasEdgeSecret(r)
	st, err := s.indexerStatus(r.Context())
	if err != nil {
		log.Printf("health: DB 확인 실패 %v", err)
		if authed {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "db": false, "error": "DB 연결 실패"})
		} else {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false})
		}
		return nil
	}
	ok := isTruthyAny(st["ok"])
	code := http.StatusOK
	if !ok {
		code = http.StatusServiceUnavailable
	}
	if !authed {
		writeJSON(w, code, map[string]any{"ok": ok})
		return nil
	}
	ixSummary := make(map[string]any, 7)
	for _, k := range []string{"last_run_at", "lag_seconds", "stale", "stale_after_seconds", "backlog_seconds", "last_error", "watermark"} {
		ixSummary[k] = st[k]
	}
	writeJsonable(w, code, map[string]any{"ok": ok, "db": true, "indexer": ixSummary})
	return nil
}

func (s *Server) handleFilters(w http.ResponseWriter, r *http.Request) error {
	s.filtersMu.Lock()
	defer s.filtersMu.Unlock()
	if s.filtersData == nil || time.Since(s.filtersAt) > 60*time.Second {
		row, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT
			(SELECT array_agg(DISTINCT metadata->>'user_api_key_alias') FROM %s WHERE metadata->>'user_api_key_alias' IS NOT NULL) AS aliases,
			(SELECT array_agg(DISTINCT model) FROM %s WHERE model <> '') AS models,
			(SELECT array_agg(DISTINCT call_type) FROM %s) AS call_types,
			(SELECT array_agg(DISTINCT tool_name) FROM console.tool_call) AS tools`, slTable, slTable, slTable))
		if err != nil {
			return err
		}
		res := make(map[string]any, 4)
		for _, k := range []string{"aliases", "models", "call_types", "tools"} {
			var strs []string
			if row != nil {
				strs = sortedStrSlice(row[k])
			} else {
				strs = []string{}
			}
			res[k] = strs
		}
		s.filtersData = res
		s.filtersAt = time.Now()
	}
	writeJSON(w, http.StatusOK, s.filtersData)
	return nil
}

func sortedStrSlice(v any) []string {
	out := make([]string, 0)
	if v == nil {
		return out
	}
	switch x := v.(type) {
	case []any:
		for _, el := range x {
			if el != nil {
				out = append(out, fmt.Sprint(el))
			}
		}
	case []string:
		out = append(out, x...)
	}
	sort.Strings(out)
	return out
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 24)
	if apiErr != nil {
		return apiErr
	}
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	p := pgx.NamedArgs{"t0": t0, "t1": t1, "tz": s.displayTZ}
	kpi, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`WITH tc AS (
		  SELECT count(*) AS tool_calls,
				 count(*) FILTER (WHERE risk_level IS NOT NULL) AS risky,
				 count(*) FILTER (WHERE kind = 'agent') AS agent_calls
		  FROM console.tool_call WHERE called_at BETWEEN @t0 AND @t1
		)
		SELECT count(*) AS requests, count(*) FILTER (WHERE s.status='failure') AS failures,
		coalesce(sum(s.spend),0) AS spend, coalesce(sum(s.total_tokens),0) AS tokens,
		count(DISTINCT %s) AS sessions,
		(SELECT count(DISTINCT %s) FROM %s WHERE s."startTime" >= (now() AT TIME ZONE 'UTC') - interval '10 minutes') AS active_sessions,
		(SELECT tool_calls FROM tc) AS tool_calls,
		(SELECT risky FROM tc) AS risky,
		(SELECT agent_calls FROM tc) AS agent_calls,
		(SELECT count(*) FROM console.install_event i JOIN console.tool_call t USING (fmt, call_id)
		  WHERE t.called_at BETWEEN @t0 AND @t1) AS installs,
		count(*) FILTER (WHERE (CASE WHEN rm.request_id IS NOT NULL THEN rm.attempted_fallbacks
		  ELSE coalesce((s.metadata->>'attempted_fallbacks')::int,0) END) > 0) AS fallbacks
		FROM %s
		LEFT JOIN console.request_meta rm ON rm.request_id = s.request_id
		WHERE s."startTime" BETWEEN @t0 AND @t1`, sidExpr, sidExpr, slsJoin, slsJoin), p)
	if err != nil {
		return err
	}
	if kpi == nil {
		kpi = map[string]any{}
	}
	reqs := toInt64(kpi["requests"])
	fails := toInt64(kpi["failures"])
	if reqs > 0 {
		kpi["success_rate"] = math.Round(1000.0*float64(reqs-fails)/float64(reqs)) / 10.0
	} else {
		kpi["success_rate"] = nil
	}

	bucket := BucketOf(hours)
	series, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS t,
		coalesce(CASE WHEN rm.request_id IS NOT NULL THEN rm.key_alias
		  ELSE coalesce(vt.key_alias, s.metadata->>'user_api_key_alias') END, '(키 없음)') AS g,
		count(*) AS n, count(*) FILTER (WHERE s.status='failure') AS fail, coalesce(sum(s.spend),0) AS spend
		FROM %s s
		LEFT JOIN console.request_meta rm ON rm.request_id = s.request_id
		LEFT JOIN "LiteLLM_VerificationToken" vt ON vt.token = s.api_key
		WHERE s."startTime" BETWEEN @t0 AND @t1 GROUP BY 1,2 ORDER BY 1`, BucketSQL(`s."startTime"`, bucket, true), slTable), p)
	if err != nil {
		return err
	}
	recentTools, err := s.store.QueryRows(r.Context(), `SELECT t.fmt, t.call_id, t.called_at, t.key_alias, t.session_id, t.tool_name, left(t.command,300) AS command,
		t.risk_level, o.exit_code, o.is_error FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		ORDER BY t.called_at DESC LIMIT 12`)
	if err != nil {
		return err
	}
	recentErrors, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT request_id, "startTime", model, model_group, call_type,
		coalesce(nullif(requester_ip_address,''), metadata->>'requester_ip_address') AS requester_ip,
		metadata->>'user_api_key_alias' AS alias,
		left(coalesce(metadata->'error_information'->>'error_message', metadata->'error_information'->>'error_class'),300) AS error
		FROM %s WHERE status='failure' ORDER BY "startTime" DESC LIMIT 6`, slTable))
	if err != nil {
		return err
	}
	for _, er := range recentErrors {
		er["api_format"] = indexer.APIFormatOf(strOf(er["call_type"]))
	}
	budgets, err := s.store.QueryRows(r.Context(), `SELECT token, key_alias, spend, max_budget, budget_duration, budget_reset_at, blocked, last_active
		FROM "LiteLLM_VerificationToken" ORDER BY (CASE WHEN max_budget > 0 THEN spend/max_budget ELSE 0 END) DESC, spend DESC LIMIT 10`)
	if err != nil {
		return err
	}
	latency, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT model,
		coalesce(array_agg(DISTINCT model_group) FILTER (WHERE model_group <> ''), ARRAY[]::text[]) AS aliases,
		count(*) AS n,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p50,
		percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p95,
		count(*) FILTER (WHERE status='failure') AS fail
		FROM %s WHERE "startTime" BETWEEN @t0 AND @t1 AND model <> '' GROUP BY 1 ORDER BY 3 DESC LIMIT 10`, slTable), p)
	if err != nil {
		return err
	}
	buckets, err := s.bucketList(r.Context(), t0, t1, bucket)
	if err != nil {
		return err
	}
	ixStatus, err := s.indexerStatus(r.Context())
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"kpi":           kpi,
		"bucket":        bucket,
		"buckets":       buckets,
		"series":        series,
		"recent_tools":  recentTools,
		"recent_errors": recentErrors,
		"budgets":       budgets,
		"latency":       latency,
		"indexer":       ixStatus,
		"t0":            t0,
		"t1":            t1,
	})
	return nil
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 50, 1, 500)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	start := queryStrDefault(r, "start", "")
	end := queryStrDefault(r, "end", "")
	t0, t1, apiErr := TimeWindow(&hours, start, end)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	qStr := Like(queryStrDefault(r, "q", ""))
	p := pgx.NamedArgs{"t0": t0, "t1": t1, "alias": alias, "q": qStr, "limit": limit, "offset": offset}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`WITH s AS (
		SELECT %s AS session_id, min(s."startTime") AS started, max(coalesce(s."endTime",s."startTime")) AS ended, count(*) AS requests,
		  count(*) FILTER (WHERE s.status='failure') AS failures, coalesce(sum(s.spend),0) AS spend,
		  coalesce(sum(s.total_tokens),0) AS tokens, array_agg(DISTINCT s.metadata->>'user_api_key_alias') AS aliases,
		  array_agg(DISTINCT s.model) AS models, array_agg(DISTINCT s.call_type) AS call_types
		FROM %s WHERE %s IS NOT NULL AND s."startTime" BETWEEN @t0 AND @t1
		  AND (@alias::text IS NULL OR s.metadata->>'user_api_key_alias' = @alias)
		GROUP BY 1)
	  SELECT s.*, count(*) OVER () AS total,
		(SELECT count(*) FROM console.tool_call t WHERE t.session_id = s.session_id) AS tool_calls,
		(SELECT count(*) FROM console.tool_call t WHERE t.session_id = s.session_id AND t.risk_level IS NOT NULL) AS risky
	  FROM s WHERE @q::text IS NULL OR s.session_id ILIKE @q OR array_to_string(s.aliases, ' ') ILIKE @q
		OR EXISTS (SELECT 1 FROM console.tool_call t WHERE t.session_id = s.session_id AND t.command ILIKE @q)
	  ORDER BY ended DESC LIMIT @limit OFFSET @offset`, sidExpr, slsJoin, sidExpr), p)
	if err != nil {
		return err
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
	return nil
}

func lastUserText(req map[string]any) *string {
	if req == nil {
		return nil
	}
	if s, ok := req["input"].(string); ok {
		return &s
	}
	if inp, ok := req["input"].([]any); ok {
		for i := len(inp) - 1; i >= 0; i-- {
			it, _ := inp[i].(map[string]any)
			if it == nil {
				continue
			}
			tp := strOf(it["type"])
			if tp == "" {
				tp = "message"
			}
			if tp == "message" && strOf(it["role"]) == "user" {
				t := indexer.TextOf(it["content"])
				if strings.TrimSpace(t) != "" {
					return &t
				}
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for i := len(msgs) - 1; i >= 0; i-- {
			m, _ := msgs[i].(map[string]any)
			if m == nil || strOf(m["role"]) != "user" {
				continue
			}
			c := m["content"]
			if list, ok := c.([]any); ok && len(list) > 0 {
				allToolResult := true
				var filtered []any
				for _, b := range list {
					bm, isMap := b.(map[string]any)
					if isMap && strOf(bm["type"]) == "tool_result" {
						continue
					}
					allToolResult = false
					filtered = append(filtered, b)
				}
				if allToolResult {
					continue
				}
				t := indexer.TextOf(filtered)
				if strings.TrimSpace(t) != "" {
					return &t
				}
			} else {
				t := indexer.TextOf(c)
				if strings.TrimSpace(t) != "" {
					return &t
				}
			}
		}
	}
	if contents, ok := req["contents"].([]any); ok {
		for i := len(contents) - 1; i >= 0; i-- {
			c, _ := contents[i].(map[string]any)
			if c == nil || strOf(c["role"]) != "user" {
				continue
			}
			parts, _ := c["parts"].([]any)
			var texts []string
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok {
					if _, has := pm["text"]; has {
						texts = append(texts, strOf(pm["text"]))
					}
				}
			}
			t := strings.Join(texts, "\n")
			if strings.TrimSpace(t) != "" {
				return &t
			}
		}
	}
	return nil
}

func assistantText(resp map[string]any) (*string, *string) {
	if resp == nil {
		return nil, nil
	}
	var out, reasoning []string
	if items, ok := resp["output"].([]any); ok {
		for _, raw := range items {
			it, _ := raw.(map[string]any)
			if it == nil {
				continue
			}
			switch strOf(it["type"]) {
			case "message":
				if t := indexer.TextOf(it["content"]); t != "" {
					out = append(out, t)
				}
			case "reasoning":
				if sums, ok := it["summary"].([]any); ok {
					for _, s := range sums {
						if t := indexer.TextOf(s); t != "" {
							reasoning = append(reasoning, t)
						}
					}
				}
			}
		}
	}
	if choices, ok := resp["choices"].([]any); ok {
		for _, raw := range choices {
			ch, _ := raw.(map[string]any)
			msg, _ := ch["message"].(map[string]any)
			if msg == nil {
				continue
			}
			if isNonEmpty(msg["content"]) {
				if t := indexer.TextOf(msg["content"]); t != "" {
					out = append(out, t)
				}
			}
			if rc := strOf(msg["reasoning_content"]); rc != "" {
				reasoning = append(reasoning, rc)
			}
		}
	}
	if cands, ok := resp["candidates"].([]any); ok {
		for _, raw := range cands {
			cand, _ := raw.(map[string]any)
			content, _ := cand["content"].(map[string]any)
			parts, _ := content["parts"].([]any)
			for _, rawP := range parts {
				p, _ := rawP.(map[string]any)
				if p == nil {
					continue
				}
				if txt := strOf(p["text"]); txt != "" {
					if isTruthyAny(p["thought"]) {
						reasoning = append(reasoning, txt)
					} else {
						out = append(out, txt)
					}
				}
			}
		}
	}
	var outPtr, reasPtr *string
	if len(out) > 0 {
		s := strings.Join(out, "\n\n")
		outPtr = &s
	}
	if len(reasoning) > 0 {
		s := strings.Join(reasoning, "\n\n")
		reasPtr = &s
	}
	return outPtr, reasPtr
}

func (s *Server) handleSessionDetail(w http.ResponseWriter, r *http.Request) error {
	sid := r.PathValue("sid")
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, 1, 300)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	p := pgx.NamedArgs{"session": sid, "limit": limit, "offset": offset}
	head, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT @session::text AS session_id, min(s."startTime") AS started, max(coalesce(s."endTime",s."startTime")) AS ended,
		count(*) AS requests, count(*) FILTER (WHERE s.status='failure') AS failures, coalesce(sum(s.spend),0) AS spend,
		coalesce(sum(s.total_tokens),0) AS tokens, coalesce(sum(s.prompt_tokens),0) AS prompt_tokens,
		coalesce(sum(s.completion_tokens),0) AS completion_tokens,
		array_agg(DISTINCT s.metadata->>'user_api_key_alias') AS aliases, array_agg(DISTINCT s.model) AS models,
		array_agg(DISTINCT s.metadata->>'user_agent') AS user_agents, array_agg(DISTINCT s.requester_ip_address) AS ips,
		count(DISTINCT s.session_id) AS litellm_sessions,
		(SELECT array_agg(DISTINCT source) FROM console.request_session WHERE session_id = @session) AS session_sources
		FROM %s s WHERE %s HAVING count(*) > 0`, slTable, sessMatch), p)
	if err != nil {
		return err
	}
	if head == nil {
		return newAPIError(http.StatusNotFound, "세션 없음")
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT s.request_id, s.call_type, s."startTime", s."endTime", s.model, s.status, s.spend, s.total_tokens, s.prompt_tokens,
		s.completion_tokens, s.metadata->>'user_api_key_alias' AS alias, s.metadata->'error_information' AS error,
		s.proxy_server_request AS req, s.response AS resp
		FROM %s s WHERE %s ORDER BY s."startTime" LIMIT @limit OFFSET @offset`, slTable, sessMatch), p)
	if err != nil {
		return err
	}
	calls, err := s.store.QueryRows(r.Context(), `SELECT t.*, o.output, o.is_error, o.exit_code, o.request_id AS output_request_id, o.seen_at AS output_at,
		o.truncated AS output_truncated FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE t.session_id = $1 ORDER BY t.called_at`, sid)
	if err != nil {
		return err
	}
	byReq := make(map[string][]map[string]any)
	for _, c := range calls {
		rid := strOf(c["request_id"])
		byReq[rid] = append(byReq[rid], c)
	}
	turns := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		reqMap, _ := indexer.AsObj(row["req"]).(map[string]any)
		respMap, _ := indexer.AsObj(row["resp"]).(map[string]any)
		txt, reas := assistantText(respMap)
		rid := strOf(row["request_id"])
		tcs := byReq[rid]
		if tcs == nil {
			tcs = []map[string]any{}
		}
		turns = append(turns, map[string]any{
			"request_id":        rid,
			"call_type":         row["call_type"],
			"start":             row["startTime"],
			"end":               row["endTime"],
			"model":             row["model"],
			"status":            row["status"],
			"spend":             row["spend"],
			"tokens":            row["total_tokens"],
			"prompt_tokens":     row["prompt_tokens"],
			"completion_tokens": row["completion_tokens"],
			"alias":             row["alias"],
			"error":             row["error"],
			"user_text":         lastUserText(reqMap),
			"assistant_text":    txt,
			"reasoning":         reas,
			"stored":            len(reqMap) > 0 || len(respMap) > 0,
			"tool_calls":        tcs,
		})
	}
	writeJsonable(w, http.StatusOK, map[string]any{"session": head, "turns": turns, "tool_call_total": len(calls)})
	return nil
}

func (s *Server) handleToolCalls(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, 1, 1000)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	start := queryStrDefault(r, "start", "")
	end := queryStrDefault(r, "end", "")
	t0, t1, apiErr := TimeWindow(&hours, start, end)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	tool := queryStr(r, "tool")
	risk := queryStrDefault(r, "risk", "")
	session := queryStr(r, "session")
	qRaw := queryStrDefault(r, "q", "")
	status := queryStrDefault(r, "status", "")
	category := queryStr(r, "category")
	kind := queryStr(r, "kind")
	program := queryStrDefault(r, "program", "")

	p := pgx.NamedArgs{
		"t0": t0, "t1": t1, "alias": alias, "tool": tool, "session": session,
		"q": Like(qRaw), "category": category, "kind": kind, "limit": limit, "offset": offset,
	}
	where := []string{"t.called_at BETWEEN @t0 AND @t1"}
	if category != nil {
		where = append(where, "t.category = @category")
	}
	if kind != nil {
		where = append(where, "t.kind = @kind")
	}
	if program != "" {
		prog, sub, _ := strings.Cut(program, " ")
		p["prog"] = prog
		if sub != "" {
			p["sub"] = sub
			where = append(where, "EXISTS (SELECT 1 FROM console.command_part c WHERE c.fmt=t.fmt AND c.call_id=t.call_id AND c.program=@prog AND c.subcommand=@sub)")
		} else {
			where = append(where, "EXISTS (SELECT 1 FROM console.command_part c WHERE c.fmt=t.fmt AND c.call_id=t.call_id AND c.program=@prog)")
		}
	}
	if alias != nil {
		where = append(where, "t.key_alias = @alias")
	}
	if tool != nil {
		where = append(where, "t.tool_name = @tool")
	}
	if session != nil {
		where = append(where, "t.session_id = @session")
	}
	if qRaw != "" {
		where = append(where, "(t.command ILIKE @q OR t.arguments_raw ILIKE @q OR o.output ILIKE @q)")
	}
	if risk == "any" {
		where = append(where, "t.risk_level IS NOT NULL")
	} else if risk != "" {
		p["risk"] = risk
		where = append(where, "t.risk_level = @risk")
	}
	if status == "error" {
		where = append(where, "(o.is_error OR coalesce(o.exit_code,0) <> 0)")
	} else if status == "nooutput" {
		where = append(where, "o.call_id IS NULL")
	}
	wSQL := strings.Join(where, " AND ")
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.fmt, t.call_id, t.origin, t.request_id, t.session_id, t.called_at, t.key_alias, t.model,
		t.tool_type, t.tool_name, t.category, t.kind, left(t.command, 500) AS command, t.workdir, t.truncated, t.risk_level, t.risk_rules,
		o.exit_code, o.is_error, o.seen_at AS output_at, left(o.output, 300) AS output_preview, length(o.output) AS output_len,
		count(*) OVER () AS total
		FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE %s ORDER BY t.called_at DESC LIMIT @limit OFFSET @offset`, wSQL), p)
	if err != nil {
		return err
	}
	stats, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.tool_name, count(*) AS n FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE %s GROUP BY 1 ORDER BY 2 DESC LIMIT 20`, wSQL), p)
	if err != nil {
		return err
	}
	for i, row := range rows {
		rows[i] = RedactToolRow(row)
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"total": total, "rows": rows, "by_tool": stats})
	return nil
}

func (s *Server) handleToolCallDetail(w http.ResponseWriter, r *http.Request) error {
	fmtStr := r.PathValue("fmt")
	callID := r.PathValue("call_id")
	c, err := s.store.QueryRow(r.Context(), `SELECT t.*, o.output, o.is_error, o.exit_code, o.request_id AS output_request_id, o.seen_at AS output_at,
		o.truncated AS output_truncated FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE t.fmt=$1 AND t.call_id=$2`, fmtStr, callID)
	if err != nil {
		return err
	}
	if c == nil {
		return newAPIError(http.StatusNotFound, "호출 없음")
	}
	c = RedactToolRow(c)
	isSensitive := strOf(c["output"]) == redactedOutputText
	raw := make(map[string]any)
	if !isSensitive {
		reqID := strOf(c["request_id"])
		outReqID := strOf(c["output_request_id"])
		lookups := [][3]string{
			{"call", reqID, "response"},
			{"call_request", reqID, "proxy_server_request"},
			{"output", outReqID, "proxy_server_request"},
		}
		for _, lk := range lookups {
			label, rid, col := lk[0], lk[1], lk[2]
			if rid == "" {
				continue
			}
			row, err := s.store.QueryRow(r.Context(), fmt.Sprintf("SELECT %s AS j FROM %s WHERE request_id=$1", col, slTable), rid)
			if err != nil {
				return err
			}
			if row != nil {
				found := indexer.FindItems(indexer.AsObj(row["j"]), callID)
				if len(found) > 0 {
					raw[label] = map[string]any{"request_id": rid, "column": col, "matches": found}
				}
			}
		}
	}
	var ruleIDs []int32
	if arr, ok := c["risk_rules"].([]any); ok {
		for _, el := range arr {
			ruleIDs = append(ruleIDs, int32(toInt64(el)))
		}
	}
	if ruleIDs == nil {
		ruleIDs = []int32{}
	}
	rules, err := s.store.QueryRows(r.Context(), "SELECT id, name, severity, pattern FROM console.risk_rule WHERE id = ANY($1)", ruleIDs)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"call": c, "raw": raw, "rules": rules})
	return nil
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	kind := queryStr(r, "kind")
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	p := pgx.NamedArgs{"t0": t0, "t1": t1, "alias": alias, "kind": kind, "tz": s.displayTZ}
	wClause := "t.called_at BETWEEN @t0 AND @t1"
	if alias != nil {
		wClause += " AND t.key_alias = @alias"
	}
	if kind != nil {
		wClause += " AND t.kind = @kind"
	}
	base := "FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id) WHERE " + wClause
	kpi, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT count(*) AS calls, count(*) FILTER (WHERE t.kind='tool') AS tool_calls,
		count(*) FILTER (WHERE t.kind='agent') AS agent_calls, count(*) FILTER (WHERE %s) AS failures,
		count(DISTINCT t.session_id) AS sessions, count(DISTINCT t.key_alias) AS agents,
		count(*) FILTER (WHERE t.risk_level IS NOT NULL) AS risky,
		(SELECT count(*) FROM console.command_part c JOIN console.tool_call t USING (fmt, call_id) WHERE %s) AS shell_steps,
		(SELECT count(*) FROM console.install_event i JOIN console.tool_call t USING (fmt, call_id) WHERE %s) AS installs
		%s`, failSQL, wClause, wClause, base), p)
	if err != nil {
		return err
	}

	catRows, err := s.store.QueryRows(r.Context(), "SELECT DISTINCT ON (category) category, label FROM console.tool_category ORDER BY category, priority")
	if err != nil {
		return err
	}
	labels := make(map[string]string)
	for _, cr := range catRows {
		labels[strOf(cr["category"])] = strOf(cr["label"])
	}
	if _, ok := labels["other"]; !ok {
		labels["other"] = "기타"
	}

	byCategory, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.kind, t.category, count(*) AS n, count(DISTINCT t.session_id) AS sessions,
		count(DISTINCT t.tool_name) AS tools, count(*) FILTER (WHERE %s) AS fail,
		count(*) FILTER (WHERE t.risk_level IS NOT NULL) AS risky, max(t.called_at) AS last
		%s GROUP BY 1,2 ORDER BY n DESC`, failSQL, base), p)
	if err != nil {
		return err
	}
	for _, row := range byCategory {
		cat := strOf(row["category"])
		if lbl, ok := labels[cat]; ok {
			row["label"] = lbl
		} else {
			row["label"] = cat
		}
	}

	byTool, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.tool_name, t.kind, t.category, count(*) AS n, count(DISTINCT t.session_id) AS sessions,
		array_agg(DISTINCT t.key_alias) AS agents, count(*) FILTER (WHERE %s) AS fail,
		count(*) FILTER (WHERE o.call_id IS NULL) AS no_output, avg(length(o.output))::int AS avg_output,
		count(*) FILTER (WHERE t.risk_level IS NOT NULL) AS risky, max(t.called_at) AS last
		%s GROUP BY 1,2,3 ORDER BY n DESC LIMIT 100`, failSQL, base), p)
	if err != nil {
		return err
	}

	byProgram, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT c.program, count(*) AS n, count(DISTINCT c.call_id) AS calls, count(DISTINCT t.session_id) AS sessions,
		array_agg(DISTINCT t.key_alias) AS agents, count(DISTINCT c.call_id) FILTER (WHERE %s) AS fail,
		max(t.called_at) AS last
		FROM console.command_part c JOIN console.tool_call t USING (fmt, call_id) LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE %s GROUP BY 1 ORDER BY n DESC LIMIT 100`, failSQL, wClause), p)
	if err != nil {
		return err
	}

	bySubcommand, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT c.program || coalesce(' ' || c.subcommand, '') AS command, c.program, c.subcommand, count(*) AS n,
		count(DISTINCT c.call_id) AS calls, count(DISTINCT t.session_id) AS sessions, array_agg(DISTINCT t.key_alias) AS agents,
		count(DISTINCT c.call_id) FILTER (WHERE %s) AS fail, max(t.called_at) AS last
		FROM console.command_part c JOIN console.tool_call t USING (fmt, call_id) LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE %s AND c.subcommand IS NOT NULL GROUP BY 1,2,3 ORDER BY n DESC LIMIT 100`, failSQL, wClause), p)
	if err != nil {
		return err
	}

	byAgent, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(t.key_alias,'(키 없음)') AS agent, count(*) AS n, count(*) FILTER (WHERE t.kind='agent') AS agent_calls,
		count(DISTINCT t.session_id) AS sessions, count(DISTINCT t.tool_name) AS tools, count(*) FILTER (WHERE %s) AS fail,
		count(*) FILTER (WHERE t.risk_level IS NOT NULL) AS risky
		%s GROUP BY 1 ORDER BY n DESC`, failSQL, base), p)
	if err != nil {
		return err
	}

	mixRows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(t.key_alias,'(키 없음)') AS agent, t.category, count(*) AS n %s GROUP BY 1,2`, base), p)
	if err != nil {
		return err
	}
	for _, a := range byAgent {
		mix := make(map[string]any)
		agName := strOf(a["agent"])
		for _, m := range mixRows {
			if strOf(m["agent"]) == agName {
				mix[strOf(m["category"])] = m["n"]
			}
		}
		a["mix"] = mix
	}

	bucket := BucketOf(hours)
	series, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS t, t.category AS g, count(*) AS n %s GROUP BY 1,2 ORDER BY 1`,
		BucketSQL("t.called_at", bucket, false), base), p)
	if err != nil {
		return err
	}
	for _, row := range series {
		g := strOf(row["g"])
		if lbl, ok := labels[g]; ok {
			row["g"] = lbl
		}
	}

	buckets, err := s.bucketList(r.Context(), t0, t1, bucket)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"kpi":           kpi,
		"by_category":   byCategory,
		"by_tool":       byTool,
		"by_program":    byProgram,
		"by_subcommand": bySubcommand,
		"by_agent":      byAgent,
		"series":        series,
		"bucket":        bucket,
		"buckets":       buckets,
		"labels":        labels,
		"t0":            t0,
		"t1":            t1,
	})
	return nil
}

func (s *Server) handleAgentCalls(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 720)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	p := pgx.NamedArgs{"t0": t0, "t1": t1, "alias": alias}
	kpi, err := s.store.QueryRow(r.Context(), `SELECT count(*) AS calls, count(DISTINCT t.session_id) AS sessions FROM console.tool_call t
		WHERE t.kind = 'agent' AND t.called_at BETWEEN @t0 AND @t1 AND (@alias::text IS NULL OR t.key_alias = @alias)`, p)
	if err != nil {
		return err
	}
	if kpi == nil {
		kpi = map[string]any{}
	}
	rows, err := s.store.QueryRows(r.Context(), `SELECT t.fmt, t.call_id, t.called_at, t.key_alias, t.session_id, t.tool_name, t.model, t.arguments_raw,
		left(t.command, 500) AS command, o.exit_code, o.is_error, length(o.output) AS output_len, left(o.output, 300) AS output_preview
		FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		WHERE t.kind = 'agent' AND t.called_at BETWEEN @t0 AND @t1 AND (@alias::text IS NULL OR t.key_alias = @alias)
		ORDER BY t.called_at DESC LIMIT 500`, p)
	if err != nil {
		return err
	}

	type rankEntry struct {
		toolName string
		subagent string
		n        int
		sessions map[string]bool
		agents   map[string]bool
		last     time.Time
		hasLast  bool
	}
	rankMap := make(map[[2]string]*rankEntry)
	for _, row := range rows {
		rawArgs := row["arguments_raw"]
		delete(row, "arguments_raw")
		a, _ := indexer.AsObj(rawArgs).(map[string]any)
		tname := strOf(row["tool_name"])
		subagent := tname
		instr := ""
		if a != nil {
			for _, k := range []string{"subagent_type", "agent_type", "role", "name", "to", "agent_id"} {
				if v := strOf(a[k]); v != "" {
					subagent = v
					break
				}
			}
			for _, k := range []string{"description", "prompt", "message", "task", "input"} {
				if v := a[k]; v != nil && v != "" {
					instr = clipStrRunes(indexer.TextOf(v), 500)
					break
				}
			}
		}
		row["subagent"] = subagent
		row["instruction"] = instr

		rk := [2]string{tname, subagent}
		re, ok := rankMap[rk]
		if !ok {
			re = &rankEntry{toolName: tname, subagent: subagent, sessions: map[string]bool{}, agents: map[string]bool{}}
			rankMap[rk] = re
		}
		re.n++
		re.sessions[strOf(row["session_id"])] = true
		if ag := strOf(row["key_alias"]); ag != "" {
			re.agents[ag] = true
		}
		if ct, ok := row["called_at"].(time.Time); ok {
			if !re.hasLast || ct.After(re.last) {
				re.last = ct
				re.hasLast = true
			}
		}
	}

	ranking := make([]map[string]any, 0, len(rankMap))
	for _, re := range rankMap {
		agList := make([]string, 0, len(re.agents))
		for ag := range re.agents {
			agList = append(agList, ag)
		}
		sort.Strings(agList)
		var lastVal any
		if re.hasLast {
			lastVal = re.last
		}
		ranking = append(ranking, map[string]any{
			"tool_name": re.toolName,
			"subagent":  re.subagent,
			"n":         re.n,
			"sessions":  len(re.sessions),
			"agents":    agList,
			"last":      lastVal,
		})
	}
	sort.Slice(ranking, func(i, j int) bool {
		return ranking[i]["n"].(int) > ranking[j]["n"].(int)
	})
	kpi["subagents"] = len(ranking)
	kpi["listed"] = len(rows)
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows, "ranking": ranking, "kpi": kpi})
	return nil
}

func (s *Server) handleInstalls(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 2160)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 200, 1, 1000)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	manager := queryStr(r, "manager")
	action := queryStr(r, "action")
	qRaw := queryStrDefault(r, "q", "")

	p := pgx.NamedArgs{
		"t0": t0, "t1": t1, "alias": alias, "manager": manager, "action": action,
		"q": Like(qRaw), "limit": limit, "offset": offset,
	}
	where := []string{"t.called_at BETWEEN @t0 AND @t1"}
	if alias != nil {
		where = append(where, "t.key_alias = @alias")
	}
	if manager != nil {
		where = append(where, "i.manager = @manager")
	}
	if action != nil {
		where = append(where, "i.action = @action")
	}
	if qRaw != "" {
		where = append(where, "(i.package ILIKE @q OR i.segment ILIKE @q)")
	}
	base := fmt.Sprintf("FROM console.install_event i JOIN console.tool_call t USING (fmt, call_id) LEFT JOIN console.tool_output o USING (fmt, call_id) WHERE %s",
		strings.Join(where, " AND "))

	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT i.fmt, i.call_id, i.seq, i.item, i.manager, i.action, i.package, i.version, i.scope, i.segment,
		t.called_at, t.key_alias, t.session_id, t.workdir, t.tool_name, o.exit_code, o.is_error, o.call_id IS NOT NULL AS has_output,
		count(*) OVER () AS total %s ORDER BY t.called_at DESC LIMIT @limit OFFSET @offset`, base), p)
	if err != nil {
		return err
	}
	ranking, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT i.manager, i.package, count(*) AS n, array_agg(DISTINCT i.version) FILTER (WHERE i.version IS NOT NULL) AS versions,
		array_agg(DISTINCT i.action) AS actions, array_agg(DISTINCT i.scope) FILTER (WHERE i.scope IS NOT NULL) AS scopes,
		array_agg(DISTINCT t.key_alias) AS agents, count(DISTINCT t.session_id) AS sessions,
		count(*) FILTER (WHERE o.call_id IS NOT NULL AND NOT %s) AS ok, count(*) FILTER (WHERE %s) AS fail,
		min(t.called_at) AS first, max(t.called_at) AS last %s GROUP BY 1,2 ORDER BY n DESC, last DESC LIMIT 500`, failSQL, failSQL, base), p)
	if err != nil {
		return err
	}
	byManager, err := s.store.QueryRows(r.Context(), fmt.Sprintf("SELECT i.manager, count(*) AS n, count(DISTINCT i.package) AS packages %s GROUP BY 1 ORDER BY 2 DESC", base), p)
	if err != nil {
		return err
	}
	kpi, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT count(*) AS events, count(DISTINCT (i.manager, i.package)) AS packages, count(*) FILTER (WHERE %s) AS fail,
		count(DISTINCT i.manager) AS managers, count(DISTINCT t.session_id) AS sessions %s`, failSQL, base), p)
	if err != nil {
		return err
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"total": total, "rows": rows, "ranking": ranking, "by_manager": byManager, "kpi": kpi,
	})
	return nil
}

func (s *Server) handleToolCategories(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.store.QueryRows(r.Context(), `SELECT c.*, (SELECT count(*) FROM console.tool_call t WHERE t.category = c.category) AS calls
		FROM console.tool_category c ORDER BY priority, id`)
	if err != nil {
		return err
	}
	unmatched, err := s.store.QueryRows(r.Context(), "SELECT tool_name, count(*) AS n FROM console.tool_call WHERE category = 'other' GROUP BY 1 ORDER BY 2 DESC LIMIT 50")
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows, "unmatched": unmatched})
	return nil
}

func (s *Server) handleToolCategoryCreate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkCategoryBody(body); apiErr != nil {
		return apiErr
	}
	for _, k := range []string{"pattern", "category", "label", "kind"} {
		if strOf(body[k]) == "" {
			return newAPIError(http.StatusBadRequest, k+" 필수")
		}
	}
	prio := 100
	if p := toIntPtr(body["priority"]); p != nil {
		prio = *p
	}
	enabled := true
	if en, exists := body["enabled"]; exists {
		enabled = isTruthyAny(en)
	}
	row, err := s.store.QueryRow(r.Context(),
		`INSERT INTO console.tool_category (priority, pattern, category, label, kind, enabled, updated_by)
		 VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING *`,
		prio, body["pattern"], body["category"], body["label"], body["kind"], enabled, who,
	)
	if err != nil {
		return err
	}
	tid := fmt.Sprint(row["id"])
	_ = s.writeAudit(r.Context(), who, "tool_category.create", "tool_category", &tid, body, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeDerived(r.Context())
	}
	writeJsonable(w, http.StatusOK, row)
	return nil
}

func (s *Server) handleToolCategoryUpdate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	cid, err := strconv.Atoi(r.PathValue("cid"))
	if err != nil {
		return newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — cid: 정수 필요")
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkCategoryBody(body); apiErr != nil {
		return apiErr
	}
	allowed := []string{"priority", "pattern", "category", "label", "kind", "enabled"}
	var sets []string
	args := pgx.NamedArgs{"who": who, "id": cid}
	for _, k := range allowed {
		if v, exists := body[k]; exists {
			sets = append(sets, fmt.Sprintf("%s=@%s", k, k))
			args[k] = v
		}
	}
	if len(sets) == 0 {
		return newAPIError(http.StatusBadRequest, "변경 항목 없음")
	}
	row, err := s.store.QueryRow(r.Context(),
		fmt.Sprintf("UPDATE console.tool_category SET %s, updated_at=now(), updated_by=@who WHERE id=@id RETURNING *", strings.Join(sets, ", ")),
		args,
	)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "분류 없음")
	}
	tid := strconv.Itoa(cid)
	_ = s.writeAudit(r.Context(), who, "tool_category.update", "tool_category", &tid, body, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeDerived(r.Context())
	}
	writeJsonable(w, http.StatusOK, row)
	return nil
}

func (s *Server) handleToolCategoryDelete(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	cid, err := strconv.Atoi(r.PathValue("cid"))
	if err != nil {
		return newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — cid: 정수 필요")
	}
	row, err := s.store.QueryRow(r.Context(), "DELETE FROM console.tool_category WHERE id=$1 RETURNING *", cid)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "분류 없음")
	}
	tid := strconv.Itoa(cid)
	_ = s.writeAudit(r.Context(), who, "tool_category.delete", "tool_category", &tid, nil, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeDerived(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 24)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 50, 1, 500)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	fulltext, apiErr := parseBoolQuery(r, "fulltext", false)
	if apiErr != nil {
		return apiErr
	}
	start := queryStrDefault(r, "start", "")
	end := queryStrDefault(r, "end", "")
	t0, t1, apiErr := TimeWindow(&hours, start, end)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	model := queryStr(r, "model")
	status := queryStr(r, "status")
	callType := queryStr(r, "call_type")
	session := queryStr(r, "session")
	key := queryStr(r, "key")
	qRaw := queryStrDefault(r, "q", "")
	fallback := queryStrDefault(r, "fallback", "")

	p := pgx.NamedArgs{
		"t0": t0, "t1": t1, "alias": alias, "model": model, "status": status,
		"call_type": callType, "session": session, "key": key, "q": Like(qRaw),
		"limit": limit, "offset": offset,
	}
	where := []string{`s."startTime" BETWEEN @t0 AND @t1`}
	if alias != nil {
		where = append(where, "s.metadata->>'user_api_key_alias' = @alias")
	}
	if model != nil {
		where = append(where, "s.model = @model")
	}
	if status != nil {
		where = append(where, "s.status = @status")
	}
	if callType != nil {
		where = append(where, "s.call_type = @call_type")
	}
	if session != nil {
		where = append(where, sessMatch)
	}
	if key != nil {
		where = append(where, "s.api_key = @key")
	}
	if fallback != "" {
		where = append(where, "coalesce((s.metadata->>'attempted_fallbacks')::int,0) > 0")
		if fallback != "any" && strings.Contains(fallback, ">") {
			from, to, _ := strings.Cut(fallback, ">")
			p["fb_from"] = from
			p["fb_to"] = to
			where = append(where, "s.metadata->>'original_model_group' = @fb_from AND s.model_group = @fb_to")
		}
	}
	if qRaw != "" {
		ft := ""
		if fulltext {
			ft = " OR s.proxy_server_request::text ILIKE @q OR s.response::text ILIKE @q"
		}
		where = append(where, "(s.request_id ILIKE @q OR s.session_id ILIKE @q OR s.model ILIKE @q OR s.model_group ILIKE @q"+
			" OR EXISTS (SELECT 1 FROM console.request_session x WHERE x.request_id = s.request_id AND x.session_id ILIKE @q)"+ft+")")
	}

	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`WITH page AS (
		  SELECT s.request_id, count(*) OVER () AS total FROM %s s WHERE %s
		  ORDER BY s."startTime" DESC, s.request_id LIMIT @limit OFFSET @offset)
		SELECT s.request_id, s.call_type, s."startTime", s."endTime", s.model, s.model_group, s.custom_llm_provider,
		s.status, s.spend, s.total_tokens, s.prompt_tokens, s.completion_tokens, s.cache_hit, %s AS session_id,
		s.requester_ip_address, s.api_key, s.metadata->>'user_api_key_alias' AS alias, s.metadata->>'user_api_key_team_alias' AS team,
		s.request_duration_ms, s.metadata->>'original_model_group' AS original_model_group,
		coalesce((s.metadata->>'attempted_fallbacks')::int,0) AS fallbacks, length(s.proxy_server_request::text) AS req_len, length(s.response::text) AS resp_len,
		(SELECT count(*) FROM console.tool_call t WHERE t.request_id = s.request_id AND t.origin='response') AS tool_calls,
		left(coalesce(s.metadata->'error_information'->>'error_message',''),200) AS error,
		page.total
		FROM page JOIN %s ON s.request_id = page.request_id ORDER BY s."startTime" DESC, s.request_id`,
		slTable, strings.Join(where, " AND "), sidExpr, slsJoin), p)
	if err != nil {
		return err
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
	return nil
}

func (s *Server) handleRequestDetail(w http.ResponseWriter, r *http.Request) error {
	rid := r.PathValue("rid")
	row, err := s.store.QueryRow(r.Context(), fmt.Sprintf("SELECT * FROM %s WHERE request_id=$1", slTable), rid)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "요청 없음")
	}
	for _, k := range []string{"metadata", "messages", "response", "proxy_server_request", "request_tags"} {
		if o := indexer.AsObj(row[k]); o != nil {
			row[k] = o
		}
	}
	link, err := s.store.QueryRow(r.Context(), "SELECT session_id, source FROM console.request_session WHERE request_id=$1", rid)
	if err != nil {
		return err
	}
	if link != nil {
		row["litellm_session_id"] = row["session_id"]
		row["session_id"] = link["session_id"]
		row["session_source"] = link["source"]
	}
	calls, err := s.store.QueryRows(r.Context(), `SELECT t.fmt, t.call_id, t.origin, t.tool_name, left(t.command,300) AS command, t.risk_level, o.exit_code
		FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id) WHERE t.request_id=$1 ORDER BY t.origin DESC`, rid)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"row": row, "tool_calls": calls})
	return nil
}

func (s *Server) handleErrors(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, 1, 500)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	alias := queryStr(r, "alias")
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	p := pgx.NamedArgs{"t0": t0, "t1": t1, "alias": alias, "limit": limit, "offset": offset}
	extra := ""
	if alias != nil {
		extra = "AND metadata->>'user_api_key_alias' = @alias"
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT request_id, "startTime", call_type, model, session_id, requester_ip_address,
		metadata->>'user_api_key_alias' AS alias, metadata->'error_information'->>'error_class' AS error_class,
		metadata->'error_information'->>'error_code' AS error_code, metadata->'error_information'->>'llm_provider' AS provider,
		left(metadata->'error_information'->>'error_message', 400) AS error_message, count(*) OVER () AS total
		FROM %s WHERE status='failure' AND "startTime" BETWEEN @t0 AND @t1 %s
		ORDER BY "startTime" DESC LIMIT @limit OFFSET @offset`, slTable, extra), p)
	if err != nil {
		return err
	}
	groups, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(metadata->'error_information'->>'error_class','?') AS error_class,
		coalesce(metadata->'error_information'->>'error_code','') AS error_code, count(*) AS n, max("startTime") AS last
		FROM %s WHERE status='failure' AND "startTime" BETWEEN @t0 AND @t1 %s GROUP BY 1,2 ORDER BY 3 DESC`, slTable, extra), p)
	if err != nil {
		return err
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"total": total, "rows": rows, "groups": groups})
	return nil
}

func (s *Server) handleRiskRules(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.store.QueryRows(r.Context(), `SELECT r.*, (SELECT count(*) FROM console.tool_call t WHERE r.id = ANY(t.risk_rules)) AS hits
		FROM console.risk_rule r ORDER BY r.id`)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows})
	return nil
}

func (s *Server) handleRiskRuleCreate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkRuleBody(body); apiErr != nil {
		return apiErr
	}
	if strOf(body["name"]) == "" || strOf(body["pattern"]) == "" || strOf(body["severity"]) == "" {
		return newAPIError(http.StatusBadRequest, "name·pattern·severity 필수")
	}
	enabled := true
	if en, exists := body["enabled"]; exists {
		enabled = isTruthyAny(en)
	}
	row, err := s.store.QueryRow(r.Context(),
		`INSERT INTO console.risk_rule (name, pattern, severity, enabled, note, created_by, updated_by)
		 VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING *`,
		body["name"], body["pattern"], body["severity"], enabled, body["note"], who, who,
	)
	if err != nil {
		return err
	}
	tid := fmt.Sprint(row["id"])
	_ = s.writeAudit(r.Context(), who, "risk_rule.create", "risk_rule", &tid, body, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeRisk(r.Context())
	}
	writeJsonable(w, http.StatusOK, row)
	return nil
}

func (s *Server) handleRiskRuleUpdate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	rid, err := strconv.Atoi(r.PathValue("rid"))
	if err != nil {
		return newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — rid: 정수 필요")
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkRuleBody(body); apiErr != nil {
		return apiErr
	}
	var sets []string
	args := pgx.NamedArgs{"who": who, "id": rid}
	for _, k := range []string{"name", "pattern", "severity", "enabled", "note"} {
		if v, exists := body[k]; exists {
			sets = append(sets, fmt.Sprintf("%s=@%s", k, k))
			args[k] = v
		}
	}
	if len(sets) == 0 {
		return newAPIError(http.StatusBadRequest, "변경 항목 없음")
	}
	row, err := s.store.QueryRow(r.Context(),
		fmt.Sprintf("UPDATE console.risk_rule SET %s, updated_at=now(), updated_by=@who WHERE id=@id RETURNING *", strings.Join(sets, ", ")),
		args,
	)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "규칙 없음")
	}
	tid := strconv.Itoa(rid)
	_ = s.writeAudit(r.Context(), who, "risk_rule.update", "risk_rule", &tid, body, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeRisk(r.Context())
	}
	writeJsonable(w, http.StatusOK, row)
	return nil
}

func (s *Server) handleRiskRuleDelete(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	rid, err := strconv.Atoi(r.PathValue("rid"))
	if err != nil {
		return newAPIError(http.StatusUnprocessableEntity, "입력값 오류 — rid: 정수 필요")
	}
	row, err := s.store.QueryRow(r.Context(), "DELETE FROM console.risk_rule WHERE id=$1 RETURNING *", rid)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "규칙 없음")
	}
	tid := strconv.Itoa(rid)
	_ = s.writeAudit(r.Context(), who, "risk_rule.delete", "risk_rule", &tid, nil, row, true)
	if s.spendIx != nil {
		_, _ = s.spendIx.RecomputeRisk(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) error {
	days, apiErr := parseIntBoundQuery(r, "days", 30, 1, 3660)
	if apiErr != nil {
		return apiErr
	}
	group := queryStrDefault(r, "group", "alias")
	cols := map[string]string{
		"alias":     "coalesce(metadata->>'user_api_key_alias','(키 없음)')",
		"model":     "coalesce(nullif(model_group,''), model, '?')",
		"team":      "coalesce(metadata->>'user_api_key_team_alias','(팀 없음)')",
		"call_type": "call_type",
		"status":    "status",
	}
	col, ok := cols[group]
	if !ok {
		return newAPIError(http.StatusBadRequest, "group 값 오류")
	}
	t1 := time.Now().UTC()
	t0 := t1.Add(-time.Duration(days) * 24 * time.Hour)
	p := pgx.NamedArgs{"t0": t0, "tz": s.displayTZ}
	daily, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS d, %s AS g, count(*) AS n, coalesce(sum(spend),0) AS spend,
		coalesce(sum(total_tokens),0) AS tokens, coalesce(sum(prompt_tokens),0) AS prompt_tokens,
		coalesce(sum(completion_tokens),0) AS completion_tokens
		FROM %s WHERE "startTime" >= @t0 GROUP BY 1,2 ORDER BY 1`, BucketSQL(`"startTime"`, "day", true), col, slTable), p)
	if err != nil {
		return err
	}
	totals, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS g, count(*) AS n, count(*) FILTER (WHERE status='failure') AS fail,
		coalesce(sum(spend),0) AS spend, coalesce(sum(total_tokens),0) AS tokens, count(DISTINCT %s) AS sessions
		FROM %s WHERE s."startTime" >= @t0 GROUP BY 1 ORDER BY spend DESC`, col, sidExpr, slsJoin), p)
	if err != nil {
		return err
	}
	buckets, err := s.bucketList(r.Context(), t0, t1, "day")
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"daily": daily, "totals": totals, "buckets": buckets, "t0": t0, "t1": t1,
	})
	return nil
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) error {
	limit, apiErr := parseIntBoundQuery(r, "limit", 200, 1, 1000)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	rows, err := s.store.QueryRows(r.Context(), "SELECT *, count(*) OVER () AS total FROM console.audit_log ORDER BY at DESC, id DESC LIMIT $1 OFFSET $2", limit, offset)
	if err != nil {
		return err
	}
	var total any = 0
	if len(rows) > 0 {
		total = rows[0]["total"]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
	return nil
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) error {
	counts, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT (SELECT count(*) FROM %s) AS spend_logs,
		(SELECT count(*) FROM %s WHERE pg_column_size(proxy_server_request) > 16) AS with_body,
		(SELECT min("startTime") FROM %s) AS oldest, (SELECT max("startTime") FROM %s) AS newest,
		(SELECT count(*) FROM console.tool_call) AS tool_calls, (SELECT count(*) FROM console.tool_output) AS tool_outputs,
		(SELECT count(*) FROM console.tool_call WHERE truncated) AS truncated_calls,
		(SELECT count(*) FROM console.tool_output WHERE truncated) AS truncated_outputs,
		(SELECT count(*) FROM console.request_session) AS session_links,
		pg_size_pretty(pg_total_relation_size('"LiteLLM_SpendLogs"')) AS spend_logs_size`,
		slTable, slTable, slTable, slTable))
	if err != nil {
		return err
	}
	ix, err := s.indexerStatus(r.Context())
	if err != nil {
		return err
	}
	code, health := s.litellmAPI(r.Context(), http.MethodGet, "/health/readiness", nil)
	admins := make([]string, 0, len(s.cfg.AdminUsers))
	for u := range s.cfg.AdminUsers {
		admins = append(admins, u)
	}
	sort.Strings(admins)
	writeJsonable(w, http.StatusOK, map[string]any{
		"indexer":  ix,
		"counts":   counts,
		"litellm":  map[string]any{"status": code, "body": health},
		"settings": map[string]any{"litellm_base": s.cfg.LiteLLMBase, "admin_users": admins, "display_tz": s.displayTZ},
	})
	return nil
}

func (s *Server) handleSystemReindex(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	n := 0
	if s.spendIx != nil {
		var err error
		n, err = s.spendIx.Rebuild(r.Context())
		if err != nil {
			return err
		}
	}
	tid := "spendlogs"
	_ = s.writeAudit(r.Context(), who, "indexer.rebuild", "indexer", &tid, nil, map[string]any{"rows": n}, true)
	writeJSON(w, http.StatusOK, map[string]any{"rows": n})
	return nil
}
