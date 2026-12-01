-- 4단계: ACP 세션 기록 (acpx가 남기는 ~/.acpx/sessions/*.json + *.stream*.ndjson 파일을 색인)
--
-- 원천은 각 PC의 acpx 세션 파일이고, 이 표들은 그 파생 색인이다(지워도 다음 색인 때 다시 채워짐).
-- 다른 PC를 붙일 때를 위해 host를 키에 포함한다.
--
-- 되돌림(필요할 때 수동 실행, 코드도 이전 판으로 되돌린 뒤):
--   DROP TABLE console.acp_turn; DROP TABLE console.acp_session;
--   DELETE FROM console.schema_version WHERE version = 4;

CREATE TABLE IF NOT EXISTS console.acp_session (
  host            text        NOT NULL,                 -- 세션 파일이 있는 PC(ACP_HOST)
  record_id       text        NOT NULL,                 -- acpx_record_id(파일 이름)
  acp_session_id  text,                                 -- 에이전트 쪽 ACP 세션 ID
  agent           text        NOT NULL,                 -- 판정한 에이전트: claude·codex·agy·gemini·기타(명령 첫 단어)
  agent_command   text        NOT NULL,                 -- acpx가 띄운 어댑터 실행 명령
  name            text,                                 -- acpx sessions new --name 값(없으면 기본 세션)
  title           text,
  cwd             text,
  model           text,                                 -- acpx.current_model_id
  created_at      timestamptz,
  last_used_at    timestamptz,
  last_prompt_at  timestamptz,
  closed          boolean     NOT NULL DEFAULT false,
  closed_at       timestamptz,
  last_exit_code  int,
  turns           int         NOT NULL DEFAULT 0,
  file_mtime      timestamptz NOT NULL,                 -- 색인 당시 파일 수정 시각(변경 감지)
  indexed_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, record_id)
);
CREATE INDEX IF NOT EXISTS acp_session_last_used ON console.acp_session (last_used_at DESC);

-- 턴 = 프롬프트 한 번과 그 응답. 세션 파일에는 턴별 시각이 없어서
-- started_at·ended_at은 "마지막 턴은 세션 기록 시각, 그 밖에는 색인기가 처음 본 시각"으로 채운다(observed=true면 관측값).
CREATE TABLE IF NOT EXISTS console.acp_turn (
  host          text        NOT NULL,
  record_id     text        NOT NULL,
  request_id    text        NOT NULL,                   -- acpx 턴 요청 ID(journal turn_started.request_id)
  seq           int         NOT NULL,                   -- 세션 안 순번(1부터)
  prompt        text,                                   -- 사용자 프롬프트(앞 4000자)
  reply         text,                                   -- 에이전트 응답 글(앞 4000자)
  status        text        NOT NULL,                   -- running·completed·failed·cancelled 등 acpx 결과값
  stop_reason   text,
  error         text,
  tool_calls    int         NOT NULL DEFAULT 0,
  tools         text[],                                 -- 이 턴에서 쓴 도구 이름(중복 제거, 순서 유지)
  model         text,                                   -- 응답한 모델(어댑터가 알려 준 값, 예: _claude/model)
  tokens        bigint,                                 -- 턴 전체 토큰(turn_result 또는 prompt 결과의 usage)
  started_at    timestamptz,
  ended_at      timestamptz,
  observed      boolean     NOT NULL DEFAULT false,
  first_seen_at timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, record_id, request_id),
  FOREIGN KEY (host, record_id) REFERENCES console.acp_session (host, record_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS acp_turn_time ON console.acp_turn ((coalesce(started_at, first_seen_at)) DESC);

INSERT INTO console.schema_version (version) VALUES (4) ON CONFLICT DO NOTHING;
