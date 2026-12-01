-- 10단계: Orca Router 모델 카탈로그 캐시
--
-- Orca Router 공개 모델 목록(GET /v1/models)을 DB에 캐시해 2단계 선택기(제공사 → 모델)와
-- 모델 교체·별칭 추가 검증에 사용한다. 네트워크 장애 시 기존 캐시를 stale 상태로 반환한다.
--
-- 되돌림(필요할 때 수동 실행):
--   DROP TABLE IF EXISTS console.orcarouter_catalog;
--   DELETE FROM console.schema_version WHERE version = 10;

CREATE TABLE IF NOT EXISTS console.orcarouter_catalog (
  full_id                text             PRIMARY KEY,
  provider               text             NOT NULL,
  model_slug             text             NOT NULL,
  display_name           text,
  context_length         int,
  max_completion_tokens  int,
  prompt_cost            double precision,
  completion_cost        double precision,
  prompt_per_million     double precision,
  completion_per_million double precision,
  is_free                boolean          NOT NULL DEFAULT false,
  raw                    jsonb            NOT NULL DEFAULT '{}'::jsonb,
  fetched_at             timestamptz      NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS orcarouter_catalog_provider_idx
  ON console.orcarouter_catalog (provider, model_slug);

INSERT INTO console.schema_version (version) VALUES (10) ON CONFLICT DO NOTHING;
