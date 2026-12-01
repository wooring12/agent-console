#!/bin/sh
# 포털 전용 DB 계정·스키마 생성(1회, 재실행 안전). LiteLLM DB 소유자(litellm)로 실행.
#  - console_app: LiteLLM 원본 테이블 읽기 전용 + console 스키마 소유(파생 데이터·감지 규칙·작업 이력)
set -eu
cd "$(dirname "$0")/.."
PW=$(grep '^CONSOLE_DB_PASSWORD=' .env | cut -d= -f2-)
docker exec -i llm-gateway-db-1 psql -v ON_ERROR_STOP=1 -U litellm -d litellm -v pw="$PW" <<'SQL'
SELECT format(CASE WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname='console_app')
              THEN 'ALTER ROLE console_app LOGIN PASSWORD %L' ELSE 'CREATE ROLE console_app LOGIN PASSWORD %L' END, :'pw') \gexec
ALTER ROLE console_app SET statement_timeout = '30s';
CREATE SCHEMA IF NOT EXISTS console AUTHORIZATION console_app;
GRANT USAGE ON SCHEMA public TO console_app;
-- 읽기 허용 범위: 요청 로그·키·팀·사용자·일별 집계(설정·모델 비밀값 테이블은 제외)
GRANT SELECT ON "LiteLLM_SpendLogs", "LiteLLM_VerificationToken", "LiteLLM_TeamTable",
  "LiteLLM_UserTable", "LiteLLM_TeamMembership", "LiteLLM_ErrorLogs",
  "LiteLLM_DailyUserSpend", "LiteLLM_DailyTeamSpend", "LiteLLM_DailyModelUsage",
  "LiteLLM_SpendLogToolIndex", "LiteLLM_ToolTable", "LiteLLM_AuditLog" TO console_app;
SQL
echo "setup ok"
