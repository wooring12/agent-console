<div align="center">

# agent-console

**LiteLLM 요청 로그와 멀티 에이전트 실행 기록(ACP · A2A · Claude · Hermes)을 `console` 스키마로 색인·시각화하는 Go 기반 모니터링 및 게이트웨이 관리 콘솔**

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-pgx%2Fv5-4169E1?logo=postgresql&logoColor=white)](https://github.com/jackc/pgx)
[![SQLite](https://img.shields.io/badge/SQLite-modernc.org%2Fsqlite-003B57?logo=sqlite&logoColor=white)](https://pkg.go.dev/modernc.org/sqlite)
[![Docker](https://img.shields.io/badge/Docker-Alpine%203.21-2496ED?logo=docker&logoColor=white)](./Dockerfile)
[![Zero CDN UI](https://img.shields.io/badge/UI-Embedded%20Vanilla%20SPA-0969da?logo=javascript&logoColor=white)](./app/embed.go)

<br/>

<p>
  <a href="#quick-start">
    <img src="https://img.shields.io/badge/Quick%20Start-5%20Min%20Guide-1f6feb?style=for-the-badge&logo=rocket&logoColor=white" alt="Quick Start"/>
  </a>
  <a href="#architecture">
    <img src="https://img.shields.io/badge/Architecture-Diagram-8957e5?style=for-the-badge&logo=excalidraw&logoColor=white" alt="Architecture"/>
  </a>
  <a href="#project-structure">
    <img src="https://img.shields.io/badge/Project-Structure-238636?style=for-the-badge&logo=go&logoColor=white" alt="Project Structure"/>
  </a>
</p>

[Demo](#demo) · [Tech Stack](#tech-stack) · [Architecture](#architecture) · [Key Features](#key-features) · [Installation](#download--installation) · [Quick Start](#quick-start) · [Structure](#project-structure) · [References](#references--inspirations)

</div>

---

## Demo

<div align="center">
  <img src="./docs/demo.gif" alt="agent-console demo" width="100%"/>
</div>

`agent-console`은 PostgreSQL의 `public."LiteLLM_SpendLogs"`를 읽기 전용으로 추적하면서 **세션 묶음 · 도구 호출 파싱 · 셸 명령 분해 · 위험 탐지 · ACP/Claude/Hermes 오케스트레이션 트리**를 `console` 스키마로 색인하고, 임베디드 정적 SPA(`app/static/`)와 LiteLLM 관리 API 프록시를 단일 Go 바이너리(`127.0.0.1:4520`)로 제공합니다.

---

## Tech Stack

<div align="center">

![Go](https://img.shields.io/badge/Go%201.26-00ADD8?style=for-the-badge&logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL%20%2B%20pgx%2Fv5-4169E1?style=for-the-badge&logo=postgresql&logoColor=white)
![SQLite](https://img.shields.io/badge/SQLite%20(Pure%20Go)-003B57?style=for-the-badge&logo=sqlite&logoColor=white)
![Docker](https://img.shields.io/badge/Docker%20Compose-2496ED?style=for-the-badge&logo=docker&logoColor=white)
![Alpine Linux](https://img.shields.io/badge/Alpine%203.21-0D597F?style=for-the-badge&logo=alpinelinux&logoColor=white)
![JavaScript](https://img.shields.io/badge/Vanilla%20JS%20SPA-F7DF1E?style=for-the-badge&logo=javascript&logoColor=black)
![Python](https://img.shields.io/badge/Python%203%20(acpx%20wrapper)-3776AB?style=for-the-badge&logo=python&logoColor=white)

</div>

---

## Architecture

<div align="center">
  <img src="./docs/architecture.svg" alt="agent-console architecture" width="100%"/>
</div>

- **비침투 원천 분리**: LiteLLM 원본 테이블(`public."LiteLLM_SpendLogs"` 등)에는 외래 키·뷰·인덱스를 추가하지 않으며 `console_app` 계정에 `SELECT` 권한만 부여합니다.
- **3계층 백그라운드 색인기**: `SpendLogs` 색인기(10초 주기 · 직전 30분 재확인), `ACP` 색인기(5초 주기), `Orchestration` 색인기(5초 주기)가 파생 테이블을 비동기 갱신합니다.
- **경량 메타 역압축 회피**: `011_request_meta.sql`·`012_request_meta_api_ip.sql`을 통해 `metadata` TOAST 역압축 없이 실시간 호출과 오류 화면을 즉시 조회합니다.

---

## Key Features

| 영역 | 주요 기능 및 구현 모듈 |
| :--- | :--- |
| **오케스트레이션 · ACP · A2A** | 부모 모델 → 하위 에이전트(`ch1..chN`) 분기 트리, TUI 실행 로그, Claude `subagents`, `acpx` 세션/호출자(`tools/acpx-wrapper/acpx`), Hermes `state.db` 비동기 위임(`modernc.org/sqlite`), A2A 브리지 태스크(`009_a2a.sql`) 통합 조회 |
| **도구 호출 & 셸 분해** | OpenAI Responses(Codex) · Chat Completions(OpenCode 등) · Anthropic Messages(Claude Code) · Gemini 포맷 파싱; `internal/shellparse`로 `sh`/PowerShell 명령 단계·래퍼(`sudo`/`timeout`/`env`)·패키지 설치/다운로드 이벤트 추출 |
| **게이트웨이 & 모델 관리** | LiteLLM 관리 API 연동 키·팀·사용자·별칭 CRUD, OrcaRouter 공개 모델 카탈로그(`GET /v1/models`) DB 캐시(`010_orcarouter_catalog.sql`), 공급자 출처 판별·연결 점검·폴백 구조 및 실시간 호출 조회 |
| **세션 묶음 & 분류 규칙** | `client_metadata.session_id`, `thread_id`, Claude Code `metadata.user_id`, `session-id` 헤더 기반 세션 그룹화(`console.request_session`) 및 `console.tool_category`·`console.risk_rules` 동적 관리 |
| **보안 · 인증 · 마스킹** | Bearer 토큰(`CONSOLE_API_TOKEN`) 및 엣지 시크릿(`X-Edge-Console-Secret` + `ADMIN_USERS`) 인증, `Sec-Fetch-Site: cross-site` 차단, CSP `script-src 'self'`, `internal/server/mask.go` 기반 API 키/Bearer/JWT/PEM 마스킹 및 `console.audit_log` 감사 기록 |

---

## Download & Installation

### 요구 사항

- **Go 1.26+** (단일 바이너리 빌드 시; `Dockerfile`은 `golang:1.27-alpine` + `alpine:3.21` 사용)
- **PostgreSQL** (`LiteLLM_SpendLogs` 테이블이 포함된 LiteLLM DB)
- **Docker & Docker Compose** (컨테이너 배포 시 선택)

### 소스 빌드 및 설치

```bash
git clone https://github.com/wooring12/agent-console.git
cd agent-console

# 정적 단일 바이너리 빌드 (임베디드 SQL·정적 UI 포함)
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o agent-console ./cmd/console
```

### 환경 변수 설정

저장소 루트에 `.env` 파일을 생성해 필수 값을 설정합니다.

| 변수 | 필수 여부 | 설명 | 기본값 |
| :--- | :--- | :--- | :--- |
| `DATABASE_URL` | 필수 | PostgreSQL 접속 URL (`console_app` 계정 권장) | — |
| `CONSOLE_DB_PASSWORD` | `setup_db.sh` 시 필수 | `console_app` DB 역할 비밀번호 | — |
| `CONSOLE_API_TOKEN` | API 인증 시 필수 | Bearer 토큰 및 `X-Edge-Console-Secret` 검증값 | — |
| `LITELLM_BASE` | 선택 | LiteLLM 프록시 서버 주소 | `http://127.0.0.1:4001` |
| `LITELLM_ADMIN_KEY` | 선택 | LiteLLM 키·팀·모델 관리 API 키 | — |
| `ADMIN_USERS` | 선택 | 변경 권한 허용 사용자 목록(쉼표 구분 또는 `*`) | — |
| `CONSOLE_LISTEN` | 선택 | HTTP 수신 주소 (`-listen` 플래그로 재정의 가능) | `127.0.0.1:4520` |
| `DISPLAY_TZ` | 선택 | 일별 집계 및 UI 표시 시간대 | `Asia/Seoul` |
| `INDEXER_ENABLED` | 선택 | `0` 설정 시 색인기 없이 화면·API만 기동 | `1` |
| `ORCAROUTER_API_BASE` | 선택 | OrcaRouter 모델 카탈로그 조회 엔드포인트 | `https://api.orcarouter.ai/v1` |

---

## Quick Start

### 1. DB 스키마 초기화 및 Docker Compose 기동

```bash
# 최초 1회: console_app 계정, console 스키마, LiteLLM 테이블 읽기 권한 생성
./scripts/setup_db.sh

# read_only + host 네트워크 + healthcheck 컨테이너 기동
docker compose up -d --build
```

### 2. 로컬 바이너리 직접 실행 및 테스트

```bash
# 단위 테스트 및 레이스 검증
go test -race ./...

# 색인기 포함 실행 (기동 시 app/sql/001..012 자동 마이그레이션)
./agent-console -listen 127.0.0.1:4520

# 기존 컨테이너와 분리해 화면·API만 검증할 때
INDEXER_ENABLED=0 ./agent-console -listen 127.0.0.1:4521
```

### 3. 헬스체크

```bash
./agent-console -healthcheck
curl -sS -H "Authorization: Bearer $CONSOLE_API_TOKEN" http://127.0.0.1:4520/api/health
```

- `GET /api/health`: DB 연결 및 `spendlogs` 색인 주기 확인(정상 `200`, 60초 이상 지연 또는 오류 시 `503`).
- `GET /`: 임베디드 정적 SPA 서빙(`CONSOLE_STATIC_DIR` 지정 시 디스크 우선).

---

## Project Structure

```text
.
├── cmd/console/
│   ├── main.go               # CLI 진입점 (-listen, -healthcheck), 색인기·HTTP 서버 수명 주기
│   └── main_test.go
├── internal/
│   ├── indexer/
│   │   ├── indexer.go        # LiteLLM_SpendLogs 증분 색인기 (10초 주기, 30분 겹침)
│   │   ├── parse.go          # OpenAI / Anthropic / Gemini 도구 호출 및 결과 추출기
│   │   ├── acp.go            # acpx 세션(.json/.ndjson) 및 callers(.jsonl) 색인기
│   │   └── orch.go           # Claude subagents · ACP 연쇄 · Hermes SQLite 오케스트레이션 색인기
│   ├── shellparse/           # sh / PowerShell 명령 단계 분해 및 패키지 설치·다운로드 추출
│   └── server/
│       ├── server.go         # HTTP API 라우터 (/api/*) 및 임베디드/디스크 SPA 서빙
│       ├── auth.go           # Bearer / Edge Secret 인증, ADMIN_USERS 권한, CSP/CORS 방어
│       ├── mask.go           # 응답 비밀값(API 키·Bearer·JWT·PEM·민감 경로 명령) 마스킹
│       ├── db.go             # pgxpool 관리 및 app/sql/001..012 마이그레이션 실행기
│       ├── catalog.go        # OrcaRouter 모델 카탈로그 동기화 및 캐시
│       ├── litellm.go        # LiteLLM Admin API 연동 클라이언트
│       └── handlers_*.go     # 코어·에이전트·오케스트레이션·모델/키 핸들러
├── app/
│   ├── embed.go              # go:embed sql/*.sql 및 static/*
│   ├── sql/                  # PostgreSQL 마이그레이션 (001_init.sql .. 012_request_meta_api_ip.sql)
│   └── static/               # 무의존성 SPA (index.html, app.js, style.css, logos/*)
├── scripts/setup_db.sh       # console_app 계정 및 읽기 전용 권한 초기화 스크립트
├── tools/acpx-wrapper/acpx   # acpx 실행 호출자(caller) 메타 기록 래퍼 (Python 3)
├── compose.yaml              # read_only 컨테이너 및 로컬 에이전트 로그 볼륨 마운트 설정
├── Dockerfile                # Go 멀티스테이지 → Alpine 3.21 정적 바이너리 이미지
├── go.mod
└── go.sum
```

---

## References & Inspirations

| 프로젝트 / 라이브러리 | 용도 및 링크 |
| :--- | :--- |
| **jackc/pgx v5** | PostgreSQL 커넥션 풀 및 파라미터 바인딩 ([github.com/jackc/pgx](https://github.com/jackc/pgx)) |
| **modernc.org/sqlite** | CGO 없는 순수 Go SQLite 드라이버 — Hermes `state.db` 조회 ([pkg.go.dev/modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)) |
| **dlclark/regexp2** | Lookbehind/역참조 지원 정규식 — 셸 heredoc 및 시크릿 마스킹 ([github.com/dlclark/regexp2](https://github.com/dlclark/regexp2)) |
| **LiteLLM** | `LiteLLM_SpendLogs` 원천 스키마 및 Admin API 대상 게이트웨이 ([github.com/BerriAI/litellm](https://github.com/BerriAI/litellm)) |
| **Go `embed`** | SQL 마이그레이션과 정적 SPA 단일 바이너리 내장 ([pkg.go.dev/embed](https://pkg.go.dev/embed)) |
| **Docker Compose** | `read_only` 컨테이너·볼륨 마운트·헬스체크 배포 ([docs.docker.com/compose](https://docs.docker.com/compose/)) |

---

## License

현재 이 저장소에는 별도의 `LICENSE` 파일이 포함되어 있지 않습니다.
