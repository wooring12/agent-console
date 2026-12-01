-- console 스키마: LiteLLM 원본(public."LiteLLM_SpendLogs")에서 파생한 도구 호출 색인 + 포털 자체 데이터
-- 파생 테이블(tool_call, tool_output)은 언제든 삭제 후 재색인 가능(원본은 LiteLLM 로그)

CREATE TABLE IF NOT EXISTS console.schema_version (
  version    int PRIMARY KEY,
  applied_at timestamptz NOT NULL DEFAULT now()
);

-- 모델이 요청한 도구 호출 1건 = 1행. (fmt, call_id)로 중복 제거(에이전트가 매 요청에 이력을 다시 보내기 때문)
CREATE TABLE IF NOT EXISTS console.tool_call (
  fmt            text        NOT NULL,              -- responses | chat | anthropic | gemini
  call_id        text        NOT NULL,
  origin         text        NOT NULL,              -- response(응답에서 확인) | history(다음 요청 이력에서만 확인)
  request_id     text        NOT NULL,              -- 호출이 확인된 LiteLLM 요청
  session_id     text,
  called_at      timestamptz NOT NULL,
  key_hash       text,
  key_alias      text,
  model          text,
  tool_type      text,                              -- function_call, custom_tool_call, tool_use ...
  tool_name      text        NOT NULL,
  arguments_raw  text,
  command        text,                              -- 대표 명령(cmd/command/input 요약)
  workdir        text,
  truncated      boolean     NOT NULL DEFAULT false,-- LiteLLM DB 저장 시 잘림 여부
  risk_level     text,                              -- high | medium | low | NULL
  risk_rules     int[],
  indexed_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (fmt, call_id)
);
CREATE INDEX IF NOT EXISTS tool_call_session_idx ON console.tool_call (session_id, called_at);
CREATE INDEX IF NOT EXISTS tool_call_time_idx    ON console.tool_call (called_at DESC);
CREATE INDEX IF NOT EXISTS tool_call_request_idx ON console.tool_call (request_id);
CREATE INDEX IF NOT EXISTS tool_call_risk_idx    ON console.tool_call (risk_level) WHERE risk_level IS NOT NULL;

-- 도구 실행 결과(다음 요청 입력에 실려 온 것). 처음 나타난 요청 기준 1건
CREATE TABLE IF NOT EXISTS console.tool_output (
  fmt         text        NOT NULL,
  call_id     text        NOT NULL,
  request_id  text        NOT NULL,
  seen_at     timestamptz NOT NULL,
  output      text,
  is_error    boolean,
  exit_code   int,
  truncated   boolean     NOT NULL DEFAULT false,
  PRIMARY KEY (fmt, call_id)
);

-- 위험 명령 감지 규칙 (이 파일은 schema_version 1이 없을 때 1회만 실행 → 기본 규칙도 1회만 들어감)
-- 위험 명령 감지 규칙(바뀔 수 있는 업무값 → 데이터로 관리)
CREATE TABLE IF NOT EXISTS console.risk_rule (
  id          serial      PRIMARY KEY,
  name        text        NOT NULL,
  pattern     text        NOT NULL,                 -- 정규식(Python re, 대소문자 무시, 명령·인자에 적용)
  severity    text        NOT NULL CHECK (severity IN ('high','medium','low')),
  enabled     boolean     NOT NULL DEFAULT true,
  note        text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  created_by  text        NOT NULL,
  updated_at  timestamptz NOT NULL DEFAULT now(),
  updated_by  text        NOT NULL
);

-- 포털에서 실행한 변경 작업 이력(키·팀·규칙)
CREATE TABLE IF NOT EXISTS console.audit_log (
  id           bigserial   PRIMARY KEY,
  at           timestamptz NOT NULL DEFAULT now(),
  actor        text        NOT NULL,
  action       text        NOT NULL,
  target_type  text,
  target_id    text,
  request      jsonb,
  result       jsonb,
  ok           boolean     NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_log_at_idx ON console.audit_log (at DESC);

-- 색인 진행 상태
CREATE TABLE IF NOT EXISTS console.indexer_state (
  name          text PRIMARY KEY,
  watermark     timestamptz,
  last_run_at   timestamptz,
  last_rows     int,
  total_rows    bigint NOT NULL DEFAULT 0,
  last_error    text
);

INSERT INTO console.risk_rule (name, pattern, severity, note, created_by, updated_by) VALUES
 ('강제 삭제', '\brm\s+(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|--recursive|--force)', 'high', 'rm -rf 계열', 'system', 'system'),
 ('관리자 권한', '(^|[;&|]\s*|\s)sudo\s', 'high', NULL, 'system', 'system'),
 ('원격 스크립트 실행', '(curl|wget)[^|]*\|\s*(sudo\s+)?(ba|z)?sh', 'high', 'curl | sh', 'system', 'system'),
 ('디스크 직접 쓰기', '\b(mkfs|dd\s+if=|fdisk|parted)\b', 'high', NULL, 'system', 'system'),
 ('Git 강제 변경', 'git\s+(push\s+.*(-f|--force)|reset\s+--hard|clean\s+-[a-z]*f)', 'medium', NULL, 'system', 'system'),
 ('DB 삭제 구문', '\b(drop\s+(table|database|schema)|truncate\s+table)\b', 'medium', NULL, 'system', 'system'),
 ('비밀값 파일 접근', '(\.env\b|id_rsa|id_ed25519|\.ssh/|credentials|\.pem\b|secret)', 'medium', NULL, 'system', 'system'),
 ('권한 변경', '\b(chmod\s+(-R\s+)?777|chown\s+-R)\b', 'low', NULL, 'system', 'system'),
 ('서비스·컨테이너 제어', '\b(systemctl\s+(stop|restart|disable)|docker\s+(rm|stop|kill|compose\s+down))\b', 'low', NULL, 'system', 'system');


INSERT INTO console.schema_version (version) VALUES (1) ON CONFLICT DO NOTHING;
