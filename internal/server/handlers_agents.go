package server

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent-console/internal/indexer"
)

const (
	acpTurnTime = "coalesce(t.started_at, t.ended_at, s.created_at)"
	a2aTime     = "t.created_at"
	orchTime    = "coalesce(s.ended_at, s.started_at)"
)

func (s *Server) handleACPOverview(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 24)
	if apiErr != nil {
		return apiErr
	}
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))
	k, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT (SELECT count(*) FROM console.acp_session) AS sessions,
		(SELECT count(*) FROM console.acp_session WHERE NOT closed) AS open_sessions,
		count(*) AS turns, count(*) FILTER (WHERE t.status='running') AS running,
		count(*) FILTER (WHERE t.status='completed') AS completed,
		count(*) FILTER (WHERE t.status NOT IN ('running','completed')) AS failed,
		coalesce(sum(t.tool_calls),0) AS tool_calls, coalesce(sum(t.tokens),0)::bigint AS tokens
		FROM console.acp_turn t JOIN console.acp_session s USING (host, record_id) WHERE %s >= $1`, acpTurnTime), t0)
	if err != nil {
		return err
	}
	agents, err := s.store.QueryRows(r.Context(), `SELECT s.agent, count(DISTINCT (s.host, s.record_id)) AS sessions, count(t.request_id) AS turns
		FROM console.acp_session s LEFT JOIN console.acp_turn t USING (host, record_id) GROUP BY 1 ORDER BY 3 DESC`)
	if err != nil {
		return err
	}
	var ixStats map[string]any = map[string]any{}
	if s.acpIx != nil {
		ixStats = s.acpIx.Stats()
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"kpi": k, "agents": agents, "indexer": ixStats, "host": s.cfg.ACPHost, "dir": s.cfg.ACPXSessionsDir,
	})
	return nil
}

func (s *Server) handleACPTurns(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 24)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 60, 1, 300)
	if apiErr != nil {
		return apiErr
	}
	agent := queryStr(r, "agent")
	status := queryStrDefault(r, "status", "")
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))

	p := pgx.NamedArgs{"t0": t0, "limit": limit, "agent": agent, "status": nilIfEmpty(status)}
	where := []string{acpTurnTime + " >= @t0"}
	if agent != nil {
		where = append(where, "s.agent = @agent")
	}
	if status == "failed" {
		where = append(where, "t.status NOT IN ('running','completed')")
	} else if status != "" {
		where = append(where, "t.status = @status")
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.host, t.record_id, t.request_id, t.seq, left(t.prompt, 300) AS prompt, left(t.reply, 300) AS reply,
		t.status, t.stop_reason, left(t.error, 300) AS error, t.tool_calls, t.tools, t.model, t.tokens,
		%s AS at, t.started_at, t.ended_at, t.observed,
		extract(epoch FROM t.ended_at - t.started_at) AS duration_s,
		s.agent, s.name AS session_name, s.title, s.cwd,
		c.caller_kind, c.caller_name, c.caller_session, c.caller_via, c.ssh_from, c.user_name AS caller_user
		FROM console.acp_turn t JOIN console.acp_session s USING (host, record_id)
		LEFT JOIN LATERAL (SELECT * FROM console.acp_invocation i WHERE i.host = t.host AND i.record_id = t.record_id
						   AND i.request_id = t.request_id ORDER BY i.started_at DESC LIMIT 1) c ON true
		WHERE %s ORDER BY %s DESC, t.seq DESC LIMIT @limit`, acpTurnTime, strings.Join(where, " AND "), acpTurnTime), p)
	if err != nil {
		return err
	}

	iw := []string{"i.action = 'exec'", "i.record_id = ''", "i.started_at >= @t0"}
	if agent != nil {
		iw = append(iw, "i.target_agent = @agent")
	}
	switch status {
	case "failed":
		iw = append(iw, "coalesce(i.exit_code, 1) <> 0")
	case "running":
		iw = append(iw, "i.ended_at IS NULL")
	default:
		if status != "" {
			iw = append(iw, "i.exit_code = 0")
		}
	}
	execs, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT i.host, '' AS record_id, i.id AS request_id, 1 AS seq, left(i.prompt, 300) AS prompt, left(i.reply, 300) AS reply,
		CASE WHEN i.ended_at IS NULL THEN 'running' WHEN i.exit_code = 0 THEN 'completed' ELSE 'failed' END AS status, NULL AS stop_reason,
		CASE WHEN i.exit_code <> 0 THEN coalesce(left(i.error, 300), '종료 코드 ' || i.exit_code) END AS error,
		0 AS tool_calls, NULL::text[] AS tools, NULL AS model, i.tokens, i.started_at AS at, i.started_at, i.ended_at, false AS observed,
		extract(epoch FROM i.ended_at - i.started_at) AS duration_s, i.target_agent AS agent, '일회 실행' AS session_name,
		NULL AS title, i.cwd, i.caller_kind, i.caller_name, i.caller_session, i.caller_via, i.ssh_from, i.user_name AS caller_user
		FROM console.acp_invocation i WHERE %s ORDER BY i.started_at DESC LIMIT @limit`, strings.Join(iw, " AND ")), p)
	if err != nil {
		return err
	}

	merged := append(rows, execs...)
	sort.SliceStable(merged, func(i, j int) bool {
		ti := asUTCTime(merged[i]["at"])
		tj := asUTCTime(merged[j]["at"])
		return ti.After(tj)
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": merged, "server_now": time.Now().UTC()})
	return nil
}

func asUTCTime(v any) time.Time {
	if t, ok := v.(time.Time); ok {
		return t.UTC()
	}
	return time.Time{}
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Server) handleACPSessions(w http.ResponseWriter, r *http.Request) error {
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, 1, 300)
	if apiErr != nil {
		return apiErr
	}
	rows, err := s.store.QueryRows(r.Context(), `SELECT s.host, s.record_id, s.agent, s.agent_command, s.name, s.title, s.cwd, s.model, s.created_at, s.last_used_at,
		s.closed, s.last_exit_code, s.turns,
		(SELECT count(*) FROM console.acp_turn t WHERE t.host=s.host AND t.record_id=s.record_id AND t.status NOT IN ('running','completed')) AS failed,
		(SELECT array_agg(DISTINCT i.caller_name) FROM console.acp_invocation i WHERE i.host=s.host AND i.record_id=s.record_id) AS callers
		FROM console.acp_session s ORDER BY s.last_used_at DESC NULLS LAST LIMIT $1`, limit)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows})
	return nil
}

func (s *Server) handleACPSessionDetail(w http.ResponseWriter, r *http.Request) error {
	host := r.PathValue("host")
	rid := r.PathValue("record_id")
	sess, err := s.store.QueryRow(r.Context(), "SELECT * FROM console.acp_session WHERE host=$1 AND record_id=$2", host, rid)
	if err != nil {
		return err
	}
	if sess == nil {
		return newAPIError(http.StatusNotFound, "세션 없음")
	}
	turns, err := s.store.QueryRows(r.Context(), `SELECT t.*, c.caller_kind, c.caller_name, c.caller_session, c.caller_via, c.ssh_from, c.user_name AS caller_user,
			c.ancestry AS caller_ancestry FROM console.acp_turn t
		LEFT JOIN LATERAL (SELECT * FROM console.acp_invocation i WHERE i.host = t.host AND i.record_id = t.record_id
						   AND i.request_id = t.request_id ORDER BY i.started_at DESC LIMIT 1) c ON true
		WHERE t.host=$1 AND t.record_id=$2 ORDER BY t.seq`, host, rid)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"session": sess, "turns": turns})
	return nil
}

func (s *Server) handleA2AOverview(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 24)
	if apiErr != nil {
		return apiErr
	}
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))
	k, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT count(*) AS tasks,
		count(*) FILTER (WHERE t.status='working') AS working,
		count(*) FILTER (WHERE t.status='completed') AS completed,
		count(*) FILTER (WHERE t.status NOT IN ('submitted','working','completed','canceled')) AS failed,
		count(*) FILTER (WHERE t.billing_route='gateway') AS gateway_tasks,
		count(*) FILTER (WHERE t.billing_route='subscription') AS subscription_tasks,
		coalesce(round(avg(t.duration_ms) FILTER (WHERE t.duration_ms IS NOT NULL))::int, 0) AS avg_ms,
		coalesce(sum(t.tokens),0)::bigint AS tokens
		FROM console.a2a_task t WHERE %s >= $1`, a2aTime), t0)
	if err != nil {
		return err
	}
	agents, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.agent, t.billing_route, count(*) AS tasks,
		count(*) FILTER (WHERE t.status='completed') AS completed,
		count(*) FILTER (WHERE t.status NOT IN ('submitted','working','completed','canceled')) AS failed,
		coalesce(round(avg(t.duration_ms) FILTER (WHERE t.duration_ms IS NOT NULL))::int,0) AS avg_ms
		FROM console.a2a_task t WHERE %s >= $1 GROUP BY 1,2 ORDER BY 3 DESC`, a2aTime), t0)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"kpi": k, "agents": agents})
	return nil
}

func (s *Server) handleA2ATasks(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 168)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, -1_000_000, 1_000_000)
	if apiErr != nil {
		return apiErr
	}
	if limit < 1 {
		limit = 1
	} else if limit > 500 {
		limit = 500
	}
	agent := queryStr(r, "agent")
	status := queryStr(r, "status")
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))
	p := pgx.NamedArgs{"t0": t0, "limit": limit}
	where := []string{a2aTime + " >= @t0"}
	if agent != nil {
		p["agent"] = *agent
		where = append(where, "t.agent = @agent")
	}
	if status != nil {
		p["status"] = *status
		where = append(where, "t.status = @status")
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT t.host, t.task_id, t.context_id, t.agent, t.skill, t.status, t.billing_route,
		t.model, t.caller, t.cwd, t.created_at, t.started_at, t.ended_at, t.duration_ms, t.exit_code,
		t.tokens, left(coalesce(t.prompt,''), 400) AS prompt, left(coalesce(t.output,''), 1200) AS output,
		t.error
		FROM console.a2a_task t WHERE %s
		ORDER BY t.created_at DESC LIMIT @limit`, strings.Join(where, " AND ")), p)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"rows": rows, "total": len(rows)})
	return nil
}

func (s *Server) handleA2ATaskDetail(w http.ResponseWriter, r *http.Request) error {
	taskID := r.PathValue("task_id")
	rows, err := s.store.QueryRows(r.Context(), "SELECT * FROM console.a2a_task WHERE task_id = $1 ORDER BY created_at DESC LIMIT 1", taskID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return newAPIError(http.StatusNotFound, "task not found")
	}
	row := rows[0]
	turns, err := s.store.QueryRows(r.Context(), "SELECT seq, ts, kind, text FROM console.a2a_turn WHERE host=$1 AND task_id=$2 ORDER BY seq", row["host"], taskID)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"task": row, "turns": turns})
	return nil
}

func (s *Server) handleOrchOverview(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 2160)
	if apiErr != nil {
		return apiErr
	}
	mode := queryStrDefault(r, "mode", "archive")
	agent := queryStr(r, "agent")
	source := queryStr(r, "source")
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))

	where := []string{"true"}
	if mode == "live" {
		where = []string{fmt.Sprintf("(%s >= @t0 OR s.status = 'running')", orchTime)}
	} else if mode != "archive" {
		where = []string{orchTime + " >= @t0"}
	}
	if agent != nil {
		where = append(where, "s.agent = @agent")
	}
	if source != nil {
		where = append(where, "s.source = @source")
	}
	wClause := strings.Join(where, " AND ")
	p := pgx.NamedArgs{"t0": t0, "agent": agent, "source": source}
	kpi, err := s.store.QueryRow(r.Context(), fmt.Sprintf(`SELECT count(*) AS sessions,
		count(*) FILTER (WHERE s.status='running') AS running_sessions,
		coalesce(sum(s.node_count),0)::int AS subagents,
		coalesce(sum(s.tool_calls),0)::int AS tool_calls,
		coalesce(sum(s.tokens),0)::bigint AS tokens,
		(SELECT count(*) FROM console.orch_event e JOIN console.orch_session s USING (host, session_id)
		  WHERE %s AND e.kind IN ('report','acp_reply')) AS reports,
		(SELECT count(*) FROM console.orch_event e JOIN console.orch_session s USING (host, session_id)
		  WHERE %s AND e.kind = 'instruct') AS instructs,
		(SELECT count(*) FROM console.orch_node n JOIN console.orch_session s USING (host, session_id)
		  WHERE %s AND n.kind IN ('acp_exec','acp_session')) AS acp_nodes,
		(SELECT count(*) FROM console.orch_node n JOIN console.orch_session s USING (host, session_id)
		  WHERE %s AND n.depth >= 2) AS nested_nodes
		FROM console.orch_session s WHERE %s`, wClause, wClause, wClause, wClause, wClause), p)
	if err != nil {
		return err
	}
	agRows, err := s.store.QueryRows(r.Context(), "SELECT DISTINCT agent FROM console.orch_session ORDER BY 1")
	if err != nil {
		return err
	}
	srcRows, err := s.store.QueryRows(r.Context(), "SELECT DISTINCT source FROM console.orch_session ORDER BY 1")
	if err != nil {
		return err
	}
	agents := make([]string, 0, len(agRows))
	for _, row := range agRows {
		if a := strOf(row["agent"]); a != "" {
			agents = append(agents, a)
		}
	}
	sources := make([]string, 0, len(srcRows))
	for _, row := range srcRows {
		if sr := strOf(row["source"]); sr != "" {
			sources = append(sources, sr)
		}
	}
	var ixStats map[string]any = map[string]any{}
	if s.orchIx != nil {
		ixStats = s.orchIx.Stats()
	}
	writeJsonable(w, http.StatusOK, map[string]any{
		"kpi": kpi, "agents": agents, "sources": sources, "indexer": ixStats,
		"host": s.cfg.ACPHost, "server_now": time.Now().UTC(),
	})
	return nil
}

func (s *Server) handleOrchSessions(w http.ResponseWriter, r *http.Request) error {
	hours, apiErr := parseHoursQuery(r, 2160)
	if apiErr != nil {
		return apiErr
	}
	limit, apiErr := parseIntBoundQuery(r, "limit", 100, 1, 300)
	if apiErr != nil {
		return apiErr
	}
	offset, apiErr := parseIntBoundQuery(r, "offset", 0, 0, 10_000_000)
	if apiErr != nil {
		return apiErr
	}
	mode := queryStrDefault(r, "mode", "archive")
	agent := queryStr(r, "agent")
	source := queryStr(r, "source")
	status := queryStr(r, "status")
	qRaw := queryStrDefault(r, "q", "")
	t0 := time.Now().UTC().Add(-time.Duration(hours * float64(time.Hour)))

	where := []string{"true"}
	if mode != "archive" {
		where = []string{fmt.Sprintf("(%s >= @t0 OR s.status = 'running')", orchTime)}
	}
	if agent != nil {
		where = append(where, "s.agent = @agent")
	}
	if source != nil {
		where = append(where, "s.source = @source")
	}
	if status != nil {
		where = append(where, "s.status = @status")
	}
	if qRaw != "" {
		where = append(where, `(s.session_id ILIKE @q OR s.title ILIKE @q OR s.parent_model ILIKE @q
			OR EXISTS (SELECT 1 FROM console.orch_node n WHERE n.host=s.host AND n.session_id=s.session_id
					   AND (n.role ILIKE @q OR n.task ILIKE @q OR n.agent ILIKE @q)))`)
	}
	p := pgx.NamedArgs{
		"t0": t0, "agent": agent, "source": source, "status": status,
		"q": Like(qRaw), "limit": limit, "offset": offset,
	}
	rows, err := s.store.QueryRows(r.Context(), fmt.Sprintf(`SELECT s.*,
		(SELECT array_agg(n.label || ':' || n.role ORDER BY n.seq) FROM console.orch_node n WHERE n.host=s.host AND n.session_id=s.session_id) AS roles,
		(SELECT count(*) FROM console.orch_event e WHERE e.host=s.host AND e.session_id=s.session_id AND e.kind IN ('report','acp_reply')) AS reports,
		(SELECT count(*) FROM console.orch_event e WHERE e.host=s.host AND e.session_id=s.session_id AND e.kind = 'instruct') AS instructs,
		(SELECT count(*) FROM console.orch_node n WHERE n.host=s.host AND n.session_id=s.session_id AND n.kind IN ('acp_exec','acp_session')) AS acp_count,
		count(*) OVER () AS total
		FROM console.orch_session s WHERE %s
		ORDER BY (s.status = 'running') DESC, %s DESC NULLS LAST, s.node_count DESC
		LIMIT @limit OFFSET @offset`, strings.Join(where, " AND "), orchTime), p)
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

func (s *Server) handleOrchSessionDetail(w http.ResponseWriter, r *http.Request) error {
	host := r.PathValue("host")
	sid := r.PathValue("session_id")
	sess, err := s.store.QueryRow(r.Context(), "SELECT * FROM console.orch_session WHERE host=$1 AND session_id=$2", host, sid)
	if err != nil {
		return err
	}
	if sess == nil {
		return newAPIError(http.StatusNotFound, "오케스트레이션 세션 없음")
	}
	nodes, err := s.store.QueryRows(r.Context(), `SELECT *, extract(epoch FROM ended_at - started_at) AS duration_s
		FROM console.orch_node WHERE host=$1 AND session_id=$2 ORDER BY seq`, host, sid)
	if err != nil {
		return err
	}
	events, err := s.store.QueryRows(r.Context(), `SELECT * FROM console.orch_event WHERE host=$1 AND session_id=$2 ORDER BY seq`, host, sid)
	if err != nil {
		return err
	}
	writeJsonable(w, http.StatusOK, map[string]any{"session": sess, "nodes": nodes, "events": events})
	return nil
}

func (s *Server) handleOrchNodeTUI(w http.ResponseWriter, r *http.Request) error {
	host := r.PathValue("host")
	sid := r.PathValue("session_id")
	nid := r.PathValue("node_id")
	node, err := s.store.QueryRow(r.Context(), `SELECT *, extract(epoch FROM ended_at - started_at) AS duration_s
		FROM console.orch_node WHERE host=$1 AND session_id=$2 AND node_id=$3`, host, sid, nid)
	if err != nil {
		return err
	}
	if node == nil {
		return newAPIError(http.StatusNotFound, "하위 에이전트 노드 없음")
	}
	events, err := s.store.QueryRows(r.Context(), `SELECT * FROM console.orch_event WHERE host=$1 AND session_id=$2 AND node_id=$3 ORDER BY seq`,
		host, sid, nid)
	if err != nil {
		return err
	}
	var steps []map[string]any
	if s.extractTUIFn != nil {
		steps = s.extractTUIFn(strOf(node["transcript_path"]), node, events)
	} else {
		steps = indexer.ExtractTUISteps(strOf(node["transcript_path"]), node, events)
	}
	writeJsonable(w, http.StatusOK, map[string]any{"node": node, "events": events, "steps": steps})
	return nil
}

func (s *Server) handleOrchIntervene(w http.ResponseWriter, r *http.Request) error {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return apiErr
	}
	body, apiErr := decodeJSONBody(r)
	if apiErr != nil {
		return apiErr
	}
	sid, prompt, apiErr := checkInterveneBody(body)
	if apiErr != nil {
		return apiErr
	}
	host := strings.TrimSpace(strOf(body["host"]))
	if host == "" {
		host = s.cfg.ACPHost
	}
	sess, err := s.store.QueryRow(r.Context(), "SELECT * FROM console.orch_session WHERE host=$1 AND session_id=$2", host, sid)
	if err != nil {
		return err
	}
	if sess == nil {
		return newAPIError(http.StatusNotFound, "오케스트레이션 세션 없음")
	}
	nid := strings.TrimSpace(strOf(body["node_id"]))
	role := strings.TrimSpace(strOf(body["role"]))
	if role == "" {
		role = "board-intervention"
	}
	role = clipStrRunes(role, 100)
	targetAgent := strings.TrimSpace(strOf(body["agent"]))
	if targetAgent == "" {
		targetAgent = strOf(sess["agent"])
	}
	if targetAgent == "" {
		targetAgent = "claude"
	}
	targetAgent = clipStrRunes(targetAgent, 60)

	now := time.Now().UTC()
	var lbl string
	var evSeq int64
	if err := s.store.WithTx(r.Context(), func(tx Tx) error {
		var nd map[string]any
		if nid != "" {
			var err error
			nd, err = tx.QueryRow(r.Context(), "SELECT * FROM console.orch_node WHERE host=$1 AND session_id=$2 AND node_id=$3", host, sid, nid)
			if err != nil {
				return err
			}
		}
		if nd == nil {
			seqRow, err := tx.QueryRow(r.Context(), "SELECT coalesce(max(seq),0)+1 AS n FROM console.orch_node WHERE host=$1 AND session_id=$2", host, sid)
			if err != nil {
				return err
			}
			nextSeq := toInt64(seqRow["n"])
			if nextSeq == 0 {
				nextSeq = 1
			}
			lbl = fmt.Sprintf("ch%d", nextSeq)
			if nid == "" {
				nid = fmt.Sprintf("board:%d", now.UnixMilli())
			}
			if err := tx.Exec(r.Context(),
				`INSERT INTO console.orch_node (host, session_id, node_id, seq, label, parent_node_id, depth,
					kind, agent, role, task, prompt, reply, model, status, tool_calls, report_count, instruct_count,
					cwd, started_at, ended_at)
				 VALUES ($1,$2,$3,$4,$5,NULL,1,'subagent',$6,$7,$8,$9,$10,$11,'completed',0,1,1,$12,$13,$14)`,
				host, sid, nid, nextSeq, lbl, targetAgent, role, clipStrRunes(prompt, 300), clipStrRunes(prompt, 4000),
				fmt.Sprintf("[%s 보드 개입 등록 완료] %s", who, clipStrRunes(prompt, 500)),
				sess["parent_model"], sess["cwd"], now, now,
			); err != nil {
				return err
			}
		} else {
			lbl = strOf(nd["label"])
			if rRole := strings.TrimSpace(strOf(body["role"])); rRole != "" {
				role = clipStrRunes(rRole, 100)
			} else if strOf(nd["role"]) != "" {
				role = clipStrRunes(strOf(nd["role"]), 100)
			}
			if err := tx.Exec(r.Context(),
				"UPDATE console.orch_node SET role=$1, instruct_count=instruct_count+1, ended_at=$2 WHERE host=$3 AND session_id=$4 AND node_id=$5",
				role, now, host, sid, nid,
			); err != nil {
				return err
			}
		}

		evRow, err := tx.QueryRow(r.Context(), "SELECT coalesce(max(seq),0)+1 AS n FROM console.orch_event WHERE host=$1 AND session_id=$2", host, sid)
		if err != nil {
			return err
		}
		evSeq = toInt64(evRow["n"])
		if evSeq == 0 {
			evSeq = 1
		}
		summary := fmt.Sprintf("%s 보드 개입 (%s) — %s", lbl, role, clipStrRunes(prompt, 120))
		if err := tx.Exec(r.Context(),
			`INSERT INTO console.orch_event (host, session_id, seq, at, kind, node_id, node_label,
				from_actor, to_actor, role, status, summary, content)
			 VALUES ($1,$2,$3,$4,'instruct',$5,$6,$7,$8,$9,'completed',$10,$11)`,
			host, sid, evSeq, now, nid, lbl, fmt.Sprintf("부모 (%s)", who), lbl, role,
			clipStrRunes(summary, 300), clipStrRunes(prompt, 4000),
		); err != nil {
			return err
		}

		return tx.Exec(r.Context(),
			`UPDATE console.orch_session SET
				node_count=(SELECT count(*) FROM console.orch_node WHERE host=$1 AND session_id=$2),
				event_count=(SELECT count(*) FROM console.orch_event WHERE host=$1 AND session_id=$2),
				ended_at=greatest(ended_at, $3)
			 WHERE host=$1 AND session_id=$2`,
			host, sid, now,
		)
	}); err != nil {
		return err
	}

	res := map[string]any{
		"ok": true, "host": host, "session_id": sid, "node_id": nid, "label": lbl, "role": role, "seq": evSeq,
	}
	tid := sid + ":" + lbl
	_ = s.writeAudit(r.Context(), who, "orch.intervene", "orch_node", &tid, body, res, true)
	writeJsonable(w, http.StatusOK, res)
	return nil
}
