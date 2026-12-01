-- 8단계: 에이전트 오케스트레이션 모니터링 (Claude 하위 에이전트·ACP 연쇄·Hermes 위임·LiteLLM 에이전트 호출 통합 색인)
--
-- 원천은 각 PC의 ~/.claude/projects/*/*/subagents/, ~/.acpx/{sessions,callers}, ~/.hermes/state.db, LiteLLM 로그이며
-- 이 표들은 파생 색인이다(지워도 다음 색인 때 다시 채워짐).
--
-- 되돌림(필요할 때 수동 실행, 코드도 이전 판으로 되돌린 뒤):
--   DROP TABLE console.orch_event; DROP TABLE console.orch_node; DROP TABLE console.orch_session;
--   DELETE FROM console.schema_version WHERE version = 8;

CREATE TABLE IF NOT EXISTS console.orch_session (
  host          text        NOT NULL,
  session_id    text        NOT NULL,                 -- 부모 오케스트레이션 세션 ID
  source        text        NOT NULL,                 -- claude·acp·hermes·litellm
  agent         text        NOT NULL,                 -- 부모 에이전트: claude-code·codex·hermes·agy 등
  parent_model  text,                                 -- 부모 에이전트가 사용한 대표 모델
  title         text,                                 -- 부모 세션 첫 사용자 지시 또는 제목
  cwd           text,                                 -- 작업 폴더
  started_at    timestamptz,
  ended_at      timestamptz,
  status        text        NOT NULL DEFAULT 'completed', -- running·completed·failed
  node_count    int         NOT NULL DEFAULT 0,       -- 하위 에이전트(ch1..chN + ACP exec) 수
  event_count   int         NOT NULL DEFAULT 0,       -- 중간/최종 보고·추가 지시·ACP 위임 이벤트 수
  tool_calls    int         NOT NULL DEFAULT 0,       -- 하위 에이전트 도구 호출 합계
  tokens        bigint      NOT NULL DEFAULT 0,       -- 하위 에이전트 토큰 합계
  file_mtime    timestamptz NOT NULL DEFAULT now(),
  indexed_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, session_id)
);
CREATE INDEX IF NOT EXISTS orch_session_ended ON console.orch_session ((coalesce(ended_at, started_at)) DESC);

CREATE TABLE IF NOT EXISTS console.orch_node (
  host            text        NOT NULL,
  session_id      text        NOT NULL,
  node_id         text        NOT NULL,               -- 하위 에이전트 ID(agentId·acp ID·delegation ID·call_id)
  seq             int         NOT NULL,               -- 세션 안 순번(1부터 → ch1, ch2, ...)
  label           text        NOT NULL,               -- 화면 표시 별칭(ch1, ch2, ...)
  parent_node_id  text,                               -- 중첩 위임(depth>=2 또는 ch4 아래 ACP exec)일 때 부모 node_id
  depth           int         NOT NULL DEFAULT 1,     -- 1=직속 자식, 2+=자식의 자식(fork·ACP exec)
  kind            text        NOT NULL,               -- subagent·fork·acp_exec·acp_session·delegation·agent_tool
  agent           text        NOT NULL,               -- 실행 에이전트: claude·codex·hermes·opencode·agy 등
  role            text        NOT NULL,               -- 역할(agentType: general-purpose·fork·Explore·Plan·web-fetch·codex-acp 등)
  task            text,                               -- 맡은 과제 요약(description)
  prompt          text,                               -- 초기 부여된 프롬프트(앞 4000자)
  reply           text,                               -- 최종 완료 보고/답장(앞 4000자)
  error           text,                               -- 실패·한도 초과 오류 메시지
  model           text,                               -- 하위 에이전트 실행 모델
  status          text        NOT NULL DEFAULT 'completed', -- running·completed·failed
  tool_use_id     text,                               -- 부모가 이 자식을 부른 tool_use_id
  tool_calls      int         NOT NULL DEFAULT 0,     -- 이 하위 에이전트가 실행한 도구 호출 수
  tools           text[],                             -- 사용한 도구 이름 목록(순서 유지·중복 제거)
  tokens          bigint,
  report_count    int         NOT NULL DEFAULT 0,     -- 부모에게 보낸 중간/최종 보고 횟수
  instruct_count  int         NOT NULL DEFAULT 0,     -- 부모로부터 받은 추가 Role/Task 지시(SendMessage) 횟수
  cwd             text,
  transcript_path text,                               -- TUI 원문 파일 경로(컨테이너 내부 경로)
  started_at      timestamptz,
  ended_at        timestamptz,
  PRIMARY KEY (host, session_id, node_id),
  FOREIGN KEY (host, session_id) REFERENCES console.orch_session (host, session_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS orch_node_session_seq ON console.orch_node (host, session_id, seq);

CREATE TABLE IF NOT EXISTS console.orch_event (
  host        text        NOT NULL,
  session_id  text        NOT NULL,
  seq         int         NOT NULL,                   -- 세션 안 시간순 번호(1부터)
  at          timestamptz,
  kind        text        NOT NULL,                   -- spawn(생성)·report(작업 보고)·instruct(추가 Role/Task 지시)·acp_call(ACP 요청)·acp_reply(ACP 답장)
  node_id     text,                                   -- 관련 하위 에이전트 node_id
  node_label  text,                                   -- ch1, ch2, ...
  from_actor  text        NOT NULL,                   -- 보낸 쪽(부모·ch1·ch4 등)
  to_actor    text        NOT NULL,                   -- 받는 쪽(ch1·부모·codex 등)
  role        text,                                   -- 부여·변경된 역할 또는 상태
  status      text,                                   -- running·completed·failed
  summary     text,                                   -- 한 줄 제목(예: ch1 작업 보고, ch4 추가 지시)
  content     text,                                   -- 보고 원문 또는 지시 본문(앞 4000자)
  tool_use_id text,
  PRIMARY KEY (host, session_id, seq),
  FOREIGN KEY (host, session_id) REFERENCES console.orch_session (host, session_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS orch_event_time ON console.orch_event (at DESC);

INSERT INTO console.schema_version (version) VALUES (8) ON CONFLICT DO NOTHING;
