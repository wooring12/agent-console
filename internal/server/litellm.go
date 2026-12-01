package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

func (s *Server) litellmAPI(ctx context.Context, method, path string, body any) (int, any) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return http.StatusBadRequest, map[string]any{"error": err.Error()}
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.cfg.LiteLLMBase+path, bodyReader)
	if err != nil {
		return http.StatusBadGateway, map[string]any{"error": err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.LiteLLMAdminKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return http.StatusBadGateway, map[string]any{"error": err.Error()}
	}
	defer resp.Body.Close()

	rawBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return http.StatusBadGateway, map[string]any{"error": err.Error()}
	}
	rawStr := strings.TrimSpace(string(rawBytes))
	if rawStr == "" {
		return resp.StatusCode, map[string]any{}
	}
	var parsed any
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return resp.StatusCode, map[string]any{"error": string(rawBytes)}
	}
	return resp.StatusCode, parsed
}

func (s *Server) writeAudit(ctx context.Context, who, action, ttype string, tid *string, reqBody, resBody any, ok bool) error {
	reqJSON := mustMarshalJSON(Jsonable(reqBody))
	resJSON := mustMarshalJSON(Jsonable(resBody))
	return s.store.Exec(ctx,
		`INSERT INTO console.audit_log (actor, action, target_type, target_id, request, result, ok)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		who, action, ttype, tid, reqJSON, resJSON, ok,
	)
}

func mustMarshalJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func (s *Server) adminCall(ctx context.Context, r *http.Request, action, ttype string, tid *string, method, path string, body any) (any, *APIError) {
	who, apiErr := s.RequireAdmin(r)
	if apiErr != nil {
		return nil, apiErr
	}
	code, res := s.litellmAPI(ctx, method, path, body)
	ok := code >= 200 && code < 300

	effTID := tid
	if effTID == nil {
		if m, isMap := res.(map[string]any); isMap {
			if tok, isStr := m["token"].(string); isStr && tok != "" {
				effTID = &tok
			} else if teamID, isStr := m["team_id"].(string); isStr && teamID != "" {
				effTID = &teamID
			}
		}
	}

	if err := s.writeAudit(ctx, who, action, ttype, effTID, body, map[string]any{"status": code, "body": res}, ok); err != nil {
		log.Printf("audit 기록 실패: actor=%s action=%s target=%v status=%d err=%v", who, action, effTID, code, err)
	}
	if !ok {
		return nil, newAPIError(code, res)
	}
	return res, nil
}

func fmtTID(tid *string) string {
	if tid == nil {
		return ""
	}
	return fmt.Sprint(*tid)
}
