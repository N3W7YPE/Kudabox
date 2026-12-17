# Kudabox Improvement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Довести Kudabox от технического прототипа до понятного рабочего инструмента по загруженному владельцем дизайн-примеру и подготовить доказательную базу для защиты: безопасный визуальный фундамент и PWA-каркас оболочки, вертикальные срезы экранов, рублёвый контракт денег, два read-only ИИ-среза (подбор контейнеров по описанию и объяснение блока «Что важно сейчас»), браузерная приёмка и честная документация.

**Architecture:** Один Go-сервис, PostgreSQL и серверные страницы (`html/template` + htmx) без SPA. Этапы идут инкрементально: M1 фундамент → M2 оболочка/PWA-каркас → M3 вертикальные срезы → M4 деньги → AI (read-only `FilterSpec` + правила/опциональный live-провайдер; объяснение «Что важно» по готовым фактам) → приёмка/документация. Журнал событий и проекция остаются единственным источником истины; ИИ только предлагает фильтр или пересказывает готовые факты и ничего не пишет.

**Tech Stack:** Go 1.27.5, `net/http` ServeMux, `html/template`, htmx 2.0.11, `internal/web/static/styles.css`, vanilla JS, PostgreSQL + pgx v5, Excelize v2.11.1, testcontainers-go, mock-1C, GitHub Actions CI.

**Spec:** `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md` (все решения по дизайну, ИИ, деньгам и объёму зафиксированы там; план аргументирует задачи им).

## Global Constraints

- Go module `kudabox`; новых Go/Node зависимостей нет. ИИ-клиент — стандартный `net/http`.
- Стек: серверные шаблоны + htmx 2.0.11; один `internal/web/static/styles.css`; без SPA, CDN и self-hosted шрифтов. PWA-каркас — только устанавливаемая mobile-first оболочка (manifest, иконки 192/512, `theme-color`, `viewport-fit=cover`, bottom nav 58 px + safe-area); service worker/офлайн-кэш/офлайн-очередь в этот план не входят.
- Строгий CSP остаётся `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`; inline `<style>`/`style=`/инлайн-скрипты в HTML не добавляются (инлайн-стили/скрипты дизайн-примера не копируются); htmx не вставляет индикаторные стили (`meta htmx-config` c `includeIndicatorStyles:false`); переключение темы — внешний `theme.js` + cookie `kudabox_theme` + `[data-theme="dark"]` на `<html>`.
- Деньги в домене — `int64` копейки (`*_minor`); правила аренды/НДС/округления не меняются. Вывод единый: `formatMoneyMinor` → `7 320,00 ₽`; ввод принимает рубли (`rate_rub`, `cost_rub`, `company_share_rub`) и legacy `*_minor`, видимое поле рублей имеет приоритет, пустая доля компании допустима.
- Сохранять `data-*`, маршруты, имена/значения полей и тексты, на которые опираются существующие тесты и `scripts/smoke.sh`, либо синхронно обновлять тесты/smoke в том же PR. Legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` должны оставаться в HTML разрешённых форм (тесты проверяют их наличие/отсутствие по ролям).
- RBAC/CSRF/optimistic `operation_version`/`form_token`, серверное скрытие финансов/фото/payload по ролям не ослабляются. 403-страницы импорта не содержат `<form>`.
- ИИ: только read-only подбор контейнеров по описанию (`kind=fleet_filter`) и объяснение готовых фактов блока «Что важно сейчас» (`kind=summary_brief`); `AI_MODE=off|live` (пустое значение = `off`); `live` fail-closed требует `AI_BASE_URL` (https), `AI_API_KEY`, `AI_MODEL`; при ошибке/таймауте/невалидном JSON/новых числах в тексте — fallback на детерминированные правила/шаблон с пометкой; аудит без сырого текста запроса/фактов; никаких записей в журнал/проекцию/аренду/начисления/1С и никакого свободного SQL. Во внешний live-вызов уходят только синтетические/обезличенные данные; в live-объяснение «Что важно» — только агрегированные ключи/подписи/числа без сумм, клиентов и ПДн.
- Единственная разрешённая миграция — `internal/db/migrations/0005_ai_audit.sql` (таблица `ai_audit_log` с `kind`/`query_hash` 64 hex/`filter_spec`/источником/провайдером/моделью/версией промпта/результатом/ошибкой; сырого текста запроса/фактов в схеме нет); доменная схема не меняется.
- Демо-данные только синтетические; live-ИИ только для синтетики/обезличенных запросов. Не трогать чужие незакоммиченные файлы; каждый PR — короткая ветка от свежего `main`.
- Проверки для каждого кодового PR: `gofmt -l`, `go build ./...`, `go vet ./...`, `go test ./...`, `govulncheck ./...`, `bash -n scripts/smoke.sh` и smoke на mock-стеке (где применимо). Коммиты: `docs:`/`feat:`/`fix:`/`test:` + короткая суть.

## Review Focus (каждый получает тест в своей задаче)

1. Фасетные счётчики при активном `availability`: выбранная корзина фильтрует строки, но остальные корзины остаются осмысленными; без `availability` сумма счётчиков равна числу строк.
2. Импорт: по умолчанию отмечены только `ok`-строки, но чекбоксы всех строк остаются в DOM; повторная загрузка/подтверждение и smoke не создают дублей и показывают ожидаемые статусы.
3. CSP/безопасность: на основных страницах нет inline-стилей/`<style>`, htmx не вставляет стили, 403-страницы импорта без `<form>`, серверное скрытие финансов/фото сохраняется.
4. Осмотр: превью строится без `blob:`; сбой `DataTransfer` не даёт ложного превью; статусы «Выбрано/Отправляется/ошибка с повтором»; без JS показывается `<noscript>`.
5. Деньги: старые `*_minor` POST и новые рублёвые значения дают одинаковую сумму; «120000» как рубли и как копейки не смешиваются; вывод единый; нечисловой/отрицательный/более 2 знаков ввод отклоняется.
6. ИИ: `AI_MODE=off` работает правилами/шаблоном с пометкой; `live` при сбое/невалидном JSON откатывается на правила/шаблон; запрос не превращается в произвольный SQL; инъекция в строку запроса безопасна; аудит не хранит сырой текст; объяснение «Что важно» не добавляет новых чисел/ID вне фактов; нет изменений событий/проекции/1С; RBAC и серверное скрытие финансов соблюдаются.

---

## Phase 1 — M1: безопасный визуальный фундамент и контрактные исправления

### Task 1: CSS-токены из дизайн-примера, темы и недостающие классы

**Files:**
- Modify: `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go` (создать)

**Interfaces:**
- Consumes: существующие классы шаблонов (`.summary-*`, `.badge*`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-*`, `.snapshot-as-of`, `.field`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.menu`, `.top-nav`, `.flash`, `.skip-link`).
- Produces: токены из загруженного дизайн-примера (`stitch_kudabox_ui_ux_design_system`): `--bg-canvas:#F3F4F6`, `--bg-surface:#FFFFFF`, `--bg-surface-alt:#F8F9FA`, `--bg-hover:#F1F5F9`, `--sidebar-bg:#162231`, `--sidebar-border:#243447`, `--sidebar-ink:#CBD5E1`, `--sidebar-ink-muted:#8B9BB0`, `--sidebar-active-bg:#1E3A5F`, `--sidebar-active-accent:#38BDF8`, `--ink-primary:#111827`, `--ink-secondary:#374151`, `--ink-muted:#6B7280`, `--ink-on-accent:#FFFFFF`, `--border-subtle:#E2E8F0`, `--border-strong:#CBD5E1`, `--accent:#1D4ED8`, `--accent-hover:#1E40AF`, `--accent-soft:#EFF6FF`, `--accent-border:#BFDBFE`, `--ok-ink:#15803D`/`--ok-bg:#F0FDF4`/`--ok-border:#BBF7D0`, `--warn-ink:#B45309`/`--warn-bg:#FFFBEB`/`--warn-border:#FDE68A`, `--danger-ink:#B91C1C`/`--danger-bg:#FEF2F2`/`--danger-border:#FECACA`, `--info-ink:#0369A1`/`--info-bg:#F0F9FF`/`--info-border:#BAE6FD`, `--neutral-ink:#4B5563`/`--neutral-bg:#F3F4F6`/`--neutral-border:#D1D5DB`, `--font-sans`, `--font-mono` (`ui-monospace`, `tabular-nums`), `--r-xs:2px`, `--r-sm:3px`, `--r-md:4px`, `--focus-ring`, `--sidebar-w:224px`, `--topbar-h:52px`, `--nav-bottom-h:58px`; `[data-theme="dark"]` с тёмными значениями из примера (фон `#0F141A`, поверхность `#161D26`, sidebar `#0B1016`, акцент `#60A5FA`, те же семантические пары); `@media (prefers-reduced-motion: reduce)`; правила для всех перечисленных классов и новых `.app-shell`/`.sidebar`/`.topbar`/`.mobile-bottom-nav`/`.status-badge`/`.plate`/`.row-review`/`.important-now` (последние могут уточняться в задачах 6/9/13).

- [ ] **Step 1: Написать падающий тест** `TestStylesDefineContractClasses`: GET `/static/styles.css` без сессии; проверить наличие токенов/селекторов `--bg-canvas: #F3F4F6` (допуская пробелы), `--sidebar-bg: #162231`, `--accent: #1D4ED8`, `--font-mono`, `ui-monospace`, `font-variant-numeric: tabular-nums`, `[data-theme="dark"]`, `.summary-tile-list`, `.summary-tile`, `.summary-tile-count`, `.summary-tile-label`, `.summary-expense-total`, `.badge`, `.badge-mock`, `.badge-live`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-job`, `.snapshot-as-of`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.skip-link`, `.flash`, `.plate`, `.status-badge`, `.row-review`, `.important-now`, `.mobile-bottom-nav`. Дополнительно GET `/summary` под диспетчером и проверить, что страница содержит классы `.summary-page`, `.summary-tile-list`, `.summary-tile`.
- [ ] **Step 2: Запустить тест и убедиться, что он падает** на отсутствующих классах/токенах: `go test ./internal/web -run TestStylesDefineContractClasses -count=1`.
- [ ] **Step 3: Реализовать токены и стили** в `internal/web/static/styles.css`: перенести палитру/метрики загруженного дизайн-примера (светлая тема по умолчанию, `[data-theme="dark"]` вместо старого `@media (prefers-color-scheme: dark)`; старые имена переменных при необходимости оставить алиасами); системный UI-стек + `ui-monospace`/`tabular-nums` для номеров/ID/дат/денег; стили `.summary-*` (плитки/корзины/расходы/таблица), `.badge*`, `.data-table`, карточек/таймлайна/ремонтов, `.field*`, `.fleet-table`, импортных `.review/.scroll/.error/.ok`, `.flash`, `.skip-link`, `.plate`, `.status-badge`, `.row-review`, `.important-now`, `.mobile-bottom-nav`, фокус (`--focus-ring`), 44px цели, `prefers-reduced-motion`, адаптивные таблицы/формы. Не менять HTML-контракты и существующие селекторы тестов; inline-стили/скрипты из примера не копировать.
- [ ] **Step 4: Запустить тест и убедиться, что он проходит**; затем `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/static/styles.css internal/web/ui_contract_test.go && git commit -m "feat: add design-system UI tokens and complete missing styles"`.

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

### Task 5: Осмотр — крупные карточки вердикта, CSP-безопасное превью, камера, статусы и noscript

**Files:**
- Modify: `internal/web/static/survey.js`, `internal/web/templates/survey_form.html`, `internal/web/handlers_survey.go`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_survey_test.go`

**Interfaces:**
- Consumes: id/имена полей `survey_photo`, `survey_photo_camera`, `survey_photo_preview`, `survey_photo_preview_wrap`, `survey_photo_retake`, `survey_photo_status`, htmx-атрибуты формы, CSP `img-src 'self' data:`, `surveyPageData.Error`, `surveyFormState`, серверные значения `verdict` (`wear|damage|bad_repair`), `damage_type`, `cedex_code`, `description`, `photo`.
- Produces: крупные карточки вердикта со штампами OK/CHK/DMG по макету осмотра (`<fieldset id="survey_verdict">` + radio `name="verdict"` с теми же значениями и `required`, либо стилизованный эквивалент с тем же серверным полем; подписи/значения и тесты сохранены), крупные поля `damage_type`/`cedex_code`/`description`, заметная кнопка «Сохранить осмотр»; `FileReader.readAsDataURL` для превью (без `URL.createObjectURL`/`blob:`); при сбое `DataTransfer` — очистка `camera.value`, статус «Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.», без ложного превью; статусы «Выбрано: …», «Отправляется…» на `htmx:beforeRequest`, ошибка с предложением повторить; `<noscript>` в форме осмотра с текстом про CSRF/htmx; серверная ошибка формы осмотра имеет `role="alert"` и связывается с формой через `aria-describedby` (id `survey_error`), не теряя введённые поля; стили формы/ошибок доступны на 320/375 px; инлайн-скрипты/стили из примера не копируются, `survey.js` остаётся внешним.

- [ ] **Step 1: Написать падающие тесты**: GET формы осмотра содержит `<noscript>` с предупреждением о JavaScript/CSRF, поля `verdict`/`damage_type`/`cedex_code`/`description`/`photo` с прежними именами и `<fieldset id="survey_verdict">` (или эквивалент с `name="verdict"`); GET `/static/survey.js` содержит `FileReader` и `readAsDataURL`, не содержит `createObjectURL`/`blob:`; при ошибке POST форма содержит `role="alert"`/`id="survey_error"` и `aria-describedby="survey_error"` при сохранённых verdict/description; существующие проверки полей/id/htmx/сохранения введённого при ошибке остаются зелёными.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Survey' -count=1`.
- [ ] **Step 3: Реализовать** изменения в `survey.js`, `survey_form.html` и `handlers_survey.go`; сохранить все id, имена, значения, htmx-атрибуты, `hx-target="body"`, `hx-encoding`, `hx-headers`, `hx-disabled-elt`, `role="status"`/`aria-live`; не обещать офлайн; ошибки отправки по-прежнему показывать в `#survey_photo_status`; серверный контракт формы не меняется.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Survey' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/static/survey.js internal/web/templates/survey_form.html internal/web/handlers_survey.go internal/web/handlers_survey_test.go && git commit -m "feat: restyle survey with CSP-safe photo preview and upload states"`.

---

## Phase 2 — M2: аутентифицированная оболочка и навигация

### Task 6: Единый app-shell по дизайн-примеру, навигация по ролям, поиск, тема и PWA-каркас

**Files:**
- Create: `internal/web/static/theme.js`, `internal/web/static/manifest.webmanifest`, `internal/web/static/icon-192.png`, `internal/web/static/icon-512.png`
- Modify: `internal/web/templates/layout.html`, `internal/web/templates/login.html`, `internal/web/templates/containers.html`, `internal/web/templates/container_card.html`, `internal/web/templates/accruals.html`, `internal/web/templates/summary.html`, `internal/web/templates/survey_form.html`, `internal/web/handlers_login.go`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_summary.go`, `internal/web/handlers_survey.go`, `internal/web/server.go` (или новый `internal/web/shell.go`), `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go`, `internal/web/handlers_*_test.go`

**Interfaces:**
- Consumes: `CurrentAuthor(r)`, `CSRFToken(r)`, `Can(role, action)`, `FieldVisible`, `POST /logout` (обработчик `handleLogout` уже проверяет CSRF), существующие счётчики корзин `container_availability`.
- Produces:
  - `type shellCounter struct { Key, Label string; Count int; Href string }` (ссылки/счётчики «Статусы парка» по тем же корзинам: `on_review`, `in_repair`, `in_use`, `idle`, `unavailable`; загрузка одним запросом через helper `loadShellCounters(ctx, db)`; при ошибке счётчики опускаются, страница не падает);
  - `type shellData struct { ShowShell, ShowLogout, IncludeSurveyJS bool; Role, RoleLabel, CSRFToken, Theme string; CanReadAccrual, CanImport bool; Flash string; ParkCounters []shellCounter }`; `newShellData(r)` заполняет роль/права/CSRF/Flash и `Theme` из cookie `kudabox_theme` (`dark` → `"dark"`, иначе `"light"`); поле `Shell shellData` в `containerListPage`, `containerCardPage`, `accrualsPageData`, `summaryPageData`, `surveyPageData`, `loginPageData` (`ShowShell:false` для login);
  - `layout.html`: `<html lang="ru" data-theme="{{.Shell.Theme}}">`, manifest/theme-color/viewport-fit/apple-meta, skip-link, `<div class="app-shell">` с `<aside class="sidebar">` (десктоп ≥1024px: бренд KB/KUDABOX, «Разделы» — Парк `/containers`, Загрузки `/imports/registry` и `/imports/events` только при `CanImport`, Начисления `/accruals` только при `CanReadAccrual`, Сводка `/summary`; «Статусы парка» — `ParkCounters`), `<header class="topbar">` с глобальным поиском `<form action="/containers" method="get"><input id="shell_q" name="q" …></form>`, ролью, кнопкой темы `type="button" data-theme-toggle` (подпись «Тёмная»/«Светлая», без инлайновых обработчиков), `<main id="main">`, `<nav class="mobile-bottom-nav" aria-label="Нижняя навигация">` по правам (диспетчер: Парк/Загрузки/Сводка; финансовые роли: Парк/Начисления/Сводка; терминал: Парк/Сводка; на осмотре — Парк/Осмотр); форма `POST /logout` с hidden `csrf_token` при `ShowLogout`; `IncludeSurveyJS` управляет подключением `/static/survey.js`; `theme.js` подключается внешним `<script src="/static/theme.js" defer>`;
  - `theme.js`: по клику `[data-theme-toggle]` переключает `document.documentElement.dataset.theme` (`light|dark`), обновляет подпись кнопки и ставит cookie `kudabox_theme` (`path=/; max-age=31536000; samesite=lax`), без inline-скриптов;
  - `manifest.webmanifest`: `name`/`short_name` Kudabox, `start_url:"/containers"`, `display:"standalone"`, `background_color:"#F3F4F6"`, `theme_color:"#162231"`, иконки 192/512 PNG (простая тёмно-синяя плитка с монограммой KB, файлы коммитятся); статический сервер отдаёт `.webmanifest` как `application/manifest+json`; layout ссылается на manifest, meta `theme-color #162231`, `viewport-fit=cover`, `apple-mobile-web-app-capable=yes`;
  - страницы без дублирующей локальной `top-nav`; login остаётся без shell/навигации; 403 импорта сохраняют отсутствие `<form>` (Task 7).

- [ ] **Step 1: Написать падающие тесты**: под каждой из 4 ролей проверить наличие/отсутствие ссылок навигации (`dispatcher` видит `/imports/registry`, `/imports/events`, не видит `/accruals`; `lease_mgr`/`accountant` видят `/accruals`, не видят импорт; `terminal` не видит ни импорт, ни начисления), роль, форму logout с hidden `csrf_token`, глобальный поиск `/containers` (input `shell_q`), кнопку `data-theme-toggle` и внешний `<script src="/static/theme.js"`; проверить, что при cookie `kudabox_theme=dark` `<html … data-theme="dark">`, по умолчанию `light`; `GET /static/theme.js` содержит `kudabox_theme` и не содержит inline; `GET /static/manifest.webmanifest` → 200/`application/manifest+json` с `display=standalone`, `theme_color=#162231`, иконками 192/512; `GET /static/icon-192.png` и `icon-512.png` → 200; в layout есть `<link rel="manifest">`, `theme-color`, `viewport-fit=cover`; `POST /logout` без CSRF → 403, с CSRF → 303 `/login`; login не содержит sidebar/nav/logout; на `/containers` нет `<script src="/static/survey.js">`, на `/containers/{number}/survey` есть; на фикстурах sidebar показывает ссылки «Статусы парка» и счётчики, совпадающие с корзинами; после логина заголовки/формы страниц не дублируются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'TestShell|TestNavigation|TestLogout|TestTheme|TestManifest' -count=1` (новые тесты назвать явно).
- [ ] **Step 3: Реализовать** `shellData`/`newShellData`/`loadShellCounters`, `theme.js`, manifest/иконки, обновить `layout.html` и page-модели/шаблоны; убрать дублирующие `top-nav` из контентных шаблонов, сохранив заголовки/роли/ссылки тестов; не менять маршруты и обработчики команд, кроме добавления полей shell; `login.html` не получает nav/logout; стили sidebar/topbar/bottom nav/темы добавить в `styles.css`; не добавлять service worker и фиктивный индикатор «Сеть: Онлайн».
- [ ] **Step 4: Проверить** `go test ./internal/web -count=1` (включая существующие тесты ролей/карточек/сводки).
- [ ] **Step 5: Commit** `git add … && git commit -m "feat: add design-system app shell, theme toggle and PWA manifest"`.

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

### Task 9: Парк — ведомость по дизайн-примеру, таблички номеров, штампы и мобильные строки

**Files:**
- Modify: `internal/web/templates/containers.html`, `internal/web/static/styles.css`, `internal/web/handlers_containers.go`
- Test: `internal/web/ui_contract_test.go` (или `handlers_containers_test.go`)

**Interfaces:**
- Consumes: `<tr data-container-number>` с `HasPendingReview` в строке модели, `data-axis`/`data-value`/`data-availability`/`data-reason`, фильтры и чипы, счётчики, `data-row-count`.
- Produces: у ячеек `<td>` атрибуты `data-label` («Местонахождение», «Гружёность», «Перевозка», «Техсостояние», «Доступность»); номер в `<th scope="row">` оформлен как табличка `.plate` (моно-шрифт, рамка, `data-container-number` на `<tr>` сохранён); все статусные значения — штампы `.status-badge` + модификатор (`status-ok|warn|danger|info|neutral`) с текстом и формой, не только цветом; для `HasPendingReview` строка получает класс `.row-review` (жёлтая подсветка/левая полоса) и пояснение под таблицей (текст с ссылкой на ревью/фильтр `availability=on_review`); таблица в `.table-wrap` со скроллом только внутри; мобильный CSS (<720px) превращает строки в карточки-слипы, сохраняя DOM `<tr>`; поиск/фильтры визуально упорядочены (поиск первичен, вторичные поля компактны); все существующие `data-*`, id полей, колонки и тексты сохранены; НЕ добавлять чекбоксы выгрузки (T16 вне плана) и демо-кнопки «Пустой парк»/«Демо 404» из примера.

- [ ] **Step 1: Написать падающий тест**: GET `/containers` содержит `data-label` у ячеек, классы `.plate`/`.status-badge`/модификаторы статусов, `data-container-number` на `<tr>`, прежние счётчики/чипы/поля фильтров; для строки с pending review есть `.row-review` и пояснение; на странице нет вложенных горизонтально растягивающих элементов вне `.table-wrap` (проверить наличие `.table-wrap` и отсутствие новых table вне обёртки); нет чекбоксов выгрузки и демо-кнопок; существующие тесты парка/фильтров сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** разметку `data-label`/`.plate`/`.status-badge`/`.row-review` и CSS-правила для десктопа/телефона; не менять предикаты/данные и не добавлять новые колонки (provenance-ссылки остаются в карточке/таймлайне).
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Container' -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/templates/containers.html internal/web/static/styles.css internal/web/handlers_containers.go internal/web/ui_contract_test.go && git commit -m "feat: turn fleet list into design-system ledger with status stamps"`.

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

### Task 13: Сводка — стили по дизайну и детерминированный блок «Что важно сейчас»

**Files:**
- Modify: `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_summary_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `summaryPageData`, `h.cards.loadFleetSnapshotWithTime(ctx)`, `summaryExpenseView` (`PendingCount`), `CanReadAccrual`/`canViewExpense`, `domain.Bucket*`, существующие маршруты `/containers?availability=...`/`/containers?tech=...`/`/summary`.
- Produces: `type importantItem struct { Key, Label string; Count int; Href string }`; поле `Important []importantItem` в `summaryPageData`; helper `buildImportantItems(snapshot, counts, expense, canViewExpense) []importantItem`, который считает по уже загруженному снимку/расходам без новой схемы и без новых запросов по строкам: `on_review` (корзина `on_review` → `/containers?availability=on_review`), `awaiting_survey` (строки снимка с `TechCondition=awaiting_survey` → `/containers?tech=awaiting_survey`), `damaged` (`TechCondition=damaged` → `/containers?tech=damaged`), `in_repair` (корзина `in_repair` → `/containers?availability=in_repair`), `repairs_pending` (только при `canViewExpense` и `Expense.PendingCount>0` → `/summary#summary-expenses-heading`); нулевые пункты в разметку не выводятся; если пунктов нет — показывается «Срочных пунктов нет». В шаблоне блок `<section class="important-now" data-important-now aria-labelledby="important-now-heading">` с заголовком «Что важно сейчас», списком ссылок (`data-important-key`, `data-important-count`) и подписью «Считается по данным парка и сводки; ИИ-объяснение появится в задаче 19»; стили `.important-now` по дизайн-системе.

- [ ] **Step 1: Написать падающие тесты**: на фикстурах с контейнерами `availability=on_review`, `tech=awaiting_survey`, `tech=damaged`/`in_repair` и ремонтом с неподтверждённой долей GET `/summary` содержит `data-important-now`, пункты с `data-important-key`/`data-important-count`, числа совпадают с корзинами сводки/ожидающими ремонтами, ссылки ведут на существующие фильтры/якорь; под диспетчером/терминалом пункт `repairs_pending` отсутствует, под бухгалтером присутствует; на пустом парке блок показывает «Срочных пунктов нет»; существующие тесты сводки/расходов сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Summary|Important' -count=1`.
- [ ] **Step 3: Реализовать** helper/поле и шаблон/CSS; не менять расчёт корзин/расходов и RBAC; никаких внешних вызовов и ИИ в этой задаче.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Summary' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_summary.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go internal/web/ui_contract_test.go && git commit -m "feat: add deterministic important-now block to summary"`.

---

## Phase 4 — M4: денежный контракт

### Task 14: Рубли в формах, совместимость с `*_minor` и единый формат вывода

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

## Phase 5 — AI: read-only подбор по описанию и объяснение «Что важно»

### Task 15: ADR-0005, конфиг AI и миграция аудита

**Files:**
- Create: `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `internal/db/migrations/0005_ai_audit.sql`, `internal/ai/store.go`
- Modify: `internal/config/config.go`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`
- Test: `internal/config/config_test.go`, `internal/ai/store_test.go` (создать)

**Interfaces:**
- Consumes: `config.Load`, env override pattern `INTEGRATION_MODE`, pgxpool, миграции goose.
- Produces: `type AIConfig struct { Mode string; BaseURL, APIKey, Model string; TimeoutSeconds int }`; `Config.AI AIConfig` (yaml `ai`, env `AI_MODE`, `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL`, `AI_TIMEOUT_SECONDS`); режимы `off` (пусто/`off`) и `live`; `live` без валидных https `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL` → ошибка загрузки конфига; `off` не требует настроек; миграция `0005_ai_audit.sql` создаёт `ai_audit_log (id BIGSERIAL PRIMARY KEY, actor_id BIGINT NOT NULL REFERENCES users(id), role TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('fleet_filter','summary_brief')), query_hash TEXT NOT NULL CHECK (query_hash ~ '^[0-9a-f]{64}$'), filter_spec JSONB NULL CHECK (filter_spec IS NULL OR jsonb_typeof(filter_spec) = 'object'), source TEXT NOT NULL CHECK (source IN ('rules','live')), provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', prompt_version TEXT NOT NULL DEFAULT '', result_count INT NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT now())`; `internal/ai.Store` с `func (s *Store) Log(ctx context.Context, entry AuditEntry) error`; `type AuditEntry struct { ActorID int64; Role, Kind, QueryHash, Source, Provider, Model, PromptVersion string; FilterSpec []byte; ResultCount int; ErrorCode string }` (без полей сырого текста запроса/фактов; `FilterSpec` может быть nil для `summary_brief`); ADR-0005 фиксирует границы обоих ИИ-срезов (read-only, no writes, audit, modes, privacy, fact-check для объяснения, fallback).

- [ ] **Step 1: Написать падающие тесты**: config `AI_MODE=off` без настроек → ok; `AI_MODE=live` без URL/key/model → ok false/failure; `AI_MODE=live` с https URL/данными → ok; миграция создаёт таблицу с ограничениями `kind`, `source`, `query_hash` 64 hex, `filter_spec` object/null; `Store.Log` вставляет строку `fleet_filter` и `summary_brief` и отвергает невалидный hash/kind/source (в структуре нет поля raw query; hash проверяется БД); `goose`/db tests используют реальный PostgreSQL testcontainer.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai -count=1`.
- [ ] **Step 3: Реализовать** ADR, config, миграцию, store, wiring в `cmd/kudabox/main.go` (передать AI-зависимости в `web.Deps`), обновить `.env.example`/`config.yaml`; не включать AI по умолчанию.
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add AI mode config, unified audit log and ADR-0005"`.

### Task 16: `FilterSpec` и детерминированный `RulesTranslator`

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

### Task 17: Live-адаптер LLM, сервис с fallback и аудит

**Files:**
- Create: `internal/ai/live.go`, `internal/ai/service.go`
- Test: `internal/ai/live_test.go`, `internal/ai/service_test.go` (создать)

**Interfaces:**
- Consumes: `Translator`, `FilterSpec.Validate`, `Store.Log`, `AuditEntry`, `http.Client`, `AI_MODE`/config.
- Produces: `type LiveTranslator struct { Client *http.Client; BaseURL, APIKey, Model, PromptVersion string }` — POST `<BaseURL>/chat/completions` с `Authorization: Bearer <key>`, `model`, messages с системной инструкцией вернуть только JSON `FilterSpec` и списком разрешённых площадок; таймаут из конфига; строгий парсинг JSON, извлечение content (безопасно), проверка `Validate`; ошибки `ErrProvider`/`ErrInvalidResponse`; `type Service struct { Store *Store; Rules Translator; Live Translator; Mode string; Provider string; Model string; PromptVersion string }` с `func (s *Service) Describe(ctx context.Context, actorID int64, role, query string, facilities []Facility) (FilterSpec, string, error)`: в `off` → Rules; в `live` → Live, при любой ошибке/невалидном ответе → Rules с `source="rules"` (или ошибка, если правила не поняли), логирует попытку через `Store.Log` с `AuditEntry{Kind:"fleet_filter", QueryHash:sha256(query), Source, Provider, Model, PromptVersion, FilterSpec, ErrorCode}`, без сырого текста; вызов провайдера не в транзакции; Store может быть nil в тестах (nil-safe логирование).
- [ ] **Step 1: Написать падающие тесты**: httptest-сервер возвращает валидный JSON FilterSpec → live-результат; невалидный JSON/500/таймаут → fallback Rules (source rules) и ошибка провайдера не утекает в UI; в `off` Live не вызывается (httptest фиксирует 0 запросов); `Describe` пишет аудит `kind=fleet_filter` с 64-hex hash, без raw query; при нераспознанной фразе и ошибке live возвращает ошибку, но аудит с error_code; RBAC/роль сохраняется в записи; тесты не делают внешних сетевых вызовов.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** адаптер/сервис; не логировать API key; ограничить размер ответа/таймаут; не использовать внешние библиотеки; при `AI_MODE=live` сервис создаётся только после валидации конфига.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`.
- [ ] **Step 5: Commit** `git add internal/ai/live.go internal/ai/service.go internal/ai/live_test.go internal/ai/service_test.go && git commit -m "feat: add live AI adapter with rules fallback and audit"`.

### Task 18: UI и обработчик «Подобрать по описанию» на странице Парк

**Files:**
- Modify: `internal/web/server.go` (или `internal/web/handlers_containers.go`), `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/static/styles.css`, `internal/web/server.go` (Deps AI), `cmd/kudabox/main.go`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `ai.Service` (интерфейс/зависимость в `web.Deps`), `shellData`, существующий `handleList` и `listFilterState`, `facilities`.
- Produces: `Deps.AI *ai.Service` (nil → сервис с Rules/Store? если nil, работает только Rules без аудита? Решить: в проде обязателен; в тестах можно передать fake/Rules; при nil использовать правила без записи аудита или 503? Для простоты `Deps.AI` может быть `ai.Service` с rules; в newHandler если nil — создать `ai.NewService` с правилами и без Store (nil-safe).); `handleList` читает `describe := strings.TrimSpace(query.Get("describe"))`; если непусто: вызывает `h.ai.Describe(ctx, actorID, role, describe, facilities)`; при успехе применяет `FilterSpec` к `filter` (все существующие поля, `FilterFacilityOption`/`FacilityID`), сохраняет `DescribeQuery`, `DescribeSource` (`live|rules`), `DescribeNotice`; при ошибке — не применяет spec, выставляет `DescribeError` (русское сообщение по коду) и сохраняет запрос; рендер страницы без redirect; шаблон добавляет форму `GET /containers` с `<input id="describe" name="describe" ...>` и кнопкой «Подобрать», подсказку с примерами, баннер `role="status"` об источнике/ошибке; сохраняет обычные фильтры/чипы/счётчики/`data-*`; на странице в `AI_MODE=off`/fallback источник отображается как «Подобрано правилами», при live — «Подобрано ИИ — проверьте фильтры»; аудит получает `result_count` равным числу строк после применения фильтра; никакие события/проекции не меняются.

- [ ] **Step 1: Написать падающие тесты**: на тестовом сервере с fake AI/Rules передать `describe=порожние на Терминале Северный без перевозки` → 200, применён фильтр (`data-row-count`/строки соответствуют `load=empty&trip=none&facility=...`), есть баннер источника и запрос сохранён; неизвестная фраза → 200 с `DescribeError`, строки/фильтры не изменены; `describe` с инъекцией безопасен; все 4 роли могут использовать (ActionReadCard), но не получают финансовых данных; запрос не создаёт событий/не меняет проекцию/счётчики сущностей; в `ai_audit_log` записана строка `kind=fleet_filter` с `result_count`; без AI-режима/сбое live банер сообщает о правилах; форма/подсказка/aria-атрибуты в HTML (поле `id="describe"`/кнопка «Подобрать» в стиле дизайн-примера).
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** передачу AI-зависимости из `main`, обработку `describe` в `handleList`, поля страницы и шаблон/CSS; ошибки ИИ не раскрывают внутренние детали; не менять действие обычных фильтров/URL; при непустом `describe` он формирует полный `FilterSpec` и заменяет обычные параметры фильтра (явные `q`/`facility`/... игнорируются в этом запросе), иначе используются обычные параметры; это зафиксировано тестом.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Describe|Container' -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add natural-language fleet filter with audited AI fallback"`.

### Task 19: ИИ-объяснение блока «Что важно сейчас» с проверкой фактов и fallback

**Files:**
- Create: `internal/ai/brief.go`
- Modify: `internal/ai/service.go`, `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`, `internal/web/templates/layout.html` (если нужна кнопка/стили), `internal/web/static/styles.css`
- Test: `internal/ai/brief_test.go`, `internal/web/handlers_summary_test.go`

**Interfaces:**
- Consumes: `Service`/`LiveTranslator`/`Store`/`AuditEntry`, `importantItem`/`summaryPageData` из задачи 13, `AI_MODE`/настроенный AI-сервис, cookie/сессия роли, `GET /summary`.
- Produces:
  - `type BriefFact struct { Key, Label string; Count int }`; `func TemplateBrief(facts []BriefFact) string` — детерминированный русский шаблон («Требуют внимания: 2 записи на сверке, 5 контейнеров ждут осмотра, 1 повреждён…» / «Срочных пунктов нет.»); факты в `internal/web` формируются из `Important` (только `Key/Label/Count`, без сумм/клиентов/ПДн; финансовый пункт — только если `canViewExpense`);
  - `func (s *Service) ExplainBrief(ctx context.Context, actorID int64, role string, facts []BriefFact) (text, source string, err error)`: если `Mode!="live"` или `Live==nil` → `TemplateBrief(facts)`, `source="rules"`, аудит не пишется; в `live` — один вызов провайдера с системной инструкцией пересказать **только** переданные факты без новых чисел/ID/сумм и без советов-действий; ответ ограничен по длине; сервер извлекает все числа из текста и проверяет, что каждое есть среди `facts[].Count` (нормализация пробелов/форматов), а новых чисел/ID нет; при невалидном ответе/таймауте/ошибке/новом числе → `TemplateBrief(facts)`, `source="rules"`, ошибка не утекает в UI; при успехе/попытке live пишется `Store.Log` с `AuditEntry{Kind:"summary_brief", QueryHash:sha256(canonical facts JSON), Source, Provider, Model, PromptVersion, ResultCount:len(facts), ErrorCode}` (сырые факты/текст не хранятся); вызов вне транзакции;
  - `handlers_summary.go`: блок «Что важно сейчас» всегда показывает детерминированные пункты и `TemplateBrief(facts)` с пометкой «шаблон»; при `AI_MODE=live` показывается кнопка/ссылка «Объяснить (ИИ)» (`GET /summary?explain=1`); обработчик при `explain=1` вызывает `h.ai.ExplainBrief` (только после `Authorize(ActionReadSummary)`), передаёт результат в `summaryPageData.BriefText/BriefSource/BriefError` и рендерит `role="status"`/`data-brief-source="rules|live"`; без параметра внешний вызов не делается; ошибки не раскрывают детали провайдера; шаблон/разметка без inline-стилей/скриптов; никаких изменений событий/проекции/расчётов.

- [ ] **Step 1: Написать падающие тесты**: `TemplateBrief` для набора фактов и пустого списка; `ExplainBrief` в `off` возвращает шаблон/`rules` и не вызывает httptest-провайдера (0 запросов); в `live` валидный ответ провайдера с теми же числами → `source=live`, текст показан; ответ с новым числом/суммой/ID → fallback шаблон/`rules`; невалидный JSON/500/таймаут → fallback; аудит `kind=summary_brief` с 64-hex hash канонических фактов, без raw facts/text; на `/summary` без `explain` внешний вызов не делается; с `explain=1` под `AI_MODE=live` (fake AI) показывается «Объяснить (ИИ)»/результат с `data-brief-source`, под `off` кнопки/внешнего вызова нет; под диспетчером/терминалом финансовый факт не уходит в факты/текст; инъекция в текст провайдера не меняет фильтры/состояние; запрос не создаёт событий/не меняет проекцию; существующие тесты сводки/расходов/ролей зелёные.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/ai ./internal/web -run 'Brief|Summary' -count=1`.
- [ ] **Step 3: Реализовать** `brief.go`, метод `ExplainBrief`, разметку/обработчик `explain=1`, стили `.important-brief`; не добавлять чат-пузыри/искры/новые маршруты; `AI_MODE=off` не делает внешних вызовов; аудит только для live-попытки объяснения.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`, `go test ./internal/web -run 'Summary|Brief' -count=1`, `go test ./...`.
- [ ] **Step 5: Commit** `git add internal/ai/brief.go internal/ai/service.go internal/ai/brief_test.go internal/web/handlers_summary.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go && git commit -m "feat: add fact-checked AI explanation for important summary block"`.

---

## Phase 6 — Приёмка и документация

### Task 20: Браузерная/визуальная приёмка на заполненной синтетике

**Files:**
- Create: `docs/development/ui-acceptance.md`
- Test: ручная/инструментальная проверка (Playwright MCP/браузер) без добавления Playwright в CI; при обнаружении дефектов — исправление в соответствующей задаче с регрессионным тестом.

**Interfaces:**
- Consumes: локальный Compose/Podman-стек из `docker-compose.yml`, `scripts/smoke.sh` (наполняет синтетический парк/события), роли из `docs/team-workflow.md`, `docs/web-app-audit.md`.
- Produces: заполненный `docs/development/ui-acceptance.md` с фактическими результатами/скриншотами/`PASS`/`NOT RUN` по матрице: страницы `/login`, `/containers`, `/containers/CSQU3054383`, `/summary`, `/accruals`, `/containers/.../survey`, `/imports/registry`, `/imports/events`; ширины 320/375/768/1280; роли dispatcher/lease_mgr/terminal/accountant; проверка оболочки/навигации/выхода/глобального поиска/переключателя темы/манифеста/нижней навигации/flash/пустых состояний/фокуса/контраста/отсутствия CSP-ошибок в консоли; проверка поля «Опишите выборку» (правила/fallback), блока «Что важно сейчас» и ИИ-объяснения (при наличии live-провайдера; иначе честно `NOT RUN`/`rules`); отдельно `NOT RUN`: реальный телефон, live-1С, ручная репетиция втроём, backup/restore, 152-ФЗ.

- [ ] **Step 1: Поднять чистый стенд и наполнить синтетикой**: поднять postgres/mock-1c/app, дождаться `/readyz`, прогнать `scripts/smoke.sh` под демо-учётками (или импортировать `testdata/demo_registry.xlsx` и `demo_events.xlsx` через UI/HTTP), не использовать реальные данные.
- [ ] **Step 2: Пройти матрицу** на 320/375/768/1280 и четырёх ролях, зафиксировать в `docs/development/ui-acceptance.md` фактические результаты, скриншоты/команды, все `NOT RUN`; проверить отсутствие горизонтального скролла страницы, видимость фокуса, контраст, CSP-консоль, работу форм/редиректов/flash.
- [ ] **Step 3: Исправить найденные дефекты** в соответствующих задачах/файлах с тестом (если дефект в объёме плана); повторить затронутые проверки.
- [ ] **Step 4: Проверить** `go test ./...`, `go vet ./...`, `go build ./...`, `gofmt -l .`, `govulncheck ./...`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add docs/development/ui-acceptance.md ... && git commit -m "test: record UI acceptance on synthetic fleet"`.

### Task 21: Документационный долг и фиксация доказательств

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

- T16/ярус 3: выгрузка отфильтрованного списка XLSX/CSV, полная очередь «требует внимания», обзор активных аренд — после T15/отдельного плана (компактный блок «Что важно сейчас» на сводке уже входит в задачу 13).
- OCR номера контейнера с ISO 6346 (P1 только после выбора OCR-контура), распознавание повреждений/CEDEX по фото, разбор EIR/договоров, 1С-ассистент, generic-чат, размещение/next-move/ETA, голосовой ввод, черновики писем — пилоты/будущие планы; не подменять фейковым AI.
- Live-тенант 1С:Фреш, реальный телефон, совместная репетиция, backup/restore, 152-ФЗ-оценка — внешние/пилотные ворота.
- Self-hosted шрифты, Playwright/Node в CI, SPA, service worker/офлайн-кэш — вне принятого объёма.
