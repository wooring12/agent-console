<div align="center">

# agent-console

**AI 에이전트의 모든 모델 호출·도구 실행·비용을 한눈에 보고, 게이트웨이 키와 모델 라우팅까지 관리하는 모니터링 콘솔**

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

`agent-console`은 여러 AI 코딩 에이전트(Claude Code · Codex · Hermes · OpenCode 등)가 LiteLLM 게이트웨이를 통해 주고받는 요청과 실행 기록을 실시간으로 모아 보여주는 단일 바이너리 웹 콘솔입니다.

복잡한 외부 대시보드 없이 **실시간 호출 현황, 폴백(자동 전환) 이력, 부모→하위 에이전트 실행 트리, 위험 명령 감지, 모델 별칭·API 키 관리**를 브라우저 한 곳에서 바로 확인하고 제어할 수 있습니다.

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

- **원본 DB 무변경(읽기 전용 추적)**: LiteLLM 기본 로그 테이블을 수정하거나 락을 걸지 않고, 읽기 전용 권한으로 데이터를 가져와 별도의 `console` 스키마에 정리합니다.
- **자동 백그라운드 수집**: 요청 로그(10초 주기)와 멀티 에이전트 실행 기록(5초 주기)을 백그라운드에서 자동 정리해, 화면이 항상 최신 상태를 유지합니다.
- **빠른 조회와 단일 배포**: 요약 메타데이터를 미리 인덱싱해 로그가 수만 건 쌓여도 대시보드가 즉시 열리며, 프런트엔드와 마이그레이션 SQL을 Go 바이너리 하나에 담아 배포가 간단합니다.

---

## Key Features

| 영역 | 제공 기능 |
| :--- | :--- |
| **실시간 대시보드 & 폴백 추적** | 요청 수·성공률·토큰·비용 KPI와 에이전트별 호출 추이를 실시간으로 보여주고, 장애 시 어떤 백업 모델로 자동 전환되었는지 한눈에 추적합니다. |
| **멀티 에이전트 오케스트레이션** | 부모 에이전트가 하위 에이전트(`ch1`, `ch2` 등)에 작업을 분배하고 보고받는 흐름을 계층 트리와 드래그 가능한 보드, 실시간 TUI 로그로 시각화합니다. |
| **도구 호출 & 위험 명령 감지** | OpenAI · Anthropic · Gemini 요청에서 파일 편집·터미널 명령·패키지 설치 내역을 자동 추출하고, 사전에 정의한 위험 패턴을 탐지해 알림을 띄웁니다. |
| **세션 묶음 & 상세 타임라인** | 흩어진 API 호출을 작업 세션 단위로 자동 묶어, 각 세션에서 어떤 모델과 도구를 얼마나 썼는지 타임라인으로 되짚어 볼 수 있습니다. |
| **모델 별칭 · 키 · 예산 관리** | LiteLLM 관리 API와 연동해 모델 별칭 교체, 폴백 체인 편집, 팀·사용자별 API 키 발급과 월 예산 한도 관리를 웹 UI에서 바로 처리합니다. |
| **응답 마스킹 & 보안 통제** | 화면에 노출되는 API 키·토큰·비밀값을 자동으로 가려주고, 관리자 권한 검증·크로스사이트 요청 차단·감사 로그 기록을 기본 적용합니다. |

---

## Download & Installation

### 요구 사항

- **Go 1.26+** (소스에서 단일 바이너리를 직접 빌드할 때)
- **PostgreSQL** (LiteLLM 요청 로그가 저장된 DB)
- **Docker & Docker Compose** (컨테이너로 간편하게 실행할 때)

### 소스 빌드 및 설치

```bash
git clone https://github.com/wooring12/agent-console.git
cd agent-console

# 웹 UI와 SQL 마이그레이션이 내장된 단일 실행 파일 빌드
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o agent-console ./cmd/console
```

### 환경 변수 설정

저장소 루트에 `.env` 파일을 만들고 환경에 맞는 값을 입력합니다.

| 변수 | 필수 여부 | 설명 | 기본값 |
| :--- | :--- | :--- | :--- |
| `DATABASE_URL` | 필수 | PostgreSQL 접속 주소 (`console_app` 계정 권장) | — |
| `CONSOLE_DB_PASSWORD` | 초기 DB 설정 시 | `setup_db.sh`가 생성할 `console_app` 계정 비밀번호 | — |
| `CONSOLE_API_TOKEN` | API 인증 시 | API Bearer 토큰 및 리버스 프록시 비밀 검증값 | — |
| `LITELLM_BASE` | 선택 | 연동할 LiteLLM 게이트웨이 주소 | `http://127.0.0.1:4001` |
| `LITELLM_ADMIN_KEY` | 선택 | 키·팀·모델 관리 기능에 필요한 LiteLLM 관리자 키 | — |
| `ADMIN_USERS` | 선택 | 수정·삭제 권한을 줄 관리자 목록 (쉼표 구분 또는 `*`) | — |
| `CONSOLE_LISTEN` | 선택 | 웹 콘솔 수신 주소 (`-listen` 옵션으로 변경 가능) | `127.0.0.1:4520` |
| `DISPLAY_TZ` | 선택 | 일별 집계와 화면 표시 시간대 | `Asia/Seoul` |
| `INDEXER_ENABLED` | 선택 | `0`으로 두면 수집기 없이 웹 화면·API만 실행 | `1` |
| `ORCAROUTER_API_BASE` | 선택 | 공개 모델 카탈로그 조회 엔드포인트 | `https://api.orcarouter.ai/v1` |

---

## Quick Start

### 1. DB 초기화 및 Docker Compose로 실행

```bash
# 최초 1회: 전용 읽기 계정(console_app)과 console 스키마 생성
./scripts/setup_db.sh

# 컨테이너 빌드 및 백그라운드 실행
docker compose up -d --build
```

### 2. 로컬 바이너리로 직접 실행 및 테스트

```bash
# 단위 테스트 및 동시성(race) 점검
go test -race ./...

# 콘솔 실행 (최초 실행 시 필요한 테이블을 자동 생성)
./agent-console -listen 127.0.0.1:4520

# 수집기를 끄고 화면·API만 가볍게 띄울 때
INDEXER_ENABLED=0 ./agent-console -listen 127.0.0.1:4521
```

### 3. 정상 동작 확인

```bash
# 내장 헬스체크 실행
./agent-console -healthcheck

# API 상태 직접 조회
curl -sS -H "Authorization: Bearer $CONSOLE_API_TOKEN" http://127.0.0.1:4520/api/health
```

- `GET /api/health`: DB 연결과 로그 수집 지연 여부를 반환합니다(정상 `200`, 지연·오류 시 `503`).
- `GET /`: 브라우저에서 대시보드 웹 UI를 바로 열 수 있습니다.

---

## Project Structure

```text
.
├── cmd/console/
│   ├── main.go               # 실행 진입점 (-listen, -healthcheck) 및 서버·수집기 수명 관리
│   └── main_test.go
├── internal/
│   ├── indexer/
│   │   ├── indexer.go        # LiteLLM 요청 로그 증분 수집기
│   │   ├── parse.go          # OpenAI / Anthropic / Gemini 도구 호출 파서
│   │   ├── acp.go            # ACP 세션 및 호출자 기록 수집기
│   │   └── orch.go           # 멀티 에이전트 오케스트레이션 트리 수집기
│   ├── shellparse/           # 셸·PowerShell 명령 분해 및 설치·다운로드 추출기
│   └── server/
│       ├── server.go         # HTTP API 라우터(/api/*) 및 내장 웹 UI 서빙
│       ├── auth.go           # 토큰·프록시 인증, 관리자 권한 및 보안 헤더 처리
│       ├── mask.go           # 응답 내 API 키·토큰·민감값 자동 마스킹
│       ├── db.go             # PostgreSQL 연결 풀 및 자동 마이그레이션
│       ├── catalog.go        # 모델 카탈로그 동기화 및 캐시
│       ├── litellm.go        # LiteLLM 관리자 API 클라이언트
│       └── handlers_*.go     # 홈·세션·오케스트레이션·모델/키 API 핸들러
├── app/
│   ├── embed.go              # SQL 마이그레이션 및 정적 웹 UI 바이너리 내장
│   ├── sql/                  # PostgreSQL 스키마 마이그레이션 (001..012)
│   └── static/               # 내장 웹 UI (index.html, app.js, style.css, logos/*)
├── scripts/setup_db.sh       # DB 계정 및 읽기 전용 권한 초기화 스크립트
├── tools/acpx-wrapper/acpx   # 호출자 메타데이터 기록용 래퍼 스크립트
├── compose.yaml              # Docker Compose 배포 구성
├── Dockerfile                # Go 멀티스테이지 → Alpine 경량 이미지 빌드
├── go.mod
└── go.sum
```

---

## References & Inspirations

| 프로젝트 / 라이브러리 | 용도 및 링크 |
| :--- | :--- |
| **jackc/pgx v5** | PostgreSQL 고성능 커넥션 풀 및 쿼리 드라이버 ([github.com/jackc/pgx](https://github.com/jackc/pgx)) |
| **modernc.org/sqlite** | CGO 없이 동작하는 순수 Go SQLite 드라이버 ([pkg.go.dev/modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)) |
| **dlclark/regexp2** | 고급 정규식 매칭 — 셸 명령 파싱 및 비밀값 마스킹 ([github.com/dlclark/regexp2](https://github.com/dlclark/regexp2)) |
| **LiteLLM** | 통합 LLM 게이트웨이 및 요청 로그 원천 스키마 ([github.com/BerriAI/litellm](https://github.com/BerriAI/litellm)) |
| **Go `embed`** | 정적 웹 UI와 SQL 파일을 단일 바이너리에 내장 ([pkg.go.dev/embed](https://pkg.go.dev/embed)) |
| **Docker Compose** | 읽기 전용 컨테이너 및 헬스체크 배포 구성 ([docs.docker.com/compose](https://docs.docker.com/compose/)) |

---

## License

현재 이 저장소에는 별도의 `LICENSE` 파일이 포함되어 있지 않습니다.
