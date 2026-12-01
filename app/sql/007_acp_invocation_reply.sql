-- 7단계: acpx 실행 1회의 답장(부른 쪽이 받은 표준 출력)·토큰·오류. 일회 실행(exec)은 세션 파일이 없어
-- 답장이 여기에만 남는다. 감싸기는 출력이 단말이 아닐 때(에이전트·스크립트가 받을 때)만 복사한다.
-- 되돌림: ALTER TABLE console.acp_invocation DROP COLUMN reply, DROP COLUMN tokens, DROP COLUMN error;
--         DELETE FROM console.schema_version WHERE version = 7;
ALTER TABLE console.acp_invocation
  ADD COLUMN IF NOT EXISTS reply  text,     -- 답장(앞 4000자)
  ADD COLUMN IF NOT EXISTS tokens bigint,
  ADD COLUMN IF NOT EXISTS error  text;
INSERT INTO console.schema_version (version) VALUES (7) ON CONFLICT DO NOTHING;
