# ADR: Go + SQLite Post-Mortem Platform (Phase 1 PoC)

## 1. 개요 및 목표

장애 회고(Post-Mortem) 및 트러블슈팅 문서를 태그 기반으로 기록·검색하기 위한 내부 플랫폼 구축.

* **Phase 1 범위**: 마크다운 문서 CRUD, 평면구조 태그(최소 1개) 저장, 다중 태그 교집합(AND) 필터링 (인증 없음, 간단한 PoC)
* **런타임 환경**: ROSA, `restricted-v2` SCC 준수(아마 클러스터 와이드 정책인 듯) (`runAsNonRoot: true`, `readOnlyRootFilesystem: true`, 메모리 `64Mi~256Mi`, 포트 `8080`)
		https://docs.redhat.com/en/documentation/openshift_container_platform/4.11/html/authentication_and_authorization/managing-pod-security-policies 참고

* **구현 방향**: Go 표준, 일부 K8S에서 영향받은 설계패턴 차용. 작은 인터페이스, 값 기반 에러 처리, 명시적 의존성 주입을 기준으로 설계

## 2. 설계 결정

### 2.1 도메인 모델 (`internal/domain`)

1. **메타데이터와 본문 분리**
* 목록 조회 및 태그 필터링 시 본문 로딩을 피하기 위해 `Metadata`와 마크다운 원문 `Content`를 분리
* `Document`는 `Metadata`를 구조체 임베딩으로 포함한다.


2. **값 타입 및 검증 규칙 (`Tag`, `TagSelector`)**
* `Tag`: 소문자 영문, 숫자, 하이픈으로 정규화된 단일 키워드 (자유도 보장)
* 모든 문서는 생성·수정 시 최소 1개 이상의 태그(`len(Tags) >= 1`)를 포함해야 하며, 태그 목록은 소문자 변환·중복 제거·사전순 정렬 상태 유지
* `TagSelector`: 태그 필터 조건을 표현하는 값 객체. 비어 있으면 전체 문서를 조회하고, 1개 이상 지정되면 모든 태그를 포함한 문서(AND)만 반환한다.



```go
package domain

import "time"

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

### 2.2 계층 구조 및 인터페이스 (`internal/api`)

1. **Service 계층 생략**
* 단순 위임만 수행하는 `Service` 계층을 두지 않는다.
* 입력 검증은 `domain` 패키지의 생성자(`NewDocument`, `ParseTagSelector`)에서 처리하고, `api` 핸들러가 저장소 인터페이스를 직접 호출한다.


2. **인터페이스 분리**
* 읽기(`Reader`), 쓰기(`Writer`), 헬스체크(`Pinger`) 인터페이스를 분리 정의하고 `Store`로 임베딩한다.
* `sqlite.Open()`은 구체 타입(`*sqlite.Store`)을 반환하고, 각 핸들러는 필요한 최소 인터페이스만 주입받는다.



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

### 2.3 에러 처리, SQLite 동시성, 프로세스 생명주기

1. **에러 처리**
* 현재로서는 `domain.ErrNotFound` (`404`)와 `domain.ErrValidation` (`400`) 두 가지 센티넬 에러만 사용한다.
* `sqlite` 계층에서 `sql.ErrNoRows` 발생 시 `domain.ErrNotFound`로 래핑하여 반환, `api` 계층에서 `errors.Is`로 상태 코드 매핑
* 처리되지 않은 내부 오류는 상세 내용을 숨긴 채 `500` 응답을 반환하고 `log/slog`(JSON)로 남긴다.


2. **SQLite 설정 (`CGO_ENABLED=0`)**
* 정적 바이너리 빌드를 위해 Pure-Go 드라이버(`modernc.org/sqlite`) 사용
* `PRAGMA journal_mode = WAL`, `PRAGMA busy_timeout = 5000`, `PRAGMA foreign_keys = ON`을 설정한다.
* 쓰기 잠금 충돌(`SQLITE_BUSY`)을 피하기 위해 `db.SetMaxOpenConns(1)`로 커넥션 수를 1개로 제한한다.
* `readOnlyRootFilesystem: true` 환경에 맞춰 `DB_PATH`는 쓰기 가능한 볼륨 경로(예: `/tmp/data/postmortem.db`)를 사용한다.


3. **헬스체크 및 종료 처리**
* `GET /healthz`: 외부 의존성 검사 없이 프로세스 생존 여부만 확인해 `200 OK` 반환.
* `GET /readyz`: 짧은 타임아웃으로 `Pinger.Ping(ctx)`를 호출해 DB 연결 상태 확인.
* `SIGINT`, `SIGTERM` 수신 시 `http.Server.Shutdown` 이후 `store.Close()` 순서로 종료한다.



### 2.4 입출력 직렬화 및 조회 쿼리

1. **DTO 경계**
* 요청 본문은 `writeDocumentRequest` DTO로 디코딩한 뒤 `domain.NewDocument(req.Title, req.Content, req.Tags)`를 호출해 검증한다.
* 응답은 이미 검증된 `domain.Document` 및 `[]domain.Metadata` 구조체를 직접 JSON으로 직렬화한다.


2. **2-Step 배치 조회**
* 목록 조회(`List`) 시 `GROUP_CONCAT` 문자열 파싱 대신 두 번의 쿼리로 처리한다.
1. 조건(전체 또는 다중 태그 교집합 `HAVING COUNT(DISTINCT t.name) = N`)에 맞는 문서 `Metadata` 목록을 최신순으로 조회한다.
2. 조회된 문서 ID 목록으로 `WHERE dt.document_id IN (?, ...)` 단일 쿼리를 실행해 태그를 매핑한다.





## 3. API 명세

### REST API 엔드포인트

| 메서드 | 경로 | 설명 | 상태 코드 |
| --- | --- | --- | --- |
| `GET` | `/healthz` | Liveness 프로브 | `200 OK` |
| `GET` | `/readyz` | Readiness 프로브 (SQLite Ping) | `200 OK` / `503` |
| `POST` | `/api/v1/documents` | 문서 생성 (`title`, `content`, `tags` 필수) | `201 Created` / `400` |
| `GET` | `/api/v1/documents` | 문서 메타데이터 목록 조회 (`?tags=db,timeout` AND 필터링) | `200 OK` / `400` |
| `GET` | `/api/v1/documents/{id}` | 단일 문서 상세 조회 (`Metadata` + `Content`) | `200 OK` / `404` |
| `PUT` | `/api/v1/documents/{id}` | 문서 제목, 본문, 태그 전체 수정 | `200 OK` / `400` / `404` |
| `DELETE` | `/api/v1/documents/{id}` | 문서 삭제 (`ON DELETE CASCADE`) | `204 No Content` / `404` |
| `GET` | `/api/v1/tags` | 등록된 전체 태그 목록 조회 (사전순) | `200 OK` |