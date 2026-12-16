# Kudabox MVP Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Веб-приложение Kudabox: реестр контейнеров с ISO 6346, журнал событий + проекция состояния, аренда/начисления, осмотр с фото, обмен с 1С:Фреш (mock для демо, live-адаптер в архитектуре), сводка, 4 роли - полный MVP за 3 дня.

**Architecture:** Один Go-сервис, PostgreSQL, серверные страницы + htmx; журнал событий и проекция-строка обновляются одной транзакцией командного gateway (ADR-0003, R-04); вызов 1С - только после durable записи ExchangeRecord (DESIGN_GUIDELINES №9-10).

**Tech Stack:** Go 1.27.5, net/http ServeMux, html/template, htmx 2.0.x, PostgreSQL + pgx v5 + sqlc, goose, Excelize v2.11.1, testcontainers-go, docker-compose.

**Spec:** `docs/superpowers/specs/2026-12-14-kudabox-mvp-design.md`, `DONE_REVIEW.md` (контракты R-01..R-16), `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, приёмка - `docs/web-app-audit.md §1`.

## Имена и порядок задач

- Данил (А) ведёт T1a, T2, T3, T5, T7, T8, T14a. Владеет миграциями и общим шлюзом. Его задачи проверяет Илья.
- Илья (Б) ведёт T1b, T6, T9a, T9, T11, T12, T14b и необязательную T16. Владеет общей веб-обвязкой, правами, шаблонами, запуском и CI. Его задачи проверяет Данил.
- Анна (В) ведёт T4, T10, T13, T14c и T15. Владеет арендой, обменом с 1С и заглушкой. Её задачи проверяет Данил. Изменения Анны в `docker-compose.yml` принимает Илья.

Данил и Илья начинают в первый день с параллельных T1a и T1b. Затем Данил ведёт T2 → T3 → T5 → T7 → T8, а Илья начинает T6 и T9a. Анна подключается на втором этапе и ведёт T4 → T10 → T13. Если Анна не может начать T4 к началу второго этапа, владелец проекта до начала T4 определяет, кому передать T4 и T10, и назначает для каждой задачи проверяющего, который не является её автором.

Ответственный начинает каждую задачу в короткой ветке от свежего `main`. Изменение вливаем после ревью коллеги, который не является автором, и успешных проверок. Связку T10/T11 на общей версии принимает Анна. Если она недоступна, владелец проекта назначает проверяющего, который не участвовал в реализации связки. Вечером первого дня общий сценарий на `main` проходят Данил и Илья, после подключения Анны его проходят втроём. В T15 участвуют все трое, изменение по задаче проверяет Данил. [Командный процесс](../../team-workflow.md#имена-зоны-и-задачи-mvp)

## Global Constraints (входят в каждую задачу)

- Go module `kudabox`; версии: Go 1.27.5, pgx v5, Excelize v2.11.1, goose, htmx 2.0.x (закреплённый файл + checksum в репо), testcontainers-go.
- Сервер: `net/http` ServeMux (Go 1.22+ паттерны), `html/template`; без SPA, без ORM, без casbin; один путь миграций `internal/db/migrations/` (goose embed).
- Деньги: `int64` копейки (`*_minor`). Эталон: ставка 120000, 5 платных дней = base 600000. НДС: `taxMode` `vat_on_top` (600000 + vat 132000 = total 732000 при 22%) | `vat_included` (total 600000 → vat 108197, net 491803 при 22/122, округление по итогу документа); округление целочисленное в копейках; `vatRateBps` = 2200 из конфига.
- Правило дней: `day_rule`: `return_day_free` (default, demo assumption) | `both_edge_days`; `elapsed = returnedOn - issuedOn` в календарных днях timezone оператора (`Europe/Kaliningrad`); `periodDays = elapsed` для `return_day_free` (same-day = 0) и `elapsed + 1` для `both_edge_days` (same-day = 1); `freeApplied = min(freeDays, periodDays)` (первые N дней от выдачи); `paidDays = periodDays - freeApplied`; `baseMinor = paidDays * rateMinor`; возврат раньше выдачи - ошибка.
- Условия аренды фиксируются снапшотом при создании (rule, timezone, vat mode/rate, rounding, rate, freeDays, terms_version, ID событий). Конфиг после создания аренду не меняет.
- Типы событий: `GATE_IN, GATE_OUT, TRIP_ASSIGNED, TRIP_RELEASED, LEASE_ISSUED, LEASE_RETURNED, SURVEY_COMPLETED, REPAIR_DISPATCHED, REPAIR_COMPLETED, INVENTORY_CONFIRMED, CORRECTION`; `planned_or_actual` in {planned, actual}; `append_seq` монотонный per-container, выдаётся под блокировкой строки `containers`.
- Спорные входящие записи: immutable payload + `event_reviews` (pending/accepted/rejected, reviewed_by/at/reason); pending не меняет проекцию/аренду/начисление/1С; accept/reject один раз под блокировкой, идемпотентно на повторе; принятое событие уникально по `(source, external_id)` (непустой); диспетчер не подтверждает сырые финансовые факты.
- Роли: `dispatcher, lease_manager, terminal_worker, accountant`; RBAC command + record + field на сервере; `view_money` - lease_manager + accountant; подтверждение доли ремонта и 1С send/refresh - только accountant; сессия/роль перечитываются из БД; CSRF и optimistic version/operation token на мутирующих формах.
- Идемпотентность: реестр - нормализованный номер (upper, без пробелов, `[A-Z]{3}U[0-9]{7}` + checksum); события - `(source, external_id)` + `payload_hash`; файл - SHA-256 (не идентичность события); фото - `operation_id` + hash payload.
- Лимиты: фото ≤ 10 MB (JPEG/PNG; HEIC без проверенного конвейера - явный отказ), XLSX ≤ 10 MB, ≤ 10 000 строк, ≤ лимита листов; превышение - понятная ошибка.
- Режимы 1С: `INTEGRATION_MODE=live|mock` явно, fail-closed; mock видимо помечен; live-фейл не падает в mock; mock и live хранят mode и correlation_id.
- Коммиты: `<type>: <imperative summary>` (docs/feat/test/fix), логические чекпоинты. Типографика - ASCII в новых текстах.
- Конфиг: `config.yaml` + env `DATABASE_URL`, `LISTEN_ADDR` (`:8080`), `PHOTO_DIR` (`./data/photos`), `INTEGRATION_MODE`, `MOCK1C_URL`, `LEGACY_1C_*`.

## Review Focus (каждый получает тест в своей задаче)

1. Две одновременные выдачи аренды на один контейнер -> ровно одна аренда (тест T10); последовательные валидные операции обе успешны.
2. Повторная загрузка того же XLSX -> ноль новых записей (T7, T8); перепутанный профиль B/C падает на валидации раскладки, не потоком ошибок строк (T7).
3. Тот же `(source, external_id)` с другим payload -> `event_reviews` pending, состояние не меняется; accept/reject дважды применяется один раз (T5, T8).
4. Потеря ответа 1С / restart mock между send и refresh -> тот же счёт, без второго; first-observed номер не перезаписывается (T13).
5. Обрыв загрузки фото / потеря успешного ответа -> завершённый осмотр без файла невозможен, replay по `operation_id` возвращает существующее (T11).
6. Опечатка с остатком КЦ 10->0 и кириллический омоглиф -> отклонение/явная ошибка (T2); дубль по нормализованному номеру (T7).
7. Поздний факт, меняющий более новую ось -> pending (T3, T5); rebuild проекции совпадает (T5).

---

### Task 1: Скелет сервиса, БД, режимы, docker-compose [T1a Данил: SQL; T1b Илья: запуск]

**Files:**
- Create: `go.mod`, `cmd/kudabox/main.go`, `internal/config/config.go`, `internal/db/db.go`, `internal/db/migrations/0001_schema.sql` (реальная начальная схема: users, sessions, facilities, containers, container_events, event_reviews, container_state, leases, accruals, exchange_records, surveys, photos, repair_jobs, import_batches, import_rows), `internal/db/migrations/0002_seed_users_facilities.sql` (4 пользователя demo + demo-площадки; БЕЗ контейнеров), `internal/web/server.go` (`/healthz`, `/readyz`), `internal/web/templates/layout.html`, `internal/web/static/htmx.min.js` (+ sha256 в `internal/web/static/htmx.sha256`), `docker-compose.yml` (сервисы `app` и `postgres` (образ БД `postgres:16`), healthchecks, named volumes `pgdata` и `photos`), `config.yaml`, `Dockerfile`, `.env.example`
- Test: `internal/db/db_test.go`, `internal/config/config_test.go`

**Interfaces:**
- Produces: `config.Load(path string) (Config, error)` (env override; валидация: `INTEGRATION_MODE` in {live, mock}; live требует непустых `LEGACY_1C_*` и не стартует иначе; mock требует `MOCK1C_URL`); `db.Connect(ctx, url) (*pgxpool.Pool, error)`; `db.Migrate(pool) error`; `web.New(deps) *http.Server` с `GET /healthz` (liveness, 200 always `{"status":"ok"}`) и `GET /readyz` (DB ping + goose version = last, 200/503).
- Consumes: ничего.

T1a (Данил) создаёт `internal/db/migrations/0001_schema.sql` и `0002_seed_users_facilities.sql`. T1b (Илья) создаёт остальные файлы, включая конфигурацию, подключение БД, веб-обвязку, Compose и тесты. Части идут параллельно. Перед слиянием T1b Илья подключает миграции T1a и проверяет запуск с чистой базой.

- [ ] **Проверка T1a до слияния:** Данил применяет SQL отдельной утилитой `goose` на пустой одноразовой PostgreSQL, в том числе до появления `go.mod`. Переменную `KUDABOX_T1A_TEST_DSN` задаём локально для этой базы. DSN передаём без пароля, а для аутентификации используем локальные настройки PostgreSQL. В отчёт записываем команды и результаты, значения DSN и учётные данные оставляем в локальном окружении.

  ```bash
  : "${KUDABOX_T1A_TEST_DSN:?Set the DSN for the disposable T1a database}"
  export GOOSE_DRIVER=postgres GOOSE_DBSTRING="$KUDABOX_T1A_TEST_DSN"
  goose -dir internal/db/migrations up &&
    goose -dir internal/db/migrations status &&
    psql -X -v ON_ERROR_STOP=1 -d "$KUDABOX_T1A_TEST_DSN" \
      -c 'SELECT count(*) AS demo_users FROM users;' \
      -c 'TABLE facilities;' \
      -c 'SELECT count(*) AS registry_rows FROM containers;'
  ```

  Ожидаем обе применённые миграции (`0001_schema.sql`, `0002_seed_users_facilities.sql`), `demo_users = 4`, полный набор демо-площадок из `0002_seed_users_facilities.sql` и `registry_rows = 0`. Илья повторяет проверку и принимает изменение к слиянию. После слияния применённые файлы сохраняем неизменными, дальнейшие правки схемы и seed вносим новыми миграциями.

**Проверки T1b.** Ранний Compose запускает только `app` и `postgres`. В окружении приложения задаём `INTEGRATION_MODE=mock` и синтаксически корректный синтетический `MOCK1C_URL=http://mock-1c.invalid:8080`. В проверках запуска запросов к 1С нет. `/readyz` проверяет только доступность БД и актуальность миграций. Рабочий адрес постоянной заглушки появляется в T13.

- [ ] **Step 1: failing tests** - config: `INTEGRATION_MODE=live` без LEGACY_1C_* -> ошибка старта; `mock` без MOCK1C_URL -> ошибка; `mock` валиден -> ok. db: testcontainers postgres; Connect+Migrate; версия goose совпадает с последней миграцией; `/readyz` при живом DB 200; при остановленном DB (закрыть pool) `/readyz` 503, `/healthz` 200.
- [ ] **Step 2: run** `go test ./internal/db/ ./internal/config/ -v` -> FAIL.
- [ ] **Step 3: implement** config, pgxpool, goose embed up, server healthz/readyz; compose с healthcheck postgres (`pg_isready`), `depends_on: condition: service_healthy`, named volumes, app `restart: unless-stopped`.
- [ ] **Step 4: run** -> PASS. После подключения T1a и появления Go-модуля выполнить `go test ./... && go vet ./...`. С указанными параметрами mock выполнить `docker compose up -d --build postgres app`. После старта приложения `curl -fsS http://localhost:8080/healthz` и `curl -fsS http://localhost:8080/readyz` возвращают 200.
- [ ] **Step 5: commit** `feat: service skeleton with migrations, modes, readiness and compose`

### Task 2: Валидатор ISO 6346 [Данил]

**Files:**
- Create: `internal/domain/iso6346.go`
- Test: `internal/domain/iso6346_test.go`

**Interfaces:**
- Produces: `ValidateContainerNumber(raw string) (Normalized, error)`; `type Normalized struct { Number, OwnerCode, Category, Serial string }` (без поля size: коды размера/типа приходят отдельной колонкой); `Normalize(raw string) string`; `NormalizeForSearch(raw string) string` (частичный поиск без требования полной КЦ); ошибки `ErrFormat`, `ErrCheckDigit{Expected int}`, `ErrCategory`.
- Consumes: ничего. Consumed by: T7, T9.

- [ ] **Step 1: failing tests** - table: `CSQU3054383` ok (owner `CSQU`, category `U`, serial `305438`); `csqu 3054383` normalize ok; `CSQU3054384` -> ErrCheckDigit expected 3; remainder-10 case `CSQU3050080` -> valid (КЦ `0`); категория `J`/`Z` -> ErrCategory; кириллические омоглифы (`СSQU...` с кириллической С) -> ErrFormat; короткий -> ErrFormat; `[A-Z]{3}U[0-9]{7}` shape проверяется отдельно от checksum.
- [ ] **Step 2: run** -> FAIL.
- [ ] **Step 3: implement** алгоритм (буквы A=10..Z=38 с пропуском кратных 11, веса 2^0..2^9, mod 11, остаток 10 -> 0), нормализация ASCII upper/trim/space.
- [ ] **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: iso6346 validator with check digit and category rules`

### Task 3: Типы событий, reducer переходов, классификация сводки [Данил]

**Files:**
- Create: `internal/domain/events.go`, `internal/domain/state.go`, `internal/domain/classify.go`
- Test: `internal/domain/state_test.go`, `internal/domain/classify_test.go`

**Interfaces:**
- Produces:
  - `type EventType string`; `type PlannedActual string`; `type Event struct { Type EventType; Planned PlannedActual; FactDate time.Time; DateOnly bool; Reason string; Payload json.RawMessage }`; payload-типы из `domain-model.md §2`; `type AxisState struct { LocationMode string /*unknown|at_facility|in_transit*/; FacilityID *int64; LastFacilityID *int64; LoadStatus string; TripStatus string /*none|active*/; TripNumber string; TechCondition string }`;
  - `type Flags struct { HasActiveLease bool; HasActiveRepair bool; AwaitingSurvey bool }`;
  - `Reduce(cur AxisState, ev Event, flags Flags) (AxisState, error)` - чистый детерминированный reducer; ошибки `ErrTransition{Reason string}`; правила: TRIP_ASSIGNED запрещён при lease/repair/awaiting; GATE_IN при active lease меняет только location; REPAIR_DISPATCHED не меняет location; REPAIR_COMPLETED не меняет location; TRIP_RELEASED не отменяет in_transit и требует непустую причину `Event.Reason`; GATE_IN не снимает trip; SURVEY_COMPLETED wear->ok, damage|bad_repair->damaged; LEASE_ISSUED/LEASE_RETURNED проверяют предкомандные flags (для LEASE_RETURNED нужен `HasActiveLease=true` до закрытия аренды в той же команде); LEASE_RETURNED -> awaiting_survey + facility/load; INVENTORY_CONFIRMED -> все оси; CORRECTION -> явные новые значения осей. Матрица `planned_or_actual`: GATE_IN, GATE_OUT, LEASE_ISSUED, LEASE_RETURNED, SURVEY_COMPLETED, REPAIR_DISPATCHED, REPAIR_COMPLETED, INVENTORY_CONFIRMED, CORRECTION — только `actual`; TRIP_ASSIGNED — только `planned`; TRIP_RELEASED — `planned` или `actual`; пустые и иные комбинации отклоняются `ErrTransition`. Контракт передачи в T5/T10 (без изменений кода T5/T10 в этом PR): T5 сохраняет `Event.Reason` и передаёт предкомандные flags; T10/gateway обеспечивает точное совпадение активной аренды по `lease_id` и атомарность транзакции; replay/rebuild идёт через тот же `Reduce`.
  - `Classify(state AxisState, flags Flags, hasPendingReview, onOperatorSite bool) Bucket` - приоритет: `on_review` (только неразрешённое pending-ревью `hasPendingReview=true` | конфликт/противоречивые или невалидные оси; accepted/rejected-ревью решены и не удерживают в `on_review`) > `in_repair` > `in_use` (trip active | in_transit | active lease) > `idle` (известная гружёность `full`/`empty` + `ok` + `at_facility` с валидным `facility_id` на площадке оператора `onOperatorSite=true` + нет активных операций) > `unavailable` (awaiting_survey; валидные согласованные `unknown`-оси, включая unknown location/load/condition); `onOperatorSite` вычисляется по тому же снапшоту `facilities`, что и состояние, в T9/T12; `BucketSum(states) == len(states)`.
- Consumes: T2 (нормализация выше по стеку). Consumed by: T5, T9, T12.

- [ ] **Step 1: failing tests** - таблица (cur, ev, flags) -> AxisState/ErrTransition: минимум 15 кейсов, включая все запрещённые комбинации, GATE_IN у арендованного, in_transit без trip, RELEASE в пути, матрицу `planned_or_actual` по всем типам событий (разрешённые/запрещённые значения, пустое значение отклоняется); classify: матрица 8 состояний, проверка `sum==fleet`, приоритет on_review > in_repair > in_use > idle > unavailable, idle только при известном load (`full`/`empty`) на площадке оператора (`onOperatorSite=true`), resolved-ревью с `hasPendingReview=false` не даёт `on_review`.
- [ ] **Step 2: run** -> FAIL. **Step 3: implement**. **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: pure event reducer and fleet classification`

### Task 4: Расчёт аренды, НДС, интервалы [Анна]

**Files:**
- Create: `internal/domain/lease.go`
- Test: `internal/domain/lease_test.go`

**Interfaces:**
- Produces: `type DayRule string` (`return_day_free` | `both_edge_days`); `type TaxMode string` (`vat_on_top` | `vat_included`); `type Terms struct { DayRule DayRule; Timezone string; TaxMode TaxMode; VatRateBps int; Rounding string /*total|per_day*/; RateMinor int64; FreeDays int; Version string }`;
  `CalcRent(issued, returned time.Time, t Terms, loc *time.Location) (RentResult, error)`; `type RentResult struct { PeriodDays, FreeApplied, PaidDays int; BaseMinor, VatMinor, TotalMinor int64 }`; `IntervalsOverlap(aStart, aEndExclusive, bStart, bEndExclusive time.Time, rule DayRule) bool`; ошибки `ErrBadPeriod`.
- Consumes: ничего. Consumed by: T10.
- Values: 3-10 Dec 2026, return_day_free, free 2, rate 120000 -> Period 7, Paid 5, Base 600000; both_edge_days -> Period 8? (elapsed 7 + 1 = 8, free 2, paid 6, base 720000); same-day: return_day_free -> 0, both_edge_days -> 1; vat_on_top 22% -> 600000/132000/732000; vat_included 22/122 total rounding -> 600000/108197/491803; per-day rounding -> 108195; returned<issued -> ErrBadPeriod; overlap backdated rejected; adjacency allowed only non-overlapping; config change after issue amounts unchanged (snapshot).
- [ ] Steps: failing tests (8 кейсов) -> FAIL -> implement -> PASS -> commit `feat: rent calculation with rule, VAT, rounding and interval checks`

### Task 5: Командный gateway, схема БД, sqlc, журнал и reviews [Данил]

**Files:**
- Create: новая миграция в `internal/db/migrations/` (дополнить схему по контрактам после слияния `0001_schema.sql` из T1a), `internal/db/queries/*.sql`, `internal/containers/store.go`, `internal/containers/gateway.go`, `sqlc.yaml`
- Test: `internal/containers/store_test.go` (testcontainers)

**Interfaces:**
- Schema additions surface (см. `domain-model.md §1`): `containers(id, container_number unique, size_type_code, owner_code)`; `container_events(id, container_id, append_seq, event_type, planned_or_actual, fact_date, date_only, recorded_at, author_id, source, source_ref, external_id, reason, payload jsonb, payload_hash, UNIQUE(container_id, append_seq), UNIQUE(source, external_id) WHERE external_id <> '')`; `event_reviews(id, container_id, candidate_payload jsonb с payload_hash/existing_event_id/pending_reason, source, external_id, status, reviewed_by, reviewed_at, reason, accepted_event_id)`; `container_state(container_id pk, location_mode, facility_id, last_facility_id, location_event_id, load_status, load_event_id, trip_status, trip_number, trip_event_id, tech_condition, tech_event_id, availability_reason)`; view `container_availability(container_id, availability_reason)` (`needs_review` при любом pending); `leases` (partial unique active по container_id, CHECK interval); `accruals(kind, adjusts_accrual_id, ... )` + `UNIQUE(lease_id) WHERE kind='ORIGINAL'`; `exchange_records(...)`, `surveys`, `photos(survey_id unique, operation_id unique, ...)`, `repair_jobs` (partial unique active, CHECK 0<=share<=cost), `import_batches`, `import_rows`.
- Produces: `containers.Gateway.WithCommand(ctx, containerID, actor Actor, fn func(tx *Tx, locked Container) error) error` - одна транзакция: `SELECT ... FROM containers WHERE id=$1 FOR UPDATE`, authorize (callback), validate (callback), внутри вызываются `AppendEvent`, затем domain-записи; `containers.Store.AppendEvent(ctx, tx, containerID, authorID, source, sourceRef, externalID, ev domain.Event) (eventID int64, nextSeq int, err error)`: seq = `coalesce(max(append_seq),0)+1` для контейнера, hash payload; при занятом `(source, external_id)` и совпавшем hash -> `ErrDuplicate`; при занятом и другом hash -> создать `event_reviews` pending, вернуть `(0, 0, ErrConflict)`; `ReducedState(ctx, containerID) (AxisState, flags, err)`; `ApplyAcceptedReview(ctx, tx, reviewID, reviewerID, accept bool, reason string, correctionPayload)` - один раз под блокировкой, повтор -> идемпотентный результат; `RebuildAndCompare(ctx, containerID) (mismatch bool, err error)` - пересчёт reducer'ом из журнала и сверка всех осей и ссылок.
- Consumes: T1a, T3. Consumed by: T7-T13.
- Values: pending/reject не меняют `container_state` и проекцию; effective `availability_reason` читается из `container_availability` (`needs_review` при любом pending), rebuild сравнивает базовую причину; accept создаёт `CORRECTION` только с частичной provenance (refs/timestamps только изменившихся осей); `target_event_id` — существующее событие того же контейнера и равно `existing_event_id` кандидата, если задан; cross-container `external_id` конфликт reject-only (`ErrInvalid`, review остаётся pending; T9 скрывает accept по `ReviewRejectOnly`); повтор accept/reject идемпотентен для blank/того же семантического payload, другое действие/битый или другой payload -> `ErrReviewDecided`/409; статус и действие проверяются до payload; поздний/identity-конфликтный `REPAIR_DISPATCHED` после `Tx.CreateRepairJob` откатывает job/мутации команды к savepoint и коммитит только pending review с существующим `ReviewID` (`repair_jobs=0`, effective `needs_review`), грязный путь -> `ErrInvalid`; блокировка: containers row; HTTP внутри транзакции нет.

- [ ] **Step 1: failing integration tests** - append GATE_IN -> проекция обновлена, append_seq 1; повтор той же строки -> ErrDuplicate, seq не растёт; тот же external_id другой payload -> ErrConflict + event_reviews pending, состояние не меняется, нет события с пустым external_id; accept review -> проекция меняется один раз, повтор accept идемпотентен, reject после accept -> 409; forced failure связанной записи (например начисление) -> откат всех изменений; **одновременный один и тот же запрос** (2 goroutines на один контейнер: один GATE_IN с одним ключом) -> один успех, один ErrDuplicate; **последовательные валидные** (два разных GATE_IN) -> оба успешны, append_seq 1,2; RebuildAndCompare -> mismatch=false; после ручного удаления проекции -> rebuild даёт совпадение. Дополнительно для T5/T8: поздний/identity-конфликтный `REPAIR_DISPATCHED` после `CreateRepairJob` -> `ErrConflict` с существующим pending `ReviewID`, `repair_jobs=0`, событие/проекция не изменились, effective `needs_review`; movement-only `CORRECTION` сохраняет `tech_event_id`/`tech_at`; cross-container `external_id` accept -> `ErrInvalid` и review pending, reject работает; повтор accept с пустым/тем же semantic payload -> nil, другой/битый/противоположный -> `ErrReviewDecided`.
- [ ] **Step 2: run** -> FAIL. **Step 3: implement** schema + sqlc + gateway/store (одна транзакция = одно бизнес-изменение; без внешних вызовов). **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: command gateway, event journal, reviews and transactional projection`

### Task 6: Вход, сессии, RBAC command+record+field [Илья]

**Files:**
- Create: `internal/web/auth.go`, `internal/web/rbac.go`, `internal/web/handlers_login.go`, `internal/web/templates/login.html`
- Использовать четыре демоучётные записи из T1a. Если их данные нужно уточнить для входа, Данил добавляет новую миграцию в `internal/db/migrations/`.
- Test: `internal/web/rbac_test.go`, `internal/web/auth_test.go`

**Interfaces:**
- Produces: `RequireRole(action string)` middleware; `Authorize(role, action string, rec RecordScope) error`; `FieldVisible(role, field string) bool`; RBAC-матрица `command × record × field`: чтение карточки/таймлайна - все (финансовые поля только `view_money` = lease_manager, accountant); импорт реестра/сверка/движения/назначения/release/разбор операционных конфликтов - dispatcher write; аренда условия/выдача - lease_manager write; возврат/осмотр/фото загрузка/просмотр/ремонт dispatch+operational complete - terminal_worker write; подтверждение доли/плательщика ремонта, отправка/сверка 1С, корректировки начислений - accountant write; `GET /photos/{id}` - authentication + `view_photo` + object scope; CSRF-токен на мутирующих формах; `OperationToken{Version int64}` (optimistic) и отказ 409 при stale; `CurrentAuthor(r) (id int64, role string, err error)` перечитывает из БД.
- Values: seed users `dispatcher/lease_mgr/terminal/accountant` (bcrypt demo-only).
- Consumes: T1, T5. Consumed by: все страницы.

- [ ] **Step 1: failing tests** - login ok/401; RequireRole 403; матрица action × role × record: минимум 20 кейсов (dispatcher не пишет финансовое; terminal не видит сводку расходов и не отправляет 1С; lease_manager читает расход на ремонт, не подтверждает долю; accountant подтверждает и отправляет); FieldVisible: сумма скрыта для dispatcher/terminal; stale operation token -> 409; запрос без CSRF -> 403; смена роли в БД между запросами -> доступ пересчитан.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: sessions and command-record-field authorization`

### Task 7: Импорт реестра из XLSX с профилем листа [Данил]

**Files:**
- Create: `internal/imports/registry.go`, `internal/imports/profile.go`, `internal/web/handlers_import.go`, `internal/web/templates/import_registry.html`
- Test: `internal/imports/registry_test.go`

**Interfaces:**
- Produces: `type SheetProfile struct { SheetName string; NumberColumn string; TypeColumn string }` (для листа "БПК Репозиция": **NumberColumn = C, TypeColumn = B**); `ValidateLayout(rows [][]string, p SheetProfile) error` (проверяет заголовки/раскладку до разбора строк; перепутанный профиль -> ошибка раскладки, не поток ошибок строк); `ParseRegistry(r io.Reader, p SheetProfile, limit RowLimit) ([]RegistryRow, error)`; `type RegistryRow struct { RowNo int; Sheet string; NumberRaw string; SizeTypeRaw string; Status string /*ok|error|duplicate|conflict|invalid|not_processed*/; ExpectedDigit int; Reason string }`; `ConfirmRegistry(ctx, batchID, selectedRowIDs, authorID) (outcomes []RowOutcome, err error)` - staged batch в БД, браузер присылает только batch id + выбранные строки; повторная проверка актора и данных; SHA-256 файла + dedup по нормализованному номеру.
- Values: synthetic fixture в форме `B=type, C=number`; valid/duplicate/type-conflict строки; 1000 valid + 1 duplicate + 1 bad checksum -> 1000 created, 1 duplicate, 1 error; replay -> 0 created; category J/Z -> error; конфликт типа -> conflict.
- Consumes: T2, T5. Consumed by: T14.

- [ ] **Step 1: failing tests** - 3 строки (валид, ошибка КЦ expected 3, ` csqu 3054383 ` duplicate); перепутанный профиль B/C -> layout error до разбора строк; повтор файла -> 0 новых; 10001 строка -> лимит; staged batch resume после обрыва -> без дублей; конфликт типа по одному номеру -> conflict.
- [ ] Steps 2-5: FAIL -> implement (excelize `Rows()` потоково; лимиты байт/строк/листов) -> PASS -> commit `feat: registry import with sheet profile validation, staged batch and dedup`

### Task 8: Импорт событий v1 и разбор конфликтов [Данил]

**Files:**
- Create: `internal/imports/events.go`, `internal/web/handlers_import_events.go`, `internal/web/templates/import_events.html`
- Test: `internal/imports/events_test.go`

**Interfaces:**
- Produces: `ParseEvents(r io.Reader, limit RowLimit) ([]EventRow, error)`; фиксированный шаблон v1 колонок: `container_number, event_type (только GATE_IN|GATE_OUT|TRIP_ASSIGNED|TRIP_RELEASED), planned_or_actual, fact_date, fact_time?, facility?, load_status?, trip_number?, reason, row_id`; producer namespace (имя источника) + `row_id` = `external_id`; `ConfirmEvents(ctx, batchID, selectedRowIDs, authorID)` -> через `Gateway`/`AppendEvent`; конфликт -> `event_reviews`; отчёт `created/duplicate/conflict/invalid/not_processed`; маршруты разбора: `POST /reviews/{id}/accept` (только dispatcher; accept с причиной и (для операционных) новыми значениями), `POST /reviews/{id}/reject` (причина). Excel не может выразить аренду/осмотр/ремонт/коррекции. Для pending-коррекции сервер подставляет текущий `tech_condition` только для полноты payload; provenance неизменённых осей сохраняется. Повтор решения после accept: nil/`null`/тот же семантический payload -> nil, другой/битый/`{}`/массив -> `ErrReviewDecided` (409); pending cross-container `external_id` конфликт помечается `ReviewRejectOnly` (accept -> `ErrInvalid`/400, reject работает, T9 скрывает accept).
- Consumes: T3, T5, T7. Consumed by: T9.

- [ ] **Step 1: failing tests** - валидная строка GATE_IN -> событие + проекция; повтор -> duplicate; тот же row_id другой payload -> conflict + pending review, проекция не меняется; accept review один раз -> проекция меняется, повтор -> идемпотентно; reject -> без изменений; неизвестный event_type -> error строки; контейнер вне реестра -> row error «нет в реестре»; попытка прислать LEASE_ISSUED через Excel -> invalid.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: fixed v1 events import with conflict reviews`

### Task 9: Парк, карточка, формы событий [Илья]

**Files:**
- Create: `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/templates/container_card.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_containers_test.go` (integration, testcontainers + seed users/facilities)

**Interfaces:**
- Produces (routes): `GET /containers?q&facility&load&trip&tech&availability` - таблица с колонками (номер, location_mode/last facility, гружёность, перевозка active/none, техсостояние) + фильтры conjunctive + счётчики + чипы активных фильтров, пустой результат с кнопкой сброса; `GET /containers/{number}` - карточка: четыре оси раздельно, каждая с подтверждающим событием и временем (`*_event_id`), effective `availability_reason` из `container_availability`, timeline (факт/внесение/автор/источник/причина, append_seq), финансовые поля только при `view_money`; формы htmx: GATE_IN, GATE_OUT, TRIP_ASSIGNED, TRIP_RELEASED (причина), `INVENTORY_CONFIRMED` (ручная форма по одному контейнеру), `CORRECTION` (выбор исходного события + типизированные новые значения + причина; доступно dispatcher для операционного, accountant для финансового); все формы несут CSRF и version token. Разбор конфликтов: pending cross-container `external_id` конфликт (`ReviewRejectOnly`) показывает подсказку и только reject-форму, accept скрыт; решённые ревью показывают итоговый статус без форм.
- T9a (Илья, результат первого дня): `GET /containers` (таблица, поиск, фильтры), `GET /containers/{number}`, ручная форма `GATE_IN` через Gateway с правами T6 и version token. Подготовку списка, карточки и формы T9a начинаем на общих фикстурах до готовности T5 и T6. Обе задачи нужны для подключения Gateway и прав, полного прогона тестов T9a и слияния. Остальные формы карточки и связку с импортом и разбором конфликтов принимаем после T8 на общей версии.
- Consumes: T5, T6 для T9a. T8 требуется для полной приёмки T9. Consumed by: T10, T11, T12. Классификация/фильтр `availability` использует `Classify` с тем же приоритетом, что domain-model §6: `onOperatorSite` берётся из того же снапшота `facilities`, что и состояние; принятые/отклонённые ревью не удерживают в `on_review`.

- [ ] **Step 1 (T9a):** добавить тесты с двумя контейнерами. Поиск `csqu 3054383` находит номер, фильтры facility+tech применяются вместе, счётчик совпадает с числом строк, сброс работает. Карточка показывает четыре оси и подтверждающие события. POST `GATE_IN` от диспетчера возвращает 303 и обновляет карточку, от бухгалтера возвращает 403, с устаревшим version token возвращает 409. Без `view_money` поле скрыто, запрос отклоняется.
- [ ] **Step 2 (T9a):** после T5 и T6 интегрировать список, карточку и `GATE_IN` с Gateway и правами T6, выполнить полный прогон тестов T9a и зафиксировать `feat: fleet table, container card and gate-in form`. Данил проверяет T9a отдельным изменением. После его ревью и успешных проверок влить T9a в `main` для прогона первого дня.
- [ ] **Step 3 (полная T9):** добавить тесты остальных форм, включая обновление осей через `INVENTORY_CONFIRMED` и обновление проекции через `CORRECTION` с подтверждением. Исходная запись остаётся в истории. После T8 проверить связку с импортом и разбором конфликтов на общей версии и повторить проверки T9a.
- [ ] **Step 4 (полная T9):** после успешных проверок зафиксировать `feat: remaining container event forms with versioning` и влить после отдельного ревью Данила.

<a name="task-10-аренда-и-начисления-в"></a>

### Task 10: Аренда и начисления [Анна]

**Files:**
- Create: `internal/leases/store.go`, `internal/web/handlers_leases.go`, `internal/web/templates/accruals.html`
- Test: `internal/leases/store_test.go` (integration)

**Interfaces:**
- Produces: `leases.Store.Issue(ctx, containerID, lessee, issuedOn, freeDays, rateMinor, authorID) (leaseID int64, err error)` - через Gateway, проверка Flags и отсутствия пересечения интервалов (включая backdated), снапшот `Terms` (rule/timezone/vat mode+rate/rounding/version); `type ReturnResult struct { ReturnEventID int64; AccrualID int64 }`; `Return(ctx, leaseID, returnedOn, facility, loadStatus, authorID) (ReturnResult, error)` - одна транзакция: `LEASE_RETURNED` + проекция + закрытие аренды + `ORIGINAL` начисление (`CalcRent`, даты периода, ID событий выдачи/возврата, seq `A-%04d`). После commit возвращает сохранённые ID события возврата и его начисления. Точный повтор возвращает те же ID без новых записей, изменённые данные для того же возврата вызывают конфликт; `GetAccrual(id)`, `ListAccruals(filter)`; маршруты `POST /containers/{number}/lease/issue` (lease_manager), `POST /leases/{id}/return` (terminal_worker), `GET /accruals` (view_money).
- Consumes: T3, T4, T5, T6, T9. Consumed by: T11, T13.

- [ ] **Step 1: failing tests** - эталон -> accrual base 600000, vat/total по режиму; same-day оба правила; overlap/backdated overlap отклонены; adjacency после ordered return допустима; два одновременных Issue -> ровно один успех (Review Focus 1); повторный Return возвращает те же `ReturnEventID` и `AccrualID`, без нового события и начисления (уникальность исходного начисления по `lease_id`); `ReturnEventID` совпадает с событием `LEASE_RETURNED`, на которое ссылается начисление; повтор возврата с изменёнными данными вызывает конфликт; попытка второго ORIGINAL в БД -> ошибка; изменение конфига после Issue -> сумма не меняется; возврат раньше выдачи -> ошибка; финансы недоступны terminal (403).
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: lease lifecycle with frozen terms and single original accrual`

<a name="task-11-осмотр-и-фото-с-телефона-б"></a>

### Task 11: Осмотр и фото с телефона [Илья]

**Files:**
- Create: `internal/inspections/store.go`, `internal/photos/photos.go`, `internal/web/handlers_survey.go`, `internal/web/templates/survey_form.html`
- Test: `internal/inspections/photos_test.go`, `internal/web/handlers_survey_test.go`

**Interfaces:**
- Produces: `photos.Store(dir string).SaveTemp(r io.Reader, maxBytes int64) (tmpPath string, err error)` - bounded bytes, проверка пикселей/мегапикселей до decode, decode+re-encode stdlib JPEG/PNG с удалением EXIF/GPS; HEIC -> `ErrUnsupportedImage` с понятным сообщением; `Finalize(tmpPath) (finalPath string, err error)` - atomic rename в `PHOTO_DIR`; `DeleteOrphans(grace time.Duration)` - только unreferenced; `inspections.Store.CreateSurvey(ctx, containerID, returnEventID, verdict, damageType, cedexCode, description, authorID, operationID, tmpPath) (surveyID int64, err error)` - одна транзакция: survey + photo + SURVEY_COMPLETED + проекция, `operation_id` unique, hash payload; `GET /photos/{id}` проверяет login + view_photo + scope, headers nosniff/Content-Disposition; форма `GET/POST /containers/{number}/survey` (accept="image/jpeg,image/png", camera optional, preview/retake, ошибки сохраняют описание/вердикт, телефон 320/375px); verdict wear→ok, damage|bad_repair→damaged; одно фото на осмотр.
- Карточка и форма: действие "Оформить осмотр" показывается, только если проекция `awaiting_survey` и её `tech_event_id` ссылается на подтверждённое событие `LEASE_RETURNED` этого контейнера. Источник `returnEventID` для формы — `tech_event_id` текущей проекции.
- При сохранении сервер в транзакции сначала проверяет права на действие и доступ к контейнеру, затем `CreateSurvey` проверяет `operation_id` и хеш данных до проверки текущей проекции. Точный повтор возвращает существующий осмотр даже после смены состояния. Повтор с изменёнными данными вызывает конфликт. Для нового осмотра `CreateSurvey` читает текущую проекцию в той же транзакции, пока общий Gateway удерживает блокировку строки реестра `containers` (`FOR UPDATE`). Проверяет состояние `awaiting_survey` и совпадение `returnEventID` с `tech_event_id` проекции. Событие по этому ID должно быть подтверждённым `LEASE_RETURNED` того же контейнера. При нарушении любого из этих условий сервер возвращает 409 без создания осмотра.
- Consumes: T3, T5, T6. До готовности T10 разработка и отдельные проверки T11 идут на общих фикстурах. Для приёмки связки T10/T11 на общей версии требуется готовая T10. Consumed by: T12, T15.

- [ ] **Step 1: failing tests** - успешный осмотр -> survey+photo+событие+проекция; неавторизованный GET фото -> 403; прямой путь вне обработчика недоступен; обрыв multipart -> survey не создан, tmp удалён; ошибка decode/rename/DB -> отдельные тесты; потеря успешного ответа + replay operation_id -> существующий survey, не дубль; повтор с другим телом тем же operation_id -> конфликт; 11 MB -> ошибка; spoofed MIME (text под image/jpeg) -> reject; EXIF/GPS вырезаны (проверка байтов re-encoded файла); HEIC -> ErrUnsupportedImage с сообщением; один survey = одно фото (вторая запись -> ошибка); форма сохраняет введённый текст при ошибке; заголовки ответа фото; устаревшая форма после смены состояния, событие чужого контейнера и ID события другого типа дают 409 без создания осмотра; два подтверждённых возврата одного контейнера: текущая проекция `awaiting_survey` относится к новому возврату, а новый запрос осмотра с ID более раннего подтверждённого возврата и остальными валидными данными даёт 409 без создания осмотра; точный повтор после смены состояния возвращает существующий осмотр только при наличии прав; запрос без прав отклоняется и при точном повторе.
- [ ] **Приёмка связки после T10** — после возврата сотрудник заново открывает карточку на телефоне в новой сессии и видит "Оформить осмотр". При сохранении фото осмотр ссылается на тот же `returnEventID`/`LEASE_RETURNED`, что и начисление T10. Повтор сохранения возвращает существующий осмотр.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: mobile survey with staged photo commit boundary`

<a name="task-12-ремонт-и-сводка-б"></a>

### Task 12: Ремонт и сводка [Илья]

**Files:**
- Create: `internal/web/handlers_repair.go`, `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`
- Test: `internal/web/handlers_summary_test.go` (integration), `internal/inspections/repair_test.go`

**Interfaces:**
- Produces: маршруты `POST /containers/{number}/repair/dispatch` (terminal_worker; требует confirmed damaged; contractor facility; один активный job; место не меняет); `POST /repair/{id}/complete` (terminal_worker; `completed_at > dispatched_at`, result ok|damaged, cost_minor, payer, proposed company_share_minor; CHECK `0<=share<=cost`; unknown share -> NULL pending); `POST /repair/{id}/confirm-share` (только accountant: payer, company_share_minor; `share_confirmed_by/at`); `GET /summary` - классификация `Classify` по единому приоритету (domain-model §6: `on_review` только неразрешённое pending-ревью/конфликт/невалидные оси; `idle` только при известном load `full`/`empty` и `ok` на площадке оператора; `onOperatorSite` из того же снапшота `facilities`), суммы корзин = парк, drill-down `GET /containers?availability=...` тем же предикатом в одном снапшоте, as-of время при другом; расходы на ремонт за период `[from, to)` в timezone оператора только с confirmed share, раскрытие в список ремонтов; agent-поля скрыты без view_money.
- Values: после confirm-share 480000 -> расходы декабря +480000, ровно один раз; unknown share не ноль, pending; 0 share -> 0.
- Consumes: T5, T10, T11. Consumed by: T15.

- [ ] **Step 1: failing tests** - survey wear->ok, damage->damaged; dispatch при ok -> ошибка; второй активный job -> ошибка; dispatch не меняет location; complete с share>cost -> ошибка; unknown share не попадает в метрику, показывается pending; accountant confirm 480000 -> метрика +480000 один раз; terminal worker не видит сумму (403); суммы корзин = числу контейнеров; tile == drill-down count в одном снапшоте; период half-open.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: repair workflow with accountant-confirmed share and fleet summary`

### Task 13: Режимы 1С, заглушка и обмен [Анна]

**Files:**
- Create: `cmd/mock1c/main.go` (своя БД/volume `mockdata`, persistent), `internal/exchange/client.go`, `internal/exchange/store.go`, `internal/exchange/live.go` (OData adapter skeleton + preflight/post/read-back), `internal/web/handlers_exchange.go`, Modify: `internal/web/templates/accruals.html` (видимая метка режима, correlation id, кнопки Передать/Обновить статус, статусы словами), `docker-compose.yml` (добавить сервис `mock-1c` с `mockdata` и задать приложению его рабочий `MOCK1C_URL` для локального демо, сохранив `app` и `postgres`). Изменения Compose принимает Илья.
- Test: `internal/exchange/exchange_test.go` (integration; реальный HTTP к httptest/mock; testcontainers)

**Interfaces:**
- Produces: `exchange.Service` c `mode` из конфига (fail-closed); запись `exchange_records` durable до HTTP: `external_id = "accrual-{id}"`, `mode`, `correlation_id`; transport_state `pending → request_in_progress → accepted_by_transport → document_known` (+ `needs_reconciliation`, `transport_failed`); document_state `unknown → pending → missing|issued|rejected`; монотонные переходы (stale/out-of-order не понижает статус); `first_*` не перезаписывается, изменения в append-only history. `Send(ctx, accrualID)` (accountant): claim under short tx, HTTP вне транзакции, timeout; `RefreshStatus(ctx, accrualID)`: GET `/invoices/by-accrual/{external_id}`; на любую неоднозначность — lookup, при отсутствии ответа `needs_reconciliation`, без авто-повтора. Mock: DB/volume, `POST /accruals` (Idempotency-Key + canonical hash; тот же ключ+тело -> 200 replay, другое тело -> 409 `payload_mismatch`; in-flight -> `request_in_progress`), `GET /invoices/by-accrual/{id}` -> transportStatus/documentStatus/firstObserved*/current*/history; machine codes `request_in_progress, payload_mismatch, business_rejected, not_found, reconciliation_required`; 24h — только mock. Live adapter: `PreflightByExternalID`, `CreateDraft`, `Post()`, `ReadByRefKey(Number/Posted)`; при отсутствии unique external identity — авто-повтор запрещён, ambiguity -> hold; live-mode failure никогда не вызывает mock.
- Consumes: T5, T10, T6. Consumed by: T14, T15.

- [ ] **Step 1: failing tests** - Send -> запись до HTTP (порядок через задержку/хук), транспортное состояние accepted; Refresh -> `issued` с `first_invoice_number=DEMO-0001`, `first_ref_key`; потеря ответа (mock возвращает 500 после persist) -> повторный Refresh находит тот же счёт, count один; **restart mock (новый инстанс с тем же volume) между send и refresh** -> тот же счёт и ключ; same key diff body -> 409/`needs_reconciliation`; in-flight same key -> `request_in_progress`; number change в mock -> first_* сохранён, history appended, stale ответ не понижает; `INTEGRATION_MODE=live` без настроек -> старт падает; mock mode visible in exchange record + UI; POST send от terminal_worker -> 403; в live mode ошибка не переходит в mock (unit на клиенте); 2xx не считается issued без read-back.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: integration modes, persistent 1c mock and idempotent exchange`

### Task 14: Синтетика, пустой реестр, чистый запуск [T14a Данил: синтетика; T14b Илья: CI/запуск; T14c Анна: сквозной smoke]

**Files:**
- T14a (Данил): Create `testdata/make_demo_registry.go` (go run: 1000 валидных номеров включая CSQU3054383, затем дубль `csqu 3054383` и ошибка КЦ `CSQU3054384`; лист `БПК Репозиция` с колонками B=type, C=number), `testdata/demo_events.xlsx` (v1 шаблон: GATE_IN, TRIP_ASSIGNED TRIP-2048, TRIP_RELEASED, GATE_IN; producer namespace + row_id), `testdata/sample.jpg` (или генерируемый валидный JPEG).
- T14b (Илья): Create `.github/workflows/ci.yml` (vet/test/govulncheck; compose health/ready smoke) и базовую проверку чистого запуска.
- T14c (Анна): Create `scripts/smoke.sh` после T13. Скрипт проверяет полный маршрут и права через curl, полный прогон выполняется в T15.
- Test: T14a проверяет генератор и прогоняет данные через парсеры T7/T8. T14b проверяет запуск и CI. T14c проверяет синтаксис скрипта перед слиянием, полный маршрут проверяется в T15.

**Interfaces:**
- Produces: чистая база (только seed users/facilities; реестр пуст) -> импорт реестра через UI -> `INVENTORY_CONFIRMED` ручной формой -> импорт событий -> аренда/возврат -> осмотр -> ремонт -> 1С -> сводка.

- [ ] **Step 1 (T14a, Данил):** сгенерировать оба XLSX в первый день. По мере готовности T7 и T8 проверить их парсерами. Для реестра ожидаются 1000 created, 1 duplicate, 1 error, при повторе 0 created, при перепутанном профиле layout error.
- [ ] **Step 2 (T14b, Илья):** завести CI в первый день и проверить команду `go vet ./... && go test ./... && govulncheck ./...`. Когда сервисы T1b готовы, проверить чистый запуск только `app` и `postgres` командой `docker compose up -d --build postgres app`, с теми же `INTEGRATION_MODE=mock` и синтетическим `MOCK1C_URL`, что и в T1b. Проверить `/healthz` и `/readyz` (доступность БД и актуальность миграций). Запросов к 1С в этом прогоне нет. Если для чистого прогона нужен `docker compose down -v`, выполнять его только на проверенном одноразовом локальном демостенде с разрешением владельца по [порядку работы](../../engineering/policy/OPERATING_MODEL.md). Записать, какие тома удалены.
- [ ] **Step 3 (T14c, Анна):** после T13 подготовить `scripts/smoke.sh` для логина четырёх ролей, импорта, формы `INVENTORY_CONFIRMED`, маршрута до счёта и проверок прав. Перед слиянием выполнить `bash -n scripts/smoke.sh`. Полный прогон выполнить в T15.
- [ ] **Step 4:** каждый владелец фиксирует свою часть отдельным изменением с результатом её проверки.

### Task 15: Приёмка, отказы, репетиция [Анна ведёт; проверяют все]

**Files:**
- Create: `docs/development/acceptance-run.md` (результаты прогона по `web-app-audit.md §1` в объёме ярусов 1-2 и матрице `DONE_REVIEW.md`)

**Interfaces:**
- Produces: заполненный чек-лист с фактическими результатами и указанием NOT RUN.
- Consumes: T14c для полного прогона `scripts/smoke.sh`.

Анна ведёт прогон и записывает результаты. Данил проверяет импорт и журнал, Илья проверяет роли, телефон и сводку, Анна сверяет расчёт, счёт и заглушку.

- [ ] **Step 1:** `go vet ./... && go test ./... && govulncheck ./...` зелёные; CI зелёный.
- [ ] **Step 2:** полный прогон `scripts/smoke.sh` и ручная приёмка на чистой базе: 11 шагов демо-сценария, 4 роли, второй контейнер, повтор импорта, две одновременные выдачи, потеря ответа 1С + restart mock, stale форма после смены роли, прямой URL фото, перезапуск compose (фото/счёт/ключ на месте), мобильный осмотр на реальном телефоне (HTTPS или localhost), лимиты/ошибки сохранённого текста.
- [ ] **Step 3:** зафиксировать PASSED/NOT RUN честно.
- [ ] **Step 4: commit** `test: acceptance run evidence`

### Task 16 (опционально, вне критического пути): очередь «требует внимания» и выгрузка XLSX [Илья]

**Files:**
- Create: `internal/web/handlers_attention.go`, `internal/web/handlers_export.go`, Modify: `templates/summary.html`

**Interfaces:**
- Produces: `GET /attention` (pending reviews, активные аренды без возврата, начисления awaiting exchange); `GET /containers/export?...` (XLSX по тем же фильтрам).

- [ ] Только после прохождения Task 15; тест экспорта; commit `feat: attention queue and filtered export`.
