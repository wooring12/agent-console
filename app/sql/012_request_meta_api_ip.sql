-- 12단계: 요청 요약 메타에 호출자 IP · API 프로토콜 형태 · JSON 페이로드 형태 추가
--
-- 홈(#/home) 실시간 호출·최근 오류에서 TOAST 역압축 없이 API 형태와 호출자 IP를
-- 즉시 표시하기 위해 console.request_meta 에 경량 필드를 확장한다.
--
-- 되돌림(필요할 때 수동 실행):
--   ALTER TABLE console.request_meta
--     DROP COLUMN IF EXISTS requester_ip,
--     DROP COLUMN IF EXISTS api_format,
--     DROP COLUMN IF EXISTS payload_shape;
--   DELETE FROM console.schema_version WHERE version = 12;

ALTER TABLE console.request_meta
  ADD COLUMN IF NOT EXISTS requester_ip  text,
  ADD COLUMN IF NOT EXISTS api_format    text,
  ADD COLUMN IF NOT EXISTS payload_shape text;

-- 1) 비-TOAST 컬럼(requester_ip_address, call_type)으로 전체 행 즉시 백필
UPDATE console.request_meta rm
SET requester_ip = nullif(s.requester_ip_address, ''),
    api_format = CASE
      WHEN lower(coalesce(s.call_type, '')) LIKE '%responses%' THEN 'openai_responses'
      WHEN lower(coalesce(s.call_type, '')) LIKE '%anthropic%'
        OR lower(coalesce(s.call_type, '')) LIKE '%/messages%' THEN 'anthropic'
      WHEN lower(coalesce(s.call_type, '')) LIKE '%gemini%'
        OR lower(coalesce(s.call_type, '')) LIKE '%generate_content%'
        OR lower(coalesce(s.call_type, '')) LIKE '%generatecontent%' THEN 'gemini'
      WHEN lower(coalesce(s.call_type, '')) LIKE '%embedding%' THEN 'embedding'
      WHEN lower(coalesce(s.call_type, '')) IN ('/v1/models', '/models', '/model/info', 'models')
        OR lower(coalesce(s.call_type, '')) LIKE '%/models%' THEN 'models'
      WHEN lower(coalesce(s.call_type, '')) IN ('acompletion', 'completion', 'chat.completion', 'chat_completion')
        OR lower(coalesce(s.call_type, '')) LIKE '%chat/completions%' THEN 'openai_chat'
      ELSE 'other'
    END
FROM "LiteLLM_SpendLogs" s
WHERE rm.request_id = s.request_id
  AND (rm.api_format IS NULL OR rm.requester_ip IS NULL);

-- 2) JSON 페이로드 형태는 최근 2시간분만 경량 백필 (이후 신규 요청은 indexer가 10초마다 자동 적재)
UPDATE console.request_meta rm
SET payload_shape = CASE
      WHEN rm.api_format = 'models' THEN 'GET'
      ELSE (
        CASE
          WHEN s.proxy_server_request->'response_format'->>'type' = 'json_schema' THEN 'JSON Schema'
          WHEN s.proxy_server_request->'response_format'->>'type' = 'json_object' THEN 'JSON Object'
          WHEN s.proxy_server_request->>'stream' = 'true' THEN 'SSE'
          ELSE 'JSON'
        END
        || CASE
          WHEN jsonb_typeof(s.proxy_server_request->'tools') = 'array'
           AND jsonb_array_length(s.proxy_server_request->'tools') > 0 THEN '+Tools'
          ELSE ''
        END
      )
    END
FROM "LiteLLM_SpendLogs" s
WHERE rm.request_id = s.request_id
  AND rm.started_at >= now() - interval '2 hours'
  AND rm.payload_shape IS NULL;

INSERT INTO console.schema_version (version) VALUES (12) ON CONFLICT DO NOTHING;
