-- 3단계: 세션 묶음 기준 보강, 누적 처리 건수 바로잡기, 기본 분류 기준 보완 (추가형 변경만)
--
-- 되돌림(필요할 때 수동 실행, 코드도 이전 판으로 되돌린 뒤):
--   DROP TABLE console.request_session;
--   UPDATE console.tool_category SET pattern = replace(pattern, 'run_command|run_commands|', 'run_command|')
--    WHERE category = 'shell' AND updated_by = 'system';
--   UPDATE console.tool_category SET pattern = replace(pattern, 'read_file|read_files|list_files|', 'read_file|')
--    WHERE category = 'read' AND updated_by = 'system';
--   DELETE FROM console.schema_version WHERE version = 3;
--   (tool_call.session_id는 전체 재색인으로 LiteLLM session_id 기준으로 돌아감)

-- 요청 → 에이전트 세션. LiteLLM은 세션 헤더가 없는 요청에 매번 새 session_id를 붙여서(중계기를 거친 Codex 요청 등)
-- 한 작업이 요청 수만큼의 세션으로 쪼개진다. 요청 본문에 에이전트가 실어 보낸 세션 식별자가 LiteLLM session_id와
-- 다를 때만 여기에 기록하고, 조회 시 coalesce(이 표의 session_id, LiteLLM session_id)로 묶는다.
-- 파생 데이터(재색인 대상). LiteLLM 표를 참조하는 외래 키·뷰는 두지 않는다(LiteLLM 스키마 변경을 막지 않도록).
CREATE TABLE IF NOT EXISTS console.request_session (
  request_id          text        PRIMARY KEY,            -- "LiteLLM_SpendLogs".request_id
  session_id          text        NOT NULL,               -- 에이전트가 보낸 세션 식별자(묶음 기준)
  source              text        NOT NULL,               -- 식별자 출처: client_metadata.session_id, metadata.user_id, header.session-id ...
  litellm_session_id  text,                               -- LiteLLM이 붙인 원래 session_id
  started_at          timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS request_session_session_idx ON console.request_session (session_id, started_at);

-- 기존 요청의 세션 묶음 채우기와 누적 처리 건수 바로잡기(이전 판은 10초마다 재확인 구간의 같은 요청을 다시 더해
-- 실제 로그 수보다 수백 배 컸음)는 색인기가 기동 때 한 번 수행한다(indexer.REINDEX_VERSION, indexer_state 'reindex' 행).

-- 기본 분류 기준 보완: 실제 수집된 도구 이름 중 '기타'로 빠지던 것(run_commands, read_files).
-- 화면에서 고친 기준은 건드리지 않도록 기본값 그대로(updated_by = 'system')인 행만 바꾼다.
UPDATE console.tool_category
   SET pattern = '(exec_command|shell|local_shell|Bash|bash|run_command|run_commands|execute_command|run_terminal_cmd|write_stdin|BashOutput|KillShell|terminal.*)',
       updated_at = now()
 WHERE updated_by = 'system'
   AND pattern = '(exec_command|shell|local_shell|Bash|bash|run_command|execute_command|run_terminal_cmd|write_stdin|BashOutput|KillShell|terminal.*)';
UPDATE console.tool_category
   SET pattern = '(read_file|read_files|list_files|Read|view|view_image|list_dir|LS|NotebookRead|open_file)',
       updated_at = now()
 WHERE updated_by = 'system'
   AND pattern = '(read_file|Read|view|view_image|list_dir|LS|NotebookRead|open_file)';

INSERT INTO console.schema_version (version) VALUES (3) ON CONFLICT DO NOTHING;
