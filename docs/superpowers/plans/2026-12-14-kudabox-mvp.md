# Kudabox MVP Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Веб-приложение Kudabox: реестр контейнеров с ISO 6346, журнал событий + проекция состояния, аренда/начисления, осмотр с фото, обмен с заглушкой 1С:Фреш, сводка, 4 роли - полный MVP за 3 дня.

**Architecture:** Один Go-сервис, PostgreSQL, серверные страницы + htmx; журнал событий и проекция-строка обновляются одной транзакцией (ADR-0003); вызов 1С - только после durable записи ExchangeRecord (DESIGN_GUIDELINES №9-10).

**Tech Stack:** Go 1.27, net/http ServeMux, html/template, htmx 2.x, PostgreSQL + pgx v5 + sqlc, goose, Excelize v2.11, testcontainers-go, docker-compose.

**Spec:** `docs/superpowers/specs/2026-12-14-kudabox-mvp-design.md` (читать вместе с планом; домен - `docs/domain/domain-model.md`, приёмка - `docs/web-app-audit.md §1`).

## Global Constraints (копируются дословно из спеки; входят в каждую задачу)

- Go module: `kudabox`; версии: pgx v5, Excelize v2.11.1, goose, htmx 2.0.x (локальный файл в `internal/web/static/`), testcontainers-go.
- Сервер: `net/http` ServeMux (Go 1.22+ паттерны), `html/template`; без SPA, без ORM, без casbin.
- Деньги: `int64` копейки (`*_minor`). Пример-эталон: ставка 120000, 5 платных дней = 600000 (= 6 000 rub). НДС: `vat_rate` из конфига (0.22), `vat_amount_minor = round(amount_minor * vat_rate)`; в демо `amount_minor` - без НДС.
- Правило дней аренды: конфиг `day_rule`: `return_day_free` (default, demo assumption) | `both_edge_days` (ADR-0004).
- Типы событий (machine-readable, английские): `GATE_IN, GATE_OUT, TRIP_ASSIGNED, TRIP_RELEASED, LEASE_ISSUED, LEASE_RETURNED, SURVEY_COMPLETED, REPAIR_DISPATCHED, REPAIR_COMPLETED, INVENTORY_CONFIRMED, CORRECTION`; поле `planned_or_actual` in {planned, actual}.
- Роли: `dispatcher, lease_manager, terminal_worker, accountant`; право проверяется на сервере для каждой операции и записи.
- Идемпотентность: реестр - нормализованный номер (upper, без пробелов); события - пара `(source, external_id)`; файл - SHA-256. Повтор с теми же данными = SKIP, тот же ID с другими данными = конфликт (needs_review).
- Спорные события: `needs_review=true` не меняют проекцию до подтверждения диспетчером (domain-model §2).
- Лимиты: фото <= 10 MB (JPEG/HEIC), XLSX <= 10 MB и <= 10000 строк; превышение - понятная ошибка по строке/полю.
- Коммиты: `<type>: <imperative summary>` (docs/feat/test/fix), только логические чекпоинты (policy/OPERATING_MODEL.md). Типографика проектных текстов - ASCII (policy/STYLE.md §6).
- Конфиг: `config.yaml` (в корне, для разработки) + env: `DATABASE_URL`, `LISTEN_ADDR` (default `:8080`), `PHOTO_DIR` (default `./data/photos`).

## Review Focus (непроверенные входы; каждый получает тест в своей задаче)

1. Две одновременные выдачи аренды на один контейнер -> ровно одна аренда, вторая 409 (тест: T10).
2. Повторная загрузка того же XLSX -> ноль новых записей, отчёт "уже существуют" (тесты: T7, T8).
3. Событие с тем же `(source, external_id)` и другими данными -> конфликт, состояние не меняется (тест: T8).
4. Ответ 1С потерян, повторный запрос статуса -> тот же номер счёта, без второго счёта (тест: T13).
5. Обрыв загрузки фото -> записи осмотра без успешно сохранённого файла не существует (тест: T11).
6. Номер с контрольной цифрой 10, записанной как 0, и опечатка, дающая валидный номер -> валидатор отклоняет дубль реестра по номеру, тест случай 10->0 (тест: T2).

---

### Task 1: Скелет сервиса, БД, docker-compose [В]

**Files:**
- Create: `go.mod`, `cmd/kudabox/main.go`, `internal/config/config.go`, `internal/db/db.go`, `internal/db/migrations/0001_schema.sql` (пустой placeholder schema, тело в T5), `internal/web/server.go` (только `/healthz`), `internal/web/templates/layout.html`, `internal/web/static/htmx.min.js`, `docker-compose.yml`, `config.yaml`, `Dockerfile`
- Test: `internal/db/db_test.go`

**Interfaces:**
- Produces: `config.Load(path string) (Config, error)`; `db.Connect(ctx, url) (*pgxpool.Pool, error)`; `db.Migrate(pool) error` (goose, embed `migrations`); `web.New(deps) *http.Server` с маршрутом `GET /healthz` -> 200 `{"status":"ok"}`.
- Consumes: ничего.

- [ ] **Step 1: failing test** - `db_test.go`: testcontainers postgres; `Connect` + `Migrate` проходят, `SELECT count(*) FROM goose_db_version >= 1`; запрос `GET /healthz` на `httptest.Server` -> 200.
- [ ] **Step 2: run** `go test ./internal/db/ -v` -> FAIL (нет функций).
- [ ] **Step 3: implement** config (yaml + env override), pgxpool, goose embed up, server с healthz; docker-compose: postgres:16-alpine + app (build) + mock-1c placeholder (пока stub-контейнер с http 404).
- [ ] **Step 4: run** -> PASS; `docker compose up -d && curl localhost:8080/healthz` -> ok.
- [ ] **Step 5: commit** `feat: service skeleton with migrations, config and compose`

### Task 2: Валидатор ISO 6346 [А]

**Files:**
- Create: `internal/domain/iso6346.go`
- Test: `internal/domain/iso6346_test.go`

**Interfaces:**
- Produces: `ValidateContainerNumber(raw string) (Normalized, error)`; `type Normalized struct { Number, OwnerCode, SizeType string }`; `Normalize(raw string) string` (upper, trim, без пробелов); ошибки: `ErrFormat`, `ErrCheckDigit` (с полем `expected int`), `ErrCategory` (J/Z).
- Consumes: ничего.

- [ ] **Step 1: failing tests** - table-driven: `CSQU3054383` ok (owner `CSQU`, size `3054`); `csqu 3054383` -> normalize ok; `CSQU3054384` -> ErrCheckDigit expected 3; номер с остатком 10 -> КЦ `0` валидна; категория `J`/`Z` -> ErrCategory; слишком короткий -> ErrFormat. Явный тест: два разных номера, дающие одинаковый валидный вид при опечатке КЦ=10->0, не должны оба проходить сверку реестра (дубль ловит T7 по нормализованному номеру).
- [ ] **Step 2: run** -> FAIL.
- [ ] **Step 3: implement** алгоритм: буквы A=10..Z=38 с пропуском кратных 11, веса 2^0..2^9, mod 11, остаток 10 -> 0. One-liner: сверь по тестам, не по памяти.
- [ ] **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: iso6346 validator with check digit and category rules`

### Task 3: Типы событий и валидатор переходов [А]

**Files:**
- Create: `internal/domain/events.go`, `internal/domain/state.go`
- Test: `internal/domain/state_test.go`

**Interfaces:**
- Produces:
  - `type EventType string` (константы из Global Constraints); `type PlannedActual string` (planned|actual);
  - `type Event struct { Type EventType; Planned PlannedActual; FactTime time.Time; Precision string /*date|datetime*/; Reason string; Payload json.RawMessage }`;
  - payload-типы: `GatePayload{Facility string; LoadStatus string /*full|empty|unknown*/}`, `TripPayload{TripNumber string}`, `LeasePayload{LeaseID int64}`, `SurveyPayload{SurveyID int64; Condition string /*ok|damaged*/}`, `RepairPayload{RepairID int64; CostMinor, ShareMinor int64; Condition string}`, `InventoryPayload{Facility, LoadStatus, Condition string; TripNumber string}`, `CorrectionPayload{TargetEventID int64; Fields map[string]any}`;
  - `type AxisState struct { Facility string; FacilityAt *time.Time; LoadStatus string; LoadAt *time.Time; TripNumber string; TripStatus string /*none|assigned|in_transit*/; TechCondition string; TechAt *time.Time }`;
  - `ValidateTransition(cur AxisState, ev Event, flags Flags) (AxisState, error)`; `type Flags struct { HasActiveLease bool; HasActiveRepair bool; AwaitingSurvey bool }`;
  - ошибки: `ErrTransition` с человекочитаемой причиной.
- Rules (domain-model §3, демо-допущения): `GATE_IN` -> facility+load, отдельным `GATE_OUT` -> facility пусто, facility сохраняется как last known; `TRIP_ASSIGNED` запрещён если `HasActiveLease || HasActiveRepair || AwaitingSurvey`; `TRIP_RELEASED` -> trip none; `LEASE_ISSUED/RETURNED/SURVEY/REPAIR_*` валидируются по Flags + типу (выдача запрещена при повреждении/ремонте/ожидании осмотра/активной аренде); `REPAIR_DISPATCHED` не меняет facility; `GATE_IN` при active lease меняет только facility (аренда продолжается); `CORRECTION` = пере-вызов `ValidateTransition` на снапшоте до target-события с новыми значениями (проверяется при подтверждении, T9).
- Consumes: Task 2 (номер уже нормализован выше по стеку).
- Consumed by: T5, T7-T10, T12.

- [ ] **Step 1: failing tests** - таблица: (cur, event, flags) -> expected AxisState/err; минимум 12 кейсов включая все запрещённые комбинации из правил выше; кейс `GATE_IN` у арендованного.
- [ ] **Step 2: run** -> FAIL. **Step 3: implement**. **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: event types and transition validator with demo assumptions`

### Task 4: Расчёт аренды [В]

**Files:**
- Create: `internal/domain/lease.go`
- Test: `internal/domain/lease_test.go`

**Interfaces:**
- Produces: `type DayRule string` (return_day_free | both_edge_days); `CalcRent(issued, returned time.Time, freeDays int, rateMinor int64, rule DayRule) (PaidDays int, AmountMinor int64, err error)`.
- Consumes: ничего. Consumed by: T10.
- Values: issued 2026-12-03, returned 2026-12-10, free 2, rate 120000, return_day_free -> PaidDays 5, Amount 600000; both_edge_days -> 6, 720000; same-day -> 0 (начисление сохраняется, без отправки); returned<issued -> error; freeDays >= period -> 0 платных.

- [ ] Steps: failing tests (5 кейсов выше) -> FAIL -> implement (календарные даты, никакого времени суток) -> PASS -> commit `feat: rent calculation with configurable day rule`

### Task 5: Схема БД, sqlc, запись события транзакцией [А]

**Files:**
- Modify: `internal/db/migrations/0001_schema.sql` (тело), Create: `internal/db/migrations/0002_seed.sql` (4 пользователя + demo facilities + контейнер CSQU3054383), `internal/db/queries/*.sql` (sqlc), `internal/containers/store.go`, `sqlc.yaml`
- Test: `internal/containers/store_test.go` (testcontainers)

**Interfaces:**
- Schema (0001): `users(id, login unique, password_hash, role)`, `sessions(token pk, user_id fk, created_at)`, `facilities(id, name_normalized unique, name_display, type, unlocode, facility_code)`, `containers(id, container_number unique, size_type_code, owner_code)`, `container_events(id, container_id fk, event_type, planned_or_actual, fact_time, time_precision, recorded_at, author_id, source, source_ref, external_id, reason, needs_review bool, payload jsonb, dedup_hash text)` + index `(container_id, recorded_at)` + index `(source, external_id)`; `container_state(container_id pk fk, facility_id, facility_at, load_status, load_at, trip_number, trip_status, trip_event_id, tech_condition, tech_at, availability_reason)`; `leases(id, container_id fk, lessee, issued_on, returned_on, daily_rate_minor, free_days, day_rule, vat_rate, status, issued_by)` + partial unique `(container_id) WHERE status='active'`; `accruals(id, lease_id unique fk, date_from, date_to_exclusive, paid_days, free_days_applied, rate_minor, vat_rate, amount_minor, vat_amount_minor, seq_no unique, created_at)`; `exchange_records(id, accrual_id fk, external_id unique, status, invoice_number, invoice_status, ref_key, updated_at)`; `surveys(id, container_id, return_event_id, verdict, damage_type, cedex_code, description, author_id)`; `photos(id, survey_id fk, stored_path, status, mime, size_bytes)`; `repair_jobs(id, container_id, contractor_facility_id, dispatched_at, completed_at, cost_minor, company_share_minor, result_condition)` + partial unique active; `import_batches(id, kind, filename, sha256 unique, created_by, created_at)`; `import_rows(id, batch_id, row_no, status, error, payload jsonb)`.
- Produces: `containers.Store`: `AppendEvent(ctx, tx-внутри метода, containerID int64, authorID int64, source string, sourceRef string, externalID string, ev domain.Event) (eventID int64, err error)` - внутри: `SELECT ... FROM container_state WHERE container_id FOR UPDATE`; facilities: `UpsertFacility(name string, typ string) (id int64, err error)` (name_normalized); `GetState(containerID) (domain.AxisState, flags, err)`; `ListStates(filter Filter) ([]Row, counts, error)` (номер ILIKE, facility, tech_condition, availability_reason); `ConfirmNeedsReview(eventID, authorID) error` (подтверждение диспетчером -> применить к проекции повторным `ValidateTransition`).
- Dedup: перед вставкой SELECT по `(source, external_id)`: есть и `dedup_hash` совпал -> `ErrDuplicate` (SKIP); есть и hash другой -> `ErrConflict` (создаётся needs_review событие c `external_id=''`, reason='conflict').
- Consumes: T3. Consumed by: T7-T13.

- [ ] **Step 1: failing integration test** - AppendEvent GATE_IN -> проекция обновлена, событие в журнале; повтор той же строки -> ErrDuplicate и состояние не изменилось; тот же external_id с другой датой -> ErrConflict + needs_review событие; needs_review событие НЕ меняет проекцию до ConfirmNeedsReview; два параллельных AppendEvent на один контейнер (goroutine x2) -> один успех, один блок/ошибка без рассинхрона.
- [ ] **Step 2: run** -> FAIL. **Step 3: implement** schema + sqlc + store (одна транзакция = одно бизнес-изменение; внешних вызовов внутри нет). **Step 4: run** -> PASS.
- [ ] **Step 5: commit** `feat: event journal with transactional projection and dedup`

### Task 6: Вход, сессии, RBAC [Б]

**Files:**
- Create: `internal/web/auth.go`, `internal/web/rbac.go`, `internal/web/handlers_login.go`, `internal/web/templates/login.html`, Modify: `internal/db/migrations/0002_seed.sql` (users: пароли bcrypt), `internal/web/server.go`
- Test: `internal/web/rbac_test.go`, `internal/web/auth_test.go`

**Interfaces:**
- Produces: `middleware.RequireRole(roles ...string)`; `LoginHandler` (cookie `kudabox_session`, httpOnly, SameSite=Lax); `CurrentAuthor(r) (authorID int64, role string)`; RBAC-матрица `can(role, action) bool`: actions = `import_registry, import_events, gate_in, gate_out, trip_assign, trip_release, lease_issue, lease_return, survey, repair, accrual_send, confirm_review, view_money`. view_money: accountant+lease_manager.
- Values: 4 пользователя seed: `dispatcher/lease_mgr/terminal/accountant` (демо-пароли, bcrypt, помечено в seed как demo-only).
- Consumes: T1 (server), T5 (users). Consumed by: все страницы.

- [ ] **Step 1: failing tests** - login ok -> 303 + cookie; неверный пароль -> 401; `RequireRole("accountant")` на запросе роли dispatcher -> 403; cookie отсутствует -> 303 на /login; матрица `can` - table test по всем action x role.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: sessions and role-based access control`

### Task 7: Импорт реестра из XLSX [А]

**Files:**
- Create: `internal/imports/registry.go`, `internal/web/handlers_import.go`, `internal/web/templates/import_registry.html` (+ htmx-фрагмент предпросмотра)
- Test: `internal/imports/registry_test.go`

**Interfaces:**
- Produces: `ParseRegistry(r io.Reader, limit RowLimit) ([]RegistryRow, error)`; `type RegistryRow struct { RowNo int; Number string; SizeType string; Status string /*ok|error|duplicate|conflict*/; ExpectedDigit int; Reason string }`; `ConfirmRegistry(ctx, rows, authorID) (created int, skipped int)`; handler: `GET/POST /imports/registry` (multipart, MaxBytesReader 10MB, строк <= 10000); предпросмотр htmx: таблица строк со статусами, кнопка "Подтвердить" -> POST c выбранными строками.
- Values: колонка B = номер, C = тип (формат листа "БПК Репозиция"); дубль = нормализованный номер уже есть в пакете или в БД; category J/Z -> error.
- Consumes: T2 (validator), T5 (store, import_batches). Consumed by: T9 (карточки), T14 (демо-файл).

- [ ] **Step 1: failing tests** - 3 строки (валид, ошибка КЦ expected 3, ` csqu 3054383 ` = duplicate) -> статусы и Reasons; повтор парсинга того же файла -> Confirm создаёт 0 (dedup по номеру); файл 10001 строк -> ошибка лимита с указанием лимита.
- [ ] Steps 2-5: FAIL -> implement (excelize `Rows()` потоково; SHA-256 файла в import_batches) -> PASS -> commit `feat: registry import with preview, dedup and row errors`

### Task 8: Импорт событий из XLSX + подтверждение спорных [А]

**Files:**
- Create: `internal/imports/events.go`, `internal/web/handlers_import_events.go`, `internal/web/templates/import_events.html`
- Test: `internal/imports/events_test.go`

**Interfaces:**
- Produces: `ParseEvents(r io.Reader, limit RowLimit) ([]EventRow, error)`; колонки шаблона: `container_number, event_type, planned_or_actual, fact_date, fact_time?, facility?, load_status?, trip_number?, reason, row_id` (`row_id` = external_id источника); `ConfirmEvents(ctx, rows, authorID, source="import")` -> AppendEvent per row; skip/conflict -> в отчёт;handler `GET/POST /imports/events`; диспетчер подтверждает needs_review: `POST /containers/{id}/events/{eventID}/confirm`.
- Values: `event_type` только из списка Global Constraints (иначе error по строке); container отсутствует в реестре -> status "нет в реестре"; событие задним числом, меняющее подтверждённый итог -> needs_review=true.
- Consumes: T3, T5, T7. Consumed by: T9 (timeline), T14.

- [ ] **Step 1: failing tests** - валидная строка GATE_IN создаёт событие и меняет проекцию; повтор той же строки -> SKIP; тот же row_id с другой датой -> конфликт-запись needs_review, проекция не меняется; неизвестный event_type -> ошибка строки; контейнер вне реестра -> отчёт.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: events import with dedup, conflicts and review confirmation`

### Task 9: Парк, карточка, формы событий [Б]

**Files:**
- Create: `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/templates/container_card.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_containers_test.go` (integration, testcontainers + seed)

**Interfaces:**
- Produces (маршруты): `GET /containers?q&facility&tech&availability` (таблица: номер, место, гружёность, перевозка, состояние + счётчики у фильтров + чипы активных фильтров); `GET /containers/{number}` (карточка: 4 оси + "когда/кем/из какого события" по каждой оси + причина недоступности + timeline событий с фактом/внесением/автором/источником); формы htmx на карточке по роли: gate-in, gate-out, TRIP_ASSIGNED (номер), TRIP_RELEASED (причина), INVENTORY_CONFIRMED (ручная форма по одному контейнеру - решение builder check), CORRECTION (выбор события + новые значения осей + причина).
- Consumes: T5 (List/State/Append), T6 (role), T8 (confirm). Consumed by: T10-T12 (действия на карточке), T16.
- Values: поиск нормализует ввод (T2 Normalize); пустой результат -> "ничего не найдено" + кнопка сброса фильтров.

- [ ] **Step 1: failing tests** - seed: 2 контейнера; поиск "csqu 3054383" находит; фильтр facility даёт счётчик == числу строк; карточка показывает 4 оси и источник каждой; POST gate-in под dispatcher -> 303, карточка обновлена; тот же POST под accountant -> 403; INVENTORY_CONFIRMED формой меняет оси; CORRECTION создаёт событие и (после подтверждения диспетчера) меняет проекцию, исходная запись в timeline.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: fleet table, container card and event forms`

### Task 10: Аренда и начисления [В]

**Files:**
- Create: `internal/leases/store.go`, `internal/web/handlers_leases.go`, `internal/web/templates/accruals.html`
- Test: `internal/leases/store_test.go` (integration)

**Interfaces:**
- Produces: `leases.Store`: `Issue(ctx, containerID, lessee, issuedOn, freeDays, rateMinor, rule, authorID) (leaseID, err)` (проверка Flags: нет active lease/repair/awaitingSurvey/active trip; иначе `ErrUnavailable` с причиной); `Return(ctx, leaseID, returnedOn, facility, loadStatus, authorID) (accrualID, err)` - ОДНА транзакция: LEASE_RETURNED событие + проекция (tech=awaiting_survey) + lease.status=closed + accrual (CalcRent по rule, seq из счётчика `SELECT 'A-'||lpad(nextval('accrual_seq')::text,4,'0')`); `GetAccrual(id)`; маршруты: `POST /containers/{number}/lease/issue`, `POST /leases/{id}/return`, `GET /accruals` (список с периодом, днями, суммой, статусом обмена).
- Values: day_rule из конфига; ошибка второй аренды -> 409 с причиной на карточке (Review Focus 1).
- Consumes: T3, T4, T5, T6, T9 (формы на карточке). Consumed by: T13.

- [ ] **Step 1: failing tests** - issue+return по эталону -> accrual 600000; второй issue при активной -> ErrUnavailable; параллельные два issue (goroutines) -> ровно один успех (Review Focus 1); повторный Return того же lease -> один accrual (idempotent по lease_id unique); same-day return -> accrual 0, без exchange.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: lease lifecycle with atomic accrual`

### Task 11: Осмотр и фото с телефона [Б]

**Files:**
- Create: `internal/inspections/store.go`, `internal/photos/photos.go`, `internal/web/handlers_survey.go`, `internal/web/templates/survey_form.html`
- Test: `internal/inspections/photos_test.go`, `internal/web/handlers_survey_test.go`

**Interfaces:**
- Produces: `photos.Save(dir string, r io.Reader, mime string, maxBytes int64) (path string, err error)` (проверка содержимого JPEG/HEIC, служебное имя, лимит 10MB); `inspections.Store`: `CreateSurvey(ctx, containerID, returnEventID, verdict, damageType, cedexCode, description, authorID, photoTmpPath)` - survey+photo+событие SURVEY_COMPLETED ОДНОЙ транзакцией, файл переименовывается из tmp в PHOTO_DIR только после успешной вставки (Review Focus 5); `GET /photos/{id}` - после проверки роли (view_money не требуется, но неавторизованный -> 403); маршруты: форма осмотра `GET/POST /containers/{number}/survey` (mobile-friendly, `<input type=file accept="image/*">`).
- Values: verdict in {wear, damage, bad_repair} (словарь IICL); SURVEY_COMPLETED payload.Condition = ok|damaged.
- Consumes: T3, T5, T6. Consumed by: T12, T16.

- [ ] **Step 1: failing tests** - форма сохраняет survey+фото, карточка -> состояние ok|damaged; неавторизованный GET фото -> 403; обрыв multipart (unclosed reader) -> survey не создан, tmp файл удалён; файл 11MB -> понятная ошибка; повторная загрузка того же фото в тот же survey -> один файл (замена, не дубль записи).
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: mobile survey with transactional photo storage`

### Task 12: Ремонт и сводка [Б]

**Files:**
- Create: `internal/web/handlers_repair.go`, `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`
- Test: `internal/web/handlers_summary_test.go` (integration)

**Interfaces:**
- Produces: маршруты `POST /containers/{number}/repair/dispatch` (contractor facility), `POST /repair/{id}/complete` (cost, share, result condition) - обе роли terminal_worker; сводка `GET /summary`: используется (trip assigned | in_transit | active lease), простаивает (tech ok + facility известен + свободен), в ремонте, на сверке (needs_review + unknown оси); каждое число - ссылка на список `GET /containers?availability=...` с теми же условиями; расходы на ремонт за период: сумма company_share по completed_at, раскрытие в список ремонтов.
- Values: правила сводки = domain-model §6 (конъюнкция осей, никаких отдельный статус-колонок).
- Consumes: T5, T10, T11. Consumed by: T15 (приёмка).

- [ ] **Step 1: failing tests** - эталонный сценарий данных: после dispatch+complete сводка: в ремонте -1, простой +1, расходы периода + 480000; клик по числу -> список с тем же фильтром; период фильтрует расходы по completed_at.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: repair actions and fleet summary with drilldown`

### Task 13: Заглушка 1С и обмен [В]

**Files:**
- Create: `cmd/mock1c/main.go`, `internal/exchange/client.go`, `internal/exchange/store.go`, `internal/web/handlers_exchange.go`, Modify: `internal/web/templates/accruals.html` (кнопки "Передать"/"Обновить статус", статусы словами)
- Test: `internal/exchange/exchange_test.go` (integration: real HTTP к mock в testcontainers/httptest)

**Interfaces:**
- Produces: `exchange.Client`: `Send(ctx, accrualID) error` - ПОРЯДОК: (1) insert exchange_records status=created с external_id=`accrual-{id}` (durable, ДО сети); (2) POST {MOCK_URL}/accruals c `Idempotency-Key` (timeout 5s); (3) статус sent->accepted. `RefreshStatus(ctx, accrualID)` - GET /invoices/by-accrual/{external_id}; повтор после потери ответа -> тот же invoice (Review Focus 4); конфликт (другое тело под тем же ключом) -> status=needs_reconciliation. Mock (research/1c-fresh-and-accounting.md §6 + приложение): POST /accruals (Idempotency-Key: повтор same body -> Idempotent-Replayed:true + тот же результат; same key diff body -> 409; processing window -> 409), GET /invoices/by-accrual/{id} -> {externalId, invoiceNumber, status}; окно гарантии 24h константой; поля запроса: externalId, customerRef, containerNumber, from, toExclusive, freeDaysApplied, billableDays, dailyRateMinor, amountMinor, vatRate, vatAmountMinor, currency=RUB; ответ: Ref_Key.
- Consumes: T5 (exchange_records), T10 (accruals), T6 (только accountant). Consumed by: T14, T15.

- [ ] **Step 1: failing tests** - Send -> records created до HTTP (порядок проверяется фейковой задержкой); Refresh -> invoiceNumber=ДЕМО-0001 status=issued; потеря ответа (mock 500 после записи) -> повторный Refresh находит счёт по external_id, второй счёт не создаётся; same-key-diff-body -> needs_reconciliation; POST отправки от terminal_worker -> 403.
- [ ] Steps 2-5: FAIL -> implement -> PASS -> commit `feat: 1c exchange with idempotent client and mock service`

### Task 14: Демо-данные и чистый запуск [В]

**Files:**
- Create: `testdata/make_demo_registry.go` (go run: генерирует demo_registry.xlsx: 1002 строки = 1000 валидных CSQU3054xxx + дубль `csqu 3054383` + ошибка КЦ), `testdata/demo_events.xlsx` (маршрут CSQU3054383: GATE_IN, TRIP_ASSIGNED TRIP-2048, TRIP_RELEASED причина "Перевозка отменена", GATE_IN), `scripts/smoke.sh` (curl-сценарий логина 4 ролей и полного маршрута по API/формам)
- Test: smoke прогон вручную; автотест T7/T8 уже покрывают парсинг.

**Interfaces:**
- Produces: `docker compose down -v && docker compose up -d` -> чистая база -> seed -> demo xlsx готовы к загрузке через UI.
- Consumes: T7, T8, T9, T10, T13.

- [ ] **Step 1:** сгенерировать оба xlsx (`go run ./testdata/make_demo_registry.go`), проверить парсерами T7/T8 (1000 ok, 1 duplicate, 1 error).
- [ ] **Step 2:** чистый прогон: compose down -v, up, импорт реестра, импорт событий, complete lease flow вручную по smoke.sh; фото прикрепить существующим JPEG из testdata.
- [ ] **Step 3: commit** `test: demo data generation and smoke script`

### Task 15: Приёмка и CI [В + все]

**Files:**
- Create: `.github/workflows/ci.yml` (go vet, go test ./..., govulncheck), `docs/development/acceptance-run.md` (чек-лист прогона по web-app-audit §1 в объёме ярусов 1-2)

**Interfaces:**
- Produces: зелёный CI; заполненный acceptance-run с фактическими результатами (evidence по TESTING_AND_EVIDENCE).

- [ ] **Step 1:** `go vet ./... && go test ./... && govulncheck ./...` зелёные.
- [ ] **Step 2:** ручная приёмка по чек-листу: 11 шагов демо-сценария, 4 роли, второй контейнер, повтор импорта, параллельная выдача (две вкладки), потеря ответа 1С (остановить mock1c), перезапуск compose -> фото и счёт на месте; мобильный осмотр на реальном телефоне.
- [ ] **Step 3:** зафиксировать в acceptance-run.md: что PASSED, что NOT RUN (честно).
- [ ] **Step 4: commit** `test: ci pipeline and acceptance run evidence`

### Task 16 (опционально, ярус 3): очередь "требует внимания" и выгрузка XLSX [Б]

**Files:**
- Create: `internal/web/handlers_attention.go`, `internal/web/handlers_export.go`, Modify: `templates/summary.html`

**Interfaces:**
- Produces: `GET /attention` - список: needs_review события, активные аренды без возврата > N дней, начисления awaiting exchange; `GET /containers/export?...` - XLSX по текущим фильтрам (excelize, тот же фильтр, что таблица).
- Values: только после прохождения Task 15 приёмки ярусов 1-2.

- [ ] Steps: тест экспорта (файл открывается, число строк == фильтру) -> FAIL -> implement -> PASS -> commit `feat: attention queue and filtered export`
