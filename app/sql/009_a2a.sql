-- 9단계: A2A 브리지 기록 (외부·내부 에이전트가 HTTP(JSON-RPC)로 넘긴 작업)
--
-- 원천은 A2A 브리지(a2a-bridge, 127.0.0.1:4600)가 직접 쓰는 표다. ACP(acpx)·오케스트레이션 색인과 달리
-- 파일 색인이 아니라 브리지가 요청을 받을 때 그 자리에서 적재한다 — 브리지는 모델을 직접 호출하지 않고
-- 각 에이전트 CLI(claude/codex/agy/opencode/hermes)를 subprocess로 띄우므로, 게이트웨이(SpendLogs)에
-- 남지 않는 구독 로그인 트래픽까지 여기서 통합 가시화한다(billing_route = gateway | subscription).
--
-- 되돌림(필요할 때 수동 실행, 브리지를 먼저 내린 뒤):
--   DROP TABLE console.a2a_turn; DROP TABLE console.a2a_task;
--   DELETE FROM console.schema_version WHERE version = 9;

CREATE TABLE IF NOT EXISTS console.a2a_task (
  host           text        NOT NULL,                    -- 브리지가 도는 PC(A2A_HOST)
  task_id        text        NOT NULL,                    -- A2A task id(UUID)
  context_id     text,                                    -- 같은 대화 문맥(여러 task 묶음)
  agent          text        NOT NULL,                    -- claude·codex·agy·opencode·hermes
  skill          text,                                    -- 요청한 스킬/용도(없으면 NULL)
  prompt         text,                                    -- 첫 메시지(앞 4000자)
  cwd            text,                                    -- 작업 폴더
  billing_route  text        NOT NULL DEFAULT 'subscription', -- gateway(게이트웨이 과금) | subscription(구독 로그인)
  model          text,                                    -- 요청 모델(있을 때)
  status         text        NOT NULL DEFAULT 'submitted',-- submitted·working·completed·failed·canceled
  caller         text,                                    -- 호출자 표기(클라이언트 이름·IP)
  created_at     timestamptz NOT NULL DEFAULT now(),
  started_at     timestamptz,
  ended_at       timestamptz,
  duration_ms    int,
  exit_code      int,
  steps          int,                                     -- 에이전트가 보고한 스텝 수(있을 때)
  tokens         bigint,
  output         text,                                    -- 최종 응답(앞 4000자)
  error          text,
  PRIMARY KEY (host, task_id)
);
CREATE INDEX IF NOT EXISTS a2a_task_created ON console.a2a_task (created_at DESC);
CREATE INDEX IF NOT EXISTS a2a_task_agent ON console.a2a_task (agent, created_at DESC);
CREATE INDEX IF NOT EXISTS a2a_task_status ON console.a2a_task (status);

-- 턴/이벤트 = 요청·출력·상태 변화 기록(브리지가 남기는 순서대로)
CREATE TABLE IF NOT EXISTS console.a2a_turn (
  host        text        NOT NULL,
  task_id     text        NOT NULL,
  seq         int         NOT NULL,
  ts          timestamptz NOT NULL DEFAULT now(),
  kind        text        NOT NULL,                       -- prompt·tool·output·error·status
  text        text,
  PRIMARY KEY (host, task_id, seq)
);

INSERT INTO console.schema_version (version) VALUES (9) ON CONFLICT DO NOTHING;
