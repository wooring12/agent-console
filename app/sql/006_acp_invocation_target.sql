-- 6단계: acpx 실행 1회의 대상(에이전트·동작·프롬프트). 세션 파일을 남기지 않는 일회 실행(exec)도
-- "누가 누구를 불렀는지" 화면에 보이도록 감싸기가 읽은 실행 인자를 저장한다.
-- 되돌림: ALTER TABLE console.acp_invocation DROP COLUMN target_agent, DROP COLUMN action, DROP COLUMN prompt;
--         DELETE FROM console.schema_version WHERE version = 6;
ALTER TABLE console.acp_invocation
  ADD COLUMN IF NOT EXISTS target_agent text,     -- 불린 에이전트(claude·codex·opencode·hermes·agy 등)
  ADD COLUMN IF NOT EXISTS action       text,     -- prompt·exec·sessions-new·status 등
  ADD COLUMN IF NOT EXISTS prompt       text;     -- 프롬프트(앞 4000자)
CREATE INDEX IF NOT EXISTS acp_invocation_time ON console.acp_invocation (started_at DESC);
INSERT INTO console.schema_version (version) VALUES (6) ON CONFLICT DO NOTHING;
