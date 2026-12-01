-- 5단계: ACP 부른 쪽 기록 (acpx 감싸기 ~/.config/ai/bin/acpx 가 남기는 ~/.acpx/callers/*.jsonl 을 색인)
--
-- acpx 세션 파일에는 누가 acpx를 불렀는지가 없다. 감싸기가 실행 1회마다 부른 쪽(사람·에이전트·스크립트)과
-- 이번 실행으로 바뀐 세션(record_id·last_request_id)을 남기고, 콘솔은 (host, record_id, request_id)로 턴과 잇는다.
-- 파생 색인이므로 지워도 다음 색인 때 다시 채워진다.
--
-- 되돌림: DROP TABLE console.acp_invocation; DELETE FROM console.schema_version WHERE version = 5;

CREATE TABLE IF NOT EXISTS console.acp_invocation (
  host            text        NOT NULL,                 -- acpx를 실행한 PC
  id              text        NOT NULL,                 -- 실행 1회 ID(감싸기가 만든 UUID)
  record_id       text        NOT NULL DEFAULT '',      -- 이번 실행으로 바뀐 세션(없으면 빈 값: 도움말·실패 등)
  request_id      text,                                 -- 그 세션의 마지막 턴 요청 ID → console.acp_turn.request_id
  started_at      timestamptz NOT NULL,
  ended_at        timestamptz,
  exit_code       int,
  caller_kind     text        NOT NULL,                 -- human·agent·script·unknown
  caller_name     text        NOT NULL,                 -- 사람=계정 이름, 에이전트=claude-code·codex·hermes·opencode·agy 등
  caller_session  text,                                 -- 부른 에이전트의 세션 ID(알 수 있을 때만, 예: Claude Code)
  caller_via      text,                                 -- 판정 근거: process:<pid>:<이름> · tty · process
  user_name       text,
  ssh_from        text,                                 -- SSH로 접속해 실행했으면 접속한 주소
  cwd             text,
  argv            jsonb,                                -- acpx 실행 인자(프롬프트 포함, 앞 40개)
  ancestry        jsonb,                                -- 부모 프로세스 사슬(앞 8개)
  indexed_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, id, record_id)
);
CREATE INDEX IF NOT EXISTS acp_invocation_turn ON console.acp_invocation (host, record_id, request_id);

INSERT INTO console.schema_version (version) VALUES (5) ON CONFLICT DO NOTHING;
