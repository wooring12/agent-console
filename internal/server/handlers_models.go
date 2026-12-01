package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent-console/internal/indexer"
)

func (s *Server) handleModelUsage(w http.ResponseWriter, r *http.Request) error {
	days, apiErr := parseIntBoundQuery(r, "days", 30, 1, 3660)
	if apiErr != nil {
		return apiErr
	}
	t1 := time.Now().UTC()
	t0 := t1.Add(-time.Duration(days) * 24 * time.Hour)
	models, sources, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	srcOfModel := make(map[string]any, len(models))
	for _, m := range models {
		srcOfModel[strOf(m["model_name"])] = m["_source"]
	}

	ranking, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(nullif(model_group,''), model, '?') AS model, count(*) AS n,
		count(*) FILTER (WHERE status='failure') AS fail, coalesce(sum(prompt_tokens),0) AS prompt_tokens,
		coalesce(sum(completion_tokens),0) AS completion_tokens, coalesce(sum(total_tokens),0) AS tokens,
		coalesce(sum(spend),0) AS spend, count(DISTINCT %s) AS sessions,
		array_agg(DISTINCT metadata->>'user_api_key_alias') FILTER (WHERE metadata->>'user_api_key_alias' IS NOT NULL) AS agents,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p50,
		count(*) FILTER (WHERE coalesce((metadata->>'attempted_fallbacks')::int,0) > 0) AS via_fallback,
		max("startTime") AS last
		FROM %s WHERE s."startTime" >= $1 AND status <> '' GROUP BY 1 ORDER BY tokens DESC`, sidExpr, slsJoin), t0)
	if err != nil {
		return err
	}

	bySourceOrder := make([]any, 0)
	bySource := make(map[any]map[string]any)
	for _, row := range ranking {
		src := srcOfModel[strOf(row["model"])]
		row["source"] = src
		entry, ok := bySource[src]
		if !ok {
			bySourceOrder = append(bySourceOrder, src)
			entry = map[string]any{"source": src, "models": 0, "n": int64(0), "fail": int64(0), "tokens": int64(0), "spend": 0.0}
			bySource[src] = entry
		}
		entry["models"] = entry["models"].(int) + 1
		entry["n"] = entry["n"].(int64) + toInt64(row["n"])
		entry["fail"] = entry["fail"].(int64) + toInt64(row["fail"])
		entry["tokens"] = entry["tokens"].(int64) + toInt64(row["tokens"])
		if sp := toFloatPtr(row["spend"]); sp != nil {
			entry["spend"] = entry["spend"].(float64) + *sp
		}
	}
	bySourceList := make([]map[string]any, 0, len(bySourceOrder))
	for _, k := range bySourceOrder {
		bySourceList = append(bySourceList, bySource[k])
	}

	daily, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS d, coalesce(nullif(model_group,''), model, '?') AS g, count(*) AS n,
		coalesce(sum(total_tokens),0) AS tokens, coalesce(sum(spend),0) AS spend
		FROM %s WHERE "startTime" >= @t0 GROUP BY 1,2 ORDER BY 1`, BucketSQL(`"startTime"`, "day", true), slTable),
		pgx.NamedArgs{"t0": t0, "tz": s.displayTZ})
	if err != nil {
		return err
	}
	buckets, err := s.bucketList(r.Context(), t0, t1, "day")
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"ranking": ranking, "by_source": bySourceList, "daily": daily, "buckets": buckets,
		"sources": sources, "error": catErr, "t0": t0, "t1": t1,
	})
	return nil
}

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	models, sources, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	statRows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(nullif(model_group,''), model) AS g, count(*) AS n,
		count(*) FILTER (WHERE status='failure') AS fail, coalesce(sum(total_tokens),0) AS tokens, coalesce(sum(spend),0) AS spend,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p50, max("startTime") AS last
		FROM %s WHERE "startTime" BETWEEN $1 AND $2 GROUP BY 1`, slTable), t0, t1)
	if err != nil {
		return err
	}
	stats := make(map[string]map[string]any, len(statRows))
	for _, row := range statRows {
		stats[strOf(row["g"])] = row
	}
	healthRows, err := s.store.QueryRows(r.Context(), `SELECT DISTINCT ON (model) model, at, ok, latency_ms, detail, actor
		FROM console.health_check ORDER BY model, at DESC`)
	if err != nil {
		return err
	}
	health := make(map[string]map[string]any, len(healthRows))
	for _, row := range healthRows {
		health[strOf(row["model"])] = row
	}

	allSources := append([]map[string]any{}, sources...)
	allSources = append(allSources, map[string]any{"id": nil, "name": "미분류", "kind": nil})

	out := make([]map[string]any, 0, len(allSources))
	for _, src := range allSources {
		sid := src["id"]
		var ms []map[string]any
		for _, m := range models {
			if m["_source"] == sid {
				ms = append(ms, m)
			}
		}
		if sid == nil && len(ms) == 0 {
			continue
		}
		rows := make([]map[string]any, 0, len(ms))
		tot := map[string]any{"n": int64(0), "fail": int64(0), "tokens": int64(0), "spend": 0.0}
		for _, m := range ms {
			name := strOf(m["model_name"])
			lp, _ := m["litellm_params"].(map[string]any)
			mi, _ := m["model_info"].(map[string]any)
			st := stats[name]
			if st != nil {
				tot["n"] = tot["n"].(int64) + toInt64(st["n"])
				tot["fail"] = tot["fail"].(int64) + toInt64(st["fail"])
				tot["tokens"] = tot["tokens"].(int64) + toInt64(st["tokens"])
				if sp := toFloatPtr(st["spend"]); sp != nil {
					tot["spend"] = tot["spend"].(float64) + *sp
				}
			}
			rows = append(rows, map[string]any{
				"model":       name,
				"upstream":    lp["model"],
				"api_base":    lp["api_base"],
				"provider":    mi["litellm_provider"],
				"model_id":    mi["id"],
				"max_input":   mi["max_input_tokens"],
				"max_output":  mi["max_output_tokens"],
				"input_cost":  mi["input_cost_per_token"],
				"output_cost": mi["output_cost_per_token"],
				"stats":       st,
				"health":      health[name],
				"raw":         m,
			})
		}
		entry := cloneMap(src)
		entry["models"] = rows
		entry["totals"] = tot
		out = append(out, entry)
	}
	writeJsonable(w, http.StatusOK, map[string]any{"sources": out, "error": catErr})
	return nil
}

func (s *Server) probeModelHealth(ctx context.Context, who, name string, sourceID any) (map[string]any, error) {
	started := time.Now()
	code, res := s.litellmAPI(ctx, http.MethodGet, "/health?model="+url.QueryEscape(name), nil)
	ms := int(time.Since(started).Milliseconds())
	resMap, _ := res.(map[string]any)
	healthyCnt := toInt64(resMap["healthy_count"])
	unhealthyCnt := toInt64(resMap["unhealthy_count"])
	ok := code == 200 && healthyCnt > 0 && unhealthyCnt == 0
	detailJSON := mustMarshalJSON(Jsonable(map[string]any{"status": code, "body": res}))
	if err := s.store.Exec(ctx,
		`INSERT INTO console.health_check (actor, model, source_id, ok, latency_ms, detail) VALUES ($1,$2,$3,$4,$5,$6)`,
		who, name, sourceID, ok, ms, detailJSON,
	); err != nil {
		return nil, err
	}
	return map[string]any{"model": name, "ok": ok, "latency_ms": ms}, nil
}

func (s *Server) handleSourcesCheck(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	rawNames, ok := body["models"].([]any)
	if !ok || len(rawNames) == 0 {
		return newAPIError(http.StatusBadRequest, "models 필수(모델 이름 목록)")
	}
	names := make([]string, 0, len(rawNames))
	for _, n := range rawNames {
		ns, isStr := n.(string)
		if !isStr || ns == "" {
			return newAPIError(http.StatusBadRequest, "models 필수(모델 이름 목록)")
		}
		names = append(names, ns)
	}
	if len(names) > 20 {
		names = names[:20]
	}

	models, _, _, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	src := make(map[string]any, len(models))
	for _, m := range models {
		src[strOf(m["model_name"])] = m["_source"]
	}

	results := make([]map[string]any, 0, len(names))
	for _, name := range names {
		if strOf(src[name]) == "auto-router" {
			continue
		}
		item, err := s.probeModelHealth(r.Context(), who, name, src[name])
		if err != nil {
			return err
		}
		results = append(results, item)
	}
	tid := strings.Join(names, ",")
	_ = s.writeAudit(r.Context(), who, "source.check", "model", &tid, body, results, true)
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
	return nil
}

func (s *Server) handleOrcaRouterCatalog(w http.ResponseWriter, r *http.Request) error {
	refresh, apiErr := parseBoolQuery(r, "refresh", false)
	if apiErr != nil {
		return apiErr
	}
	res, err := s.fetchOrcaRouterCatalog(r.Context(), refresh)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleSourceModelCreate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkTypes(body, []string{"model_name", "full_id"}, nil, nil); apiErr != nil {
		return apiErr
	}
	modelName := strings.TrimSpace(strOf(body["model_name"]))
	fullID := strings.TrimSpace(strOf(body["full_id"]))
	if modelName == "" || !modelAliasRe.MatchString(modelName) {
		return newAPIError(http.StatusBadRequest, "별칭 형식 오류(영문·숫자 시작, 영문·숫자·._- 64자 이하)")
	}
	if fullID == "" {
		return newAPIError(http.StatusBadRequest, "full_id 필수")
	}
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	for _, m := range models {
		if strOf(m["model_name"]) == modelName {
			return newAPIError(http.StatusConflict, "이미 존재하는 모델 별칭")
		}
	}
	cat, err := s.getOrcaRouterCatalogEntry(r.Context(), fullID)
	if err != nil {
		return err
	}
	if cat == nil {
		return newAPIError(http.StatusBadRequest, "카탈로그에 없는 모델 ID")
	}
	lp, mi := s.buildOrcaRouterDeployment(fullID, cat, nil, "")
	payload := map[string]any{"model_name": modelName, "litellm_params": lp, "model_info": mi}
	code, res := s.litellmAPI(r.Context(), http.MethodPost, "/model/new", payload)
	ok := code >= 200 && code < 300
	resMap, _ := res.(map[string]any)
	createdID := strOf(mi["id"])
	if resMap != nil {
		if rmi, _ := resMap["model_info"].(map[string]any); rmi != nil && strOf(rmi["id"]) != "" {
			createdID = strOf(rmi["id"])
		} else if strOf(resMap["model_id"]) != "" {
			createdID = strOf(resMap["model_id"])
		}
	}
	_ = s.writeAudit(r.Context(), who, "model.create", "model", &createdID,
		map[string]any{"model_name": modelName, "full_id": fullID, "upstream": lp["model"], "api_base": lp["api_base"]},
		map[string]any{"status": code, "body": StripAPIKey(res)}, ok)
	if !ok {
		return newAPIError(code, res)
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"ok": true, "model_id": createdID, "model_name": modelName, "upstream": lp["model"], "full_id": fullID,
	})
	return nil
}

func (s *Server) handleSourceModelUpdate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	modelID := r.PathValue("model_id")
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := checkTypes(body, []string{"full_id", "model_name"}, nil, []string{"check_after"}); apiErr != nil {
		return apiErr
	}
	fullID := strings.TrimSpace(strOf(body["full_id"]))
	if fullID == "" {
		return newAPIError(http.StatusBadRequest, "full_id 필수")
	}
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	var target map[string]any
	for _, m := range models {
		mi, _ := m["model_info"].(map[string]any)
		if strOf(mi["id"]) == modelID {
			target = m
			break
		}
	}
	if target == nil {
		return newAPIError(http.StatusNotFound, "모델 없음")
	}
	if strOf(target["_source"]) != "orca-router" {
		return newAPIError(http.StatusBadRequest, "Orca Router 모델만 변경 가능")
	}
	cat, err := s.getOrcaRouterCatalogEntry(r.Context(), fullID)
	if err != nil {
		return err
	}
	if cat == nil {
		return newAPIError(http.StatusBadRequest, "카탈로그에 없는 모델 ID")
	}
	newName := strOf(target["model_name"])
	if rawName, exists := body["model_name"]; exists && rawName != nil {
		newName = strings.TrimSpace(strOf(rawName))
		if newName == "" || !modelAliasRe.MatchString(newName) {
			return newAPIError(http.StatusBadRequest, "별칭 형식 오류(영문·숫자 시작, 영문·숫자·._- 64자 이하)")
		}
		for _, m := range models {
			mi, _ := m["model_info"].(map[string]any)
			if strOf(m["model_name"]) == newName && strOf(mi["id"]) != modelID {
				return newAPIError(http.StatusConflict, "이미 존재하는 모델 별칭")
			}
		}
	}
	existingLP, _ := target["litellm_params"].(map[string]any)
	lp, mi := s.buildOrcaRouterDeployment(fullID, cat, existingLP, modelID)
	payload := map[string]any{"model_name": newName, "litellm_params": lp, "model_info": mi}
	code, res := s.litellmAPI(r.Context(), http.MethodPatch, "/model/"+url.PathEscape(modelID)+"/update", payload)
	if code == 404 || code == 405 {
		code, res = s.litellmAPI(r.Context(), http.MethodPost, "/model/update", map[string]any{"model_id": modelID, "updated_model": payload})
	}
	ok := code >= 200 && code < 300
	before := map[string]any{"model_name": target["model_name"], "upstream": existingLP["model"], "api_base": existingLP["api_base"]}
	after := map[string]any{"model_name": newName, "upstream": lp["model"], "api_base": lp["api_base"], "full_id": fullID}
	_ = s.writeAudit(r.Context(), who, "model.repoint", "model", &modelID,
		map[string]any{"before": before, "after": after, "check_after": isTruthyAny(body["check_after"])},
		map[string]any{"status": code, "body": StripAPIKey(res)}, ok)
	if !ok {
		return newAPIError(code, res)
	}
	var checkRes any
	if isTruthyAny(body["check_after"]) {
		checkRes, err = s.probeModelHealth(r.Context(), who, newName, "orca-router")
		if err != nil {
			return err
		}
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"ok": true, "model_id": modelID, "model_name": newName,
		"upstream": lp["model"], "full_id": fullID, "check": checkRes,
	})
	return nil
}

func (s *Server) handleSourceModelDelete(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	modelID := r.PathValue("model_id")
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	var target map[string]any
	for _, m := range models {
		mi, _ := m["model_info"].(map[string]any)
		if strOf(mi["id"]) == modelID {
			target = m
			break
		}
	}
	if target == nil {
		return newAPIError(http.StatusNotFound, "모델 없음")
	}
	if strOf(target["_source"]) != "orca-router" {
		return newAPIError(http.StatusBadRequest, "Orca Router 모델만 삭제 가능")
	}
	code, res := s.litellmAPI(r.Context(), http.MethodPost, "/model/delete", map[string]any{"id": modelID})
	ok := code >= 200 && code < 300
	lp, _ := target["litellm_params"].(map[string]any)
	_ = s.writeAudit(r.Context(), who, "model.delete", "model", &modelID,
		map[string]any{"model_name": target["model_name"], "upstream": lp["model"]},
		map[string]any{"status": code, "body": StripAPIKey(res)}, ok)
	if !ok {
		return newAPIError(code, res)
	}
	writeJsonable(w, http.StatusOK, map[string]any{"ok": true, "model_id": modelID, "model_name": target["model_name"]})
	return nil
}

func (s *Server) handleAliasesCatalog(w http.ResponseWriter, r *http.Request) error {
	refresh, apiErr := parseBoolQuery(r, "refresh", false)
	if apiErr != nil {
		return apiErr
	}
	res, err := s.buildUnifiedCatalog(r.Context(), refresh)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleAliasesList(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	models, sources, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	fbMap, _ := s.routerFallbacksMap(r.Context())
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	statRows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(nullif(model_group,''), model) AS g, count(*) AS n,
		count(*) FILTER (WHERE status='failure') AS fail, coalesce(sum(total_tokens),0) AS tokens, coalesce(sum(spend),0) AS spend,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p50, max("startTime") AS last
		FROM %s WHERE "startTime" BETWEEN $1 AND $2 GROUP BY 1`, slTable), t0, t1)
	if err != nil {
		return err
	}
	stats := make(map[string]map[string]any, len(statRows))
	for _, row := range statRows {
		stats[strOf(row["g"])] = row
	}
	healthRows, err := s.store.QueryRows(r.Context(), `SELECT DISTINCT ON (model) model, at, ok, latency_ms, detail, actor
		FROM console.health_check ORDER BY model, at DESC`)
	if err != nil {
		return err
	}
	health := make(map[string]map[string]any, len(healthRows))
	for _, row := range healthRows {
		health[strOf(row["model"])] = row
	}
	srcMap := make(map[string]map[string]any, len(sources))
	for _, src := range sources {
		srcMap[strOf(src["id"])] = src
	}

	rows := make([]map[string]any, 0, len(models))
	for _, m := range models {
		rows = append(rows, extractAliasRecord(m, srcMap, fbMap, stats, health))
	}
	sort.Slice(rows, func(i, j int) bool {
		var ni, nj int64
		if st, ok := rows[i]["stats"].(map[string]any); ok && st != nil {
			ni = toInt64(st["n"])
		}
		if st, ok := rows[j]["stats"].(map[string]any); ok && st != nil {
			nj = toInt64(st["n"])
		}
		if ni != nj {
			return ni > nj
		}
		return strings.ToLower(strOf(rows[i]["alias"])) < strings.ToLower(strOf(rows[j]["alias"]))
	})
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows, "sources": sources, "error": catErr})
	return nil
}

func (s *Server) handleAliasCreate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	catalog, err := s.buildUnifiedCatalog(r.Context(), false)
	if err != nil {
		return err
	}
	alias, lp, mi, apiErr := s.buildAliasDeployment(body, catalog, nil, "")
	if apiErr != nil {
		return apiErr
	}
	for _, m := range models {
		if strOf(m["model_name"]) == alias {
			return newAPIError(http.StatusConflict, "이미 존재하는 모델 별칭")
		}
	}
	desiredFB, apiErr := validateFallbacksInput(body["fallbacks"], alias)
	if apiErr != nil {
		return apiErr
	}

	payload := map[string]any{"model_name": alias, "litellm_params": lp, "model_info": mi}
	code, res := s.litellmAPI(r.Context(), http.MethodPost, "/model/new", payload)
	ok := code >= 200 && code < 300
	createdID := strOf(mi["id"])
	if resMap, isMap := res.(map[string]any); isMap {
		if rmi, _ := resMap["model_info"].(map[string]any); rmi != nil && strOf(rmi["id"]) != "" {
			createdID = strOf(rmi["id"])
		} else if strOf(resMap["model_id"]) != "" {
			createdID = strOf(resMap["model_id"])
		}
	}
	var fbOps []map[string]any
	if ok && len(desiredFB) > 0 {
		fbOps, apiErr = s.syncAliasFallbacks(r.Context(), alias, desiredFB, "", nil)
		if apiErr != nil {
			return apiErr
		}
	}
	_ = s.writeAudit(r.Context(), who, "alias.create", "model", &createdID,
		map[string]any{"alias": alias, "litellm_params": StripAPIKey(lp), "model_info": mi, "fallbacks": desiredFB},
		map[string]any{"status": code, "body": StripAPIKey(res), "fallbacks": fbOps}, ok)
	if !ok {
		st := http.StatusBadGateway
		if code >= 400 {
			st = code
		}
		return newAPIError(st, res)
	}

	var checkRes any
	if isTruthyAny(body["check_after"]) {
		checkRes, err = s.probeModelHealth(r.Context(), who, alias, body["source_id"])
		if err != nil {
			return err
		}
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"ok": true, "model_id": createdID, "alias": alias, "upstream": lp["model"],
		"fallbacks": desiredFB, "check": checkRes,
	})
	return nil
}

func (s *Server) handleAliasUpdate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	modelID := r.PathValue("model_id")
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	var target map[string]any
	for _, m := range models {
		mi, _ := m["model_info"].(map[string]any)
		if strOf(mi["id"]) == modelID {
			target = m
			break
		}
	}
	if target == nil {
		return newAPIError(http.StatusNotFound, "모델 별칭 없음")
	}
	oldAlias := strOf(target["model_name"])
	existingLP, _ := target["litellm_params"].(map[string]any)
	fbMap, _ := s.routerFallbacksMap(r.Context())
	prevFBs := fbMap[oldAlias]
	if prevFBs == nil {
		prevFBs = map[string][]string{"general": {}, "context_window": {}, "content_policy": {}}
	}

	// Fast path: fallbacks-only update
	if len(body) > 0 {
		onlyFallbacks := true
		for k := range body {
			if k != "fallbacks" {
				onlyFallbacks = false
				break
			}
		}
		if onlyFallbacks {
			desiredFB, apiErr := validateFallbacksInput(body["fallbacks"], oldAlias)
			if apiErr != nil {
				return apiErr
			}
			fbOps, apiErr := s.syncAliasFallbacks(r.Context(), oldAlias, desiredFB, oldAlias, prevFBs)
			if apiErr != nil {
				return apiErr
			}
			_ = s.writeAudit(r.Context(), who, "alias.fallbacks.update", "model", &modelID,
				map[string]any{"alias": oldAlias, "before": prevFBs, "after": desiredFB},
				map[string]any{"fallbacks": fbOps}, true)
			writeJsonable(w, http.StatusOK, map[string]any{
				"ok": true, "model_id": modelID, "alias": oldAlias,
				"upstream": existingLP["model"], "fallbacks": desiredFB, "check": nil,
			})
			return nil
		}
	}

	catalog, err := s.buildUnifiedCatalog(r.Context(), false)
	if err != nil {
		return err
	}
	newAlias, lp, mi, apiErr := s.buildAliasDeployment(body, catalog, target, modelID)
	if apiErr != nil {
		return apiErr
	}
	if newAlias != oldAlias {
		for _, m := range models {
			mi2, _ := m["model_info"].(map[string]any)
			if strOf(m["model_name"]) == newAlias && strOf(mi2["id"]) != modelID {
				return newAPIError(http.StatusConflict, "이미 존재하는 모델 별칭")
			}
		}
	}

	patchLP := cloneMap(lp)
	for _, k := range managedOptionalLPKeys {
		if _, inEx := existingLP[k]; inEx {
			if _, inNew := patchLP[k]; !inNew {
				patchLP[k] = nil
			}
		}
	}
	if _, inEx := existingLP["api_base"]; inEx {
		if _, inNew := patchLP["api_base"]; !inNew {
			patchLP["api_base"] = nil
		}
	}

	var desiredFB map[string][]string
	if _, hasFB := body["fallbacks"]; hasFB {
		desiredFB, apiErr = validateFallbacksInput(body["fallbacks"], newAlias)
		if apiErr != nil {
			return apiErr
		}
	} else if newAlias != oldAlias {
		desiredFB = prevFBs
	} else {
		desiredFB = map[string][]string{}
	}

	payload := map[string]any{"model_name": newAlias, "litellm_params": lp, "model_info": mi}
	code, res := s.litellmAPI(r.Context(), http.MethodPost, "/model/update", payload)
	if code == 404 || code == 405 {
		code, res = s.litellmAPI(r.Context(), http.MethodPatch, "/model/"+url.PathEscape(modelID)+"/update",
			map[string]any{"model_name": newAlias, "litellm_params": patchLP, "model_info": mi})
	}
	ok := code >= 200 && code < 300
	var fbOps []map[string]any
	if ok && (len(desiredFB) > 0 || newAlias != oldAlias) {
		fbOps, apiErr = s.syncAliasFallbacks(r.Context(), newAlias, desiredFB, oldAlias, prevFBs)
		if apiErr != nil {
			return apiErr
		}
	}
	_ = s.writeAudit(r.Context(), who, "alias.update", "model", &modelID,
		map[string]any{
			"before": map[string]any{"alias": oldAlias, "litellm_params": StripAPIKey(existingLP)},
			"after":  map[string]any{"alias": newAlias, "litellm_params": StripAPIKey(lp), "model_info": mi, "fallbacks": desiredFB},
		},
		map[string]any{"status": code, "body": StripAPIKey(res), "fallbacks": fbOps}, ok)
	if !ok {
		st := http.StatusBadGateway
		if code >= 400 {
			st = code
		}
		return newAPIError(st, res)
	}

	var checkRes any
	if isTruthyAny(body["check_after"]) {
		srcID := body["source_id"]
		if srcID == nil {
			srcID = target["_source"]
		}
		checkRes, err = s.probeModelHealth(r.Context(), who, newAlias, srcID)
		if err != nil {
			return err
		}
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"ok": true, "model_id": modelID, "alias": newAlias, "upstream": lp["model"],
		"fallbacks": desiredFB, "check": checkRes,
	})
	return nil
}

func (s *Server) handleAliasDelete(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	modelID := r.PathValue("model_id")
	models, _, catErr, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	if catErr != nil {
		return newAPIError(http.StatusBadGateway, "LiteLLM 모델 목록 조회 실패")
	}
	var target map[string]any
	for _, m := range models {
		mi, _ := m["model_info"].(map[string]any)
		if strOf(mi["id"]) == modelID {
			target = m
			break
		}
	}
	if target == nil {
		return newAPIError(http.StatusNotFound, "모델 별칭 없음")
	}
	alias := strOf(target["model_name"])
	fbMap, _ := s.routerFallbacksMap(r.Context())
	prevFBs := fbMap[alias]
	code, res := s.litellmAPI(r.Context(), http.MethodPost, "/model/delete", map[string]any{"id": modelID})
	ok := code >= 200 && code < 300
	var fbOps []map[string]any
	if ok && len(prevFBs) > 0 {
		for _, ftype := range fallbackTypes {
			if len(prevFBs[ftype]) > 0 {
				dc, _ := s.litellmAPI(r.Context(), http.MethodDelete,
					fmt.Sprintf("/fallback/%s?fallback_type=%s", url.PathEscape(alias), ftype), nil)
				fbOps = append(fbOps, map[string]any{"type": ftype, "status": dc})
			}
		}
	}
	lp, _ := target["litellm_params"].(map[string]any)
	_ = s.writeAudit(r.Context(), who, "alias.delete", "model", &modelID,
		map[string]any{"alias": alias, "upstream": lp["model"]},
		map[string]any{"status": code, "body": StripAPIKey(res), "fallbacks": fbOps}, ok)
	if !ok {
		st := http.StatusBadGateway
		if code >= 400 {
			st = code
		}
		return newAPIError(st, res)
	}
	writeJsonable(w, http.StatusOK, map[string]any{"ok": true, "model_id": modelID, "alias": alias})
	return nil
}

func (s *Server) handleSourceUpdate(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	sid := r.PathValue("sid")
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	sourceFields := []string{"name", "kind", "match_provider", "match_api_base", "credential_ref", "route_desc", "note", "sort"}
	textFields := []string{"name", "kind", "match_provider", "match_api_base", "credential_ref", "route_desc", "note"}
	cols := make(map[string]any)
	for _, k := range sourceFields {
		if v, exists := body[k]; exists {
			cols[k] = v
		}
	}
	if apiErr := checkTypes(cols, textFields, []string{"sort"}, nil); apiErr != nil {
		return apiErr
	}
	if apiErr := checkRegex(cols, "match_provider", "match_api_base"); apiErr != nil {
		return apiErr
	}
	if len(cols) == 0 {
		return newAPIError(http.StatusBadRequest, "변경 항목 없음")
	}
	var sets []string
	args := pgx.NamedArgs{"who": who, "id": sid}
	for k, v := range cols {
		sets = append(sets, fmt.Sprintf("%s=@%s", k, k))
		args[k] = v
	}
	row, err := s.store.QueryRow(r.Context(),
		fmt.Sprintf("UPDATE console.model_source SET %s, updated_at=now(), updated_by=@who WHERE id=@id RETURNING *", strings.Join(sets, ", ")),
		args,
	)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "출처 없음")
	}
	_ = s.writeAudit(r.Context(), who, "source.update", "model_source", &sid, body, row, true)
	writeJsonable(w, http.StatusOK, row)
	return nil
}

func (s *Server) handleFallbacks(w http.ResponseWriter, r *http.Request) error {
	days, apiErr := parseIntBoundQuery(r, "days", 30, 1, 3660)
	if apiErr != nil {
		return apiErr
	}
	code, rs := s.litellmAPI(r.Context(), http.MethodGet, "/router/settings", nil)
	rsMap, _ := rs.(map[string]any)
	var cv map[string]any
	if code == 200 && rsMap != nil {
		cv, _ = rsMap["current_values"].(map[string]any)
	}
	if cv == nil {
		cv = map[string]any{}
	}
	models, sources, _, err := s.modelCatalog(r.Context())
	if err != nil {
		return err
	}
	srcOf := make(map[string]any, len(models))
	auto := make([]map[string]any, 0)
	for _, m := range models {
		name := strOf(m["model_name"])
		srcOf[name] = m["_source"]
		mi, _ := m["model_info"].(map[string]any)
		if strOf(mi["litellm_provider"]) == "auto_router" {
			lp, _ := m["litellm_params"].(map[string]any)
			crc, _ := lp["complexity_router_config"].(map[string]any)
			auto = append(auto, map[string]any{
				"model":      name,
				"tiers":      crc["tiers"],
				"classifier": crc["classifier_type"],
			})
		}
	}

	t0 := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	observed, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT metadata->>'original_model_group' AS src, model_group AS dst, count(*) AS n,
		count(*) FILTER (WHERE status='success') AS ok, count(*) FILTER (WHERE status='failure') AS fail, max("startTime") AS last
		FROM %s WHERE "startTime" >= $1 AND coalesce((metadata->>'attempted_fallbacks')::int,0) > 0
		GROUP BY 1,2 ORDER BY n DESC`, slTable), t0)
	if err != nil {
		return err
	}
	primRows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT coalesce(metadata->>'original_model_group', model_group) AS g, count(*) AS n,
		count(*) FILTER (WHERE status='failure') AS fail FROM %s WHERE "startTime" >= $1 GROUP BY 1`, slTable), t0)
	if err != nil {
		return err
	}
	primary := make(map[string]map[string]any, len(primRows))
	for _, row := range primRows {
		primary[strOf(row["g"])] = row
	}
	chains := make([]map[string]any, 0)
	if rawFbs, ok := cv["fallbacks"].([]any); ok {
		for _, rawF := range rawFbs {
			if fm, ok := rawF.(map[string]any); ok {
				for k, v := range fm {
					chains = append(chains, map[string]any{"model": k, "chain": v})
				}
			}
		}
	}
	settings := make(map[string]any)
	for _, k := range []string{"num_retries", "max_fallbacks", "allowed_fails", "cooldown_time", "timeout", "retry_after", "routing_strategy", "disable_cooldowns"} {
		settings[k] = cv[k]
	}
	rawOut := any(map[string]any{"status": code, "body": rs})
	if code == 200 {
		rawOut = rs
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"chains":                   chains,
		"context_window_fallbacks": cv["context_window_fallbacks"],
		"content_policy_fallbacks": cv["content_policy_fallbacks"],
		"retry_policy":             cv["retry_policy"],
		"model_group_retry_policy": cv["model_group_retry_policy"],
		"settings":                 settings,
		"source_of":                srcOf,
		"sources":                  sources,
		"auto":                     auto,
		"observed":                 observed,
		"primary":                  primary,
		"raw":                      rawOut,
	})
	return nil
}

func (s *Server) handleFallbacksLive(w http.ResponseWriter, r *http.Request) error {
	minutes, apiErr := parseIntBoundQuery(r, "minutes", 60, 1, 1440)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 24, 1, 300)
	if apiErr != nil {
		return apiErr
	}
	onlyFB, apiErr := parseBoolQuery(r, "only_fallback", false)
	if apiErr != nil {
		return apiErr
	}
	t0 := time.Now().UTC().Add(-time.Duration(minutes) * time.Minute)
	where := `s."startTime" >= @t0`
	if onlyFB {
		where += ` AND (CASE WHEN rm.request_id IS NOT NULL THEN rm.attempted_fallbacks
		  ELSE coalesce((s.metadata->>'attempted_fallbacks')::int,0) END) > 0`
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT s.request_id, s."startTime", s."endTime", s.call_type, s.status, s.spend, s.total_tokens,
		s.model, s.model_group,
		coalesce(nullif(s.requester_ip_address,''), rm.requester_ip) AS requester_ip,
		rm.api_format,
		rm.payload_shape,
		CASE WHEN rm.payload_shape IS NULL THEN s.proxy_server_request ELSE NULL END AS _req_raw,
		coalesce(CASE WHEN rm.request_id IS NOT NULL THEN rm.original_model_group
		  ELSE s.metadata->>'original_model_group' END, s.model_group) AS origin,
		CASE WHEN rm.request_id IS NOT NULL THEN rm.attempted_fallbacks
		  ELSE coalesce((s.metadata->>'attempted_fallbacks')::int,0) END AS fallbacks,
		round(coalesce(s.request_duration_ms, extract(epoch FROM s."endTime" - s."startTime") * 1000))::bigint AS duration_ms,
		CASE WHEN rm.request_id IS NOT NULL THEN rm.key_alias
		  ELSE coalesce(vt.key_alias, s.metadata->>'user_api_key_alias') END AS alias,
		CASE WHEN s.status = 'failure'
		  THEN left(coalesce(s.metadata->'error_information'->>'error_message',''),160)
		  ELSE '' END AS error
		FROM %s s
		LEFT JOIN console.request_meta rm ON rm.request_id = s.request_id
		LEFT JOIN "LiteLLM_VerificationToken" vt ON vt.token = s.api_key
		WHERE %s ORDER BY s."startTime" DESC, s.request_id LIMIT @limit`, slTable, where),
		pgx.NamedArgs{"t0": t0, "limit": limit})
	if err != nil {
		return err
	}
	for _, row := range rows {
		rawReq := row["_req_raw"]
		delete(row, "_req_raw")
		ct := strOf(row["call_type"])
		if strOf(row["api_format"]) == "" {
			row["api_format"] = indexer.APIFormatOf(ct)
		}
		if strOf(row["payload_shape"]) == "" {
			row["payload_shape"] = indexer.PayloadShapeOf(ct, rawReq)
		}
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows, "server_now": time.Now().UTC(), "minutes": minutes})
	return nil
}

// ---- Keys, Teams, Users, Models ----

var keyFields = map[string]bool{
	"key_alias": true, "team_id": true, "models": true, "max_budget": true, "budget_duration": true,
	"duration": true, "rpm_limit": true, "tpm_limit": true, "max_parallel_requests": true,
	"metadata": true, "user_id": true, "soft_budget": true,
}

var teamFields = map[string]bool{
	"team_alias": true, "models": true, "max_budget": true, "budget_duration": true,
	"rpm_limit": true, "tpm_limit": true, "metadata": true, "blocked": true,
}

func (s *Server) handleKeys(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.store.QueryRows(r.Context(), `SELECT k.token, k.key_name, k.key_alias, k.spend, k.max_budget, k.budget_duration, k.budget_reset_at,
		k.expires, k.models, k.team_id, t.team_alias, k.user_id, k.blocked, k.created_at, k.created_by, k.updated_at,
		k.last_active, k.rpm_limit, k.tpm_limit, k.max_parallel_requests, k.metadata,
		(SELECT max("startTime") FROM "LiteLLM_SpendLogs" s WHERE s.api_key = k.token) AS last_request
		FROM "LiteLLM_VerificationToken" k LEFT JOIN "LiteLLM_TeamTable" t ON t.team_id = k.team_id
		ORDER BY k.created_at DESC NULLS LAST`)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows})
	return nil
}

func (s *Server) handleKeyDetail(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	row, err := s.store.QueryRow(r.Context(), `SELECT * FROM "LiteLLM_VerificationToken" WHERE token=$1`, token)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "키 없음")
	}
	usage, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT %s AS d, count(*) AS n, coalesce(sum(spend),0) AS spend,
		coalesce(sum(total_tokens),0) AS tokens FROM %s
		WHERE api_key=@token AND "startTime" >= (now() AT TIME ZONE 'UTC') - interval '30 days'
		GROUP BY 1 ORDER BY 1`, BucketSQL(`"startTime"`, "day", true), slTable),
		pgx.NamedArgs{"token": token, "tz": s.displayTZ})
	if err != nil {
		return err
	}
	code, info := s.litellmAPI(r.Context(), http.MethodGet, "/key/info?key="+url.QueryEscape(token), nil)
	keyInfo := info
	if code != 200 {
		keyInfo = map[string]any{"status": code, "body": info}
	}
	writeJsonable(w, http.StatusOK, map[string]any{"row": row, "usage": usage, "litellm_key_info": keyInfo})
	return nil
}

func isEmptyKeyFieldVal(v any) bool {
	if v == nil || v == "" {
		return true
	}
	if arr, ok := v.([]any); ok && len(arr) == 0 {
		return true
	}
	if arr, ok := v.([]string); ok && len(arr) == 0 {
		return true
	}
	return false
}

func (s *Server) handleKeyCreate(w http.ResponseWriter, r *http.Request) error {
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	payload := make(map[string]any)
	for k, v := range body {
		if keyFields[k] && !isEmptyKeyFieldVal(v) {
			payload[k] = v
		}
	}
	if strOf(payload["key_alias"]) == "" {
		return newAPIError(http.StatusBadRequest, "key_alias 필수")
	}
	res, apiErr := s.adminCall(r.Context(), r, "key.create", "key", nil, http.MethodPost, "/key/generate", payload)
	if apiErr != nil {
		return apiErr
	}
	// Return newly issued key unmasked once (already masked inside console.audit_log).
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleKeyUpdate(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	payload := make(map[string]any)
	for k, v := range body {
		if keyFields[k] {
			payload[k] = v
		}
	}
	payload["key"] = token
	res, apiErr := s.adminCall(r.Context(), r, "key.update", "key", &token, http.MethodPost, "/key/update", payload)
	if apiErr != nil {
		return apiErr
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleKeyAction(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	action := r.PathValue("action")
	switch action {
	case "block":
		res, apiErr := s.adminCall(r.Context(), r, "key.block", "key", &token, http.MethodPost, "/key/block", map[string]any{"key": token})
		if apiErr != nil {
			return apiErr
		}
		writeJsonable(w, http.StatusOK, res)
		return nil
	case "unblock":
		res, apiErr := s.adminCall(r.Context(), r, "key.unblock", "key", &token, http.MethodPost, "/key/unblock", map[string]any{"key": token})
		if apiErr != nil {
			return apiErr
		}
		writeJsonable(w, http.StatusOK, res)
		return nil
	default:
		return newAPIError(http.StatusNotFound, "지원하지 않는 작업")
	}
}

func (s *Server) handleKeyDelete(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	res, apiErr := s.adminCall(r.Context(), r, "key.delete", "key", &token, http.MethodPost, "/key/delete", map[string]any{"keys": []string{token}})
	if apiErr != nil {
		return apiErr
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleTeams(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.store.QueryRows(r.Context(), `SELECT t.*, (SELECT count(*) FROM "LiteLLM_VerificationToken" k WHERE k.team_id=t.team_id) AS key_count
		FROM "LiteLLM_TeamTable" t ORDER BY t.created_at`)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows})
	return nil
}

func (s *Server) handleTeamDetail(w http.ResponseWriter, r *http.Request) error {
	tid := r.PathValue("tid")
	row, err := s.store.QueryRow(r.Context(), `SELECT * FROM "LiteLLM_TeamTable" WHERE team_id=$1`, tid)
	if err != nil {
		return err
	}
	if row == nil {
		return newAPIError(http.StatusNotFound, "팀 없음")
	}
	ks, err := s.store.QueryRows(r.Context(), `SELECT token, key_alias, spend, max_budget, blocked FROM "LiteLLM_VerificationToken" WHERE team_id=$1`, tid)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"row": row, "keys": ks})
	return nil
}

func (s *Server) handleTeamCreate(w http.ResponseWriter, r *http.Request) error {
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	payload := make(map[string]any)
	for k, v := range body {
		if teamFields[k] && v != nil && v != "" {
			payload[k] = v
		}
	}
	if strOf(payload["team_alias"]) == "" {
		return newAPIError(http.StatusBadRequest, "team_alias 필수")
	}
	res, apiErr := s.adminCall(r.Context(), r, "team.create", "team", nil, http.MethodPost, "/team/new", payload)
	if apiErr != nil {
		return apiErr
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleTeamUpdate(w http.ResponseWriter, r *http.Request) error {
	tid := r.PathValue("tid")
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	payload := make(map[string]any)
	for k, v := range body {
		if teamFields[k] {
			payload[k] = v
		}
	}
	payload["team_id"] = tid
	res, apiErr := s.adminCall(r.Context(), r, "team.update", "team", &tid, http.MethodPost, "/team/update", payload)
	if apiErr != nil {
		return apiErr
	}
	writeJsonable(w, http.StatusOK, res)
	return nil
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.store.QueryRows(r.Context(), `SELECT user_id, user_alias, user_email, user_role, teams, spend, max_budget, budget_duration, models,
		created_at, updated_at, metadata FROM "LiteLLM_UserTable" ORDER BY created_at`)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows})
	return nil
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	code, info := s.litellmAPI(r.Context(), http.MethodGet, "/model/info", nil)
	t0, t1, apiErr := TimeWindow(&hours, "", "")
	if apiErr != nil {
		return apiErr
	}
	statRows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT model_group, count(*) AS n, count(*) FILTER (WHERE status='failure') AS fail,
		coalesce(sum(spend),0) AS spend, coalesce(sum(total_tokens),0) AS tokens,
		percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM "endTime"-"startTime")) AS p50,
		max("startTime") AS last FROM %s WHERE "startTime" BETWEEN $1 AND $2 GROUP BY 1`, slTable), t0, t1)
	if err != nil {
		return err
	}
	stats := make(map[string]map[string]any, len(statRows))
	for _, row := range statRows {
		stats[strOf(row["model_group"])] = row
	}
	var modelList any = []any{}
	var errOut any
	if code == 200 {
		if m, ok := info.(map[string]any); ok && m["data"] != nil {
			modelList = m["data"]
		}
	} else {
		errOut = info
	}
	writeJsonable(w, http.StatusOK, map[string]any{"models": modelList, "error": errOut, "stats": stats})
	return nil
}
