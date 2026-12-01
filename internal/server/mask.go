package server

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/jackc/pgx/v5/pgtype"
)

var secretKeys = map[string]bool{
	"authorization":         true,
	"proxy-authorization":   true,
	"cookie":                true,
	"set-cookie":            true,
	"x-api-key":             true,
	"api-key":               true,
	"api_key":               true,
	"x-goog-api-key":        true,
	"x-litellm-api-key":     true,
	"aws_secret_access_key": true,
	"client_secret":         true,
	"password":              true,
	"master_key":            true,
	"litellm_master_key":    true,
	"anthropic-api-key":     true,
}

var (
	secretInTextRe = regexp2.MustCompile(
		`\bsk-[A-Za-z0-9_\-]{20,}`+
			`|(?<=[Bb]earer )[A-Za-z0-9_\-.=+/]{16,}`+
			`|(?<=[Bb]asic )[A-Za-z0-9+/=]{12,}`+
			`|\b(?:ghp|gho|ghs|github_pat)_[A-Za-z0-9_]{20,}`+
			`|\bAKIA[0-9A-Z]{16}\b`+
			`|\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`+
			`|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`,
		0,
	)

	secretKVRe = regexp2.MustCompile(
		`(\b(?:TOKEN|SECRET|PASSWORD|PASSWD|API_KEY|CREDENTIAL|MASTER_KEY)\s*[:=]\s*["']?)([A-Za-z0-9_\-.+/=]{16,})`,
		regexp2.IgnoreCase,
	)

	sensitiveCmdRe = regexp2.MustCompile(
		`(?:\.config/[^/\s]+/(?:token|secret|\.env|cred|key|totp|auth)|`+
			`\b(?:gatekeeper|a2a-bridge|gitea|wooring-drop|llm-gateway|harness-mcp|agent-console)/[^\s]*(?:token|secret|\.env|cred|key|ini)|`+
			`admin\.cred|totp\.secret|portal-sso\.key|app\.ini|\b(?:cat|head|tail|sed|awk|less|more|grep)\b[^\n]*(?:/token\b|\.env\b|secret|passwd))`,
		regexp2.IgnoreCase,
	)
)

const redactedOutputText = "[민감 경로/토큰 조회 출력 가림]"

func firstRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// RedactToolRow hides output of commands reading sensitive local token/secret paths.
func RedactToolRow(row map[string]any) map[string]any {
	if row == nil {
		return nil
	}
	cmd := strOf(row["command"])
	args := strOf(row["arguments_raw"])
	m1, _ := sensitiveCmdRe.MatchString(cmd)
	m2, _ := sensitiveCmdRe.MatchString(args)
	if m1 || m2 {
		cp := cloneMap(row)
		if isNonEmpty(cp["output_preview"]) {
			cp["output_preview"] = redactedOutputText
		}
		if isNonEmpty(cp["output"]) {
			cp["output"] = redactedOutputText
		}
		return cp
	}
	return row
}

// MaskText masks bearer tokens, API keys, JWTs, and private keys embedded inside strings.
func MaskText(s string) string {
	out, err := secretInTextRe.ReplaceFunc(s, func(m regexp2.Match) string {
		val := m.String()
		rlen := utf8.RuneCountInString(val)
		return fmt.Sprintf("%s…[가림 %d자]", firstRunes(val, 5), rlen)
	}, -1, -1)
	if err == nil {
		s = out
	}
	out2, err := secretKVRe.ReplaceFunc(s, func(m regexp2.Match) string {
		g1 := m.GroupByNumber(1).String()
		g2 := m.GroupByNumber(2).String()
		rlen := utf8.RuneCountInString(g2)
		return fmt.Sprintf("%s[가림 %d자]", g1, rlen)
	}, -1, -1)
	if err == nil {
		s = out2
	}
	return s
}

func isEmptyVal(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Ptr && rv.IsNil() {
		return true
	}
	if (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map) && rv.Len() == 0 {
		return true
	}
	return false
}

// Mask redacts secret fields, sk-* keys, embedded credentials, and normalizes timestamps/numbers for JSON.
func Mask(v any, key string) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil
		}
		return Mask(rv.Elem().Interface(), key)
	}

	if key != "" && secretKeys[strings.ToLower(key)] && !isEmptyVal(v) {
		s := strOf(v)
		rlen := utf8.RuneCountInString(s)
		if rlen <= 12 {
			return fmt.Sprintf("[가림 %d자]", rlen)
		}
		return fmt.Sprintf("%s…[가림 %d자]", firstRunes(s, 6), rlen)
	}

	switch x := v.(type) {
	case string:
		rlen := utf8.RuneCountInString(x)
		if strings.HasPrefix(x, "sk-") && rlen >= 20 && !strings.Contains(x, "...") {
			return fmt.Sprintf("%s…[가림 %d자]", firstRunes(x, 5), rlen)
		}
		if rlen >= 20 {
			return MaskText(x)
		}
		return x
	case time.Time:
		return x.UTC().Format("2006-01-02T15:04:05.999999+00:00")
	case pgtype.Numeric:
		return normalizeNumeric(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		return x
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = Mask(val, k)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Mask(val, "")
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Mask(val, "")
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Mask(val, "")
		}
		return out
	default:
		if rv.Kind() == reflect.Slice {
			if rv.IsNil() {
				return nil
			}
			out := make([]any, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				out[i] = Mask(rv.Index(i).Interface(), "")
			}
			return out
		}
		if rv.Kind() == reflect.Map {
			if rv.IsNil() {
				return nil
			}
			out := make(map[string]any, rv.Len())
			iter := rv.MapRange()
			for iter.Next() {
				k := fmt.Sprint(iter.Key().Interface())
				out[k] = Mask(iter.Value().Interface(), k)
			}
			return out
		}
		return v
	}
}

// Jsonable returns a masked, JSON-safe copy of v.
func Jsonable(v any) any {
	return Mask(v, "")
}

// StripAPIKey recursively removes "api_key" entries before writing audit logs.
func StripAPIKey(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if strings.ToLower(k) == "api_key" {
				continue
			}
			out[k] = StripAPIKey(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = StripAPIKey(val)
		}
		return out
	default:
		return v
	}
}

func strOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func isNonEmpty(v any) bool {
	return !isEmptyVal(v)
}

func normalizeNumeric(n pgtype.Numeric) any {
	if !n.Valid || n.NaN || n.InfinityModifier != pgtype.Finite {
		return nil
	}
	if n.Exp == 0 && n.Int != nil && n.Int.IsInt64() {
		return n.Int.Int64()
	}
	fv, err := n.Float64Value()
	if err != nil || !fv.Valid || math.IsNaN(fv.Float64) || math.IsInf(fv.Float64, 0) {
		return nil
	}
	return fv.Float64
}

func formatFloatClean(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}
