# Kudabox Improvement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Довести Kudabox от технического прототипа до понятного рабочего инструмента и подготовить доказательную базу для защиты: безопасный визуальный фундамент и оболочка, вертикальные срезы экранов, рублёвый контракт денег, read-only ИИ-подбор контейнеров по описанию, браузерная приёмка и честная документация.

**Architecture:** Один Go-сервис, PostgreSQL и серверные страницы (`html/template` + htmx) без SPA. Этапы идут инкрементально: M1 фундамент → M2 оболочка → M3 вертикальные срезы → M4 деньги → AI (read-only `FilterSpec`, детерминированные правила + опциональный live-провайдер) → приёмка/документация. Журнал событий и проекция остаются единственным источником истины; ИИ только предлагает фильтр и ничего не пишет.

**Tech Stack:** Go 1.27.5, `net/http` ServeMux, `html/template`, htmx 2.0.11, `internal/web/static/styles.css`, vanilla JS, PostgreSQL + pgx v5, Excelize v2.11.1, testcontainers-go, mock-1C, GitHub Actions CI.

**Spec:** `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md` (все решения по дизайну, ИИ, деньгам и объёму зафиксированы там; план аргументирует задачи им).

## Global Constraints

- Go module `kudabox`; новых Go/Node зависимостей нет. ИИ-клиент — стандартный `net/http`.
- Стек: серверные шаблоны + htmx 2.0.11; один `internal/web/static/styles.css`; без SPA/PWA, CDN и self-hosted шрифтов.
- Строгий CSP остаётся `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`; inline `<style>`/`style=` в HTML не добавляются; htmx не вставляет индикаторные стили (`meta htmx-config` c `includeIndicatorStyles:false`).
- Деньги в домене — `int64` копейки (`*_minor`); правила аренды/НДС/округления не меняются. Вывод единый: `formatMoneyMinor` → `7 320,00 ₽`; ввод принимает рубли (`rate_rub`, `cost_rub`, `company_share_rub`) и legacy `*_minor`, видимое поле рублей имеет приоритет, пустая доля компании допустима.
- Сохранять `data-*`, маршруты, имена/значения полей и тексты, на которые опираются существующие тесты и `scripts/smoke.sh`, либо синхронно обновлять тесты/smoke в том же PR. Legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` должны оставаться в HTML разрешённых форм (тесты проверяют их наличие/отсутствие по ролям).
- RBAC/CSRF/optimistic `operation_version`/`form_token`, серверное скрытие финансов/фото/payload по ролям не ослабляются. 403-страницы импорта не содержат `<form>`.
- ИИ: только read-only подбор; `AI_MODE=off|live` (пустое значение = `off`); `live` fail-closed требует `AI_BASE_URL` (https), `AI_API_KEY`, `AI_MODEL`; при ошибке/таймауте/невалидном JSON — fallback на детерминированные правила с пометкой; аудит без сырого текста запроса; никаких записей в журнал/проекцию/аренду/начисления/1С и никакого свободного SQL.
- Единственная разрешённая миграция — `internal/db/migrations/0005_ai_filter_log.sql`; доменная схема не меняется.
- Демо-данные только синтетические; live-ИИ только для синтетики/обезличенных запросов. Не трогать чужие незакоммиченные файлы; каждый PR — короткая ветка от свежего `main`.
- Проверки для каждого кодового PR: `gofmt -l`, `go build ./...`, `go vet ./...`, `go test ./...`, `govulncheck ./...`, `bash -n scripts/smoke.sh` и smoke на mock-стеке (где применимо). Коммиты: `docs:`/`feat:`/`fix:`/`test:` + короткая суть.

## Review Focus (каждый получает тест в своей задаче)

1. Фасетные счётчики при активном `availability`: выбранная корзина фильтрует строки, но остальные корзины остаются осмысленными; без `availability` сумма счётчиков равна числу строк.
2. Импорт: по умолчанию отмечены только `ok`-строки, но чекбоксы всех строк остаются в DOM; повторная загрузка/подтверждение и smoke не создают дублей и показывают ожидаемые статусы.
3. CSP/безопасность: на основных страницах нет inline-стилей/`<style>`, htmx не вставляет стили, 403-страницы импорта без `<form>`, серверное скрытие финансов/фото сохраняется.
4. Осмотр: превью строится без `blob:`; сбой `DataTransfer` не даёт ложного превью; статусы «Выбрано/Отправляется/ошибка с повтором»; без JS показывается `<noscript>`.
5. Деньги: старые `*_minor` POST и новые рублёвые значения дают одинаковую сумму; «120000» как рубли и как копейки не смешиваются; вывод единый; нечисловой/отрицательный/более 2 знаков ввод отклоняется.
6. ИИ: `AI_MODE=off` работает правилами с пометкой; `live` при сбое/невалидном JSON откатывается на правила; запрос не превращается в произвольный SQL; инъекция в строку запроса безопасна; аудит не хранит сырой текст; нет изменений событий/проекции/1С; RBAC соблюдается.

---

## Phase 1 — M1: безопасный визуальный фундамент и контрактные исправления

### Task 1: CSS-токены, тёмная/светлая темы и недостающие классы

**Files:**
- Modify: `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go` (создать)

**Interfaces:**
- Consumes: существующие классы шаблонов (`.summary-*`, `.badge*`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-*`, `.snapshot-as-of`, `.field`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.menu`, `.top-nav`, `.flash`, `.skip-link`).
- Produces: семантические CSS-переменные (`--bg`, `--surface`, `--text`, `--muted`, `--border`, `--accent`, `--accent-text`, `--focus`, `--danger`, `--ok`, `--warn`, `--info`, `--chip-bg`, `--radius`, `--font-ui`, `--font-mono`), правила для всех перечисленных классов и `@media (prefers-color-scheme: dark)`.

- [ ] **Step 1: Написать падающий тест** `TestStylesDefineContractClasses`: GET `/static/styles.css` без сессии; проверить наличие `.summary-tile-list`, `.summary-tile`, `.summary-tile-count`, `.summary-tile-label`, `.summary-expense-total`, `.badge`, `.badge-mock`, `.badge-live`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-job`, `.snapshot-as-of`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.skip-link`, `.flash`, `@media (prefers-color-scheme: dark)`, `font-variant-numeric: tabular-nums`, `ui-monospace`. Дополнительно GET `/summary` под диспетчером и проверить, что страница содержит классы `.summary-page`, `.summary-tile-list`, `.summary-tile`.
- [ ] **Step 2: Запустить тест и убедиться, что он падает** на отсутствующих классах/токенах: `go test ./internal/web -run TestStylesDefineContractClasses -count=1`.
- [ ] **Step 3: Реализовать токены и стили** в `internal/web/static/styles.css`: палитра направления A (тёплая бумага `#F4F3EE`, белые поверхности, чернила `#15191D`, вторичный `#4D5560`, акцент действия `#C2410C`, ссылки `#1F4E79`, различимые статусы с текстом/формой), тёмная тема через те же переменные; системный UI-стек + `ui-monospace` и `tabular-nums` для номеров/ID/дат/денег; стили `.summary-*` (плитки/корзины/расходы/таблица), `.badge*`, `.data-table`, карточек/таймлайна/ремонтов, `.field*`, `.fleet-table`, импортных `.review/.scroll/.error/.ok` с тёмной темой, `.flash`, `.skip-link`, фокус, 44px цели, `prefers-reduced-motion`, адаптивные таблицы/формы. Не менять HTML-контракты и существующие селекторы тестов.
- [ ] **Step 4: Запустить тест и убедиться, что он проходит**; затем `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/static/styles.css internal/web/ui_contract_test.go && git commit -m "feat: add semantic UI tokens and complete missing styles"`.

### Task 2: Фасетные счётчики и честные пустые состояния парка

**Files:**
- Modify: `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`
- Test: `internal/web/handlers_containers_test.go`

**Interfaces:**
- Consumes: `listFilterState`, `matchesListFilter`, `availabilityCounter`, `containerListPage`.
- Produces: `containerListPage.EmptyFleet bool`; счётчики считаются с `filterWithoutAvailability := filter; filterWithoutAvailability.Availability = ""` по остальным активным фильтрам; `EmptyFleet = len(snapshot) == 0 && !filter.active()`; `HasFilters`/`Rows`/`Counters` сохраняют имена и `data-*`.

- [ ] **Step 1: Написать падающие тесты**: (a) `TestContainerListFacetCountsIgnoreSelectedAvailability`: на фикстурах `seedContainerFixtures` GET `/containers?availability=idle` → строка только `CSQU3054383`, `data-row-count="1"`, но счётчики содержат `idle=1`, `on_review=1`, `unavailable=1`, `in_repair=0`, `in_use=0`; без `availability` сумма счётчиков равна числу строк. (b) `TestContainerListEmptyFleetState`: на чистую БД без контейнеров (пользователи/площадки из seed) GET `/containers` под диспетчером → текст «В реестре пока нет контейнеров», есть ссылка `/imports/registry`, нет «Ничего не найдено» и нет «Сбросить фильтры»; существующий тест фильтрованного пустого результата сохраняет «Ничего не найдено» и «Сбросить фильтры».
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'TestContainerListFacetCountsIgnoreSelectedAvailability|TestContainerListEmptyFleetState' -count=1`.
- [ ] **Step 3: Реализовать**: в `handleList` считать `bucketCounts` по копии фильтра без `Availability` (строки — по полному фильтру), заполнить `EmptyFleet`; в `containers.html` показать отдельное пустое состояние для `EmptyFleet` (ссылка на импорт только если `eq .Role "dispatcher"`), сохранить разметку фильтрованного пустого состояния и все `data-*`/тексты.
- [ ] **Step 4: Прогнать** `go test ./internal/web -run 'TestContainerList' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_containers.go internal/web/templates/containers.html internal/web/handlers_containers_test.go && git commit -m "fix: keep availability facets meaningful and distinguish empty fleet"`.

### Task 3: Импорт — итоги предпросмотра, безопасный выбор строк, скролл и возврат

**Files:**
- Modify: `internal/web/handlers_import.go`, `internal/web/handlers_import_events.go`, `internal/web/templates/import_registry.html`, `internal/web/templates/import_events.html`
- Test: `internal/web/handlers_import_test.go`, `internal/web/handlers_import_events_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: `importRegistryPage`, `importEventsPage`, `importRegistryRowView`, `importEventsRowView`, статусы `imports.StatusOK/StatusDuplicate/StatusConflict/StatusError/StatusInvalid`.
- Produces: `type importStatusCount struct { Status, Label string; Count int }`; `StatusCounts []importStatusCount` в обеих page-моделях; helper `importStatusCounts(rows...)`, заполняющий ненулевые группы в порядке `ok, duplicate, conflict, error, invalid` с существующими статус-лейблами; `Selected: row.Status == imports.StatusOK`; все чекбоксы строк остаются в DOM с прежними `name="row_id"`/`name="row_ids"` и `value`.

- [ ] **Step 1: Написать падающие тесты**: для реестра и событий preview-страница содержит блок `data-import-summary` с числами по статусам (`Готова: 2`, `Ошибка: 1`, `Дубль: 1` для демо-фикстуры/синтетики); у `ok`-строк чекбокс имеет `checked`, у `error`/`duplicate`/`conflict` — нет; при этом `name="row_id"`/`name="row_ids"` присутствует у всех строк (проверять разбором строк/HTML); таблица реестра обёрнута в `.scroll`; на upload/preview/confirm есть ссылка `href="/containers"`; существующие тесты прав и smoke-контракты сохранить.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Test.*Import' -count=1`.
- [ ] **Step 3: Реализовать**: в обработчиках заполнить `StatusCounts`, выставить `Selected` только для `StatusOK` (без изменения `ConfirmRegistry`/`ConfirmEvents`), в шаблонах вывести сводку `data-import-summary`/`data-import-count`, добавить `<div class="scroll">` вокруг таблицы реестра, ссылки «← К парку контейнеров» на всех этапах; сохранить все формы/поля/`data-status`/тексты. Убедиться, что `scripts/smoke.sh` (извлекающий все `row_id` без учёта `checked`) по-прежнему проходит без изменений.
- [ ] **Step 4: Прогнать** `go test ./internal/web -run 'Import' -count=1` и `bash -n scripts/smoke.sh` (полный smoke — в финальной задаче/на стенде).
- [ ] **Step 5: Commit** `git add internal/web/handlers_import.go internal/web/handlers_import_events.go internal/web/templates/import_registry.html internal/web/templates/import_events.html internal/web/handlers_import_test.go internal/web/handlers_import_events_test.go internal/web/handlers_t9_full_test.go && git commit -m "feat: add import preview summaries and select ready rows"`.

### Task 4: CSP-чистота, отключение htmx-индикаторных стилей и глобальный тест

**Files:**
- Modify: `internal/web/templates/accruals.html`, `internal/web/templates/layout.html`, `internal/web/templates/import_registry.html`, `internal/web/templates/import_events.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: строгий CSP в `internal/web/auth.go`; htmx 2.0.11 `meta[name="htmx-config"]` (`includeIndicatorStyles`); формы `send`/`refresh` в начислениях.
- Produces: CSS-класс `.inline-form` (`display:inline`) вместо `style="display:inline"`; `<meta name="htmx-config" content='{"includeIndicatorStyles":false}'>` в общем layout и обеих автономных импортных страницах; тест `TestAllMainPagesHaveStrictCSPAndNoInlineStyles` (или расширение существующего теста) по страницам `/login`, `/containers`, `/containers/CSQU3054383`, `/summary`, `/accruals`, `/containers/CSQU3054383/survey`, `/imports/registry`, `/imports/events` под подходящими ролями.

- [ ] **Step 1: Написать падающий тест**: получить все перечисленные страницы (включая нужные роли/фикстуры), проверить статус 200, строгий CSP без `unsafe-inline`, отсутствие `<style` и `style=` в теле, наличие meta `htmx-config` с `includeIndicatorStyles:false` на layout/импортных страницах; проверить, что в `accruals.html` нет inline-стилей и формы send/refresh сохраняют action и скрытые поля.
- [ ] **Step 2: Запустить и увидеть падение** на `accruals.html`/отсутствии meta: `go test ./internal/web -run 'CSP|Inline' -count=1`.
- [ ] **Step 3: Реализовать**: заменить inline-стили на класс `.inline-form` и добавить стиль; вставить meta `htmx-config` в `layout.html`, `import_registry.html`, `import_events.html`; CSP-заголовок не менять; существующие импортные CSP-тесты сохранить.
- [ ] **Step 4: Прогнать** `go test ./internal/web -run 'CSP|Inline|TestProductionImportPages' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/templates/accruals.html internal/web/templates/layout.html internal/web/templates/import_registry.html internal/web/templates/import_events.html internal/web/static/styles.css internal/web/handlers_t9_full_test.go && git commit -m "fix: remove inline styles and disable htmx indicator styles"`.

### Task 5: Осмотр — CSP-безопасное превью, камера, статусы и noscript

**Files:**
- Modify: `internal/web/static/survey.js`, `internal/web/templates/survey_form.html`, `internal/web/handlers_survey.go`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_survey_test.go`

**Interfaces:**
- Consumes: id/имена полей `survey_photo`, `survey_photo_camera`, `survey_photo_preview`, `survey_photo_preview_wrap`, `survey_photo_retake`, `survey_photo_status`, htmx-атрибуты формы, CSP `img-src 'self' data:`, `surveyPageData.Error`, `surveyFormState`.
- Produces: `FileReader.readAsDataURL` для превью (без `URL.createObjectURL`/`blob:`); при сбое `DataTransfer` — очистка `camera.value`, статус «Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.», без ложного превью; статусы «Выбрано: …», «Отправляется…» на `htmx:beforeRequest`, ошибка с предложением повторить; `<noscript>` в форме осмотра с текстом про CSRF/htmx; серверная ошибка формы осмотра имеет `role="alert"` и связывается с формой через `aria-describedby` (id `survey_error`), не теряя введённые поля; стили формы/ошибок доступны на 320/375 px.

- [ ] **Step 1: Написать падающие тесты**: GET формы осмотра содержит `<noscript>` с предупреждением о JavaScript/CSRF; GET `/static/survey.js` содержит `FileReader` и `readAsDataURL`, не содержит `createObjectURL`/`blob:`; при ошибке POST форма содержит `role="alert"`/`id="survey_error"` и `aria-describedby="survey_error"` при сохранённых verdict/description; существующие проверки полей/id/htmx/сохранения введённого при ошибке остаются зелёными.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Survey' -count=1`.
- [ ] **Step 3: Реализовать** изменения в `survey.js` и `survey_form.html`; сохранить все id, имена, htmx-атрибуты, `hx-target="body"`, `hx-encoding`, `hx-headers`, `hx-disabled-elt`, `role="status"`/`aria-live`; не обещать офлайн; ошибки отправки по-прежнему показывать в `#survey_photo_status`.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Survey' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/static/survey.js internal/web/templates/survey_form.html internal/web/handlers_survey_test.go && git commit -m "feat: make survey photo preview CSP-safe and improve upload states"`.

---

## Phase 2 — M2: аутентифицированная оболочка и навигация

### Task 6: Единый app-shell, навигация по ролям, глобальный поиск и выход

**Files:**
- Modify: `internal/web/templates/layout.html`, `internal/web/templates/login.html`, `internal/web/templates/containers.html`, `internal/web/templates/container_card.html`, `internal/web/templates/accruals.html`, `internal/web/templates/summary.html`, `internal/web/templates/survey_form.html`, `internal/web/handlers_login.go`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_summary.go`, `internal/web/handlers_survey.go`, `internal/web/server.go` (или новый `internal/web/shell.go`), `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go`, `internal/web/handlers_*_test.go`

**Interfaces:**
- Consumes: `CurrentAuthor(r)`, `CSRFToken(r)`, `Can(role, action)`, `FieldVisible`, `POST /logout` (обработчик `handleLogout` уже проверяет CSRF).
- Produces: `type shellData struct { ShowShell, ShowLogout, IncludeSurveyJS bool; Role, RoleLabel, CSRFToken string; CanReadAccrual, CanImport bool; Flash string }`; helper `newShellData(r *http.Request) shellData`; поле `Shell shellData` в `containerListPage`, `containerCardPage`, `accrualsPageData`, `summaryPageData`, `surveyPageData`, а также `Shell: shellData{ShowShell:false}` в `loginPageData` (иначе layout не найдёт поле); `layout.html` рисует skip-link, `<header class="app-header">`, `<nav aria-label="Разделы">` (Парк `/containers`; Загрузки `/imports/registry` и События `/imports/events` только при `CanImport`; Начисления `/accruals` только при `CanReadAccrual`; Сводка `/summary`), роль, форму `POST /logout` с `csrf_token` при `ShowLogout`, глобальный поиск `<form action="/containers" method="get">` с `input id="shell_q" name="q"`, `<main id="main">`; `IncludeSurveyJS` управляет подключением `/static/survey.js`; страницы без дублирующей локальной навигации; login остаётся без shell.

- [ ] **Step 1: Написать падающие тесты**: под каждой из 4 ролей проверить наличие/отсутствие ссылок навигации (`dispatcher` видит `/imports/registry`, `/imports/events`, не видит `/accruals`; `lease_mgr`/`accountant` видят `/accruals`, не видят импорт; `terminal` не видит ни импорт, ни начисления), роль, форму logout с hidden `csrf_token`, глобальный поиск `/containers`; проверить, что POST `/logout` без CSRF → 403, с CSRF → 303 `/login` (существующие тесты сохранить); login не содержит app-nav/logout; на `/containers` нет `<script src="/static/survey.js">`, на `/containers/{number}/survey` есть; после логина заголовки/формы страниц не дублируются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'TestShell|TestNavigation|TestLogout' -count=1` (новые тесты назвать явно).
- [ ] **Step 3: Реализовать** `shellData`/`newShellData`, обновить `layout.html` и page-модели/шаблоны; убрать дублирующие `top-nav` из контентных шаблонов, сохранив заголовки/роли/ссылки тестов; не менять маршруты и обработчики команд, кроме добавления полей shell; `login.html` не получает nav/logout; login-layout можно оставить тем же `layout.html` с `Shell.ShowShell=false`.
- [ ] **Step 4: Проверить** `go test ./internal/web -count=1` (включая существующие тесты ролей/карточек/сводки).
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add shared authenticated app shell and navigation"`.

### Task 7: Импорт в общем shell без формы на 403 и условный survey.js

**Files:**
- Modify: `internal/web/handlers_import.go`, `internal/web/handlers_import_events.go`, `internal/web/templates/import_registry.html`, `internal/web/templates/import_events.html`, `internal/web/templates/layout.html`
- Test: `internal/web/handlers_import_test.go`, `internal/web/handlers_import_events_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: `shellData`, `newShellData`, `hx-target="main"`, `hx-select="main"`, тесты `must not render upload form` на 403.
- Produces: импортные страницы используют `layout.html` + контентный шаблон (общие парсеры `template.ParseFS(layout, import_*)`); диспетчер получает shell с nav/role/logout/CSRF; на этапе ошибки/403 `Shell.ShowShell=false` (никаких `<form>`), `IncludeSurveyJS=false`; форма/предпросмотр/подтверждение сохраняют `hx-target="main"`/`hx-select="main"` и все id/поля.

- [ ] **Step 1: Написать падающие тесты**: диспетчер GET `/imports/registry` и `/imports/events` содержит nav/роль/logout/ссылку `/containers` и upload form; lease_manager/оператор без прав получает 403 и тело без `<form` (существующий тест сохраняется); после preview/confirm разметка остаётся в `<main id="main">`; htmx `hx-select="main"` и `hx-target="main"` присутствуют; на импортных страницах нет `survey.js`.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Import' -count=1`.
- [ ] **Step 3: Реализовать**: перевести оба импортных обработчика на `layout.html`; расширить `newPage`/`render` shell-данными с ролью из `CurrentAuthor`; для ошибок/403 отключать shell (или использовать layout с `ShowShell=false`); обновить `<title>`/структуру (layout ожидает `.Title`/`.Shell`); сохранить все существующие статусы, таблицы, формы и тесты 403.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Import' -count=1`; проверить smoke-контракты (формы/селекторы не сломаны).
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: render import pages inside app shell"`.

### Task 8: Короткая обратная связь после действий через allowlist-cookie

**Files:**
- Create: `internal/web/flash.go`
- Modify: `internal/web/server.go` (middleware), `internal/web/templates/layout.html`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_repair.go`, `internal/web/handlers_survey.go`, `internal/web/handlers_exchange.go`, `internal/web/handlers_import_events.go`
- Test: `internal/web/ui_contract_test.go`, `internal/web/handlers_*_test.go`

**Interfaces:**
- Consumes: `shellData.Flash`, `http.SetCookie`, `http.Redirect` 303, `withMiddleware`.
- Produces: `const flashCookieName = "kudabox_flash"`; allowlist map кодов → русские сообщения (`event_saved`: «Изменение сохранено», `lease_saved`: «Аренда сохранена», `repair_saved`: «Ремонт сохранён», `share_saved`: «Доля компании подтверждена», `survey_saved`: «Осмотр сохранён», `exchange_sent`: «Начисление передано в 1С», `exchange_refreshed`: «Статус обмена обновлён», `review_saved`: «Решение по конфликту сохранено»); `setFlash(w, code)` ставит httpOnly/SameSite=Lax/Path=/ cookie `MaxAge=30`; middleware читает cookie, кладёт код в context и выставляет истёкшую cookie; `newShellData(r)` заполняет `Flash` только для allowlist-кода; в layout `{{if .Shell.Flash}}<p class="flash" role="status">{{.Shell.Flash}}</p>{{end}}`.

- [ ] **Step 1: Написать падающие тесты**: успешный gate-in/lease issue/survey POST (303) ставит cookie `kudabox_flash` с allowlist-кодом; следующий GET карточки показывает сообщение `role="status"` и очищает cookie; произвольный код в cookie игнорируется; Location существующих 303-ответов не меняется; ошибки/409 flash не ставят.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Flash' -count=1`.
- [ ] **Step 3: Реализовать** `flash.go` и middleware; расставить `setFlash` перед успешными `http.Redirect` перечисленных обработчиков; cookie не содержит пользовательский текст; не менять коды ответов/адреса.
- [ ] **Step 4: Проверить** `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: show allowlisted flash feedback after mutations"`.

---

## Phase 3 — M3: вертикальные срезы экранов

### Task 9: Парк — читаемая ведомость и мобильные строки-карточки

**Files:**
- Modify: `internal/web/templates/containers.html`, `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go` (или `handlers_containers_test.go`)

**Interfaces:**
- Consumes: `<tr data-container-number>`, `data-axis`/`data-value`/`data-availability`/`data-reason`, фильтры и чипы, счётчики.
- Produces: у ячеек `<td>` атрибуты `data-label` («Местонахождение», «Гружёность», «Перевозка», «Техсостояние», «Доступность»); визуальные штампы статусов (классы `status-badge` + модификатор по значению) с текстом и формой; таблица в `.table-wrap` со скроллом только внутри; мобильный CSS (<720px) превращает строки в карточки-слипы, сохраняя DOM `<tr>`; поиск/фильтры визуально упорядочены (поиск первичен, вторичные поля компактны); все существующие `data-*`, id полей и тексты сохранены.

- [ ] **Step 1: Написать падающий тест**: GET `/containers` содержит `data-label` у ячеек, классы статусов, `data-container-number` на `<tr>`, прежние счётчики/чипы/поля фильтров; на странице нет вложенных горизонтально растягивающих элементов вне `.table-wrap` (проверить наличие `.table-wrap` и отсутствие незакрытых/новых table вне обёртки); существующие тесты парка/фильтров сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** разметку `data-label`/статусов и CSS-правила для десктопа/телефона; не менять предикаты/данные.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Container' -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/templates/containers.html internal/web/static/styles.css internal/web/ui_contract_test.go && git commit -m "feat: turn fleet list into readable responsive ledger"`.

### Task 10: Карточка контейнера — номер-табличка, provenance-ссылки, главное действие и раскрытие форм

**Files:**
- Modify: `internal/web/templates/container_card.html`, `internal/web/handlers_containers.go`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: `containerCardPage` (`Role`, `AvailabilityLabel`, `LocationAxis` и др. с `EventID`, `Can*`, `ActiveLease`, `ActiveRepair`, `FormErrors`), якоря `#event-{id}`, id заголовков форм (`gate-in-heading`, `gate-out-heading`, `trip-assigned-heading`, `trip-released-heading`, `inventory-heading`, `correction-heading`, `lease-issue-heading`, `lease-return-heading`, `repair-dispatch-heading`, `repair-complete-heading`).
- Produces: `type cardPrimaryAction struct { Label, Href string; Visible bool }`; поле `PrimaryAction cardPrimaryAction` в `containerCardPage`; helper `primaryCardAction(role string, page containerCardPage) cardPrimaryAction` (dispatcher: прибытие/назначение/сверка по состоянию; lease_manager: выдача/возврат; terminal: осмотр/возврат/ремонт; accountant: подтверждение доли/начисления); в шапке карточки ссылка/кнопка главного действия; provenance-ссылки `<a href="#event-{ID}">` для каждой оси с подтверждающим событием; все формы и id сохранены в DOM, обёрнуты в `<details class="action-panel">` с `<summary>`/заголовком (главная форма может быть `open`), технические коды/JSON остаются в закрытых `<details>`; сырой `availability reason` не показывается как обычный текст (остаётся в `data-availability-reason`).

- [ ] **Step 1: Написать падающие тесты**: для ролей проверить наличие `PrimaryAction` с ожидаемой ссылкой/якорем; у осей с событием есть `href="#event-{id}"`; все формы/поля/id остаются в HTML (существующие тесты форм сохраняются); сырой код `availability_reason` не выводится как видимый `<code>` (при этом `data-availability-reason` на месте); `<details>` не удаляет формы из DOM.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** helper/поле и шаблон/CSS; сохранить RBAC-скрытие финансов/фото/payload и все `data-*`; главное действие — ссылка/якорь, не отправка команды в обход формы.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'ContainerCard|Card|T9' -count=1`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add container card actions, provenance links and collapsible forms"`.

### Task 11: Импорт событий — структурированная форма разбора конфликта

**Files:**
- Modify: `internal/web/handlers_import_events.go`, `internal/web/templates/import_events.html`
- Test: `internal/web/handlers_import_events_test.go`

**Interfaces:**
- Consumes: `reviews/{id}/accept`, поля `reason`, `correction_payload`, доменный формат `{"target_event_id":…,"location_mode":…,"facility_id":…,"last_facility_id":…,"load_status":…,"trip_status":…,"trip_number":…}`.
- Produces: в блоке pending-конфликта (кроме reject-only) форма с полями `target_event_id` (number required), `location_mode` (select unknown/at_facility/in_transit), `facility_id` (number, optional), `last_facility_id` (number, optional), `load_status` (select full/empty/unknown), `trip_status` (select none/active), `trip_number` (text), `reason` (required); handler `handleReviewAccept` собирает JSON из structured-полей, если `correction_payload` пуст, и валидирует/передаёт его как раньше; в закрытом `<details>` остаётся JSON-фолбэк с `correction_payload`; reject-only по-прежнему без accept-формы.

- [ ] **Step 1: Написать падающие тесты**: pending same-container conflict содержит структурированные поля и форму accept с action `/reviews/{id}/accept`; POST только structured-полей создаёт принятую коррекцию и меняет проекцию как раньше; POST с `correction_payload` (JSON) продолжает работать; невалидный JSON/противоречивые значения → 400 и запись не меняется; reject-only accept недоступен.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** сборку payload из structured-полей (числовые ID парсить/валидировать, пустые optional не включать или `null` по текущему контракту — проверить доменный валидатор и тесты) с приоритетом явного `correction_payload`; сохранить все существующие тесты/JSON-фолбэк.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Review|ImportEvents' -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_import_events.go internal/web/templates/import_events.html internal/web/handlers_import_events_test.go && git commit -m "feat: add structured conflict review form with JSON fallback"`.

### Task 12: Начисления и 1С — расчётная карточка и журнал обмена с payloads

**Files:**
- Modify: `internal/exchange/store.go`, `internal/web/handlers_leases.go`, `internal/web/templates/accruals.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_leases_test.go`, `internal/web/handlers_exchange_test.go` (или новые тесты в них)

**Interfaces:**
- Consumes: таблицы `exchange_records` (`request_payload`) и `exchange_record_history` (`observed_at`, `transport_state`, `document_state`, `invoice_number`, `ref_key`, `correlation_id`, `response_payload`); `accrualRowView` поля периода/дней/ставки/НДС/итога/событий; `data-integration-mode`.
- Produces: в `internal/exchange` структура `type HistoryEntry struct { ObservedAt time.Time; TransportState TransportState; DocumentState DocumentState; InvoiceNumber, RefKey, CorrelationID string; ResponsePayload []byte }` и `type Details struct { Record Record; History []HistoryEntry; RequestPayload []byte }`, метод `func (s *Service) DetailsByAccrualIDs(ctx context.Context, accrualIDs []int64) (map[int64]Details, error)` (один запрос/пакет без N+1, только для финансовых ролей через существующую проверку); `accrualRowView` добавляет `Details *Details` (или вложенное view-поле без утечки в JSON API); шаблон показывает расчётную цепочку (период, бесплатные/платные дни, ставка, база, НДС, итог, ссылки на события), заметный бейдж `mock/live`, correlation ID, историю попыток и раскрываемые `request_payload`/`response_payload` в `<details>`; широкая таблица заменяется/дополняется адаптивными карточками `article.accrual-card` с сохранением всех текстов/форм/action-адресов.

- [ ] **Step 1: Написать падающие тесты**: после mock send/refresh GET `/accruals?container=...` содержит историю обмена, номер/статус счёта, correlation ID, pretty JSON запроса/ответа в `<details>`, mock-бейдж; без отправки блок примеров показывает состояние «не отправлялось»; формула/период/ставка/итог присутствуют; все существующие формы отправки/обновления и smoke-извлечения (`action="/accruals/{id}/exchange/..."`, `Счёт: DEMO-…`, `Выставлен`) сохранены; данные недоступны не-финансовым ролям (403 на `/accruals` сохраняется).
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** `DetailsByAccrualIDs`, view-поля и шаблон/CSS; не менять state machine/идемпотентность/формат exchange-таблиц; payloads выводить только в HTML для финансовых ролей, экранирование `html/template` сохранять.
- [ ] **Step 4: Проверить** `go test ./internal/exchange ./internal/web -run 'Accrual|Exchange|Lease' -count=1`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add accrual breakdown and exchange history view"`.

---

## Phase 4 — M4: денежный контракт

### Task 13: Рубли в формах, совместимость с `*_minor` и единый формат вывода

**Files:**
- Create: `internal/web/money.go`
- Modify: `internal/web/templates/container_card.html`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_repair.go`, `internal/web/templates/accruals.html`, `internal/web/templates/summary.html`, `scripts/smoke.sh`
- Test: `internal/web/money_test.go` (создать), `internal/web/handlers_leases_test.go`, `internal/web/handlers_repair_review_test.go`, `internal/web/handlers_summary_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: поля форм `rate_minor`, `cost_minor`, `company_share_minor`, тесты/smoke, отправляющие эти поля; `formatMoneyMinor(minor int64, currency string) string`; `formatMinorRUB`.
- Produces: `func parseRubleAmount(raw string) (int64, error)` (неотрицательная строка рублей: цифры, пробелы-разделители, запятая или точка, не более 2 знаков после разделителя; пусто/мусор/минус/3+ знака → ошибка); `func parseMoneyInput(rubRaw, minorRaw string, required bool) (minor int64, err error)`: если `rubRaw` непуст — парсит рубли (приоритет), иначе если `minorRaw` непуст — парсит целое число копеек (legacy), иначе при `!required` → 0,nil, иначе ошибка; `func formatRubInput(minor int64) string` (например `1 200,00` без `₽`) для предзаполнения видимых полей; формы получают видимые поля `name="rate_rub"`, `name="cost_rub"`, `name="company_share_rub"` и сохраняют скрытые/legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` в DOM разрешённых ролей; form state хранит строки `RateRub`/`CostRub`/`CompanyShareRub` для сохранения ввода при ошибке; все `formatMinorRUB` заменяются на `formatMoneyMinor` (вывод `7 320,00 ₽`), тесты/smoke обновляются (`7320,00 ₽` → `7 320,00 ₽` и т.д., включая `1 320,00 ₽`/`1 081,97 ₽`).

- [ ] **Step 1: Написать падающие тесты**: `parseRubleAmount("1200")==120000`, `"1 200,50"`/`"1200.5"=="120050"`, `"0"=="0"`, `""/"abc"/"-1"/"1,234"` → ошибка; `parseMoneyInput("1200","",true)==120000`; `parseMoneyInput("","120000",true)==120000`; `parseMoneyInput("1200","999999",true)==120000` (рубли имеют приоритет); `parseMoneyInput("","",false)==0,nil`; lease issue с `rate_rub=1200` даёт ставку `120000`; legacy `rate_minor=120000` продолжает работать; repair complete/confirm share с `cost_rub`/`company_share_rub` и с legacy `cost_minor`/`company_share_minor`; карточка/сводка/начисления выводят `7 320,00 ₽`, `6 000,00 ₽`, `1 320,00 ₽`, `4 800,00 ₽` единообразно; в HTML разрешённой формы есть видимое поле рублей и hidden/legacy имя; у запрещённых ролей поля денег отсутствуют; smoke-скрипт обновлён и его проверки проходят.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** `money.go`, заменить разбор в `handleIssueLease`, `handleCompleteRepair`, `handleConfirmShare`, добавить видимые поля/подсказки/ошибки в шаблоны и form states; заменить `formatMinorRUB` вызовы на `formatMoneyMinor` (или удалить дубль), обновить `accruals.html`/`summary.html` при необходимости; обновить тесты и `scripts/smoke.sh` (`7 320,00 ₽`). Ошибка ввода сохраняет введённую строку и не создаёт запись.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Money|Lease|Repair|Summary' -count=1`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: accept ruble inputs and unify money formatting"`.

---

## Phase 5 — AI: read-only подбор контейнеров по описанию

### Task 14: ADR-0005, конфиг AI и миграция аудита

**Files:**
- Create: `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `internal/db/migrations/0005_ai_filter_log.sql`, `internal/ai/store.go`
- Modify: `internal/config/config.go`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`
- Test: `internal/config/config_test.go`, `internal/ai/store_test.go` (создать)

**Interfaces:**
- Consumes: `config.Load`, env override pattern `INTEGRATION_MODE`, pgxpool, миграции goose.
- Produces: `type AIConfig struct { Mode string; BaseURL, APIKey, Model string; TimeoutSeconds int }`; `Config.AI AIConfig` (yaml `ai`, env `AI_MODE`, `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL`, `AI_TIMEOUT_SECONDS`); режимы `off` (пусто/`off`) и `live`; `live` без валидных https `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL` → ошибка загрузки конфига; `off` не требует настроек; миграция `0005_ai_filter_log.sql` создаёт `ai_filter_log (id, actor_id BIGINT NOT NULL REFERENCES users(id), role TEXT NOT NULL, query_hash TEXT NOT NULL CHECK (length=64), filter_spec JSONB NOT NULL CHECK object, source TEXT NOT NULL CHECK IN ('rules','live'), provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', prompt_version TEXT NOT NULL DEFAULT '', result_count INT NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT now())`; `internal/ai.Store` с `func (s *Store) LogQuery(ctx context.Context, entry QueryLog) error`; `type QueryLog struct { ActorID int64; Role, QueryHash, Source, Provider, Model, PromptVersion string; FilterSpec []byte; ResultCount int; ErrorCode string }` (без поля сырого текста запроса); ADR-0005 фиксирует границы (read-only, no writes, audit, modes, privacy, fallback).

- [ ] **Step 1: Написать падающие тесты**: config `AI_MODE=off` без настроек → ok; `AI_MODE=live` без URL/key/model → ok false/failure; `AI_MODE=live` с https URL/данными → ok; миграция создаёт таблицу с ограничениями; `Store.LogQuery` вставляет строку и не принимает сырой текст (в структуре нет поля raw query; hash 64 hex проверяется БД); `goose`/db tests используют реальный PostgreSQL testcontainer.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai -count=1`.
- [ ] **Step 3: Реализовать** ADR, config, миграцию, store, wiring в `cmd/kudabox/main.go` (передать AI-зависимости в `web.Deps`), обновить `.env.example`/`config.yaml`; не включать AI по умолчанию.
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add AI mode config, audit log and ADR-0005"`.

### Task 15: `FilterSpec` и детерминированный `RulesTranslator`

**Files:**
- Create: `internal/ai/filterspec.go`, `internal/ai/rules.go`
- Test: `internal/ai/filterspec_test.go`, `internal/ai/rules_test.go` (создать)

**Interfaces:**
- Consumes: список площадок (id/name_display/name_normalized) из web/domain; существующие значения фильтров: `load` (`full|empty|unknown`), `trip` (`active|none`), `tech` (`ok|damaged|awaiting_survey|in_repair|unknown`), `availability` (`on_review|in_repair|in_use|idle|unavailable`), `facility` (id/slug), `q` (номер).
- Produces: `type Facility struct { ID int64; Name, Normalized string }`; `type FilterSpec struct { Q, Facility, Load, Trip, Tech, Availability string }` (json omitempty); `func (s FilterSpec) Validate(facilities []Facility) error` (allowlist значений; facility — существующая площадка или пусто; q — нормализованный номер/часть без SQL-семантики); `type Translator interface { Translate(ctx context.Context, query string, facilities []Facility) (FilterSpec, error) }`; `type RulesTranslator struct{}` реализует детерминированный разбор: ё→е, lower, фразы «порожн*»→empty, «гружён/гружен»→full, «без перевозки/не назначен/без рейса»→trip none, «назначен/в перевозке/активная перевозка»→trip active, «исправен»→tech ok, «повреждён/поврежден»→tech damaged, «ждёт/ожидает осмотра»→tech awaiting_survey, «в ремонте/ремонт»→availability in_repair, «на сверке/конфликт/спорн»→availability on_review, «простаивает/простой»→availability idle, «используется/в работе»→availability in_use, «недоступен»→availability unavailable, название площадки из `facilities`→facility ID; номер контейнера/часть вида `[A-Z]{3}U?`/цифры→`q`; пустой запрос/неизвестные или противоречивые условия → `ErrUnsupportedQuery`/`ErrAmbiguousQuery` с понятным кодом.

- [ ] **Step 1: Написать падающие golden-тесты**: 25–35 русских фраз, включая «порожние на Терминале Северный без перевозки», «гружёные в пути» (неподдерживаемое → ошибка), «ждёт осмотра», «в ремонте», «на сверке», «простаивает», «исправные на площадке X», номера с пробелами/регистром, пустой/мусорный/противоречивый запрос («порожний гружёный»), инъекция `'; DROP TABLE containers;--` не даёт SQL и отклоняется/трактуется как q; `FilterSpec.Validate` отвергает неизвестные значения/facility; golden-таблица проверяет точный `FilterSpec` и ошибки.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** `filterspec.go` и `rules.go` без внешних вызовов и БД; тексты ошибок понятные русские коды (`unsupported`, `ambiguous`) для UI.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`.
- [ ] **Step 5: Commit** `git add internal/ai/filterspec.go internal/ai/rules.go internal/ai/filterspec_test.go internal/ai/rules_test.go && git commit -m "feat: add closed filter spec and deterministic Russian parser"`.

### Task 16: Live-адаптер LLM, сервис с fallback и аудит

**Files:**
- Create: `internal/ai/live.go`, `internal/ai/service.go`
- Test: `internal/ai/live_test.go`, `internal/ai/service_test.go` (создать)

**Interfaces:**
- Consumes: `Translator`, `FilterSpec.Validate`, `Store.LogQuery`, `http.Client`, `AI_MODE`/config.
- Produces: `type LiveTranslator struct { Client *http.Client; BaseURL, APIKey, Model, PromptVersion string }` — POST `<BaseURL>/chat/completions` с `Authorization: Bearer <key>`, `model`, messages с системной инструкцией вернуть только JSON `FilterSpec` и списком разрешённых площадок; таймаут из конфига; строгий парсинг JSON, извлечение content (безопасно), проверка `Validate`; ошибки `ErrProvider`/`ErrInvalidResponse`; `type Service struct { Store *Store; Rules Translator; Live Translator; Mode string; Provider string; Model string }` с `func (s *Service) Describe(ctx context.Context, actorID int64, role, query string, facilities []Facility) (FilterSpec, string, error)`: в `off` → Rules; в `live` → Live, при любой ошибке/невалидном ответе → Rules с `source="rules"` (или ошибка, если правила не поняли), логирует попытку через `Store.LogQuery` с `query_hash=sha256(query)`, `source`, `provider`, `model`, `prompt_version`, `filter_spec` (при наличии), `error_code`, без сырого текста; вызов провайдера не в транзакции.
- [ ] **Step 1: Написать падающие тесты**: httptest-сервер возвращает валидный JSON FilterSpec → live-результат; невалидный JSON/500/таймаут → fallback Rules (source rules) и ошибка провайдера не утекает в UI; в `off` Live не вызывается (httptest фиксирует 0 запросов); `Describe` пишет аудит с 64-hex hash, без raw query; при нераспознанной фразе и ошибке live возвращает ошибку, но аудит с error_code; RBAC/роль сохраняется в записи; тесты не делают внешних сетевых вызовов.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** адаптер/сервис; не логировать API key; ограничить размер ответа/таймаут; не использовать внешние библиотеки; при `AI_MODE=live` сервис создаётся только после валидации конфига.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`.
- [ ] **Step 5: Commit** `git add internal/ai/live.go internal/ai/service.go internal/ai/live_test.go internal/ai/service_test.go && git commit -m "feat: add live AI adapter with rules fallback and audit"`.

### Task 17: UI и обработчик «Подобрать по описанию» на странице Парк

**Files:**
- Modify: `internal/web/server.go` (или `internal/web/handlers_containers.go`), `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/static/styles.css`, `internal/web/server.go` (Deps AI), `cmd/kudabox/main.go`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `ai.Service` (интерфейс/зависимость в `web.Deps`), `shellData`, существующий `handleList` и `listFilterState`, `facilities`.
- Produces: `Deps.AI *ai.Service` (nil → сервис с Rules/Store? если nil, работает только Rules без аудита? Решить: в проде обязателен; в тестах можно передать fake/Rules; при nil использовать правила без записи аудита или 503? Для простоты `Deps.AI` может быть `ai.Service` с rules; в newHandler если nil — создать `ai.NewService` с правилами и без Store (nil-safe).); `handleList` читает `describe := strings.TrimSpace(query.Get("describe"))`; если непусто: вызывает `h.ai.Describe(ctx, actorID, role, describe, facilities)`; при успехе применяет `FilterSpec` к `filter` (все существующие поля, `FilterFacilityOption`/`FacilityID`), сохраняет `DescribeQuery`, `DescribeSource` (`live|rules`), `DescribeNotice`; при ошибке — не применяет spec, выставляет `DescribeError` (русское сообщение по коду) и сохраняет запрос; рендер страницы без redirect; шаблон добавляет форму `GET /containers` с `<input id="describe" name="describe" ...>` и кнопкой «Подобрать», подсказку с примерами, баннер `role="status"` об источнике/ошибке; сохраняет обычные фильтры/чипы/счётчики/`data-*`; на странице в `AI_MODE=off`/fallback источник отображается как «Подобрано правилами», при live — «Подобрано ИИ — проверьте фильтры»; аудит получает `result_count` равным числу строк после применения фильтра; никакие события/проекции не меняются.

- [ ] **Step 1: Написать падающие тесты**: на тестовом сервере с fake AI/Rules передать `describe=порожние на Терминале Северный без перевозки` → 200, применён фильтр (`data-row-count`/строки соответствуют `load=empty&trip=none&facility=...`), есть баннер источника и запрос сохранён; неизвестная фраза → 200 с `DescribeError`, строки/фильтры не изменены; `describe` с инъекцией безопасен; все 4 роли могут использовать (ActionReadCard), но не получают финансовых данных; запрос не создаёт событий/не меняет проекцию/счётчики сущностей; аудит-строка записана с result_count; без AI-режима/сбое live банер сообщает о правилах; форма/подсказка/aria-атрибуты в HTML.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** передачу AI-зависимости из `main`, обработку `describe` в `handleList`, поля страницы и шаблон/CSS; ошибки ИИ не раскрывают внутренние детали; не менять действие обычных фильтров/URL; при непустом `describe` он формирует полный `FilterSpec` и заменяет обычные параметры фильтра (явные `q`/`facility`/... игнорируются в этом запросе), иначе используются обычные параметры; это зафиксировано тестом.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Describe|Container' -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add natural-language fleet filter with audited AI fallback"`.

---

## Phase 6 — Приёмка и документация

### Task 18: Браузерная/визуальная приёмка на заполненной синтетике

**Files:**
- Create: `docs/development/ui-acceptance.md`
- Test: ручная/инструментальная проверка (Playwright MCP/браузер) без добавления Playwright в CI; при обнаружении дефектов — исправление в соответствующей задаче с регрессионным тестом.

**Interfaces:**
- Consumes: локальный Compose/Podman-стек из `docker-compose.yml`, `scripts/smoke.sh` (наполняет синтетический парк/события), роли из `docs/team-workflow.md`, `docs/web-app-audit.md`.
- Produces: заполненный `docs/development/ui-acceptance.md` с фактическими результатами/скриншотами/`PASS`/`NOT RUN` по матрице: страницы `/login`, `/containers`, `/containers/CSQU3054383`, `/summary`, `/accruals`, `/containers/.../survey`, `/imports/registry`, `/imports/events`; ширины 320/375/768/1280; роли dispatcher/lease_mgr/terminal/accountant; проверка навигации/выхода/глобального поиска/флеш/пустых состояний/фокуса/контраста/отсутствия CSP-ошибок в консоли; отдельно `NOT RUN`: реальный телефон, live-1С, ручная репетиция втроём, backup/restore, 152-ФЗ.

- [ ] **Step 1: Поднять чистый стенд и наполнить синтетикой**: поднять postgres/mock-1c/app, дождаться `/readyz`, прогнать `scripts/smoke.sh` под демо-учётками (или импортировать `testdata/demo_registry.xlsx` и `demo_events.xlsx` через UI/HTTP), не использовать реальные данные.
- [ ] **Step 2: Пройти матрицу** на 320/375/768/1280 и четырёх ролях, зафиксировать в `docs/development/ui-acceptance.md` фактические результаты, скриншоты/команды, все `NOT RUN`; проверить отсутствие горизонтального скролла страницы, видимость фокуса, контраст, CSP-консоль, работу форм/редиректов/flash.
- [ ] **Step 3: Исправить найденные дефекты** в соответствующих задачах/файлах с тестом (если дефект в объёме плана); повторить затронутые проверки.
- [ ] **Step 4: Проверить** `go test ./...`, `go vet ./...`, `go build ./...`, `gofmt -l .`, `govulncheck ./...`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add docs/development/ui-acceptance.md ... && git commit -m "test: record UI acceptance on synthetic fleet"`.

### Task 19: Документационный долг и финальная фиксация доказательств

**Files:**
- Modify: `docs/workstreams/mvp.md`, `docs/development/acceptance-run.md`, `docs/index.md`, `docs/development/main-stabilization.md` (при необходимости), `docs/development/ui-acceptance.md`
- Test: проверка ссылок/статусов; финальные команды проекта.

**Interfaces:**
- Consumes: фактические результаты PR/CI/локальных прогонов, `docs/web-app-audit.md`, `acceptance-run.md`, `workstreams/mvp.md`.
- Produces: актуальные статусы: T9 PASS, T10 PASS, T11 IN PROGRESS (реальный телефон NOT RUN), T12 PASS, T13 PASS (mock demo; live pilot NOT RUN), T14c PASS, T15 IN PROGRESS (ручная репетиция/телефон NOT RUN — до их прохождения); убрать устаревшие фразы «впереди», зафиксировать ссылку на этот план/дизайн; в `acceptance-run.md` обновить базу/CI-факты и `NOT RUN` без выдуманных номеров; в `docs/index.md` добавить ссылки на `2026-12-17-kudabox-improvement-design.md` и `2026-12-17-kudabox-improvement-plan.md`; проверить все относительные ссылки.

- [ ] **Step 1: Сверить факты** с git log/CI/acceptance-run и фактическими результатами этапов; составить список изменений статусов.
- [ ] **Step 2: Обновить документы**; не ставить PASS там, где проверка не выполнялась; явно перечислить `NOT RUN` (реальный телефон, live-1С, репетиция втроём, backup/restore, 152-ФЗ).
- [ ] **Step 3: Проверить ссылки** скриптом по всем изменённым docs и прогнать финальные проверки проекта (`gofmt -l`, `go build ./...`, `go vet ./...`, `go test ./...`, `govulncheck ./...`, `bash -n scripts/smoke.sh`, smoke на mock-стенде).
- [ ] **Step 4: Commit** `git add docs/... && git commit -m "docs: reconcile improvement evidence and MVP statuses"`.

---

## Backlog (не входит в этот план; отдельные решения/планы)

- T16/ярус 3: выгрузка отфильтрованного списка XLSX/CSV, очередь «требует внимания», обзор активных аренд — после T15/отдельного плана.
- OCR номера контейнера с ISO 6346, распознавание повреждений по фото, разбор EIR/договоров, 1С-ассистент, generic-чат — пилоты/будущие планы; не подменять фейковым AI.
- Live-тенант 1С:Фреш, реальный телефон, совместная репетиция, backup/restore, 152-ФЗ-оценка — внешние/пилотные ворота.
- Self-hosted шрифты, Playwright/Node в CI, PWA/SPA — вне принятого объёма.
