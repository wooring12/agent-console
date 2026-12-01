package indexer

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"
)

var (
	notifRe       = regexp.MustCompile(`(?s)<task-notification>([\s\S]*?)</task-notification>`)
	agentIDRe     = regexp.MustCompile(`agentId:\s*([0-9a-fA-F]{8,32})`)
	acpxCmdRe     = regexp.MustCompile(`(?:^|[;&|]\s*|\btimeout\s+\S+\s+)acpx\s+([^\n;&|]+)`)
	acpxTokRe     = regexp.MustCompile(`'[^']*'|"[^"]*"|\S+`)
	limitErrRe    = regexp.MustCompile(`(?i)(You've hit your .* limit|rate limit|quota exceeded|payment is past due)`)
	htmlTagPairRe = regexp.MustCompile(`(?s)<[^>]+>[\s\S]*?</[^>]+>`)
	htmlTagRe     = regexp.MustCompile(`<[^>]+>`)
)

func extractTag(tag, s string) string {
	rx := regexp.MustCompile(`(?s)<` + regexp.QuoteMeta(tag) + `>([\s\S]*?)</` + regexp.QuoteMeta(tag) + `>`)
	m := rx.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func cleanTitle(text string) string {
	if text == "" {
		return ""
	}
	s := htmlTagPairRe.ReplaceAllString(text, " ")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	return clipRunes(s, 200)
}

func epochTS(v any) *time.Time {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		sec := int64(x)
		nsec := int64((x - float64(sec)) * 1e9)
		t := time.Unix(sec, nsec).UTC()
		return &t
	case int64:
		t := time.Unix(x, 0).UTC()
		return &t
	case int:
		t := time.Unix(int64(x), 0).UTC()
		return &t
	default:
		return ParseTS(v)
	}
}

// ACPXInlineCall represents an inline acpx invocation extracted from a shell command.
type ACPXInlineCall struct {
	Agent     string
	Action    string
	Session   string
	Prompt    string
	Raw       string
	At        *time.Time
	ToolUseID string
}

// ParseACPXInline extracts acpx invocations from a shell command string.
func ParseACPXInline(cmd string) []ACPXInlineCall {
	var out []ACPXInlineCall
	for _, m := range acpxCmdRe.FindAllStringSubmatch(cmd, -1) {
		raw := strings.TrimSpace(m[1])
		if raw == "" || strings.HasPrefix(raw, "-h") || strings.HasPrefix(raw, "--help") {
			continue
		}
		rawTokens := acpxTokRe.FindAllString(raw, -1)
		toks := make([]string, len(rawTokens))
		for i, tk := range rawTokens {
			if len(tk) >= 2 && tk[0] == tk[len(tk)-1] && (tk[0] == '\'' || tk[0] == '"') {
				toks[i] = tk[1 : len(tk)-1]
			} else {
				toks[i] = tk
			}
		}
		agent, action, sess := "", "prompt", ""
		var words []string
		for i := 0; i < len(toks); {
			tk := toks[i]
			if (tk == "--agent" || tk == "--cwd" || tk == "--format" || tk == "--model" || tk == "--timeout") && i+1 < len(toks) {
				if tk == "--agent" {
					agent = AgentOf(toks[i+1])
				}
				i += 2
				continue
			}
			if (tk == "-s" || tk == "--session" || tk == "--name") && i+1 < len(toks) {
				sess = toks[i+1]
				i += 2
				continue
			}
			if strings.HasPrefix(tk, "-") {
				i++
				continue
			}
			if agent == "" && (tk == "claude" || tk == "codex" || tk == "hermes" || tk == "opencode" || tk == "agy" || tk == "antigravity" || tk == "gemini" || tk == "cursor") {
				if tk == "antigravity" {
					agent = "agy"
				} else {
					agent = tk
				}
				i++
				continue
			}
			if tk == "prompt" || tk == "exec" || tk == "sessions" || tk == "status" || tk == "cancel" {
				action = tk
				i++
				continue
			}
			words = append(words, tk)
			i++
		}
		if action == "sessions" && len(words) > 0 && words[0] == "new" {
			action = "sessions-new"
			words = words[1:]
		}
		if agent == "" {
			agent = "codex"
		}
		out = append(out, ACPXInlineCall{
			Agent:   agent,
			Action:  action,
			Session: sess,
			Prompt:  clipRunes(strings.Join(words, " "), 1000),
			Raw:     "acpx " + clipRunes(raw, 400),
		})
	}
	return out
}

// SubagentInfo holds parsed metadata and activity from a Claude subagent JSONL file.
type SubagentInfo struct {
	Model     string
	CWD       string
	Prompt    string
	Reply     string
	Error     string
	StartedAt *time.Time
	EndedAt   *time.Time
	ToolCalls int
	Tools     []string
	Tokens    int64
	ACPXCalls []ACPXInlineCall
}

// ParseSubagentJSONL parses agent-<id>.jsonl.
func ParseSubagentJSONL(jpath string) SubagentInfo {
	var info SubagentInfo
	f, err := os.Open(jpath)
	if err != nil {
		return info
	}
	defer f.Close()

	toolSeen := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var d map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &d); err != nil || d == nil {
			continue
		}
		tAt := ParseTS(d["timestamp"])
		if tAt != nil {
			if info.StartedAt == nil || tAt.Before(*info.StartedAt) {
				t := *tAt
				info.StartedAt = &t
			}
			if info.EndedAt == nil || tAt.After(*info.EndedAt) {
				t := *tAt
				info.EndedAt = &t
			}
		}
		tp, _ := d["type"].(string)
		switch tp {
		case "attachment":
			att, _ := d["attachment"].(map[string]any)
			atp, _ := att["type"].(string)
			if atp == "model" && info.Model == "" {
				if id, ok := att["identity"].(map[string]any); ok {
					info.Model, _ = id["modelId"].(string)
				}
			} else if atp == "environment" && info.CWD == "" {
				if snap, ok := att["snapshot"].(map[string]any); ok {
					info.CWD, _ = snap["workingDirectory"].(string)
				}
			}
		case "user":
			msg, _ := d["message"].(map[string]any)
			if info.Prompt == "" {
				if c, ok := msg["content"].(string); ok && strings.TrimSpace(c) != "" {
					info.Prompt = clipRunes(strings.TrimSpace(c), textMax)
				}
			}
		case "assistant":
			msg, _ := d["message"].(map[string]any)
			if info.Model == "" {
				if m, ok := msg["model"].(string); ok {
					info.Model = m
				}
			}
			if usage, ok := msg["usage"].(map[string]any); ok {
				info.Tokens += intVal(usage["input_tokens"]) + intVal(usage["output_tokens"]) +
					intVal(usage["cache_read_input_tokens"]) + intVal(usage["cache_creation_input_tokens"])
			}
			switch content := msg["content"].(type) {
			case string:
				trimmed := strings.TrimSpace(content)
				if trimmed != "" {
					info.Reply = clipRunes(trimmed, textMax)
					if limitErrRe.MatchString(content) {
						info.Error = clipRunes(trimmed, 500)
					}
				}
			case []any:
				var texts []string
				for _, rawB := range content {
					b, ok := rawB.(map[string]any)
					if !ok || b == nil {
						continue
					}
					bt, _ := b["type"].(string)
					if bt == "text" {
						if txt, ok := b["text"].(string); ok && strings.TrimSpace(txt) != "" {
							texts = append(texts, strings.TrimSpace(txt))
						}
					} else if bt == "tool_use" {
						info.ToolCalls++
						nm, _ := b["name"].(string)
						if nm == "" {
							nm = "tool"
						}
						if !toolSeen[nm] {
							toolSeen[nm] = true
							info.Tools = append(info.Tools, clipRunes(nm, 60))
						}
						inp, _ := b["input"].(map[string]any)
						if (nm == "Bash" || nm == "terminal" || nm == "exec_command") && inp != nil {
							cmd, _ := inp["command"].(string)
							if cmd == "" {
								cmd, _ = inp["cmd"].(string)
							}
							if strings.Contains(cmd, "acpx") {
								bid, _ := b["id"].(string)
								for _, ac := range ParseACPXInline(cmd) {
									ac.At = tAt
									ac.ToolUseID = bid
									info.ACPXCalls = append(info.ACPXCalls, ac)
								}
							}
						}
					}
				}
				if len(texts) > 0 {
					joined := strings.Join(texts, "\n\n")
					info.Reply = clipRunes(joined, textMax)
					if limitErrRe.MatchString(joined) {
						info.Error = clipRunes(joined, 500)
					}
				}
			}
		}
	}
	return info
}

func intVal(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}

// CallerInvocation represents a normalized entry from ~/.acpx/callers/*.jsonl merged with session turns.
type CallerInvocation struct {
	ID             string
	RecordID       string
	RequestID      string
	StartedAt      *time.Time
	EndedAt        *time.Time
	ExitCode       *int
	CallerKind     string
	CallerName     string
	CallerSession  string
	CWD            string
	TargetAgent    string
	Action         string
	Prompt         string
	Reply          string
	Error          string
	Model          string
	Tokens         *int64
	ToolCalls      int
	Tools          []string
	TranscriptPath string
}

// OrchSession represents console.orch_session.
type OrchSession struct {
	SessionID   string
	Source      string
	Agent       string
	ParentModel string
	Title       string
	CWD         string
	StartedAt   *time.Time
	EndedAt     *time.Time
	Status      string
	NodeCount   int
	EventCount  int
	ToolCalls   int
	Tokens      int64
}

// OrchNode represents console.orch_node.
type OrchNode struct {
	NodeID         string
	Seq            int
	Label          string
	ParentNodeID   *string
	Depth          int
	Kind           string
	Agent          string
	Role           string
	Task           string
	Prompt         string
	Reply          string
	Error          string
	Model          string
	Status         string
	ToolUseID      string
	ToolCalls      int
	Tools          []string
	Tokens         *int64
	ReportCount    int
	InstructCount  int
	CWD            string
	TranscriptPath string
	StartedAt      *time.Time
	EndedAt        *time.Time
	acpxCalls      []ACPXInlineCall
}

// OrchEvent represents console.orch_event.
type OrchEvent struct {
	Seq       int
	At        *time.Time
	Kind      string
	NodeID    string
	NodeLabel string
	FromActor string
	ToActor   string
	Role      string
	Status    string
	Summary   string
	Content   string
	ToolUseID string
}

// OrchBundle groups a session with its nodes and timeline events.
type OrchBundle struct {
	Session OrchSession
	Nodes   []OrchNode
	Events  []OrchEvent
}

// ParseClaudeOrchestration parses a Claude Code session directory into an orchestration bundle.
func ParseClaudeOrchestration(sessDir string, callerInvocations []CallerInvocation) *OrchBundle {
	subDir := filepath.Join(sessDir, "subagents")
	metas, _ := filepath.Glob(filepath.Join(subDir, "agent-*.meta.json"))
	sort.Strings(metas)
	sid := filepath.Base(sessDir)
	parentJSONL := sessDir + ".jsonl"

	var invocations []CallerInvocation
	for _, iv := range callerInvocations {
		if iv.CallerSession == sid {
			invocations = append(invocations, iv)
		}
	}
	if len(metas) == 0 && len(invocations) == 0 {
		return nil
	}

	rawNodes := make(map[string]*OrchNode)
	toolUseToAID := make(map[string]string)

	for _, mp := range metas {
		base := filepath.Base(mp)
		aid := strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".meta.json")
		rawMeta, err := os.ReadFile(mp)
		if err != nil {
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(rawMeta, &meta); err != nil || meta == nil {
			continue
		}
		jpath := filepath.Join(subDir, "agent-"+aid+".jsonl")
		sinfo := ParseSubagentJSONL(jpath)
		tuid, _ := meta["toolUseId"].(string)
		if tuid != "" {
			toolUseToAID[tuid] = aid
		}
		isFork := isTruthy(meta["isFork"])
		role, _ := meta["agentType"].(string)
		if role == "" {
			if isFork {
				role = "fork"
			} else {
				role = "subagent"
			}
		}
		model, _ := meta["pickedEffortModel"].(string)
		if model == "" {
			if mm, ok := meta["model"].(string); ok && mm != "" && mm != "inherit" {
				model = mm
			} else {
				model = sinfo.Model
			}
		}
		finished := true
		if fval, exists := meta["finished"]; exists {
			finished = isTruthy(fval)
		}
		status := "completed"
		if sinfo.Error != "" {
			status = "failed"
		} else if !finished {
			status = "running"
		}
		kind := "subagent"
		if isFork || role == "fork" {
			kind = "fork"
		}
		desc, _ := meta["description"].(string)
		if desc == "" {
			desc = role
		}
		var parentNID *string
		if p, ok := meta["parentAgentId"].(string); ok && p != "" {
			parentNID = &p
		}
		depth := int(intVal(meta["spawnDepth"]))
		if depth == 0 {
			depth = 1
		}
		var tokensPtr *int64
		if sinfo.Tokens > 0 {
			t := sinfo.Tokens
			tokensPtr = &t
		}
		tpath := ""
		if fi, err := os.Stat(jpath); err == nil && !fi.IsDir() {
			tpath = jpath
		}
		rawNodes[aid] = &OrchNode{
			NodeID:         aid,
			ParentNodeID:   parentNID,
			Depth:          depth,
			Kind:           kind,
			Agent:          "claude",
			Role:           role,
			Task:           clipRunes(desc, 300),
			Prompt:         sinfo.Prompt,
			Reply:          sinfo.Reply,
			Error:          sinfo.Error,
			Model:          model,
			Status:         status,
			ToolUseID:      tuid,
			ToolCalls:      sinfo.ToolCalls,
			Tools:          sinfo.Tools,
			Tokens:         tokensPtr,
			CWD:            sinfo.CWD,
			TranscriptPath: tpath,
			StartedAt:      sinfo.StartedAt,
			EndedAt:        sinfo.EndedAt,
			acpxCalls:      sinfo.ACPXCalls,
		}
	}

	type spawnCall struct {
		at     *time.Time
		role   string
		task   string
		prompt string
	}
	type rawEvent struct {
		at        *time.Time
		kind      string
		nodeID    string
		fromActor string
		toActor   string
		role      string
		status    string
		summary   string
		content   string
		toolUseID string
	}
	var pModel, pTitle, pCWD string
	var pStart, pEnd *time.Time
	spawnCalls := make(map[string]spawnCall)
	var rawEvents []rawEvent

	if f, err := os.Open(parentJSONL); err == nil {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			var d map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &d); err != nil || d == nil {
				continue
			}
			tAt := ParseTS(d["timestamp"])
			if tAt != nil {
				if pStart == nil || tAt.Before(*pStart) {
					t := *tAt
					pStart = &t
				}
				if pEnd == nil || tAt.After(*pEnd) {
					t := *tAt
					pEnd = &t
				}
			}
			tp, _ := d["type"].(string)
			switch tp {
			case "attachment":
				att, _ := d["attachment"].(map[string]any)
				atp, _ := att["type"].(string)
				if atp == "model" && pModel == "" {
					if id, ok := att["identity"].(map[string]any); ok {
						pModel, _ = id["modelId"].(string)
					}
				} else if atp == "environment" && pCWD == "" {
					if snap, ok := att["snapshot"].(map[string]any); ok {
						pCWD, _ = snap["workingDirectory"].(string)
					}
				}
			case "assistant":
				msg, _ := d["message"].(map[string]any)
				if pModel == "" {
					if m, ok := msg["model"].(string); ok {
						pModel = m
					}
				}
				if blocks, ok := msg["content"].([]any); ok {
					for _, rawB := range blocks {
						b, ok := rawB.(map[string]any)
						if !ok || b == nil {
							continue
						}
						if b["type"] != "tool_use" {
							continue
						}
						nm, _ := b["name"].(string)
						inp, _ := b["input"].(map[string]any)
						bid, _ := b["id"].(string)
						if (nm == "Agent" || nm == "Task") && inp != nil {
							role, _ := inp["subagent_type"].(string)
							if role == "" {
								role, _ = inp["agent_type"].(string)
							}
							if role == "" {
								role = "subagent"
							}
							task, _ := inp["description"].(string)
							if task == "" {
								task, _ = inp["name"].(string)
							}
							if task == "" {
								task = nm
							}
							pVal := inp["prompt"]
							if pVal == nil || pVal == "" {
								pVal = inp["description"]
							}
							spawnCalls[bid] = spawnCall{
								at:     tAt,
								role:   role,
								task:   task,
								prompt: clipRunes(TextOf(pVal), textMax),
							}
						} else if nm == "SendMessage" && inp != nil {
							toAID := strings.TrimSpace(fmt.Sprint(nonNilStr(inp["to"])))
							summary, _ := inp["summary"].(string)
							if summary == "" {
								summary = "추가 역할·과제 지시"
							}
							msgVal := inp["message"]
							if msgVal == nil || msgVal == "" {
								msgVal = inp["prompt"]
							}
							rawEvents = append(rawEvents, rawEvent{
								at:        tAt,
								kind:      "instruct",
								nodeID:    toAID,
								status:    "completed",
								summary:   clipRunes(summary, 300),
								content:   clipRunes(TextOf(msgVal), textMax),
								toolUseID: bid,
							})
						}
					}
				}
			case "user":
				msg, _ := d["message"].(map[string]any)
				switch c := msg["content"].(type) {
				case string:
					if strings.Contains(c, "<task-notification>") {
						for _, m := range notifRe.FindAllStringSubmatch(c, -1) {
							blk := m[1]
							tid := extractTag("task-id", blk)
							tuid := extractTag("tool-use-id", blk)
							st := extractTag("status", blk)
							if st == "" {
								st = "completed"
							}
							sm := extractTag("summary", blk)
							if sm == "" {
								sm = "하위 에이전트 작업 보고"
							}
							rs := extractTag("result", blk)
							if tid != "" && rawNodes[tid] != nil {
								rawEvents = append(rawEvents, rawEvent{
									at:        tAt,
									kind:      "report",
									nodeID:    tid,
									status:    st,
									summary:   clipRunes(sm, 300),
									content:   clipRunes(rs, textMax),
									toolUseID: tuid,
								})
							}
						}
					} else if pTitle == "" && !strings.HasPrefix(strings.TrimLeft(c, " \t\r\n"), "<") {
						pTitle = cleanTitle(c)
					}
				case []any:
					for _, rawB := range c {
						b, ok := rawB.(map[string]any)
						if !ok || b == nil {
							continue
						}
						bt, _ := b["type"].(string)
						if bt == "tool_result" {
							if tuid, ok := b["tool_use_id"].(string); ok && tuid != "" {
								txt := TextOf(b["content"])
								if m := agentIDRe.FindStringSubmatch(txt); m != nil {
									toolUseToAID[tuid] = m[1]
								}
							}
						} else if bt == "text" && pTitle == "" {
							tx, _ := b["text"].(string)
							if !strings.HasPrefix(strings.TrimLeft(tx, " \t\r\n"), "<") {
								pTitle = cleanTitle(tx)
							}
						}
					}
				}
			}
		}
		_ = f.Close()
	}

	for tuid, sc := range spawnCalls {
		aid := toolUseToAID[tuid]
		if nd := rawNodes[aid]; nd != nil {
			if nd.Prompt == "" && sc.prompt != "" {
				nd.Prompt = sc.prompt
			}
			if nd.Task == "" && sc.task != "" {
				nd.Task = clipRunes(sc.task, 300)
			}
			if sc.at != nil && (nd.StartedAt == nil || sc.at.Before(*nd.StartedAt)) {
				t := *sc.at
				nd.StartedAt = &t
			}
		}
	}

	minTime := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	ordered := make([]*OrchNode, 0, len(rawNodes))
	for _, nd := range rawNodes {
		ordered = append(ordered, nd)
	}
	sort.Slice(ordered, func(i, j int) bool {
		ti, tj := minTime, minTime
		if ordered[i].StartedAt != nil {
			ti = *ordered[i].StartedAt
		}
		if ordered[j].StartedAt != nil {
			tj = *ordered[j].StartedAt
		}
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if ordered[i].Depth != ordered[j].Depth {
			return ordered[i].Depth < ordered[j].Depth
		}
		return ordered[i].NodeID < ordered[j].NodeID
	})

	nodeMap := make(map[string]*OrchNode, len(ordered))
	for idx, nd := range ordered {
		nd.Seq = idx + 1
		nd.Label = fmt.Sprintf("ch%d", idx+1)
		if nd.Model == "" {
			nd.Model = pModel
		}
		if nd.CWD == "" {
			nd.CWD = pCWD
		}
		nodeMap[nd.NodeID] = nd
		at := nd.StartedAt
		if at == nil {
			at = pStart
		}
		content := nd.Prompt
		if content == "" {
			content = nd.Task
		}
		rawEvents = append(rawEvents, rawEvent{
			at:        at,
			kind:      "spawn",
			nodeID:    nd.NodeID,
			status:    nd.Status,
			summary:   strings.Trim(fmt.Sprintf("%s (%s) 작업 시작 — %s", nd.Label, nd.Role, nd.Task), " —"),
			content:   content,
			toolUseID: nd.ToolUseID,
		})
	}

	nextSeq := len(ordered) + 1
	baseNodes := append([]*OrchNode(nil), ordered...)
	for _, nd := range baseNodes {
		for j, ac := range nd.acpxCalls {
			acpNID := fmt.Sprintf("acp:%s:%d", nd.NodeID, j+1)
			acpLabel := fmt.Sprintf("ch%d", nextSeq)
			parentID := nd.NodeID
			taskText := ac.Prompt
			if taskText == "" {
				taskText = ac.Session
			}
			if taskText == "" {
				taskText = ac.Raw
			}
			promptText := ac.Prompt
			if promptText == "" {
				promptText = ac.Raw
			}
			stAt := ac.At
			if stAt == nil {
				stAt = nd.StartedAt
			}
			enAt := ac.At
			if enAt == nil {
				enAt = nd.EndedAt
			}
			acpNode := &OrchNode{
				NodeID:         acpNID,
				Seq:            nextSeq,
				Label:          acpLabel,
				ParentNodeID:   &parentID,
				Depth:          nd.Depth + 1,
				Kind:           "acp_exec",
				Agent:          ac.Agent,
				Role:           "ACP " + ac.Action,
				Task:           clipRunes(taskText, 300),
				Prompt:         promptText,
				Status:         "completed",
				ToolUseID:      ac.ToolUseID,
				CWD:            nd.CWD,
				TranscriptPath: nd.TranscriptPath,
				StartedAt:      stAt,
				EndedAt:        enAt,
			}
			nextSeq++
			ordered = append(ordered, acpNode)
			nodeMap[acpNID] = acpNode
			rawEvents = append(rawEvents, rawEvent{
				at:        stAt,
				kind:      "acp_call",
				nodeID:    acpNID,
				fromActor: nd.Label,
				toActor:   fmt.Sprintf("%s (%s)", acpLabel, ac.Agent),
				role:      acpNode.Role,
				status:    "completed",
				summary:   fmt.Sprintf("%s → ACP %s (%s)", nd.Label, ac.Agent, ac.Action),
				content:   promptText,
				toolUseID: ac.ToolUseID,
			})
		}
	}

	sort.SliceStable(invocations, func(i, j int) bool {
		ti, tj := minTime, minTime
		if invocations[i].StartedAt != nil {
			ti = *invocations[i].StartedAt
		}
		if invocations[j].StartedAt != nil {
			tj = *invocations[j].StartedAt
		}
		return ti.Before(tj)
	})
	for _, iv := range invocations {
		if iv.Action != "prompt" && iv.Action != "exec" && iv.Action != "sessions-new" {
			continue
		}
		acpNID := "acp:" + iv.ID
		acpLabel := fmt.Sprintf("ch%d", nextSeq)
		st := "running"
		if iv.EndedAt != nil {
			if iv.ExitCode == nil || *iv.ExitCode == 0 {
				st = "completed"
			} else {
				st = "failed"
			}
		}
		kind := "acp_session"
		if iv.Action == "exec" {
			kind = "acp_exec"
		}
		agent := iv.TargetAgent
		if agent == "" {
			agent = "codex"
		}
		task := iv.Prompt
		if task == "" {
			task = iv.RecordID
		}
		if task == "" {
			task = iv.Action
		}
		cwd := iv.CWD
		if cwd == "" {
			cwd = pCWD
		}
		repCount := 0
		if iv.Reply != "" {
			repCount = 1
		}
		acpNode := &OrchNode{
			NodeID:         acpNID,
			Seq:            nextSeq,
			Label:          acpLabel,
			Depth:          1,
			Kind:           kind,
			Agent:          agent,
			Role:           "ACP " + iv.Action,
			Task:           clipRunes(task, 300),
			Prompt:         iv.Prompt,
			Reply:          iv.Reply,
			Error:          iv.Error,
			Model:          iv.Model,
			Status:         st,
			ToolUseID:      iv.RequestID,
			ToolCalls:      iv.ToolCalls,
			Tools:          iv.Tools,
			Tokens:         iv.Tokens,
			ReportCount:    repCount,
			CWD:            cwd,
			TranscriptPath: iv.TranscriptPath,
			StartedAt:      iv.StartedAt,
			EndedAt:        iv.EndedAt,
		}
		nextSeq++
		ordered = append(ordered, acpNode)
		nodeMap[acpNID] = acpNode
		evContent := iv.Prompt
		if evContent == "" {
			evContent = "세션 " + iv.RecordID
		}
		rawEvents = append(rawEvents, rawEvent{
			at:        iv.StartedAt,
			kind:      "acp_call",
			nodeID:    acpNID,
			fromActor: "부모",
			toActor:   fmt.Sprintf("%s (%s)", acpLabel, agent),
			role:      acpNode.Role,
			status:    st,
			summary:   fmt.Sprintf("부모 → ACP %s (%s)", agent, iv.Action),
			content:   evContent,
			toolUseID: iv.RequestID,
		})
		if iv.Reply != "" || iv.Error != "" {
			repAt := iv.EndedAt
			if repAt == nil {
				repAt = iv.StartedAt
			}
			repContent := iv.Reply
			if repContent == "" {
				repContent = iv.Error
			}
			rawEvents = append(rawEvents, rawEvent{
				at:        repAt,
				kind:      "acp_reply",
				nodeID:    acpNID,
				fromActor: fmt.Sprintf("%s (%s)", acpLabel, agent),
				toActor:   "부모",
				role:      acpNode.Role,
				status:    st,
				summary:   fmt.Sprintf("%s (%s) ACP 답장 보고", acpLabel, agent),
				content:   repContent,
				toolUseID: iv.RequestID,
			})
		}
	}

	reported := make(map[string]bool)
	for _, e := range rawEvents {
		if e.kind == "report" || e.kind == "acp_reply" {
			reported[e.nodeID] = true
		}
	}
	for _, nd := range ordered {
		if !reported[nd.NodeID] && (nd.Reply != "" || nd.Error != "") {
			at := nd.EndedAt
			if at == nil {
				at = nd.StartedAt
			}
			if at == nil {
				at = pEnd
			}
			content := nd.Error
			if content == "" {
				content = nd.Reply
			}
			taskOrRole := nd.Task
			if taskOrRole == "" {
				taskOrRole = nd.Role
			}
			rawEvents = append(rawEvents, rawEvent{
				at:        at,
				kind:      "report",
				nodeID:    nd.NodeID,
				status:    nd.Status,
				summary:   fmt.Sprintf("%s 작업 보고 — %s", nd.Label, taskOrRole),
				content:   content,
				toolUseID: nd.ToolUseID,
			})
		}
	}

	kindOrder := map[string]int{"spawn": 0, "instruct": 1, "acp_call": 2, "acp_reply": 3, "report": 4}
	sort.SliceStable(rawEvents, func(i, j int) bool {
		ti, tj := minTime, minTime
		if rawEvents[i].at != nil {
			ti = *rawEvents[i].at
		}
		if rawEvents[j].at != nil {
			tj = *rawEvents[j].at
		}
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		oi, ok := kindOrder[rawEvents[i].kind]
		if !ok {
			oi = 9
		}
		oj, ok := kindOrder[rawEvents[j].kind]
		if !ok {
			oj = 9
		}
		return oi < oj
	})

	events := make([]OrchEvent, 0, len(rawEvents))
	for idx, ev := range rawEvents {
		nd := nodeMap[ev.nodeID]
		var lbl, nodeLabel string
		if nd != nil {
			lbl = nd.Label
			nodeLabel = nd.Label
		} else {
			lbl = clipRunes(ev.nodeID, 8)
			if lbl == "" {
				lbl = "ch?"
			}
		}
		role := ev.role
		if role == "" && nd != nil {
			role = nd.Role
		}
		var fromActor, toActor, summary string
		switch ev.kind {
		case "spawn":
			fromActor = "부모"
			if nd != nil && nd.ParentNodeID != nil {
				if pnd := nodeMap[*nd.ParentNodeID]; pnd != nil {
					fromActor = pnd.Label
				}
			}
			toActor = lbl
			summary = ev.summary
			if summary == "" {
				summary = lbl + " 작업 생성"
			}
		case "instruct":
			fromActor = "부모"
			toActor = lbl
			if nd != nil {
				nd.InstructCount++
			}
			summary = strings.Trim(fmt.Sprintf("%s 추가 Role·과제 지시 — %s", lbl, ev.summary), " —")
		case "report":
			fromActor = lbl
			toActor = "부모"
			if nd != nil && nd.ParentNodeID != nil {
				if pnd := nodeMap[*nd.ParentNodeID]; pnd != nil {
					toActor = pnd.Label
				}
			}
			if nd != nil {
				nd.ReportCount++
				if nd.Reply == "" && ev.content != "" {
					nd.Reply = clipRunes(ev.content, textMax)
				}
				if ev.status == "failed" {
					nd.Status = "failed"
				}
			}
			tail := ev.summary
			if tail == "" && nd != nil {
				tail = nd.Task
			}
			summary = strings.Trim(fmt.Sprintf("%s 작업 보고 — %s", lbl, tail), " —")
		default:
			fromActor = ev.fromActor
			if fromActor == "" {
				fromActor = "부모"
			}
			toActor = ev.toActor
			if toActor == "" {
				toActor = lbl
			}
			summary = ev.summary
			if summary == "" {
				summary = fromActor + " → " + toActor
			}
		}

		nodeIDOut := ev.nodeID
		if nd != nil {
			nodeIDOut = nd.NodeID
		}
		st := ev.status
		if st == "" {
			st = "completed"
		}
		events = append(events, OrchEvent{
			Seq:       idx + 1,
			At:        ev.at,
			Kind:      ev.kind,
			NodeID:    nodeIDOut,
			NodeLabel: nodeLabel,
			FromActor: fromActor,
			ToActor:   toActor,
			Role:      role,
			Status:    st,
			Summary:   clipRunes(summary, 300),
			Content:   clipRunes(ev.content, textMax),
			ToolUseID: ev.toolUseID,
		})
	}

	var sStart, sEnd *time.Time
	updateBounds := func(st, en *time.Time) {
		if st != nil && (sStart == nil || st.Before(*sStart)) {
			t := *st
			sStart = &t
		}
		if en != nil && (sEnd == nil || en.After(*sEnd)) {
			t := *en
			sEnd = &t
		}
	}
	updateBounds(pStart, pEnd)
	for _, n := range ordered {
		updateBounds(n.StartedAt, n.EndedAt)
	}
	if sStart == nil {
		now := time.Now().UTC()
		sStart = &now
	}
	if sEnd == nil {
		t := *sStart
		sEnd = &t
	}

	sStatus := "completed"
	for _, n := range ordered {
		if n.Status == "running" {
			sStatus = "running"
			break
		}
		if n.Status == "failed" {
			sStatus = "failed"
		}
	}
	if pModel == "" {
		for _, n := range ordered {
			if n.Model != "" {
				pModel = n.Model
				break
			}
		}
		if pModel == "" {
			pModel = "claude"
		}
	}
	if pTitle == "" {
		var parts []string
		for _, n := range ordered {
			if n.Task != "" {
				parts = append(parts, n.Task)
				if len(parts) >= 3 {
					break
				}
			}
		}
		if len(parts) > 0 {
			pTitle = clipRunes(strings.Join(parts, " · "), 200)
		} else {
			pTitle = "오케스트레이션 " + clipRunes(sid, 8)
		}
	}
	if pCWD == "" {
		for _, n := range ordered {
			if n.CWD != "" {
				pCWD = n.CWD
				break
			}
		}
	}

	nodesOut := make([]OrchNode, len(ordered))
	var totCalls int
	var totTokens int64
	for i, n := range ordered {
		nodesOut[i] = *n
		totCalls += n.ToolCalls
		if n.Tokens != nil {
			totTokens += *n.Tokens
		}
	}

	return &OrchBundle{
		Session: OrchSession{
			SessionID:   sid,
			Source:      "claude",
			Agent:       "claude-code",
			ParentModel: pModel,
			Title:       pTitle,
			CWD:         pCWD,
			StartedAt:   sStart,
			EndedAt:     sEnd,
			Status:      sStatus,
			NodeCount:   len(nodesOut),
			EventCount:  len(events),
			ToolCalls:   totCalls,
			Tokens:      totTokens,
		},
		Nodes:  nodesOut,
		Events: events,
	}
}

func nonNilStr(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func mapStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// ExtractTUISteps converts a subagent node transcript or events into TUI execution steps.
func ExtractTUISteps(transcriptPath string, node map[string]any, events []map[string]any) []map[string]any {
	steps := make([]map[string]any, 0)
	nodeLabel := mapStr(node, "label")
	if nodeLabel == "" {
		nodeLabel = "하위"
	}

	if transcriptPath != "" {
		base := filepath.Base(transcriptPath)
		if fi, err := os.Stat(transcriptPath); err == nil && !fi.IsDir() {
			if strings.HasPrefix(base, "agent-") && strings.HasSuffix(base, ".jsonl") {
				callMap := make(map[string]map[string]any)
				if f, err := os.Open(transcriptPath); err == nil {
					scanner := bufio.NewScanner(f)
					scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
					for scanner.Scan() {
						var d map[string]any
						if err := json.Unmarshal(scanner.Bytes(), &d); err != nil || d == nil {
							continue
						}
						tAt := ParseTS(d["timestamp"])
						tp, _ := d["type"].(string)
						msg, _ := d["message"].(map[string]any)
						switch tp {
						case "user":
							switch c := msg["content"].(type) {
							case string:
								trimmed := strings.TrimSpace(c)
								if trimmed != "" {
									kind := "prompt"
									title := "초기 Role·Task 부여"
									if len(steps) > 0 {
										kind = "instruct"
										title = "부모 추가 지시 (SendMessage)"
									}
									steps = append(steps, map[string]any{
										"kind":  kind,
										"at":    tAt,
										"actor": "부모 → " + nodeLabel,
										"title": title,
										"text":  clipRunes(trimmed, textMax),
									})
								}
							case []any:
								for _, rawB := range c {
									b, ok := rawB.(map[string]any)
									if !ok || b == nil {
										continue
									}
									bt, _ := b["type"].(string)
									if bt == "tool_result" {
										cid, _ := b["tool_use_id"].(string)
										outTxt := clipRunes(TextOf(b["content"]), textMax)
										isErr := isTruthy(b["is_error"])
										if cid != "" && callMap[cid] != nil {
											callMap[cid]["output"] = outTxt
											callMap[cid]["is_error"] = isErr
											callMap[cid]["ended_at"] = tAt
										} else {
											steps = append(steps, map[string]any{
												"kind":     "tool_call",
												"at":       tAt,
												"tool":     "tool_result",
												"command":  cid,
												"output":   outTxt,
												"is_error": isErr,
											})
										}
									} else if bt == "text" {
										tx := strings.TrimSpace(mapStr(b, "text"))
										if tx != "" && !strings.HasPrefix(tx, "[Image:") {
											steps = append(steps, map[string]any{
												"kind":  "instruct",
												"at":    tAt,
												"actor": "부모 → " + nodeLabel,
												"title": "추가 입력·지시",
												"text":  clipRunes(tx, textMax),
											})
										}
									}
								}
							}
						case "assistant":
							switch c := msg["content"].(type) {
							case string:
								trimmed := strings.TrimSpace(c)
								if trimmed != "" {
									steps = append(steps, map[string]any{
										"kind":  "reply",
										"at":    tAt,
										"actor": nodeLabel,
										"title": "응답·보고",
										"text":  clipRunes(trimmed, textMax),
									})
								}
							case []any:
								for _, rawB := range c {
									b, ok := rawB.(map[string]any)
									if !ok || b == nil {
										continue
									}
									bt, _ := b["type"].(string)
									switch bt {
									case "thinking":
										th := strings.TrimSpace(mapStr(b, "thinking"))
										if th != "" {
											steps = append(steps, map[string]any{
												"kind":  "thinking",
												"at":    tAt,
												"title": "추론",
												"text":  clipRunes(th, 2000),
											})
										}
									case "tool_use":
										cid, _ := b["id"].(string)
										if cid == "" {
											cid = fmt.Sprintf("call_%d", len(steps))
										}
										nm, _ := b["name"].(string)
										if nm == "" {
											nm = "tool"
										}
										inp := b["input"]
										var rawInpPtr *string
										if inp != nil {
											s := jsonNoEscape(inp)
											rawInpPtr = &s
										}
										cmd, wd := SummarizeArgs(nm, inp, rawInpPtr)
										cmdText := ""
										if cmd != nil {
											cmdText = *cmd
										} else if rawInpPtr != nil {
											cmdText = *rawInpPtr
										}
										stItem := map[string]any{
											"kind":     "tool_call",
											"at":       tAt,
											"call_id":  cid,
											"tool":     nm,
											"command":  cmdText,
											"workdir":  wd,
											"output":   nil,
											"is_error": false,
										}
										callMap[cid] = stItem
										steps = append(steps, stItem)
									case "text":
										tx := strings.TrimSpace(mapStr(b, "text"))
										if tx != "" {
											steps = append(steps, map[string]any{
												"kind":  "reply",
												"at":    tAt,
												"actor": nodeLabel,
												"title": "중간·최종 보고 출력",
												"text":  clipRunes(tx, textMax),
											})
										}
									}
								}
							}
						}
					}
					_ = f.Close()
				}
			} else if strings.HasSuffix(base, ".json") {
				turns := ParseTurns(JournalFiles(filepath.Dir(transcriptPath), strings.TrimSuffix(base, ".json")))
				reqID := mapStr(node, "tool_use_id")
				if reqID != "" {
					var matched []ACPTurn
					for _, t := range turns {
						if t.RequestID == reqID {
							matched = append(matched, t)
						}
					}
					if len(matched) > 0 {
						turns = matched
					}
				}
				agent := mapStr(node, "agent")
				for _, t := range turns {
					pTxt := t.Prompt
					if pTxt == "" {
						pTxt = mapStr(node, "prompt")
					}
					if pTxt == "" {
						pTxt = mapStr(node, "task")
					}
					if pTxt == "" {
						pTxt = "(프롬프트 없음)"
					}
					steps = append(steps, map[string]any{
						"kind":  "prompt",
						"at":    node["started_at"],
						"actor": fmt.Sprintf("요청 → %s (%s)", mapStr(node, "label"), agent),
						"title": fmt.Sprintf("ACP 턴 #%s", t.RequestID),
						"text":  pTxt,
					})
					for _, tl := range t.Tools {
						steps = append(steps, map[string]any{
							"kind":     "tool_call",
							"at":       node["started_at"],
							"tool":     tl,
							"command":  fmt.Sprintf("ACP 내부 도구 호출 (%s)", tl),
							"output":   nil,
							"is_error": false,
						})
					}
					if t.Reply != "" || (t.Error != nil && *t.Error != "") {
						title := "ACP 응답"
						txt := t.Reply
						hasErr := false
						if t.Error != nil && *t.Error != "" {
							title = "ACP 오류"
							txt = *t.Error
							hasErr = true
						}
						steps = append(steps, map[string]any{
							"kind":     "reply",
							"at":       node["ended_at"],
							"actor":    fmt.Sprintf("%s (%s)", mapStr(node, "label"), agent),
							"title":    title,
							"text":     txt,
							"is_error": hasErr,
						})
					}
				}
			}
		}
	}

	if len(steps) == 0 {
		initText := mapStr(node, "prompt")
		if initText == "" {
			initText = mapStr(node, "task")
		}
		if initText != "" {
			steps = append(steps, map[string]any{
				"kind":  "prompt",
				"at":    node["started_at"],
				"actor": "부모 → " + nodeLabel,
				"title": fmt.Sprintf("초기 Role(%s) · Task 부여", mapStr(node, "role")),
				"text":  initText,
			})
		}
		for _, ev := range events {
			ek := mapStr(ev, "kind")
			if ek == "instruct" {
				title := mapStr(ev, "summary")
				if title == "" {
					title = "추가 지시"
				}
				steps = append(steps, map[string]any{
					"kind":  "instruct",
					"at":    ev["at"],
					"actor": fmt.Sprintf("%s → %s", mapStr(ev, "from_actor"), mapStr(ev, "to_actor")),
					"title": title,
					"text":  mapStr(ev, "content"),
				})
			} else if ek == "acp_call" {
				cmdTxt := mapStr(ev, "content")
				if cmdTxt == "" {
					cmdTxt = mapStr(ev, "summary")
				}
				steps = append(steps, map[string]any{
					"kind":     "tool_call",
					"at":       ev["at"],
					"tool":     "acpx",
					"command":  cmdTxt,
					"output":   node["reply"],
					"is_error": mapStr(node, "status") == "failed",
				})
			}
		}
		rep := mapStr(node, "reply")
		errTxt := mapStr(node, "error")
		if rep != "" || errTxt != "" {
			at := node["ended_at"]
			if at == nil {
				at = node["started_at"]
			}
			title := "최종 작업 보고"
			txt := rep
			if errTxt != "" {
				title = "실패·오류 보고"
				txt = errTxt
			}
			steps = append(steps, map[string]any{
				"kind":     "reply",
				"at":       at,
				"actor":    nodeLabel + " → 부모",
				"title":    title,
				"text":     txt,
				"is_error": errTxt != "",
			})
		}
	}
	return steps
}

// OrchIndexer indexes Claude subagents, ACP delegations, Hermes async_delegations, and LiteLLM agent calls.
type OrchIndexer struct {
	pool         *pgxpool.Pool
	claudeDir    string
	acpxSessions string
	acpxCallers  string
	hermesDB     string
	host         string
	interval     time.Duration

	sig map[string]string

	statsMu sync.RWMutex
	stats   map[string]any

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

// NewOrchIndexer creates an OrchIndexer.
func NewOrchIndexer(pool *pgxpool.Pool, claudeDir, acpxSessions, acpxCallers, hermesDB, host string, interval time.Duration) *OrchIndexer {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &OrchIndexer{
		pool:         pool,
		claudeDir:    claudeDir,
		acpxSessions: acpxSessions,
		acpxCallers:  acpxCallers,
		hermesDB:     hermesDB,
		host:         host,
		interval:     interval,
		sig:          make(map[string]string),
		stats:        map[string]any{},
	}
}

// Stats returns a snapshot copy of the last orchestration indexer summary.
func (o *OrchIndexer) Stats() map[string]any {
	o.statsMu.RLock()
	defer o.statsMu.RUnlock()
	out := make(map[string]any, len(o.stats))
	for k, v := range o.stats {
		out[k] = v
	}
	return out
}

func (o *OrchIndexer) setStats(s map[string]any) {
	o.statsMu.Lock()
	o.stats = s
	o.statsMu.Unlock()
}

func (o *OrchIndexer) loadACPInvocations() []CallerInvocation {
	type sessMetaEntry struct {
		recordID       string
		agent          string
		cwd            string
		model          string
		turns          []ACPTurn
		transcriptPath string
	}
	sessMeta := make(map[string]sessMetaEntry)
	if fi, err := os.Stat(o.acpxSessions); err == nil && fi.IsDir() {
		jpaths, _ := filepath.Glob(filepath.Join(o.acpxSessions, "*.json"))
		sort.Strings(jpaths)
		for _, sp := range jpaths {
			if filepath.Base(sp) == "index.json" {
				continue
			}
			raw, err := os.ReadFile(sp)
			if err != nil {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal(raw, &rec); err != nil || rec["schema"] != "acpx.session.v1" {
				continue
			}
			rid := strings.TrimSuffix(filepath.Base(sp), ".json")
			acpx, _ := rec["acpx"].(map[string]any)
			sessMeta[rid] = sessMetaEntry{
				recordID:       rid,
				agent:          AgentOf(mapStr(rec, "agent_command")),
				cwd:            mapStr(rec, "cwd"),
				model:          mapStr(acpx, "current_model_id"),
				turns:          ParseTurns(JournalFiles(o.acpxSessions, rid)),
				transcriptPath: sp,
			}
		}
	}

	var invocations []CallerInvocation
	if fi, err := os.Stat(o.acpxCallers); err == nil && fi.IsDir() {
		cpaths, _ := filepath.Glob(filepath.Join(o.acpxCallers, "*.jsonl"))
		sort.Strings(cpaths)
		for _, cp := range cpaths {
			f, err := os.Open(cp)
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
				if d["schema"] != "acpx.caller.v1" {
					continue
				}
				c, _ := d["caller"].(map[string]any)
				tgt, _ := d["target"].(map[string]any)
				tAgent := ""
				if acmd := mapStr(tgt, "agent_cmd"); acmd != "" {
					tAgent = AgentOf(acmd)
				} else if ag := mapStr(tgt, "agent"); ag != "" {
					if ag == "antigravity" {
						tAgent = "agy"
					} else {
						tAgent = ag
					}
				}
				touched, ok := d["touched"].([]any)
				if !ok || len(touched) == 0 {
					touched = []any{map[string]any{}}
				}
				callerKind := mapStr(c, "kind")
				if callerKind == "" {
					callerKind = "unknown"
				}
				callerName := mapStr(c, "name")
				if callerName == "" {
					callerName = "unknown"
				}
				var exitCode *int
				if v, ok := d["exit_code"].(float64); ok {
					iv := int(v)
					exitCode = &iv
				}
				var topTok *int64
				if v, ok := d["tokens"].(float64); ok {
					iv := int64(v)
					topTok = &iv
				}

				for _, rawTG := range touched {
					tg, _ := rawTG.(map[string]any)
					rid := mapStr(tg, "record_id")
					reqID := mapStr(tg, "request_id")
					sm := sessMeta[rid]
					var tm *ACPTurn
					for i := range sm.turns {
						if sm.turns[i].RequestID == reqID {
							tm = &sm.turns[i]
							break
						}
					}
					effReqID := reqID
					if effReqID == "" {
						effReqID = mapStr(d, "id")
					}
					cwd := mapStr(d, "cwd")
					if cwd == "" {
						cwd = sm.cwd
					}
					effAgent := tAgent
					if effAgent == "" {
						effAgent = sm.agent
					}
					if effAgent == "" {
						effAgent = "codex"
					}
					action := mapStr(tgt, "action")
					if action == "" {
						action = "prompt"
					}
					prompt := ""
					if tm != nil && tm.Prompt != "" {
						prompt = tm.Prompt
					} else {
						prompt = mapStr(tgt, "prompt")
					}
					reply := ""
					if tm != nil && tm.Reply != "" {
						reply = tm.Reply
					} else {
						reply = mapStr(d, "reply")
					}
					errMsg := ""
					if tm != nil && tm.Error != nil && *tm.Error != "" {
						errMsg = *tm.Error
					} else {
						errMsg = mapStr(d, "error")
					}
					model := ""
					if tm != nil && tm.Model != nil && *tm.Model != "" {
						model = *tm.Model
					} else {
						model = sm.model
					}
					toks := topTok
					if tm != nil && tm.Tokens != nil {
						toks = tm.Tokens
					}
					tcalls := 0
					var tools []string
					if tm != nil {
						tcalls = tm.ToolCalls
						tools = tm.Tools
					}
					invocations = append(invocations, CallerInvocation{
						ID:             mapStr(d, "id"),
						RecordID:       rid,
						RequestID:      effReqID,
						StartedAt:      ParseTS(d["started_at"]),
						EndedAt:        ParseTS(d["ended_at"]),
						ExitCode:       exitCode,
						CallerKind:     callerKind,
						CallerName:     callerName,
						CallerSession:  mapStr(c, "session"),
						CWD:            cwd,
						TargetAgent:    effAgent,
						Action:         action,
						Prompt:         prompt,
						Reply:          reply,
						Error:          errMsg,
						Model:          model,
						Tokens:         toks,
						ToolCalls:      tcalls,
						Tools:          tools,
						TranscriptPath: sm.transcriptPath,
					})
				}
			}
			_ = f.Close()
		}
	}
	return invocations
}

func (o *OrchIndexer) upsertBundle(ctx context.Context, conn *pgxpool.Conn, bundle *OrchBundle) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	s := bundle.Session
	if _, err := tx.Exec(ctx,
		`INSERT INTO console.orch_session (host, session_id, source, agent, parent_model, title, cwd,
			started_at, ended_at, status, node_count, event_count, tool_calls, tokens, file_mtime, indexed_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now(),now())
		 ON CONFLICT (host, session_id) DO UPDATE SET source=EXCLUDED.source, agent=EXCLUDED.agent,
			parent_model=EXCLUDED.parent_model, title=EXCLUDED.title, cwd=EXCLUDED.cwd,
			started_at=EXCLUDED.started_at, ended_at=EXCLUDED.ended_at, status=EXCLUDED.status,
			node_count=EXCLUDED.node_count, event_count=EXCLUDED.event_count, tool_calls=EXCLUDED.tool_calls,
			tokens=EXCLUDED.tokens, file_mtime=now(), indexed_at=now()`,
		o.host, s.SessionID, s.Source, s.Agent, emptyPtr(s.ParentModel), emptyPtr(s.Title), emptyPtr(s.CWD),
		s.StartedAt, s.EndedAt, s.Status, s.NodeCount, s.EventCount, s.ToolCalls, s.Tokens,
	); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM console.orch_node WHERE host=$1 AND session_id=$2", o.host, s.SessionID); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM console.orch_event WHERE host=$1 AND session_id=$2", o.host, s.SessionID); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	for _, n := range bundle.Nodes {
		var toolsArg []string
		if len(n.Tools) > 0 {
			toolsArg = n.Tools
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO console.orch_node (host, session_id, node_id, seq, label, parent_node_id, depth,
				kind, agent, role, task, prompt, reply, error, model, status, tool_use_id, tool_calls, tools, tokens,
				report_count, instruct_count, cwd, transcript_path, started_at, ended_at)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)`,
			o.host, s.SessionID, n.NodeID, n.Seq, n.Label, n.ParentNodeID, n.Depth,
			n.Kind, n.Agent, n.Role, emptyPtr(n.Task), emptyPtr(n.Prompt), emptyPtr(n.Reply), emptyPtr(n.Error),
			emptyPtr(n.Model), n.Status, emptyPtr(n.ToolUseID), n.ToolCalls, toolsArg, n.Tokens,
			n.ReportCount, n.InstructCount, emptyPtr(n.CWD), emptyPtr(n.TranscriptPath), n.StartedAt, n.EndedAt,
		); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
	}
	for _, e := range bundle.Events {
		if _, err := tx.Exec(ctx,
			`INSERT INTO console.orch_event (host, session_id, seq, at, kind, node_id, node_label,
				from_actor, to_actor, role, status, summary, content, tool_use_id)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			o.host, s.SessionID, e.Seq, e.At, e.Kind, emptyPtr(e.NodeID), emptyPtr(e.NodeLabel),
			e.FromActor, e.ToActor, emptyPtr(e.Role), emptyPtr(e.Status), emptyPtr(e.Summary), emptyPtr(e.Content), emptyPtr(e.ToolUseID),
		); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
	}
	return tx.Commit(ctx)
}

func emptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (o *OrchIndexer) indexClaudeAndACP(ctx context.Context) int {
	invocations := o.loadACPInvocations()
	invSig := "0:"
	if len(invocations) > 0 {
		invSig = fmt.Sprintf("%d:%s", len(invocations), invocations[len(invocations)-1].ID)
	}
	changed := 0
	seenClaude := make(map[string]bool)

	if fi, err := os.Stat(o.claudeDir); err == nil && fi.IsDir() {
		projDirs, _ := os.ReadDir(o.claudeDir)
		sort.Slice(projDirs, func(i, j int) bool { return projDirs[i].Name() < projDirs[j].Name() })
		for _, pd := range projDirs {
			if !pd.IsDir() {
				continue
			}
			pPath := filepath.Join(o.claudeDir, pd.Name())
			sessEntries, _ := os.ReadDir(pPath)
			sort.Slice(sessEntries, func(i, j int) bool { return sessEntries[i].Name() < sessEntries[j].Name() })
			for _, sd := range sessEntries {
				if !sd.IsDir() {
					continue
				}
				sessDir := filepath.Join(pPath, sd.Name())
				subDir := filepath.Join(sessDir, "subagents")
				metas, _ := filepath.Glob(filepath.Join(subDir, "agent-*.meta.json"))
				sort.Strings(metas)
				hasInv := false
				for _, iv := range invocations {
					if iv.CallerSession == sd.Name() {
						hasInv = true
						break
					}
				}
				if len(metas) == 0 && !hasInv {
					continue
				}
				sid := sd.Name()
				seenClaude[sid] = true

				var sigB strings.Builder
				if pst, err := os.Stat(sessDir + ".jsonl"); err == nil && !pst.IsDir() {
					fmt.Fprintf(&sigB, "%d", pst.ModTime().UnixNano())
				} else {
					sigB.WriteByte('0')
				}
				for _, mp := range metas {
					if mst, err := os.Stat(mp); err == nil {
						fmt.Fprintf(&sigB, "|m:%s:%d", filepath.Base(mp), mst.ModTime().UnixNano())
					}
				}
				jfiles, _ := filepath.Glob(filepath.Join(subDir, "agent-*.jsonl"))
				sort.Strings(jfiles)
				for _, jp := range jfiles {
					if jst, err := os.Stat(jp); err == nil {
						fmt.Fprintf(&sigB, "|j:%s:%d", filepath.Base(jp), jst.Size())
					}
				}
				if hasInv {
					sigB.WriteString("|inv:" + invSig)
				}
				sigStr := sigB.String()
				if o.sig["claude:"+sid] == sigStr {
					continue
				}
				bundle := ParseClaudeOrchestration(sessDir, invocations)
				if bundle != nil {
					conn, err := o.pool.Acquire(ctx)
					if err == nil {
						if err := o.upsertBundle(ctx, conn, bundle); err == nil {
							o.sig["claude:"+sid] = sigStr
							changed++
						} else {
							log.Printf("orch claude upsert %s: %v", sid, err)
						}
						conn.Release()
					}
				}
			}
		}
	}

	var orphans []CallerInvocation
	for _, iv := range invocations {
		if (iv.CallerSession == "" || !seenClaude[iv.CallerSession]) && (iv.Action == "prompt" || iv.Action == "exec") {
			orphans = append(orphans, iv)
		}
	}
	if len(orphans) > 0 && o.sig["acp:orphans"] != invSig {
		byCaller := make(map[string][]CallerInvocation)
		for _, iv := range orphans {
			t := time.Now().UTC()
			if iv.StartedAt != nil {
				t = *iv.StartedAt
			}
			key := fmt.Sprintf("acp-%s-%s", iv.CallerName, t.Format("2006-01-02"))
			byCaller[key] = append(byCaller[key], iv)
		}
		conn, err := o.pool.Acquire(ctx)
		if err == nil {
			minT := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
			for key, items := range byCaller {
				sort.SliceStable(items, func(i, j int) bool {
					ti, tj := minT, minT
					if items[i].StartedAt != nil {
						ti = *items[i].StartedAt
					}
					if items[j].StartedAt != nil {
						tj = *items[j].StartedAt
					}
					return ti.Before(tj)
				})
				nodes := make([]OrchNode, 0, len(items))
				var events []OrchEvent
				var totCalls int
				var totTokens int64
				for idx, iv := range items {
					lbl := fmt.Sprintf("ch%d", idx+1)
					nid := "acp:" + iv.ID
					st := "running"
					if iv.EndedAt != nil {
						if iv.ExitCode == nil || *iv.ExitCode == 0 {
							st = "completed"
						} else {
							st = "failed"
						}
					}
					kind := "acp_session"
					if iv.Action == "exec" {
						kind = "acp_exec"
					}
					task := iv.Prompt
					if task == "" {
						task = iv.Action
					}
					repCnt := 0
					if iv.Reply != "" {
						repCnt = 1
					}
					nodes = append(nodes, OrchNode{
						NodeID: nid, Seq: idx + 1, Label: lbl, Depth: 1,
						Kind: kind, Agent: iv.TargetAgent, Role: "ACP " + iv.Action,
						Task: clipRunes(task, 300), Prompt: iv.Prompt, Reply: iv.Reply, Error: iv.Error,
						Model: iv.Model, Status: st, ToolUseID: iv.RequestID,
						ToolCalls: iv.ToolCalls, Tools: iv.Tools, Tokens: iv.Tokens,
						ReportCount: repCnt, CWD: iv.CWD, TranscriptPath: iv.TranscriptPath,
						StartedAt: iv.StartedAt, EndedAt: iv.EndedAt,
					})
					totCalls += iv.ToolCalls
					if iv.Tokens != nil {
						totTokens += *iv.Tokens
					}
					events = append(events, OrchEvent{
						Seq: len(events) + 1, At: iv.StartedAt, Kind: "acp_call",
						NodeID: nid, NodeLabel: lbl, FromActor: iv.CallerName,
						ToActor: fmt.Sprintf("%s (%s)", lbl, iv.TargetAgent), Role: "ACP " + iv.Action,
						Status: st, Summary: fmt.Sprintf("%s → ACP %s (%s)", iv.CallerName, iv.TargetAgent, iv.Action),
						Content: iv.Prompt, ToolUseID: iv.RequestID,
					})
					if iv.Reply != "" || iv.Error != "" {
						repAt := iv.EndedAt
						if repAt == nil {
							repAt = iv.StartedAt
						}
						repTxt := iv.Reply
						if repTxt == "" {
							repTxt = iv.Error
						}
						events = append(events, OrchEvent{
							Seq: len(events) + 1, At: repAt, Kind: "acp_reply",
							NodeID: nid, NodeLabel: lbl, FromActor: fmt.Sprintf("%s (%s)", lbl, iv.TargetAgent),
							ToActor: iv.CallerName, Role: "ACP " + iv.Action, Status: st,
							Summary: fmt.Sprintf("%s (%s) ACP 답장 보고", lbl, iv.TargetAgent),
							Content: repTxt, ToolUseID: iv.RequestID,
						})
					}
				}
				pModel := items[0].Model
				if pModel == "" {
					pModel = "acp"
				}
				ended := items[len(items)-1].EndedAt
				if ended == nil {
					ended = items[len(items)-1].StartedAt
				}
				bundle := &OrchBundle{
					Session: OrchSession{
						SessionID: key, Source: "acp", Agent: items[0].CallerName,
						ParentModel: pModel,
						Title:       fmt.Sprintf("%s ACP 교차 에이전트 위임 (%d건)", items[0].CallerName, len(nodes)),
						CWD:         items[0].CWD, StartedAt: items[0].StartedAt, EndedAt: ended,
						Status: "completed", NodeCount: len(nodes), EventCount: len(events),
						ToolCalls: totCalls, Tokens: totTokens,
					},
					Nodes: nodes, Events: events,
				}
				if err := o.upsertBundle(ctx, conn, bundle); err == nil {
					changed++
				}
			}
			conn.Release()
			o.sig["acp:orphans"] = invSig
		}
	}
	return changed
}

func querySQLiteRows(db *sql.DB, query string) ([]map[string]any, error) {
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				row[c] = string(b)
			} else {
				row[c] = vals[i]
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (o *OrchIndexer) indexHermes(ctx context.Context) int {
	fi, err := os.Stat(o.hermesDB)
	if err != nil || fi.IsDir() {
		return 0
	}
	sigStr := fmt.Sprintf("%d", fi.ModTime().UnixNano())
	if o.sig["hermes:db"] == sigStr {
		return 0
	}

	dsn := "file:" + o.hermesDB + "?immutable=1"
	hdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		log.Printf("hermes state.db open failed: %v", err)
		return 0
	}
	delegs, err := querySQLiteRows(hdb, "SELECT * FROM async_delegations ORDER BY dispatched_at")
	if err != nil {
		_ = hdb.Close()
		log.Printf("hermes state.db async_delegations failed: %v", err)
		return 0
	}
	sessList, err := querySQLiteRows(hdb, "SELECT id, title, model, cwd, started_at, ended_at FROM sessions")
	_ = hdb.Close()
	if err != nil {
		log.Printf("hermes state.db sessions failed: %v", err)
		return 0
	}

	sessRows := make(map[string]map[string]any, len(sessList))
	for _, r := range sessList {
		sessRows[mapStr(r, "id")] = r
	}
	byParent := make(map[string][]map[string]any)
	for _, d := range delegs {
		psid := mapStr(d, "parent_session_id")
		if psid == "" {
			psid = mapStr(d, "origin_session")
		}
		if psid == "" {
			psid = "hermes-main"
		}
		byParent[psid] = append(byParent[psid], d)
	}

	changed := 0
	conn, err := o.pool.Acquire(ctx)
	if err != nil {
		return 0
	}
	defer conn.Release()

	for psid, items := range byParent {
		ps := sessRows[psid]
		nodes := make([]OrchNode, 0, len(items))
		var events []OrchEvent
		for idx, d := range items {
			lbl := fmt.Sprintf("ch%d", idx+1)
			nid := mapStr(d, "delegation_id")
			taskObj, _ := AsObj(d["task_json"]).(map[string]any)
			resObj, _ := AsObj(d["result_json"]).(map[string]any)
			if resObj == nil {
				resObj, _ = AsObj(d["event_json"]).(map[string]any)
			}
			goal := mapStr(taskObj, "goal")
			if goal == "" {
				goal = mapStr(d, "origin_session")
			}
			if goal == "" {
				goal = nid
			}
			ctxTxt := mapStr(taskObj, "context")
			if ctxTxt == "" {
				if taskObj == nil {
					ctxTxt = "{}"
				} else {
					ctxTxt = jsonNoEscape(taskObj)
				}
			}
			summary := mapStr(resObj, "summary")
			if summary == "" {
				if resObj == nil {
					summary = "{}"
				} else {
					summary = jsonNoEscape(resObj)
				}
			}
			st := "failed"
			if mapStr(d, "state") == "completed" {
				st = "completed"
			} else if d["completed_at"] == nil {
				st = "running"
			}
			t0 := epochTS(d["dispatched_at"])
			t1Val := d["completed_at"]
			if t1Val == nil {
				t1Val = d["updated_at"]
			}
			t1 := epochTS(t1Val)
			model := mapStr(ps, "model")
			if model == "" {
				model = "deepseek-v4.1-flash"
			}
			errTxt := ""
			if st == "failed" {
				errTxt = clipRunes(summary, 500)
			}
			repCount := 0
			if summary != "" {
				repCount = 1
			}
			nodes = append(nodes, OrchNode{
				NodeID: nid, Seq: idx + 1, Label: lbl, Depth: 1,
				Kind: "delegation", Agent: "hermes", Role: "async-delegation",
				Task: clipRunes(goal, 300), Prompt: clipRunes(ctxTxt, textMax), Reply: clipRunes(summary, textMax),
				Error: errTxt, Model: model, Status: st, ToolUseID: nid,
				ReportCount: repCount, CWD: mapStr(ps, "cwd"), StartedAt: t0, EndedAt: t1,
			})
			events = append(events, OrchEvent{
				Seq: len(events) + 1, At: t0, Kind: "spawn", NodeID: nid, NodeLabel: lbl,
				FromActor: "부모", ToActor: lbl, Role: "async-delegation", Status: st,
				Summary: clipRunes(fmt.Sprintf("%s 비동기 작업 위임 — %s", lbl, goal), 300),
				Content: clipRunes(ctxTxt, textMax), ToolUseID: nid,
			})
			if summary != "" {
				at := t1
				if at == nil {
					at = t0
				}
				events = append(events, OrchEvent{
					Seq: len(events) + 1, At: at, Kind: "report", NodeID: nid, NodeLabel: lbl,
					FromActor: lbl, ToActor: "부모", Role: "async-delegation", Status: st,
					Summary: clipRunes(fmt.Sprintf("%s 작업 보고 — %s", lbl, goal), 300),
					Content: clipRunes(summary, textMax), ToolUseID: nid,
				})
			}
		}
		pModel := mapStr(ps, "model")
		if pModel == "" {
			pModel = "deepseek-v4.1-flash"
		}
		title := mapStr(ps, "title")
		if title == "" {
			title = fmt.Sprintf("Hermes 비동기 위임 세션 (%s)", psid)
		}
		ended := nodes[len(nodes)-1].EndedAt
		if ended == nil {
			ended = nodes[len(nodes)-1].StartedAt
		}
		bundle := &OrchBundle{
			Session: OrchSession{
				SessionID: "hermes:" + psid, Source: "hermes", Agent: "hermes",
				ParentModel: pModel, Title: title, CWD: mapStr(ps, "cwd"),
				StartedAt: nodes[0].StartedAt, EndedAt: ended, Status: "completed",
				NodeCount: len(nodes), EventCount: len(events),
			},
			Nodes: nodes, Events: events,
		}
		if err := o.upsertBundle(ctx, conn, bundle); err == nil {
			changed++
		}
	}
	o.sig["hermes:db"] = sigStr
	return changed
}

func (o *OrchIndexer) indexLitellmAgentCalls(ctx context.Context) int {
	conn, err := o.pool.Acquire(ctx)
	if err != nil {
		return 0
	}
	defer conn.Release()

	rows, err := conn.Query(ctx,
		`SELECT t.fmt, t.call_id, t.session_id, t.called_at, t.key_alias, t.model, t.tool_name,
			t.arguments_raw, t.command, t.workdir, o.output, o.is_error, o.exit_code, o.seen_at
		 FROM console.tool_call t LEFT JOIN console.tool_output o USING (fmt, call_id)
		 WHERE t.kind = 'agent' AND t.session_id IS NOT NULL ORDER BY t.called_at`,
	)
	if err != nil {
		return 0
	}
	type agRow struct {
		fmt, callID, sessionID        string
		calledAt                      time.Time
		keyAlias, model, toolName     *string
		argsRaw, cmd, workdir, output *string
		isError                       *bool
		exitCode                      *int
		seenAt                        *time.Time
	}
	var list []agRow
	var sigB strings.Builder
	for rows.Next() {
		var r agRow
		if err := rows.Scan(&r.fmt, &r.callID, &r.sessionID, &r.calledAt, &r.keyAlias, &r.model, &r.toolName,
			&r.argsRaw, &r.cmd, &r.workdir, &r.output, &r.isError, &r.exitCode, &r.seenAt); err != nil {
			rows.Close()
			return 0
		}
		list = append(list, r)
		fmt.Fprintf(&sigB, "%s:%v|", r.callID, r.seenAt)
	}
	rows.Close()
	if len(list) == 0 {
		return 0
	}
	sigStr := sigB.String()
	if o.sig["litellm:agent"] == sigStr {
		return 0
	}

	existing := make(map[string]bool)
	eRows, err := conn.Query(ctx, "SELECT session_id FROM console.orch_session WHERE host=$1 AND source='claude'", o.host)
	if err == nil {
		for eRows.Next() {
			var sid string
			if eRows.Scan(&sid) == nil {
				existing[sid] = true
			}
		}
		eRows.Close()
	}

	bySess := make(map[string][]agRow)
	var sessOrder []string
	for _, r := range list {
		if existing[r.sessionID] {
			continue
		}
		if _, ok := bySess[r.sessionID]; !ok {
			sessOrder = append(sessOrder, r.sessionID)
		}
		bySess[r.sessionID] = append(bySess[r.sessionID], r)
	}

	changed := 0
	for _, sid := range sessOrder {
		calls := bySess[sid]
		nodes := make([]OrchNode, 0, len(calls))
		var events []OrchEvent
		for idx, c := range calls {
			lbl := fmt.Sprintf("ch%d", idx+1)
			a, _ := AsObj(derefStr(c.argsRaw)).(map[string]any)
			tname := derefStr(c.toolName)
			role := tname
			task := derefStr(c.cmd)
			if a != nil {
				for _, rk := range []string{"subagent_type", "agent_type", "role", "name"} {
					if v := mapStr(a, rk); v != "" {
						role = v
						break
					}
				}
				for _, tk := range []string{"description", "prompt"} {
					if v := a[tk]; v != nil && v != "" {
						task = TextOf(v)
						break
					}
				}
			}
			if task == "" {
				task = role
			}
			prompt := derefStr(c.cmd)
			if a != nil {
				for _, pk := range []string{"prompt", "message", "task"} {
					if v := a[pk]; v != nil && v != "" {
						prompt = TextOf(v)
						break
					}
				}
			}
			prompt = clipRunes(prompt, textMax)

			outStr := derefStr(c.output)
			hasErr := (c.isError != nil && *c.isError) || (c.exitCode != nil && *c.exitCode != 0)
			st := "running"
			if hasErr {
				st = "failed"
			} else if outStr != "" {
				st = "completed"
			}
			errTxt := ""
			if st == "failed" {
				errTxt = clipRunes(outStr, 500)
			}
			ag := derefStr(c.keyAlias)
			if ag == "" {
				ag = "agent"
			}
			repCnt := 0
			if outStr != "" {
				repCnt = 1
			}
			ct := c.calledAt
			et := c.seenAt
			if et == nil {
				et = &ct
			}
			nodes = append(nodes, OrchNode{
				NodeID: c.callID, Seq: idx + 1, Label: lbl, Depth: 1,
				Kind: "agent_tool", Agent: ag, Role: clipRunes(role, 100),
				Task: clipRunes(task, 300), Prompt: prompt, Reply: clipRunes(outStr, textMax),
				Error: errTxt, Model: derefStr(c.model), Status: st, ToolUseID: c.callID,
				ReportCount: repCnt, CWD: derefStr(c.workdir), StartedAt: &ct, EndedAt: et,
			})
			events = append(events, OrchEvent{
				Seq: len(events) + 1, At: &ct, Kind: "spawn", NodeID: c.callID, NodeLabel: lbl,
				FromActor: "부모", ToActor: lbl, Role: clipRunes(role, 100), Status: st,
				Summary: fmt.Sprintf("%s (%s) 호출 — %s", lbl, role, clipRunes(task, 120)),
				Content: prompt, ToolUseID: c.callID,
			})
			if outStr != "" {
				events = append(events, OrchEvent{
					Seq: len(events) + 1, At: et, Kind: "report", NodeID: c.callID, NodeLabel: lbl,
					FromActor: lbl, ToActor: "부모", Role: clipRunes(role, 100), Status: st,
					Summary: fmt.Sprintf("%s (%s) 작업 보고", lbl, role),
					Content: clipRunes(outStr, textMax), ToolUseID: c.callID,
				})
			}
		}
		firstAlias := derefStr(calls[0].keyAlias)
		sessAgent := firstAlias
		if sessAgent == "" {
			sessAgent = "codex"
		}
		titleAlias := firstAlias
		if titleAlias == "" {
			titleAlias = "에이전트"
		}
		st0 := calls[0].calledAt
		lastCall := calls[len(calls)-1]
		enLast := lastCall.seenAt
		if enLast == nil {
			t := lastCall.calledAt
			enLast = &t
		}
		bundle := &OrchBundle{
			Session: OrchSession{
				SessionID: sid, Source: "litellm", Agent: sessAgent,
				ParentModel: derefStr(calls[0].model),
				Title:       fmt.Sprintf("%s 하위 에이전트 호출 — %s", titleAlias, clipRunes(nodes[0].Task, 120)),
				CWD:         derefStr(calls[0].workdir), StartedAt: &st0, EndedAt: enLast,
				Status: "completed", NodeCount: len(nodes), EventCount: len(events),
			},
			Nodes: nodes, Events: events,
		}
		if err := o.upsertBundle(ctx, conn, bundle); err == nil {
			changed++
		}
	}
	o.sig["litellm:agent"] = sigStr
	return changed
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// RunOnce runs all orchestration index sources once.
func (o *OrchIndexer) RunOnce(ctx context.Context) int {
	c1 := o.indexClaudeAndACP(ctx)
	c2 := o.indexHermes(ctx)
	c3 := o.indexLitellmAgentCalls(ctx)
	total := c1 + c2 + c3
	o.setStats(map[string]any{
		"ok":      true,
		"changed": total,
		"tracked": len(o.sig),
		"at":      time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00"),
	})
	return total
}

// Start launches the orchestration background indexing loop.
func (o *OrchIndexer) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	o.cancelMu.Lock()
	o.cancel = cancel
	o.cancelMu.Unlock()

	go func() {
		for {
			o.RunOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(o.interval):
			}
		}
	}()
}

// Stop halts the orchestration background indexing loop.
func (o *OrchIndexer) Stop() {
	o.cancelMu.Lock()
	c := o.cancel
	o.cancelMu.Unlock()
	if c != nil {
		c()
	}
}
