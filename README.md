# Go + SQLite Post-Mortem Platform (Backend)

## 1. 개요 및 목표

장애 회고(Post-Mortem) 및 트러블슈팅 문서를 태그 기반으로 기록·검색하기 위한 내부 플랫폼 백엔드입니다.

- **런타임 환경**: ROSA (`restricted-v2` SCC 준수 — `runAsNonRoot: true`, `readOnlyRootFilesystem: true`, 메모리 `64Mi~256Mi`, 포트 `8080`)
  - 참고: https://docs.redhat.com/en/documentation/openshift_container_platform/4.11/html/authentication_and_authorization/managing-pod-security-policies
- **구현 방향**: Go 표준 라이브러리(`net/http`, `log/slog`) 중심. 작은 인터페이스, 값 기반 에러 처리, 명시적 의존성 주입을 기준으로 설계합니다.

---

## 2. 스프린트 현황 및 계획

### Sprint 1 달성도

마크다운 문서 CRUD, 평면 태그 저장·정규화, 다중 태그 교집합(AND) 필터링 및 ROSA 배포 기반 구축

- [x] 도메인 모델(`Metadata`, `Document`) 및 값 객체(`Tag`, `TagSelector`) 구현 (`internal/domain`)
- [x] 태그 정규화·검증 규칙 구현 (ASCII 소문자·숫자·하이픈·점(`.`) 허용, 최대 63자, 중복 제거·사전순 정렬)
- [x] Pure-Go SQLite 저장소(`modernc.org/sqlite`, `CGO_ENABLED=0`) 구현 — WAL, `busy_timeout`, `foreign_keys`, 2-Step 배치 조회 (`internal/store/sqlite`)
- [x] REST API 핸들러 및 라우트 배선 (`/api/v1/documents`, `/api/v1/tags`, `/healthz`, `/readyz`, 1MB 요청 본문 제한, 미정의 필드 거부) (`internal/api`)
- [x] 다중 태그 AND 필터링 지원 (쉼표 구분 `?tags=go1.22,node.js` 및 반복 파라미터 `?tags=go1.22&tags=node.js` 병합)
- [x] 설정 로더(`PORT`, `DB_PATH`) 및 Graceful Shutdown(`SIGINT`/`SIGTERM`) 구현 (`internal/config`, `cmd/server`)
- [x] Red Hat UBI9 멀티스테이지 `Dockerfile` (`ubi9/go-toolset:1.27` → `ubi9/ubi-micro:9.9`, `USER 1001:0`) 및 ROSA `team5` 배포 완료

### Sprint 2 계획

<!-- TODO: Sprint 2 계획 작성 -->

### Sprint 3 계획

<!-- TODO: Sprint 3 계획 작성 -->

---

## 3. 설계 결정

### 3.1 도메인 모델 (`internal/domain`)

1. **메타데이터와 본문 분리**
   - 목록 조회 및 태그 필터링 시 본문 로딩을 피하기 위해 `Metadata`와 마크다운 원문 `Content`를 분리합니다.
   - `Document`는 `Metadata`를 구조체 임베딩으로 포함합니다.

2. **값 타입 및 태그 검증 규칙 (`Tag`, `TagSelector`)**
   - **`Tag` 허용 문자 및 정규화**:
     - 앞뒤 공백을 제거(trim)하고 ASCII 대문자는 소문자로 변환합니다.
     - 허용 문자: 소문자 ASCII 영문(`a-z`), 숫자(`0-9`), 하이픈(`-`), **점(`.`)** (예: `node.js`, `go1.22`, `spring-boot-3.2`).
     - 제약 조건: 빈 문자열 금지, 최대 길이 `63`자(`MaxTagLength = 63`), 선행·후행 하이픈(`-`) 금지, 언더스코어(`_`)·내부 공백·슬래시(`/`)·비-ASCII 문자 금지.
   - **문서 태그 불변 조건**:
     - 모든 문서는 생성·수정 시 최소 1개 이상의 태그(`len(Tags) >= 1`)를 포함해야 하며, 정규화·중복 제거·사전순 정렬 상태를 유지합니다.
   - **`TagSelector` (다중 태그 AND 필터)**:
     - 비어 있으면 전체 문서를 조회하고, 1개 이상 지정되면 모든 태그를 포함한 문서(교집합, AND)만 반환합니다.
     - 쉼표 구분(`?tags=go1.22,node.js`)과 반복 쿼리 파라미터(`?tags=go1.22&tags=node.js`) 모두 동일한 AND 필터로 병합되어 정규화·중복 제거·정렬됩니다.

```go
package domain

import "time"

const MaxTagLength = 63

// Tag is a normalized, validated flat keyword tag
// (lowercase ASCII letters, digits, hyphens, dots).
type Tag string

type Metadata struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Tags      []Tag     `json:"tags"` // len >= 1, normalized, deduplicated, sorted
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Document struct {
	Metadata
	Content string `json:"content"`
}

type TagSelector struct {
	tags []Tag
}
```

### 3.2 계층 구조 및 인터페이스 (`internal/api`)

1. **Service 계층 생략**
   - 단순 위임만 수행하는 `Service` 계층을 두지 않습니다.
   - 입력 검증은 `domain` 패키지의 생성자(`NewDocument`, `ParseTag`, `ParseTagSelector`)에서 처리하고, `api` 핸들러가 저장소 인터페이스를 직접 호출합니다.

2. **인터페이스 분리**
   - 읽기(`Reader`), 쓰기(`Writer`), 헬스체크(`Pinger`) 인터페이스를 분리 정의하고 `Store`로 임베딩합니다.
   - `sqlite.Open()`은 구체 타입(`*sqlite.Store`)을 반환하고, 각 핸들러는 필요한 최소 인터페이스만 주입받습니다.

```go
package api

import (
	"context"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

type Reader interface {
	Get(ctx context.Context, id int64) (domain.Document, error)
	List(ctx context.Context, sel domain.TagSelector) ([]domain.Metadata, error)
	ListTags(ctx context.Context) ([]domain.Tag, error)
}

type Writer interface {
	Create(ctx context.Context, doc domain.Document) (domain.Document, error)
	Update(ctx context.Context, id int64, doc domain.Document) (domain.Document, error)
	Delete(ctx context.Context, id int64) error
}

type Pinger interface {
	Ping(ctx context.Context) error
}

type Store interface {
	Reader
	Writer
	Pinger
}
```

### 3.3 에러 처리, SQLite 동시성, 프로세스 생명주기

1. **에러 처리**
   - `domain.ErrNotFound` (`404`), `domain.ErrValidation` (`400`), `domain.ErrConflict` (`409`) 세 가지 센티넬 에러를 사용합니다.
   - `sqlite` 계층에서 `sql.ErrNoRows` 발생 시 `domain.ErrNotFound`로 래핑하여 반환하고, `api` 계층에서 `errors.Is`로 HTTP 상태 코드를 매핑합니다.
   - 처리되지 않은 내부 오류는 상세 내용을 숨긴 채 `500` 응답을 반환하고 `log/slog`(JSON)로 기록합니다.

2. **SQLite 설정 (`CGO_ENABLED=0`)**
   - 정적 바이너리 빌드를 위해 Pure-Go 드라이버(`modernc.org/sqlite`)를 사용합니다.
   - `PRAGMA journal_mode = WAL`, `PRAGMA busy_timeout = 5000`, `PRAGMA foreign_keys = ON`을 설정합니다.
   - 쓰기 잠금 충돌(`SQLITE_BUSY`)을 피하기 위해 `db.SetMaxOpenConns(1)`로 커넥션 수를 1개로 제한합니다.
   - `readOnlyRootFilesystem: true` 환경에 맞춰 `DB_PATH`는 쓰기 가능한 볼륨 경로(컨테이너 기본 `/tmp/data/postmortem.db`, ROSA 배포 시 PVC 마운트 `/var/lib/postmortem/postmortem.db`)를 사용합니다.

3. **헬스체크 및 종료 처리**
   - `GET /healthz`: 외부 의존성 검사 없이 프로세스 생존 여부만 확인해 `200 OK`를 반환합니다.
   - `GET /readyz`: 짧은 타임아웃으로 `Pinger.Ping(ctx)`를 호출해 DB 연결 상태를 확인합니다.
   - `SIGINT`, `SIGTERM` 수신 시 `http.Server.Shutdown` 이후 `store.Close()` 순서로 종료합니다.

### 3.4 입출력 직렬화 및 조회 쿼리

1. **DTO 경계**
   - 요청 본문은 1MB 크기 제한(`http.MaxBytesReader`)과 미정의 필드 거부(`DisallowUnknownFields`)를 적용해 `writeDocumentRequest` DTO로 디코딩한 뒤 `domain.NewDocument(req.Title, req.Content, req.Tags)`로 검증합니다.
   - 응답은 검증된 `domain.Document` 및 `[]domain.Metadata` 구조체를 직접 JSON으로 직렬화합니다.

2. **2-Step 배치 조회**
   - 목록 조회(`List`) 시 `GROUP_CONCAT` 문자열 파싱 대신 두 번의 쿼리로 처리합니다.
     1. 조건(전체 또는 다중 태그 교집합 `HAVING COUNT(DISTINCT t.name) = N`)에 맞는 문서 `Metadata` 목록을 최신순으로 조회합니다.
     2. 조회된 문서 ID 목록으로 `WHERE dt.document_id IN (?, ...)` 단일 쿼리를 실행해 태그를 매핑합니다.

---

## 4. API 명세

### 인증

- `/api/v1/documents*`와 `/api/v1/auth/me`는 JWT가 필요합니다 (없거나 만료되면 `401`).
- JWT는 `Authorization: Bearer <jwt>` 헤더 또는 `auth_token` 쿠키로 받습니다. 헤더가 있으면 헤더만 검증하고 쿠키로 넘어가지 않습니다. log-api도 같은 규칙입니다.
- 로그인은 이메일이나 GitHub OAuth로 합니다. OAuth 콜백은 `gh_session`을 발급하고, 유효한 JWT가 없는 요청이면 GitHub 계정으로 로그인시켜 `auth_token`도 발급합니다. 이미 로그인한 사용자는 계정을 바꾸지 않고 연동만 합니다.
- GitHub 계정은 숫자 ID로 구분하고 `email`에 `github:<id>`를 저장합니다. 이메일 가입은 본인 확인이 없으므로 주소가 같아도 이메일 계정과 합치지 않습니다. 역할은 항상 `member`입니다.

### 요청 로그 및 메트릭

요청마다 stdout에 JSON 한 줄을 남깁니다 (`GET`/`HEAD` `/healthz`, `/readyz`, `/metrics` 제외). 쿼리 문자열은 OAuth `code`가 들어올 수 있어 기록하지 않습니다.

```json
{"time":"...","level":"INFO","msg":"request completed","request_id":"...","method":"GET","path":"/api/v1/documents","status":200,"latency_ms":3}
```

`X-Request-Id` 요청 헤더가 있으면 그 값을 쓰고, 응답 헤더로도 돌려줍니다. `500` 응답의 원인 로그에도 같은 `request_id`가 들어갑니다.

Prometheus 메트릭은 `GET /metrics`로 노출합니다(ClusterIP 내부 전용, 외부 Route `/api`에는 미노출). `log-api`와 동일한 `http_server_request_duration_seconds{method,route,status}` 히스토그램(`prometheus.DefBuckets`)과 Go/프로세스 런타임 메트릭을 수집합니다. `GET`/`HEAD` `/healthz`, `/readyz`, `/metrics`는 히스토그램 집계에서 제외하며, 미매칭 경로는 `route="unmatched"`, 비표준 HTTP 메서드는 `method="OTHER"`로 정규화해 라벨 카디널리티 폭발을 방지합니다.

### REST API 엔드포인트

| 메서드 | 경로 | 설명 | 상태 코드 |
| --- | --- | --- | --- |
| `GET` | `/healthz` | Liveness 프로브 | `200 OK` |
| `GET` | `/readyz` | Readiness 프로브 (SQLite Ping) | `200 OK` / `503` |
| `GET` | `/metrics` | Prometheus 메트릭 노출 (ClusterIP 내부 전용) | `200 OK` |
| `POST` | `/api/v1/documents` | 문서 생성 (`title`, `content`, `tags` 필수) | `201 Created` / `400` / `401` |
| `GET` | `/api/v1/documents` | 문서 메타데이터 목록 조회 (`?tags=go1.22,node.js` 또는 `?tags=go1.22&tags=node.js` AND 필터링) | `200 OK` / `400` / `401` |
| `GET` | `/api/v1/documents/{id}` | 단일 문서 상세 조회 (`Metadata` + `Content`) | `200 OK` / `401` / `404` |
| `PUT` | `/api/v1/documents/{id}` | 문서 제목, 본문, 태그 전체 수정 | `200 OK` / `400` / `401` / `404` |
| `DELETE` | `/api/v1/documents/{id}` | 문서 삭제 (`ON DELETE CASCADE`) | `204 No Content` / `401` / `404` |
| `GET` | `/api/v1/tags` | 등록된 전체 태그 목록 조회 (사전순) | `200 OK` |
| `POST` | `/api/v1/auth/signup` | 이메일 회원가입 (`role: "member"` 고정, `auth_token` HttpOnly Secure 쿠키 발급) | `201 Created` / `400` / `409` |
| `POST` | `/api/v1/auth/login` | 이메일 로그인 (`auth_token` HttpOnly Secure HS256 JWT 쿠키 발급, `Path=/api`) | `200 OK` / `400` / `401` |
| `POST` | `/api/v1/auth/logout` | 로그아웃 (`auth_token` 쿠키 삭제) | `204 No Content` |
| `GET` | `/api/v1/auth/me` | 현재 인증 사용자 조회 (`auth_token` 쿠키 검증 + DB 최신 상태 반환) | `200 OK` / `401` |
| `PATCH` | `/api/v1/auth/me` | 현재 인증 사용자 표시 이름 수정 (`name` 최대 20자) | `200 OK` / `400` / `401` |
| `GET` | `/api/v1/github/login` | GitHub OAuth 동의 화면으로 리다이렉트 (`GITHUB_CLIENT_ID`/`GITHUB_CLIENT_SECRET` 설정 시에만 등록) | `302 Found` |
| `GET` | `/api/v1/github/callback` | OAuth state 검증, 토큰 교환 후 세션 쿠키 발급. 로그인 전이면 `auth_token`도 발급해 `/mypage`로, 로그인한 상태면 연동만 하고 `/mypage/settings`로 리다이렉트 (실패 시 `/mypage/settings?github=error`) | `302 Found` |
| `GET` | `/api/v1/github/me` | 연동된 GitHub 계정 조회 (`{"login": "..."}`) | `200 OK` / `401` |
| `DELETE` | `/api/v1/github/session` | GitHub 연동 해제 | `204 No Content` |
| `GET` | `/api/v1/github/repos` | 연동된 계정이 접근할 수 있는 레포 목록 (최근 수정순 최대 100개) | `200 OK` / `401` / `502` |
| `GET` | `/api/v1/github/repos/{owner}/{name}/items` | 레포의 Issue와 PR 목록 (최근 수정순 최대 100개) | `200 OK` / `400` / `401` / `404` / `502` |
| `GET` | `/api/v1/repo-pages` | 생성된 공유 레포 페이지 목록 조회 (`gh_session` 필요) | `200 OK` / `401` |
| `POST` | `/api/v1/repo-pages` | 새 공유 레포 페이지 생성 (`id`, `emoji`, `description`, `env`, `gh_session` 필요) | `201 Created` / `400` / `401` / `409` / `413` |
| `GET` | `/api/v1/workspace/repos` | 현재 GitHub 계정의 워크스페이스 레포 페이지 목록 조회 (`gh_session` 필요) | `200 OK` / `401` |
| `PUT` | `/api/v1/workspace/repos/{owner}/{name}` | 기존 레포 페이지를 내 워크스페이스에 멱등 추가 (`gh_session` 필요) | `204 No Content` / `400` / `401` / `404` |
| `DELETE` | `/api/v1/workspace/repos/{owner}/{name}` | 내 워크스페이스에서 레포 멱등 제거 (공유 페이지 유지, `gh_session` 필요) | `204 No Content` / `400` / `401` |

### 환경변수

| 변수 | 필수 여부 | 설명 |
| --- | --- | --- |
| `PORT` | 선택 (기본 `8080`) | HTTP 리슨 포트 (`1~65535`) |
| `DB_PATH` | 선택 (기본 `/tmp/data/postmortem.db`) | SQLite 파일 경로 (`:memory:` 허용) |
| `JWT_SECRET` | **필수** | HS256 JWT 서명 시크릿 (32바이트 이상, 공백·제어문자 불가; 미설정 시 Fail-Fast) |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` | 선택 (쌍으로 설정) | 서버 시작 시 초기 관리자(`role: "admin"`) 1회 자동 생성 (기존 계정 존재 시 덮어쓰지 않음) |
| `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET` | 선택 (쌍으로 설정) | GitHub OAuth App 자격 증명 (미설정 시 `/api/v1/github/*` 비활성화, `/api/v1/repo-pages`·`/api/v1/workspace/repos*`는 `gh_session` 미발급으로 `401` 반환) |
