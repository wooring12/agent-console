package indexer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent-console/internal/shellparse"
)

const (
	DeriveVersion  = 4
	ReindexVersion = 1

	spendlogsName   = "spendlogs"
	overlapDuration = 30 * time.Minute
	batchSize       = 200
	bodyBatchSize   = 20
	fullRescanEvery = 30
)

const (
	upsertCallSQL = `
INSERT INTO console.tool_call AS t (fmt, call_id, origin, request_id, session_id, called_at, key_hash, key_alias,
  model, tool_type, tool_name, arguments_raw, command, workdir, truncated, risk_level, risk_rules, category, kind, indexed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,now())
ON CONFLICT (fmt, call_id) DO UPDATE SET
  origin = EXCLUDED.origin, request_id = EXCLUDED.request_id, session_id = EXCLUDED.session_id,
  called_at = EXCLUDED.called_at, key_hash = EXCLUDED.key_hash, key_alias = EXCLUDED.key_alias, model = EXCLUDED.model,
  tool_type = EXCLUDED.tool_type, tool_name = EXCLUDED.tool_name, arguments_raw = EXCLUDED.arguments_raw,
  command = EXCLUDED.command, workdir = EXCLUDED.workdir, truncated = EXCLUDED.truncated,
  risk_level = EXCLUDED.risk_level, risk_rules = EXCLUDED.risk_rules, category = EXCLUDED.category,
  kind = EXCLUDED.kind, indexed_at = now()
WHERE (t.origin = 'history' AND EXCLUDED.origin = 'response')
   OR (t.origin = EXCLUDED.origin AND EXCLUDED.called_at < t.called_at)
   OR (t.origin = EXCLUDED.origin AND t.request_id = EXCLUDED.request_id
       AND (t.command, t.workdir, t.session_id, t.tool_name, t.category, t.kind)
           IS DISTINCT FROM (EXCLUDED.command, EXCLUDED.workdir, EXCLUDED.session_id, EXCLUDED.tool_name, EXCLUDED.category, EXCLUDED.kind))
RETURNING t.fmt, t.call_id, t.tool_name, t.command, t.category`

	upsertOutSQL = `
INSERT INTO console.tool_output AS o (fmt, call_id, request_id, seen_at, output, is_error, exit_code, truncated)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (fmt, call_id) DO UPDATE SET request_id = EXCLUDED.request_id, seen_at = EXCLUDED.seen_at,
  output = EXCLUDED.output, is_error = EXCLUDED.is_error, exit_code = EXCLUDED.exit_code, truncated = EXCLUDED.truncated
WHERE EXCLUDED.seen_at < o.seen_at`

	selectIDsSQL = `
SELECT request_id, "startTime" AS st
FROM "LiteLLM_SpendLogs"
WHERE ("startTime", request_id) > ($1, $2)
ORDER BY "startTime", request_id
LIMIT $3`

	selectRowsSQL = `
SELECT request_id, call_type, "startTime" AS st, session_id, api_key, model,
       coalesce(nullif(requester_ip_address, ''), metadata->>'requester_ip_address') AS requester_ip,
       metadata->>'user_api_key_alias' AS alias,
       coalesce((metadata->>'attempted_fallbacks')::int, 0) AS attempted_fallbacks,
       metadata->>'original_model_group' AS original_model_group,
       proxy_server_request AS req, response AS resp
FROM "LiteLLM_SpendLogs"
WHERE request_id = ANY($1)
ORDER BY "startTime", request_id`

	upsertMetaSQL = `
INSERT INTO console.request_meta AS m
  (request_id, started_at, key_alias, attempted_fallbacks, original_model_group, requester_ip, api_format, payload_shape)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (request_id) DO UPDATE SET
  key_alias = EXCLUDED.key_alias,
  attempted_fallbacks = EXCLUDED.attempted_fallbacks,
  original_model_group = EXCLUDED.original_model_group,
  requester_ip = EXCLUDED.requester_ip,
  api_format = EXCLUDED.api_format,
  payload_shape = EXCLUDED.payload_shape
WHERE (m.key_alias, m.attempted_fallbacks, m.original_model_group, m.requester_ip, m.api_format, m.payload_shape)
  IS DISTINCT FROM (EXCLUDED.key_alias, EXCLUDED.attempted_fallbacks, EXCLUDED.original_model_group,
                    EXCLUDED.requester_ip, EXCLUDED.api_format, EXCLUDED.payload_shape)`

	upsertSessionSQL = `
INSERT INTO console.request_session AS r (request_id, session_id, source, litellm_session_id, started_at)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (request_id) DO UPDATE SET session_id = EXCLUDED.session_id, source = EXCLUDED.source,
  litellm_session_id = EXCLUDED.litellm_session_id, started_at = EXCLUDED.started_at
WHERE (r.session_id, r.source) IS DISTINCT FROM (EXCLUDED.session_id, EXCLUDED.source)`
)

// SpendRow holds one row fetched from LiteLLM_SpendLogs.
type spendRow struct {
	requestID          string
	callType           *string
	st                 time.Time
	sessionID          *string
	apiKey             *string
	model              *string
	requesterIP        *string
	alias              *string
	attemptedFallbacks int
	originalModelGroup *string
	req                any
	resp               any
}

// Indexer incrementally indexes LiteLLM_SpendLogs into console.* tables.
type Indexer struct {
	pool     *pgxpool.Pool
	interval time.Duration

	mu        sync.Mutex
	seen      map[string]time.Time
	seenReady bool
	runs      int

	statsMu sync.RWMutex
	stats   map[string]any

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

// NewIndexer creates a SpendLogs indexer.
func NewIndexer(pool *pgxpool.Pool, interval time.Duration) *Indexer {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	return &Indexer{
		pool:     pool,
		interval: interval,
		seen:     make(map[string]time.Time),
		stats:    map[string]any{},
	}
}

// IntervalSeconds returns the polling interval in seconds.
func (ix *Indexer) IntervalSeconds() int {
	return int(ix.interval.Seconds())
}

// OverlapMinutes returns the re-check overlap window in minutes.
func (ix *Indexer) OverlapMinutes() int {
	return int(overlapDuration.Minutes())
}

// Stats returns a snapshot copy of the last run summary.
func (ix *Indexer) Stats() map[string]any {
	ix.statsMu.RLock()
	defer ix.statsMu.RUnlock()
	out := make(map[string]any, len(ix.stats))
	for k, v := range ix.stats {
		out[k] = v
	}
	return out
}

func (ix *Indexer) setStats(s map[string]any) {
	ix.statsMu.Lock()
	ix.stats = s
	ix.statsMu.Unlock()
}

// LoadRules loads enabled risk rules from DB.
func LoadRules(ctx context.Context, conn *pgxpool.Conn) (*RiskRules, error) {
	rows, err := conn.Query(ctx, "SELECT id, pattern, severity FROM console.risk_rule WHERE enabled")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var defs []RiskRuleDef
	for rows.Next() {
		var d RiskRuleDef
		if err := rows.Scan(&d.ID, &d.Pattern, &d.Severity); err != nil {
			return nil, err
		}
		defs = append(defs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return NewRiskRules(defs), nil
}

// LoadCategories loads enabled tool categories ordered by priority, id.
func LoadCategories(ctx context.Context, conn *pgxpool.Conn) (*Categories, error) {
	rows, err := conn.Query(ctx, "SELECT id, pattern, category, kind FROM console.tool_category WHERE enabled ORDER BY priority, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var defs []ToolCategoryDef
	for rows.Next() {
		var d ToolCategoryDef
		if err := rows.Scan(&d.ID, &d.Pattern, &d.Category, &d.Kind); err != nil {
			return nil, err
		}
		defs = append(defs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return NewCategories(defs), nil
}

func deriveTx(ctx context.Context, tx pgx.Tx, fmtStr, callID, toolName string, command *string, category string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM console.install_event WHERE fmt=$1 AND call_id=$2", fmtStr, callID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM console.command_part WHERE fmt=$1 AND call_id=$2", fmtStr, callID); err != nil {
		return err
	}
	if category != "shell" || command == nil || *command == "" || notShellText[toolName] || strings.HasPrefix(strings.TrimLeft(*command, " \t\r\n"), "{\"") {
		return nil
	}
	for _, part := range shellparse.Analyze(*command) {
		if _, err := tx.Exec(ctx,
			"INSERT INTO console.command_part (fmt, call_id, seq, program, subcommand, segment) VALUES ($1,$2,$3,$4,$5,$6)",
			fmtStr, callID, part.Seq, part.Program, part.Subcommand, part.Segment,
		); err != nil {
			return err
		}
		for j, it := range part.Installs {
			if _, err := tx.Exec(ctx,
				`INSERT INTO console.install_event (fmt, call_id, seq, item, manager, action, package, version, scope, segment)
				 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
				fmtStr, callID, part.Seq, j, it.Manager, it.Action, it.Package, it.Version, it.Scope, part.Segment,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func indexRowTx(ctx context.Context, tx pgx.Tx, row spendRow, rules *RiskRules, cats *Categories) (int, error) {
	reqObj := AsObj(row.req)
	respObj := AsObj(row.resp)
	reqMap, _ := reqObj.(map[string]any)
	respMap, _ := respObj.(map[string]any)

	callType := ""
	if row.callType != nil {
		callType = *row.callType
	}
	var reqIP *string
	if row.requesterIP != nil && *row.requesterIP != "" {
		reqIP = row.requesterIP
	}

	if _, err := tx.Exec(ctx, upsertMetaSQL,
		row.requestID, row.st, row.alias, row.attemptedFallbacks, row.originalModelGroup,
		reqIP, APIFormatOf(callType), PayloadShapeOf(callType, reqObj),
	); err != nil {
		return 0, err
	}

	fmtStr := FmtOf(callType)
	scope := ""
	if row.sessionID != nil && *row.sessionID != "" {
		scope = *row.sessionID
	} else if row.apiKey != nil {
		scope = *row.apiKey
	}

	respCalls, histCalls, outputs := Extract(fmtStr, reqMap, respMap, scope)

	sessionID := row.sessionID
	if csID, csSrc, ok := ClientSession(reqObj); ok {
		curSID := ""
		if sessionID != nil {
			curSID = *sessionID
		}
		if csID != curSID {
			if _, err := tx.Exec(ctx, upsertSessionSQL, row.requestID, csID, csSrc, row.sessionID, row.st); err != nil {
				return 0, err
			}
			sessionID = &csID
			if _, err := tx.Exec(ctx,
				"UPDATE console.tool_call SET session_id=$1 WHERE request_id=$2 AND session_id IS DISTINCT FROM $3",
				csID, row.requestID, csID,
			); err != nil {
				return 0, err
			}
		}
	}

	n := 0
	for _, group := range []struct {
		origin string
		calls  []ToolCall
	}{
		{"response", respCalls},
		{"history", histCalls},
	} {
		for _, c := range group.calls {
			var rawPtr *string
			if c.HasRaw {
				r := c.Raw
				rawPtr = &r
			}
			cmd, wd := SummarizeArgs(c.ToolName, c.Args, rawPtr)
			cmdVal, rawVal := "", ""
			if cmd != nil {
				cmdVal = *cmd
			}
			if rawPtr != nil {
				rawVal = *rawPtr
			}
			lvl, rids := rules.Eval(cmdVal, rawVal)
			cat, kind := cats.Of(c.ToolName)
			trunc := strings.Contains(rawVal, truncMark)

			var chFmt, chCallID, chTool, chCat string
			var chCmd *string
			err := tx.QueryRow(ctx, upsertCallSQL,
				fmtStr, c.CallID, group.origin, row.requestID, sessionID, row.st,
				row.apiKey, row.alias, row.model, c.ToolType, c.ToolName, rawPtr,
				cmd, wd, trunc, lvl, rids, cat, kind,
			).Scan(&chFmt, &chCallID, &chTool, &chCmd, &chCat)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return n, err
			}
			if err == nil {
				if err := deriveTx(ctx, tx, chFmt, chCallID, chTool, chCmd, chCat); err != nil {
					return n, err
				}
			}
			n++
		}
	}

	for _, o := range outputs {
		txt := o.Output
		var exitCode *int
		if m := exitRe.FindStringSubmatch(clipRunes(txt, 600)); m != nil {
			if ec, err := strconv.Atoi(m[1]); err == nil {
				exitCode = &ec
			}
		}
		if _, err := tx.Exec(ctx, upsertOutSQL,
			fmtStr, o.CallID, row.requestID, row.st, txt, o.IsError, exitCode, strings.Contains(txt, truncMark),
		); err != nil {
			return n, err
		}
	}
	return n, nil
}

// RunOnce indexes any new or overlapping SpendLogs rows since the last watermark.
func (ix *Indexer) RunOnce(ctx context.Context) (int, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	conn, err := ix.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()

	tStart := time.Now()
	if _, err := conn.Exec(ctx, "INSERT INTO console.indexer_state (name) VALUES ($1) ON CONFLICT DO NOTHING", spendlogsName); err != nil {
		return 0, err
	}
	var wm *time.Time
	if err := conn.QueryRow(ctx, "SELECT watermark FROM console.indexer_state WHERE name=$1", spendlogsName).Scan(&wm); err != nil {
		return 0, err
	}

	since := time.Unix(0, 0).UTC()
	if wm != nil {
		since = wm.UTC().Add(-overlapDuration)
	}
	full := wm == nil || ix.runs%fullRescanEvery == 0
	ix.runs++

	rules, err := LoadRules(ctx, conn)
	if err != nil {
		return 0, err
	}
	cats, err := LoadCategories(ctx, conn)
	if err != nil {
		return 0, err
	}

	scanned, indexed, fresh := 0, 0, 0
	newest := wm
	keyTime := since.UTC()
	keyID := ""

	recordError := func(e error) {
		msg := clipRunes(fmt.Sprintf("%v", e), 2000)
		_, _ = conn.Exec(ctx, "UPDATE console.indexer_state SET last_run_at=now(), last_error=$1 WHERE name=$2", msg, spendlogsName)
	}

	for {
		rows, err := conn.Query(ctx, selectIDsSQL, keyTime, keyID, batchSize)
		if err != nil {
			recordError(err)
			return scanned, err
		}
		type idPair struct {
			id string
			st time.Time
		}
		var ids []idPair
		for rows.Next() {
			var p idPair
			if err := rows.Scan(&p.id, &p.st); err != nil {
				rows.Close()
				recordError(err)
				return scanned, err
			}
			ids = append(ids, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			recordError(err)
			return scanned, err
		}
		rows.Close()
		if len(ids) == 0 {
			break
		}

		lastPair := ids[len(ids)-1]
		keyTime = lastPair.st
		keyID = lastPair.id
		scanned += len(ids)

		var todo []string
		for _, p := range ids {
			if _, ok := ix.seen[p.id]; full || !ok {
				todo = append(todo, p.id)
			}
		}

		for i := 0; i < len(todo); i += bodyBatchSize {
			end := i + bodyBatchSize
			if end > len(todo) {
				end = len(todo)
			}
			chunk := todo[i:end]
			tx, err := conn.Begin(ctx)
			if err != nil {
				recordError(err)
				return scanned, err
			}
			sRows, err := tx.Query(ctx, selectRowsSQL, chunk)
			if err != nil {
				_ = tx.Rollback(ctx)
				recordError(err)
				return scanned, err
			}
			var fetched []spendRow
			for sRows.Next() {
				var r spendRow
				if err := sRows.Scan(
					&r.requestID, &r.callType, &r.st, &r.sessionID, &r.apiKey, &r.model,
					&r.requesterIP, &r.alias, &r.attemptedFallbacks, &r.originalModelGroup,
					&r.req, &r.resp,
				); err != nil {
					sRows.Close()
					_ = tx.Rollback(ctx)
					recordError(err)
					return scanned, err
				}
				r.st = r.st.UTC()
				fetched = append(fetched, r)
			}
			if err := sRows.Err(); err != nil {
				sRows.Close()
				_ = tx.Rollback(ctx)
				recordError(err)
				return scanned, err
			}
			sRows.Close()

			done := make(map[string]time.Time, len(fetched))
			for _, r := range fetched {
				if _, err := indexRowTx(ctx, tx, r, rules, cats); err != nil {
					_ = tx.Rollback(ctx)
					recordError(err)
					return scanned, err
				}
				done[r.requestID] = r.st
			}
			if err := tx.Commit(ctx); err != nil {
				_ = tx.Rollback(ctx)
				recordError(err)
				return scanned, err
			}

			for rid, st := range done {
				if _, already := ix.seen[rid]; !already && (wm == nil || ix.seenReady || st.After(wm.UTC())) {
					fresh++
				}
				ix.seen[rid] = st
			}
			indexed += len(done)
		}

		lastUTC := lastPair.st.UTC()
		if newest == nil || lastUTC.After(newest.UTC()) {
			t := lastUTC
			newest = &t
		}
		if len(ids) < batchSize {
			break
		}
	}

	if _, err := conn.Exec(ctx,
		`UPDATE console.indexer_state SET watermark=$1, last_run_at=now(), last_rows=$2,
		 total_rows=total_rows+$3, last_error=NULL WHERE name=$4`,
		newest, scanned, fresh, spendlogsName,
	); err != nil {
		return scanned, err
	}

	for k, v := range ix.seen {
		if v.Before(since) {
			delete(ix.seen, k)
		}
	}
	ix.seenReady = true
	ix.setStats(map[string]any{
		"scanned":     scanned,
		"indexed":     indexed,
		"new":         fresh,
		"full_rescan": full,
		"duration_ms": time.Since(tStart).Milliseconds(),
	})
	return scanned, nil
}

// Rebuild truncates derived tool tables and re-indexes SpendLogs from scratch.
func (ix *Indexer) Rebuild(ctx context.Context) (int, error) {
	ix.mu.Lock()
	conn, err := ix.pool.Acquire(ctx)
	if err != nil {
		ix.mu.Unlock()
		return 0, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		ix.mu.Unlock()
		return 0, err
	}
	if _, err := tx.Exec(ctx, "TRUNCATE console.install_event, console.command_part, console.tool_call, console.tool_output"); err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		ix.mu.Unlock()
		return 0, err
	}
	if _, err := tx.Exec(ctx, "UPDATE console.indexer_state SET watermark=NULL, total_rows=0 WHERE name=$1", spendlogsName); err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		ix.mu.Unlock()
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		ix.mu.Unlock()
		return 0, err
	}
	conn.Release()
	ix.seen = make(map[string]time.Time)
	ix.seenReady = false
	ix.mu.Unlock()

	return ix.RunOnce(ctx)
}

// RecomputeRisk re-evaluates all risk rules over indexed tool calls.
func (ix *Indexer) RecomputeRisk(ctx context.Context) (int, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	conn, err := ix.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()

	rules, err := LoadRules(ctx, conn)
	if err != nil {
		return 0, err
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, "SELECT fmt, call_id, command, arguments_raw FROM console.tool_call")
	if err != nil {
		_ = tx.Rollback(ctx)
		return 0, err
	}
	type item struct {
		fmt, callID  string
		cmd, rawArgs *string
	}
	var list []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.fmt, &it.callID, &it.cmd, &it.rawArgs); err != nil {
			rows.Close()
			_ = tx.Rollback(ctx)
			return 0, err
		}
		list = append(list, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		_ = tx.Rollback(ctx)
		return 0, err
	}
	rows.Close()

	for _, it := range list {
		cmdStr, rawStr := "", ""
		if it.cmd != nil {
			cmdStr = *it.cmd
		}
		if it.rawArgs != nil {
			rawStr = *it.rawArgs
		}
		lvl, rids := rules.Eval(cmdStr, rawStr)
		if _, err := tx.Exec(ctx, "UPDATE console.tool_call SET risk_level=$1, risk_rules=$2 WHERE fmt=$3 AND call_id=$4",
			lvl, rids, it.fmt, it.callID); err != nil {
			_ = tx.Rollback(ctx)
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(ctx)
		return 0, err
	}
	return len(list), nil
}

// RecomputeDerived re-classifies tools and rebuilds command_part / install_event.
func (ix *Indexer) RecomputeDerived(ctx context.Context) (int, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	conn, err := ix.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()

	cats, err := LoadCategories(ctx, conn)
	if err != nil {
		return 0, err
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, "SELECT fmt, call_id, tool_name, command FROM console.tool_call")
	if err != nil {
		_ = tx.Rollback(ctx)
		return 0, err
	}
	type item struct {
		fmt, callID, toolName string
		cmd                   *string
	}
	var list []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.fmt, &it.callID, &it.toolName, &it.cmd); err != nil {
			rows.Close()
			_ = tx.Rollback(ctx)
			return 0, err
		}
		list = append(list, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		_ = tx.Rollback(ctx)
		return 0, err
	}
	rows.Close()

	for _, it := range list {
		cat, kind := cats.Of(it.toolName)
		if _, err := tx.Exec(ctx, "UPDATE console.tool_call SET category=$1, kind=$2 WHERE fmt=$3 AND call_id=$4",
			cat, kind, it.fmt, it.callID); err != nil {
			_ = tx.Rollback(ctx)
			return 0, err
		}
		if err := deriveTx(ctx, tx, it.fmt, it.callID, it.toolName, it.cmd, cat); err != nil {
			_ = tx.Rollback(ctx)
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(ctx)
		return 0, err
	}
	return len(list), nil
}

func (ix *Indexer) versioned(ctx context.Context, name string, version int) bool {
	var lr *int
	err := ix.pool.QueryRow(ctx, "SELECT last_rows FROM console.indexer_state WHERE name=$1", name).Scan(&lr)
	return err == nil && lr != nil && *lr == version
}

func (ix *Indexer) mark(ctx context.Context, name string, version int) {
	_, _ = ix.pool.Exec(ctx,
		`INSERT INTO console.indexer_state (name, last_run_at, last_rows) VALUES ($1, now(), $2)
		 ON CONFLICT (name) DO UPDATE SET last_run_at=now(), last_rows=EXCLUDED.last_rows`,
		name, version,
	)
}

// Start launches the background indexing loop.
func (ix *Indexer) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	ix.cancelMu.Lock()
	ix.cancel = cancel
	ix.cancelMu.Unlock()

	go func() {
		if !ix.versioned(ctx, "reindex", ReindexVersion) {
			ix.mu.Lock()
			_, err := ix.pool.Exec(ctx, "UPDATE console.indexer_state SET watermark=NULL, total_rows=0 WHERE name=$1", spendlogsName)
			ix.mu.Unlock()
			if err != nil {
				log.Printf("reindex scheduling failed: %v", err)
			} else {
				ix.mark(ctx, "reindex", ReindexVersion)
				log.Printf("reindex scheduled: version %d", ReindexVersion)
			}
		}

		var one int
		err := ix.pool.QueryRow(ctx, "SELECT 1 FROM console.tool_call WHERE category IS NULL LIMIT 1").Scan(&one)
		empty := err == nil
		if empty || !ix.versioned(ctx, "derive", DeriveVersion) {
			if n, err := ix.RecomputeDerived(ctx); err != nil {
				log.Printf("recompute derived failed: %v", err)
			} else {
				log.Printf("recompute derived: %d calls", n)
				ix.mark(ctx, "derive", DeriveVersion)
			}
		}

		for {
			if _, err := ix.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("index run failed: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(ix.interval):
			}
		}
	}()
}

// Stop signals the background indexing loop to exit.
func (ix *Indexer) Stop() {
	ix.cancelMu.Lock()
	c := ix.cancel
	ix.cancelMu.Unlock()
	if c != nil {
		c()
	}
}
