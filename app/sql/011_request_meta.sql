-- 11단계: 요청 요약 메타 색인(console.request_meta)
--
-- LiteLLM_SpendLogs.metadata 는 평균 ~3.8KB로 대부분 TOAST 테이블에 저장된다.
-- 홈(/api/overview)·실시간 호출(/api/fallbacks/live) 집계마다 metadata 를 수만 건씩
-- 역압축하면 HDD 환경에서 수 초 이상 지연되므로, 집계에 필요한 경량 필드만 별도 색인한다.
--
-- 되돌림(필요할 때 수동 실행):
--   DROP TABLE IF EXISTS console.request_meta;
--   DELETE FROM console.schema_version WHERE version = 11;

CREATE TABLE IF NOT EXISTS console.request_meta (
  request_id           text PRIMARY KEY,
  started_at           timestamptz NOT NULL,
  key_alias            text,
  attempted_fallbacks  int NOT NULL DEFAULT 0,
  original_model_group text
);

CREATE INDEX IF NOT EXISTS request_meta_started_idx
  ON console.request_meta (started_at DESC);

INSERT INTO console.request_meta (request_id, started_at, key_alias, attempted_fallbacks, original_model_group)
SELECT request_id,
       "startTime" AT TIME ZONE 'UTC',
       metadata->>'user_api_key_alias',
       coalesce((metadata->>'attempted_fallbacks')::int, 0),
       metadata->>'original_model_group'
FROM "LiteLLM_SpendLogs"
ON CONFLICT (request_id) DO NOTHING;

INSERT INTO console.schema_version (version) VALUES (11) ON CONFLICT DO NOTHING;
