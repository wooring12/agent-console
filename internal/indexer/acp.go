package indexer

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const textMax = 4000

var finalStatuses = map[string]bool{
	"completed": true, "failed": true, "cancelled": true, "canceled": true, "error": true, "timeout": true,
}

// AgentOf normalizes an acpx agent command string to canonical short agent name.
func AgentOf(command string) string {
	c := strings.ToLower(command)
	pairs := [][2]string{
		{"claude-agent-acp", "claude"}, {"claude", "claude"}, {"codex", "codex"},
		{"agy", "agy"}, {"antigravity", "agy"}, {"gemini", "gemini"},
		{"opencode", "opencode"}, {"cursor", "cursor"},
	}
	for _, p := range pairs {
		if strings.Contains(c, p[0]) {
			return p[1]
		}
	}
	fields := strings.Fields(c)
	if len(fields) == 0 {
		return "unknown"
	}
	return filepath.Base(fields[0])
}

// ParseTS parses ISO-8601 timestamps into UTC time.Time.
func ParseTS(v any) *time.Time {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" || s == "<nil>" {
		return nil
	}
	s = strings.ReplaceAll(s, " ", "T")
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func acpText(blocks any) string {
	list, ok := blocks.([]any)
	if !ok {
		return ""
	}
	var out strings.Builder
	for _, raw := range list {
		b, ok := raw.(map[string]any)
		if !ok || b == nil {
			continue
		}
		if tp, _ := b["type"].(string); tp == "text" {
			if txt, ok := b["text"].(string); ok {
				out.WriteString(txt)
			}
		} else if txt, has := b["Text"]; has && txt != nil {
			out.WriteString(fmt.Sprint(txt))
		}
	}
	return out.String()
}

func acpTokens(obj map[string]any) *int64 {
	if obj == nil {
		return nil
	}
	var u map[string]any
	if rawU, ok := obj["usage"].(map[string]any); ok {
		u = rawU
	} else if meta, ok := obj["_meta"].(map[string]any); ok {
		if quota, ok := meta["quota"].(map[string]any); ok {
			if tc, ok := quota["token_count"].(map[string]any); ok {
				u = tc
			}
		}
	}
	if u == nil {
		return nil
	}
	switch v := u["totalTokens"].(type) {
	case float64:
		n := int64(v)
		return &n
	case int64:
		return &v
	case int:
		n := int64(v)
		return &n
	}
	return nil
}

// JournalFiles returns active and rotated ndjson journal files sorted oldest-first.
func JournalFiles(sdir, rid string) []string {
	matches, err := filepath.Glob(filepath.Join(sdir, rid+".stream*.ndjson"))
	if err != nil {
		return nil
	}
	prefix := rid + ".stream"
	const suffix = ".ndjson"
	orderOf := func(p string) int {
		name := filepath.Base(p)
		mid := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix), ".")
		if n, err := strconv.Atoi(mid); err == nil {
			return -n
		}
		return 0
	}
	sort.Slice(matches, func(i, j int) bool {
		oi, oj := orderOf(matches[i]), orderOf(matches[j])
		if oi != oj {
			return oi < oj
		}
		return matches[i] < matches[j]
	})
	return matches
}

// ACPTurn represents one parsed turn in an acpx session journal.
type ACPTurn struct {
	RequestID  string
	Prompt     string
	Reply      string
	Status     string
	StopReason *string
	Error      *string
	Tools      []string
	ToolCalls  int
	Model      *string
	Tokens     *int64
}

// ParseTurns extracts turns from an ordered list of acpx journal files.
func ParseTurns(paths []string) []ACPTurn {
	type workTurn struct {
		reqID      string
		prompt     string
		replyParts []string
		status     string
		stopReason *string
		errMsg     *string
		tools      []string
		toolSeen   map[string]bool
		toolCalls  int
		model      *string
		tokens     *int64
	}
	var turns []*workTurn
	var cur *workTurn
	promptIDs := make(map[string]bool)

	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			var d map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &d); err != nil || d == nil {
				continue
			}
			if schema, _ := d["schema"].(string); schema == "acpx.session.journal.v1" {
				tp, _ := d["type"].(string)
				rid, _ := d["request_id"].(string)
				if tp == "turn_started" {
					cur = &workTurn{
						reqID:    rid,
						status:   "running",
						toolSeen: make(map[string]bool),
					}
					turns = append(turns, cur)
				} else if tp == "turn_result" && cur != nil && rid == cur.reqID {
					r, _ := d["result"].(map[string]any)
					if r == nil {
						r = map[string]any{}
					}
					if st, ok := r["status"].(string); ok && st != "" {
						cur.status = st
					} else {
						cur.status = "completed"
					}
					if sr, ok := r["stopReason"].(string); ok && sr != "" {
						cur.stopReason = &sr
					}
					if errObj, ok := r["error"].(map[string]any); ok && errObj != nil {
						msg, _ := errObj["message"].(string)
						if msg == "" {
							msg = jsonNoEscape(errObj)
						}
						msg = clipRunes(msg, 1000)
						cur.errMsg = &msg
					}
					if tok := acpTokens(r); tok != nil {
						cur.tokens = tok
					}
					cur = nil
				}
				continue
			}
			if cur == nil {
				continue
			}
			method, _ := d["method"].(string)
			switch method {
			case "session/prompt":
				params, _ := d["params"].(map[string]any)
				if params != nil {
					cur.prompt = clipRunes(acpText(params["prompt"]), textMax)
				}
				if id, exists := d["id"]; exists && id != nil {
					promptIDs[formatScalar(id)] = true
				}
			case "session/update":
				params, _ := d["params"].(map[string]any)
				u, _ := params["update"].(map[string]any)
				if u == nil {
					u = map[string]any{}
				}
				kind, _ := u["sessionUpdate"].(string)
				switch kind {
				case "agent_message_chunk":
					c, _ := u["content"].(map[string]any)
					if tp, _ := c["type"].(string); tp == "text" {
						if txt, ok := c["text"].(string); ok {
							cur.replyParts = append(cur.replyParts, txt)
						}
					}
				case "tool_call":
					cur.toolCalls++
					var name string
					if meta, ok := u["_meta"].(map[string]any); ok {
						if cc, ok := meta["claudeCode"].(map[string]any); ok {
							name, _ = cc["toolName"].(string)
						}
					}
					for _, k := range []string{"name", "title", "kind"} {
						if name == "" {
							if v, ok := u[k].(string); ok {
								name = v
							}
						}
					}
					if name != "" && !cur.toolSeen[name] {
						cur.toolSeen[name] = true
						cur.tools = append(cur.tools, clipRunes(name, 60))
					}
				}
				if meta, ok := u["_meta"].(map[string]any); ok {
					if m, ok := meta["_claude/model"].(string); ok && m != "" {
						cur.model = &m
					}
				}
			default:
				idKey := ""
				if id, exists := d["id"]; exists && id != nil {
					idKey = formatScalar(id)
				}
				if resObj, ok := d["result"].(map[string]any); ok && promptIDs[idKey] {
					if sr, ok := resObj["stopReason"].(string); ok && sr != "" {
						cur.stopReason = &sr
					}
					if tok := acpTokens(resObj); tok != nil {
						cur.tokens = tok
					}
				} else if errObj, ok := d["error"].(map[string]any); ok && promptIDs[idKey] {
					msg, _ := errObj["message"].(string)
					msg = clipRunes(msg, 1000)
					cur.errMsg = &msg
				}
			}
		}
		_ = f.Close()
	}

	out := make([]ACPTurn, 0, len(turns))
	for _, t := range turns {
		if t.reqID == "" {
			continue
		}
		out = append(out, ACPTurn{
			RequestID:  t.reqID,
			Prompt:     t.prompt,
			Reply:      clipRunes(strings.Join(t.replyParts, ""), textMax),
			Status:     t.status,
			StopReason: t.stopReason,
			Error:      t.errMsg,
			Tools:      t.tools,
			ToolCalls:  t.toolCalls,
			Model:      t.model,
			Tokens:     t.tokens,
		})
	}
	return out
}

// AcpIndexer indexes ~/.acpx/sessions and ~/.acpx/callers into console.acp_*.
type AcpIndexer struct {
	pool       *pgxpool.Pool
	dir        string
	callersDir string
	host       string
	interval   time.Duration

	offsets map[string]int64
	sig     map[string]string

	statsMu sync.RWMutex
	stats   map[string]any

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

// NewAcpIndexer creates a new AcpIndexer.
func NewAcpIndexer(pool *pgxpool.Pool, sessionsDir, host string, interval time.Duration, callersDir string) *AcpIndexer {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &AcpIndexer{
		pool:       pool,
		dir:        sessionsDir,
		callersDir: callersDir,
		host:       host,
		interval:   interval,
		offsets:    make(map[string]int64),
		sig:        make(map[string]string),
		stats:      map[string]any{},
	}
}

// Stats returns a snapshot copy of the last ACP indexing summary.
func (a *AcpIndexer) Stats() map[string]any {
	a.statsMu.RLock()
	defer a.statsMu.RUnlock()
	out := make(map[string]any, len(a.stats))
	for k, v := range a.stats {
		out[k] = v
	}
	return out
}

func (a *AcpIndexer) setStats(s map[string]any) {
	a.statsMu.Lock()
	a.stats = s
	a.statsMu.Unlock()
}

func (a *AcpIndexer) signature(rid, jpath string) (string, error) {
	st, err := os.Stat(jpath)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d", st.ModTime().UnixNano())
	for _, p := range JournalFiles(a.dir, rid) {
		if fst, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "|%s:%d", filepath.Base(p), fst.Size())
		}
	}
	return b.String(), nil
}

// RunOnce indexes updated acpx session files and caller logs.
func (a *AcpIndexer) RunOnce(ctx context.Context) int {
	fi, err := os.Stat(a.dir)
	if err != nil || !fi.IsDir() {
		a.setStats(map[string]any{
			"ok":    false,
			"error": "세션 폴더 없음: " + a.dir,
			"at":    time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00"),
		})
		return 0
	}

	jpaths, _ := filepath.Glob(filepath.Join(a.dir, "*.json"))
	sort.Strings(jpaths)
	changed := 0
	seen := make(map[string]bool)

	for _, jpath := range jpaths {
		if filepath.Base(jpath) == "index.json" {
			continue
		}
		rid := strings.TrimSuffix(filepath.Base(jpath), ".json")
		seen[rid] = true
		sig, err := a.signature(rid, jpath)
		if err != nil {
			continue
		}
		if a.sig[rid] == sig {
			continue
		}
		raw, err := os.ReadFile(jpath)
		if err != nil {
			log.Printf("acp index failed %s: %v", filepath.Base(jpath), err)
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(raw, &rec); err != nil {
			log.Printf("acp index failed %s: %v", filepath.Base(jpath), err)
			continue
		}
		if schema, _ := rec["schema"].(string); schema != "acpx.session.v1" {
			continue
		}
		if err := a.indexSession(ctx, rid, rec, jpath); err != nil {
			log.Printf("acp index failed %s: %v", filepath.Base(jpath), err)
			continue
		}
		a.sig[rid] = sig
		changed++
	}
	for gone := range a.sig {
		if !seen[gone] {
			delete(a.sig, gone)
		}
	}
	calls := a.indexCallers(ctx)
	a.setStats(map[string]any{
		"ok":          true,
		"sessions":    len(seen),
		"changed":     changed,
		"invocations": calls,
		"at":          time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00"),
	})
	return changed
}

func (a *AcpIndexer) indexSession(ctx context.Context, rid string, rec map[string]any, jpath string) error {
	turns := ParseTurns(JournalFiles(a.dir, rid))
	acpx, _ := rec["acpx"].(map[string]any)
	st, err := os.Stat(jpath)
	if err != nil {
		return err
	}
	mtime := st.ModTime().UTC()
	now := time.Now().UTC()
	lastPrompt := ParseTS(rec["last_prompt_at"])
	lastUsed := ParseTS(rec["last_used_at"])
	agentCmd, _ := rec["agent_command"].(string)

	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	var currentModel *string
	if acpx != nil {
		if m, ok := acpx["current_model_id"].(string); ok && m != "" {
			currentModel = &m
		}
	}
	var lastExit *int
	if v, ok := rec["last_agent_exit_code"].(float64); ok {
		iv := int(v)
		lastExit = &iv
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO console.acp_session (host, record_id, acp_session_id, agent, agent_command, name, title, cwd, model,
			created_at, last_used_at, last_prompt_at, closed, closed_at, last_exit_code, turns, file_mtime, indexed_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now())
		 ON CONFLICT (host, record_id) DO UPDATE SET acp_session_id=EXCLUDED.acp_session_id, agent=EXCLUDED.agent,
			agent_command=EXCLUDED.agent_command, name=EXCLUDED.name, title=EXCLUDED.title, cwd=EXCLUDED.cwd, model=EXCLUDED.model,
			created_at=EXCLUDED.created_at, last_used_at=EXCLUDED.last_used_at, last_prompt_at=EXCLUDED.last_prompt_at,
			closed=EXCLUDED.closed, closed_at=EXCLUDED.closed_at, last_exit_code=EXCLUDED.last_exit_code, turns=EXCLUDED.turns,
			file_mtime=EXCLUDED.file_mtime, indexed_at=now()`,
		a.host, rid, strNil(rec["acp_session_id"]), AgentOf(agentCmd), agentCmd,
		strNil(rec["name"]), strNil(rec["title"]), strNil(rec["cwd"]), currentModel,
		ParseTS(rec["created_at"]), lastUsed, lastPrompt, isTruthy(rec["closed"]), ParseTS(rec["closed_at"]),
		lastExit, len(turns), mtime,
	); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}

	type oldTurn struct {
		startedAt *time.Time
		endedAt   *time.Time
		status    string
	}
	known := make(map[string]oldTurn)
	kRows, err := tx.Query(ctx, "SELECT request_id, started_at, ended_at, status FROM console.acp_turn WHERE host=$1 AND record_id=$2", a.host, rid)
	if err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	for kRows.Next() {
		var rID string
		var ot oldTurn
		if err := kRows.Scan(&rID, &ot.startedAt, &ot.endedAt, &ot.status); err != nil {
			kRows.Close()
			_ = tx.Rollback(ctx)
			return err
		}
		known[rID] = ot
	}
	kRows.Close()

	for i, t := range turns {
		seq := i + 1
		last := seq == len(turns)
		old, hasOld := known[t.RequestID]

		var started *time.Time
		if hasOld {
			started = old.startedAt
		}
		observed := false
		if started == nil {
			if last && lastPrompt != nil {
				started = lastPrompt
			} else if len(known) > 0 && !hasOld {
				started = &now
				observed = true
			}
		}

		var ended *time.Time
		if hasOld {
			ended = old.endedAt
		}
		if ended == nil && finalStatuses[t.Status] {
			if last && lastUsed != nil {
				ended = lastUsed
			} else if hasOld && old.status == "running" {
				ended = &now
				observed = true
			}
		}

		var toolsArg []string
		if len(t.Tools) > 0 {
			toolsArg = t.Tools
		}
		model := t.Model
		if model == nil {
			model = currentModel
		}

		if _, err := tx.Exec(ctx,
			`INSERT INTO console.acp_turn (host, record_id, request_id, seq, prompt, reply, status, stop_reason, error,
				tool_calls, tools, model, tokens, started_at, ended_at, observed, updated_at)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,now())
			 ON CONFLICT (host, record_id, request_id) DO UPDATE SET seq=EXCLUDED.seq, prompt=EXCLUDED.prompt, reply=EXCLUDED.reply,
				status=EXCLUDED.status, stop_reason=EXCLUDED.stop_reason, error=EXCLUDED.error, tool_calls=EXCLUDED.tool_calls,
				tools=EXCLUDED.tools, model=EXCLUDED.model, tokens=EXCLUDED.tokens, started_at=EXCLUDED.started_at,
				ended_at=EXCLUDED.ended_at, updated_at=now()`,
			a.host, rid, t.RequestID, seq, t.Prompt, t.Reply, t.Status, t.StopReason, t.Error,
			t.ToolCalls, toolsArg, model, t.Tokens, started, ended, observed,
		); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
	}
	return tx.Commit(ctx)
}

func (a *AcpIndexer) indexCallers(ctx context.Context) int {
	if a.callersDir == "" {
		return 0
	}
	fi, err := os.Stat(a.callersDir)
	if err != nil || !fi.IsDir() {
		return 0
	}
	files, _ := filepath.Glob(filepath.Join(a.callersDir, "*.jsonl"))
	sort.Strings(files)
	n := 0
	for _, fpath := range files {
		fname := filepath.Base(fpath)
		st, err := os.Stat(fpath)
		if err != nil {
			continue
		}
		size := st.Size()
		off := a.offsets[fname]
		if size < off {
			off = 0
		}
		if size == off {
			continue
		}
		f, err := os.Open(fpath)
		if err != nil {
			continue
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			_ = f.Close()
			continue
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			continue
		}
		cut := strings.LastIndexByte(string(data), '\n') + 1
		if cut <= 0 {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(string(data[:cut]), "\n"), "\n")

		conn, err := a.pool.Acquire(ctx)
		if err != nil {
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			conn.Release()
			continue
		}
		failed := false
		for _, line := range lines {
			var d map[string]any
			if err := json.Unmarshal([]byte(line), &d); err != nil || d == nil {
				continue
			}
			if schema, _ := d["schema"].(string); schema != "acpx.caller.v1" {
				continue
			}
			idStr, _ := d["id"].(string)
			if idStr == "" {
				continue
			}
			c, _ := d["caller"].(map[string]any)
			tgt, _ := d["target"].(map[string]any)
			var targetAgent *string
			if acmd, ok := tgt["agent_cmd"].(string); ok && acmd != "" {
				ag := AgentOf(acmd)
				targetAgent = &ag
			} else if ag, ok := tgt["agent"].(string); ok && ag != "" {
				if ag == "antigravity" {
					ag = "agy"
				}
				targetAgent = &ag
			}
			targets, ok := d["touched"].([]any)
			if !ok || len(targets) == 0 {
				targets = []any{map[string]any{}}
			}
			hostVal, _ := d["host"].(string)
			if hostVal == "" {
				hostVal = a.host
			}
			callerKind, _ := c["kind"].(string)
			if callerKind == "" {
				callerKind = "unknown"
			}
			callerName, _ := c["name"].(string)
			if callerName == "" {
				callerName = "unknown"
			}
			var exitCode *int
			if v, ok := d["exit_code"].(float64); ok {
				iv := int(v)
				exitCode = &iv
			}
			var tokens *int64
			if v, ok := d["tokens"].(float64); ok {
				iv := int64(v)
				tokens = &iv
			}
			argvJSON := jsonNoEscape(d["argv"])
			ancestryJSON := jsonNoEscape(d["ancestry"])

			for _, rawTG := range targets {
				tg, _ := rawTG.(map[string]any)
				recID, _ := tg["record_id"].(string)
				if _, err := tx.Exec(ctx,
					`INSERT INTO console.acp_invocation (host, id, record_id, request_id, started_at, ended_at,
						exit_code, caller_kind, caller_name, caller_session, caller_via, user_name, ssh_from, cwd, argv, ancestry,
						target_agent, action, prompt, reply, tokens, error)
					 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::jsonb,$16::jsonb,$17,$18,$19,$20,$21,$22)
					 ON CONFLICT (host, id, record_id) DO UPDATE SET request_id=EXCLUDED.request_id, target_agent=EXCLUDED.target_agent,
						action=EXCLUDED.action, prompt=EXCLUDED.prompt, caller_kind=EXCLUDED.caller_kind, caller_name=EXCLUDED.caller_name,
						reply=EXCLUDED.reply, tokens=EXCLUDED.tokens, error=EXCLUDED.error`,
					hostVal, idStr, recID, strNil(tg["request_id"]), ParseTS(d["started_at"]), ParseTS(d["ended_at"]),
					exitCode, callerKind, callerName, strNil(c["session"]), strNil(c["via"]), strNil(d["user"]),
					strNil(d["ssh_from"]), strNil(d["cwd"]), argvJSON, ancestryJSON,
					targetAgent, strNil(tgt["action"]), strNil(tgt["prompt"]),
					strNil(d["reply"]), tokens, strNil(d["error"]),
				); err != nil {
					log.Printf("caller index failed %s: %v", fname, err)
					failed = true
					break
				}
				n++
			}
			if failed {
				break
			}
		}
		if failed {
			_ = tx.Rollback(ctx)
			conn.Release()
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			conn.Release()
			continue
		}
		conn.Release()
		a.offsets[fname] = off + int64(cut)
	}
	return n
}

func strNil(v any) *string {
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	return &s
}

// Start starts the background ACP indexing loop.
func (a *AcpIndexer) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	a.cancelMu.Lock()
	a.cancel = cancel
	a.cancelMu.Unlock()

	go func() {
		for {
			a.RunOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(a.interval):
			}
		}
	}()
}

// Stop halts the background ACP indexing loop.
func (a *AcpIndexer) Stop() {
	a.cancelMu.Lock()
	c := a.cancel
	a.cancelMu.Unlock()
	if c != nil {
		c()
	}
}
