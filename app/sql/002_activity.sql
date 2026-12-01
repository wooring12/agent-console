-- 2단계: 에이전트 활동 분류(도구 호출 / 에이전트 호출), 셸 명령 분해, 설치·다운로드 추출, 모델 출처, 연결 점검
-- 파생 테이블(command_part, install_event)은 tool_call에서 다시 만들 수 있음(재색인 대상)

-- 도구 이름 → 분류. 바뀔 수 있는 업무값이라 데이터로 관리(우선순위 낮은 숫자부터 먼저 일치)
CREATE TABLE IF NOT EXISTS console.tool_category (
  id          serial      PRIMARY KEY,
  priority    int         NOT NULL DEFAULT 100,
  pattern     text        NOT NULL,                 -- 도구 이름 정규식(Python re, 대소문자 무시, 전체 일치)
  category    text        NOT NULL,                 -- shell | read | edit | search | web | plan | mcp | agent | other
  label       text        NOT NULL,                 -- 화면 표시 이름
  kind        text        NOT NULL CHECK (kind IN ('tool','agent')),  -- agent = 하위 에이전트 호출
  enabled     boolean     NOT NULL DEFAULT true,
  updated_at  timestamptz NOT NULL DEFAULT now(),
  updated_by  text        NOT NULL DEFAULT 'system'
);

INSERT INTO console.tool_category (priority, pattern, category, label, kind) VALUES
 (10, '(Agent|Task|spawn_agent|send_input|wait_agent|close_agent|resume_agent|SendMessage|delegate_.*|subagent.*|run_subagent)', 'agent', '에이전트 호출', 'agent'),
 (20, '(exec_command|shell|local_shell|Bash|bash|run_command|execute_command|run_terminal_cmd|write_stdin|BashOutput|KillShell|terminal.*)', 'shell', '셸 명령', 'tool'),
 (30, '(apply_patch|Edit|MultiEdit|Write|write_file|edit_file|create_file|str_replace.*|NotebookEdit|insert_.*)', 'edit', '파일 수정', 'tool'),
 (40, '(read_file|Read|view|view_image|list_dir|LS|NotebookRead|open_file)', 'read', '파일 읽기', 'tool'),
 (50, '(Grep|Glob|grep|glob|find_files|file_search|codebase_search|search_files|ToolSearch)', 'search', '검색', 'tool'),
 (60, '(web_search|WebSearch|WebFetch|web_fetch|fetch|browser.*|image_generation)', 'web', '웹', 'tool'),
 (70, '(update_plan|TodoWrite|todo.*|ExitPlanMode|EnterPlanMode)', 'plan', '계획·할 일', 'tool'),
 (80, '(mcp__.+|mcp\..+|.+\..+)', 'mcp', 'MCP 도구', 'tool');

ALTER TABLE console.tool_call ADD COLUMN IF NOT EXISTS category text;
ALTER TABLE console.tool_call ADD COLUMN IF NOT EXISTS kind text;
CREATE INDEX IF NOT EXISTS tool_call_category_idx ON console.tool_call (kind, category, called_at DESC);

-- 셸 명령 분해: 한 호출의 명령을 &&, ||, ;, |, 줄바꿈 기준 단계로 나눈 결과
CREATE TABLE IF NOT EXISTS console.command_part (
  fmt         text NOT NULL,
  call_id     text NOT NULL,
  seq         int  NOT NULL,
  program     text NOT NULL,                       -- 실행 파일 이름(경로·sudo·env 제거)
  subcommand  text,                                -- git status 의 status 등(하위 명령이 있는 도구만)
  segment     text NOT NULL,
  PRIMARY KEY (fmt, call_id, seq),
  FOREIGN KEY (fmt, call_id) REFERENCES console.tool_call (fmt, call_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS command_part_program_idx ON console.command_part (program, subcommand);

-- 설치·다운로드 추출(패키지 관리자 설치, 이미지 pull, 저장소 clone, 파일 다운로드)
CREATE TABLE IF NOT EXISTS console.install_event (
  fmt         text NOT NULL,
  call_id     text NOT NULL,
  seq         int  NOT NULL,                       -- command_part.seq
  item        int  NOT NULL,                       -- 한 단계 안 여러 패키지 순번
  manager     text NOT NULL,                       -- pip, npm, apt, docker, git, curl ...
  action      text NOT NULL,                       -- install | download | clone | pull | run(npx 등 즉시 실행)
  package     text NOT NULL,
  version     text,
  scope       text,                                -- global | user | project | system
  segment     text NOT NULL,
  PRIMARY KEY (fmt, call_id, seq, item),
  FOREIGN KEY (fmt, call_id) REFERENCES console.tool_call (fmt, call_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS install_event_pkg_idx ON console.install_event (manager, package);

-- 모델 출처(어댑터) 목록: LiteLLM 모델을 공급 경로별로 묶는 기준
CREATE TABLE IF NOT EXISTS console.model_source (
  id              text PRIMARY KEY,
  sort            int  NOT NULL DEFAULT 100,
  name            text NOT NULL,
  kind            text NOT NULL CHECK (kind IN ('cloud_api','router','onprem','virtual')),
  match_provider  text,                            -- litellm_provider 일치(정규식)
  match_api_base  text,                            -- api_base 일치(정규식)
  credential_ref  text,                            -- 인증값 보관 위치(값 자체는 저장 안 함)
  route_desc      text,                            -- 연결 경로 설명
  note            text,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  updated_by      text NOT NULL DEFAULT 'system'
);
INSERT INTO console.model_source (id, sort, name, kind, match_provider, match_api_base, credential_ref, route_desc, note) VALUES
 ('claude-api',     10, 'Claude API',               'cloud_api', '^anthropic$',  NULL,             '게이트웨이 .env ANTHROPIC_API_KEY',    'LiteLLM → api.anthropic.com',                 'Anthropic 직결'),
 ('google-gemini',  20, 'Google Gemini API',        'cloud_api', '^gemini$',     NULL,             '게이트웨이 .env GEMINI_API_KEY',       'LiteLLM → generativelanguage.googleapis.com', 'Gemini 4 / 3.x · Gemma 4 · 임베딩'),
 ('orca-router',    30, 'Orca Router',              'router',    NULL,           'orcarouter\.ai', '게이트웨이 .env ORCAROUTER_API_KEY',   'LiteLLM → api.orcarouter.ai/v1 (OpenAI 호환)', '무료·유료 모델 라우터'),
 ('openrouter',     35, 'OpenRouter',               'router',    '^openrouter$', NULL,             '게이트웨이 .env OPENROUTER_API_KEY',   'LiteLLM → openrouter.ai/api/v1',              '다중 모델 라우터'),
 ('openai-api',     40, 'OpenAI API',               'cloud_api', '^openai$',     NULL,             '게이트웨이 .env OPENAI_API_KEY',       'LiteLLM → api.openai.com/v1',                 'OpenAI 직결 (GPT / o-시리즈)'),
 ('xai-api',        50, 'xAI (Grok)',               'cloud_api', '^xai$',        NULL,             '게이트웨이 .env XAI_API_KEY',          'LiteLLM → api.x.ai/v1',                       'xAI Grok 직결'),
 ('deepseek-api',   55, 'DeepSeek API',             'cloud_api', '^deepseek$',   NULL,             '게이트웨이 .env DEEPSEEK_API_KEY',     'LiteLLM → api.deepseek.com',                  'DeepSeek 직결'),
 ('mistral-api',    60, 'Mistral API',              'cloud_api', '^mistral$',    NULL,             '게이트웨이 .env MISTRAL_API_KEY',      'LiteLLM → api.mistral.ai',                    'Mistral 직결'),
 ('groq-api',       65, 'Groq API',                 'cloud_api', '^groq$',       NULL,             '게이트웨이 .env GROQ_API_KEY',         'LiteLLM → api.groq.com/openai/v1',            '초고속 LPU 추론'),
 ('together-api',   70, 'Together AI',              'router',    '^together_ai$',NULL,             '게이트웨이 .env TOGETHERAI_API_KEY',   'LiteLLM → api.together.xyz/v1',               '오픈소스 모델 호스팅'),
 ('perplexity-api', 75, 'Perplexity API',           'cloud_api', '^perplexity$', NULL,             '게이트웨이 .env PERPLEXITYAI_API_KEY', 'LiteLLM → api.perplexity.ai',                 '검색 특화 Sonar 모델'),
 ('cohere-api',     80, 'Cohere API',               'cloud_api', '^cohere',      NULL,             '게이트웨이 .env COHERE_API_KEY',       'LiteLLM → api.cohere.com',                    'Command · Rerank · Embed'),
 ('moonshot-api',   85, 'Moonshot (Kimi)',          'cloud_api', '^moonshot$',   NULL,             '게이트웨이 .env MOONSHOT_API_KEY',     'LiteLLM → api.moonshot.ai/v1',                'Moonshot Kimi 직결'),
 ('dashscope-api',  90, 'Alibaba DashScope (Qwen)', 'cloud_api', '^dashscope$',  NULL,             '게이트웨이 .env DASHSCOPE_API_KEY',    'LiteLLM → dashscope.aliyuncs.com',            'Alibaba Qwen 직결'),
 ('auto-router',    99, '자동 라우터(LiteLLM 내부)', 'virtual',   '^auto_router$',NULL,             NULL,                                   'LiteLLM 내부 분기 → 다른 모델 그룹으로 위임',  '요청 난이도별 자동 분기');

-- 출처·모델 연결 점검 결과(LiteLLM /health?model= 호출 결과)
CREATE TABLE IF NOT EXISTS console.health_check (
  id          bigserial   PRIMARY KEY,
  at          timestamptz NOT NULL DEFAULT now(),
  actor       text        NOT NULL,
  model       text        NOT NULL,
  source_id   text,
  ok          boolean     NOT NULL,
  latency_ms  int,
  detail      jsonb
);
CREATE INDEX IF NOT EXISTS health_check_model_idx ON console.health_check (model, at DESC);

-- 기존 도구 호출을 새 분류·분해 기준으로 다시 만들도록 색인 기준 초기화
UPDATE console.indexer_state SET watermark = NULL WHERE name = 'spendlogs';

INSERT INTO console.schema_version (version) VALUES (2);
