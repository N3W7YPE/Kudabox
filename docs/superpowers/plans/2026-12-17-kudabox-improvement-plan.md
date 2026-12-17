# Kudabox Improvement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Довести Kudabox от технического прототипа до понятного рабочего инструмента по загруженному владельцем дизайн-примеру и подготовить доказательную базу для защиты: безопасный визуальный фундамент и PWA-каркас оболочки, вертикальные срезы экранов, рублёвый контракт денег, read-only ИИ-объяснение блока «Что важно сейчас» и опциональный финальный скан номера контейнера, браузерная приёмка и честная документация.

**Architecture:** Один Go-сервис, PostgreSQL и серверные страницы (`html/template` + htmx) без SPA. Этапы идут инкрементально: M1 фундамент → M2 оболочка/PWA-каркас → M3 вертикальные срезы → M4 деньги → AI (объяснение «Что важно» по готовым фактам с опциональным live-провайдером) → приёмка/документация → опциональный скан номера контейнера. Журнал событий и проекция остаются единственным источником истины; ИИ только пересказывает готовые факты, а OCR только предлагает кандидата номера и ничего не пишет.

**Tech Stack:** Go 1.27.5, `net/http` ServeMux, `html/template`, htmx 2.0.11, `internal/web/static/styles.css`, vanilla JS, PostgreSQL + pgx v5, Excelize v2.11.1, testcontainers-go, mock-1C, GitHub Actions CI.

**Spec:** `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md` (все решения по дизайну, ИИ, деньгам и объёму зафиксированы там; план аргументирует задачи им).

## Global Constraints

- Go module `kudabox`; новых Go/Node зависимостей нет. ИИ-клиент — стандартный `net/http`.
- Стек: серверные шаблоны + htmx 2.0.11; один `internal/web/static/styles.css`; без SPA, CDN и self-hosted шрифтов. PWA-каркас — только устанавливаемая mobile-first оболочка (manifest, иконки 192/512, `theme-color`, `viewport-fit=cover`, bottom nav 58 px + safe-area); service worker/офлайн-кэш/офлайн-очередь в этот план не входят.
- Строгий CSP остаётся `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`; inline `<style>`/`style=`/инлайн-скрипты в HTML не добавляются (инлайн-стили/скрипты дизайн-примера не копируются); htmx не вставляет индикаторные стили (`meta htmx-config` c `includeIndicatorStyles:false`); переключение темы — внешний `theme.js` + cookie `kudabox_theme` + `[data-theme="dark"]` на `<html>`.
- Деньги в домене — `int64` копейки (`*_minor`); правила аренды/НДС/округления не меняются. Вывод единый: `formatMoneyMinor` → `7 320,00 ₽`; ввод принимает рубли (`rate_rub`, `cost_rub`, `company_share_rub`) и legacy `*_minor`, видимое поле рублей имеет приоритет, пустая доля компании допустима.
- Сохранять `data-*`, маршруты, имена/значения полей и тексты, на которые опираются существующие тесты и `scripts/smoke.sh`, либо синхронно обновлять тесты/smoke в том же PR. Legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` должны оставаться в HTML разрешённых форм (тесты проверяют их наличие/отсутствие по ролям).
- RBAC/CSRF/optimistic `operation_version`/`form_token`, серверное скрытие финансов/фото/payload по ролям не ослабляются. 403-страницы импорта не содержат `<form>`.
- ИИ: только read-only объяснение готовых фактов блока «Что важно сейчас» (`kind=summary_brief`) и опциональный скан номера контейнера (`kind=container_scan`). NL-фильтр «подбор по описанию» и поле «Опишите выборку» исключены владельцем и не реализуются. Для объяснения: `AI_MODE=off|live` (пустое значение = `off`), `live` fail-closed требует `AI_BASE_URL` (https), `AI_API_KEY`, `AI_MODEL`; при ошибке/таймауте/невалидном JSON/новых числах в тексте — fallback на шаблон с пометкой; аудит без сырого текста/фактов; никаких записей в журнал/проекцию/аренду/начисления/1С. Во внешний live-вызов уходят только синтетические/обезличенные агрегированные ключи/подписи/числа без сумм, клиентов и ПДн. Для скана: только опционально после обязательной приёмки, `OCR_MODE=off|local` (по умолчанию `off`, форма скрыта; `local` требует `tesseract` в PATH, fail-closed); фото не сохраняется, кандидат только подставляется в поиск после явного действия пользователя, никаких автосозданий событий/записей.
- Единственная разрешённая миграция — `internal/db/migrations/0005_ai_audit.sql` (таблица `ai_audit_log` с `kind` IN (`summary_brief`,`container_scan`), `input_hash` 64 hex, `meta` jsonb, `source` IN (`rules`,`live`,`ocr`), провайдером/моделью/версией промпта/результатом/ошибкой; сырого текста/фактов/фото в схеме нет); доменная схема не меняется.
- Демо-данные только синтетические; live-ИИ только для синтетики/обезличенных запросов. Не трогать чужие незакоммиченные файлы; каждый PR — короткая ветка от свежего `main`.
- Проверки для каждого кодового PR: `gofmt -l`, `go build ./...`, `go vet ./...`, `go test ./...`, `govulncheck ./...`, `bash -n scripts/smoke.sh` и smoke на mock-стеке (где применимо). Коммиты: `docs:`/`feat:`/`fix:`/`test:` + короткая суть.

## Исполнитель и порядок ревью

- **Исполнитель всех задач 1–20 — Илья.** Он единственный разработчик этой доработки.
- **Анна в этой доработке не участвует** и не назначается ни на одну задачу или проверку.
- **Владелец проекта проводит только ревью PR.** Обсуждение и приёмка изменений идут в PR; автор не аппрувит свой PR.
- Каждый PR — одна задача или короткий срез с зелёными обязательными проверками; ветка от свежего `main`, без чужих незакоммиченных файлов.

## Review Focus (каждый получает тест в своей задаче)

1. Фасетные счётчики при активном `availability`: выбранная корзина фильтрует строки, но остальные корзины остаются осмысленными; без `availability` сумма счётчиков равна числу строк.
2. Импорт: по умолчанию отмечены только `ok`-строки, но чекбоксы всех строк остаются в DOM; повторная загрузка/подтверждение и smoke не создают дублей и показывают ожидаемые статусы.
3. CSP/безопасность: на основных страницах нет inline-стилей/`<style>`, htmx не вставляет стили, 403-страницы импорта без `<form>`, серверное скрытие финансов/фото сохраняется.
4. Осмотр: превью строится без `blob:`; сбой `DataTransfer` не даёт ложного превью; статусы «Выбрано/Отправляется/ошибка с повтором»; без JS показывается `<noscript>`.
5. Деньги: старые `*_minor` POST и новые рублёвые значения дают одинаковую сумму; «120000» как рубли и как копейки не смешиваются; вывод единый; нечисловой/отрицательный/более 2 знаков ввод отклоняется.
6. ИИ: `AI_MODE=off` показывает шаблон с пометкой; `live` при сбое/невалидном JSON/новом числе откатывается на шаблон; аудит не хранит сырой текст/факты; объяснение «Что важно» не добавляет новых чисел/ID вне фактов; нет изменений событий/проекции/1С; RBAC и серверное скрытие финансов соблюдаются. Опциональный OCR-скан (при включённом `OCR_MODE=local`): кандидат + ISO 6346/КЦ/омоглифы, только «Подставить в поиск», фото не сохраняется, автосоздания записей нет; при `off` формы и маршрута нет.

---

## Phase 1 — M1: безопасный визуальный фундамент и контрактные исправления

### Task 1: CSS-токены из дизайн-примера, темы и недостающие классы

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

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

**Assignee:** Илья

**Files:**
- Modify: `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_summary_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `summaryPageData`, `h.cards.loadFleetSnapshotWithTime(ctx)`, `summaryExpenseView` (`PendingCount`), `CanReadAccrual`/`canViewExpense`, `domain.Bucket*`, существующие маршруты `/containers?availability=...`/`/containers?tech=...`/`/summary`.
- Produces: `type importantItem struct { Key, Label string; Count int; Href string }`; поле `Important []importantItem` в `summaryPageData`; helper `buildImportantItems(snapshot, counts, expense, canViewExpense) []importantItem`, который считает по уже загруженному снимку/расходам без новой схемы и без новых запросов по строкам: `on_review` (корзина `on_review` → `/containers?availability=on_review`), `awaiting_survey` (строки снимка с `TechCondition=awaiting_survey` → `/containers?tech=awaiting_survey`), `damaged` (`TechCondition=damaged` → `/containers?tech=damaged`), `in_repair` (корзина `in_repair` → `/containers?availability=in_repair`), `repairs_pending` (только при `canViewExpense` и `Expense.PendingCount>0` → `/summary#summary-expenses-heading`); нулевые пункты в разметку не выводятся; если пунктов нет — показывается «Срочных пунктов нет». В шаблоне блок `<section class="important-now" data-important-now aria-labelledby="important-now-heading">` с заголовком «Что важно сейчас», списком ссылок (`data-important-key`, `data-important-count`) и подписью «Считается по данным парка и сводки; ИИ-объяснение появится в задаче 16»; стили `.important-now` по дизайн-системе.

- [ ] **Step 1: Написать падающие тесты**: на фикстурах с контейнерами `availability=on_review`, `tech=awaiting_survey`, `tech=damaged`/`in_repair` и ремонтом с неподтверждённой долей GET `/summary` содержит `data-important-now`, пункты с `data-important-key`/`data-important-count`, числа совпадают с корзинами сводки/ожидающими ремонтами, ссылки ведут на существующие фильтры/якорь; под диспетчером/терминалом пункт `repairs_pending` отсутствует, под бухгалтером присутствует; на пустом парке блок показывает «Срочных пунктов нет»; существующие тесты сводки/расходов сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Summary|Important' -count=1`.
- [ ] **Step 3: Реализовать** helper/поле и шаблон/CSS; не менять расчёт корзин/расходов и RBAC; никаких внешних вызовов и ИИ в этой задаче.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Summary' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_summary.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go internal/web/ui_contract_test.go && git commit -m "feat: add deterministic important-now block to summary"`.

---

## Phase 4 — M4: денежный контракт

### Task 14: Рубли в формах, совместимость с `*_minor` и единый формат вывода

**Assignee:** Илья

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

## Phase 5 — AI: read-only объяснение «Что важно»

### Task 15: ADR-0005, конфиг AI и миграция аудита

**Assignee:** Илья

**Files:**
- Create: `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `internal/db/migrations/0005_ai_audit.sql`, `internal/ai/store.go`
- Modify: `internal/config/config.go`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`
- Test: `internal/config/config_test.go`, `internal/ai/store_test.go` (создать)

**Interfaces:**
- Consumes: `config.Load`, env override pattern `INTEGRATION_MODE`, pgxpool, миграции goose.
- Produces: `type AIConfig struct { Mode string; BaseURL, APIKey, Model string; TimeoutSeconds int }`; `Config.AI AIConfig` (yaml `ai`, env `AI_MODE`, `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL`, `AI_TIMEOUT_SECONDS`); режимы `off` (пусто/`off`) и `live`; `live` без валидных https `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL` → ошибка загрузки конфига; `off` не требует настроек; миграция `0005_ai_audit.sql` создаёт `ai_audit_log (id BIGSERIAL PRIMARY KEY, actor_id BIGINT NOT NULL REFERENCES users(id), role TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('summary_brief','container_scan')), input_hash TEXT NOT NULL CHECK (input_hash ~ '^[0-9a-f]{64}$'), meta JSONB NULL CHECK (meta IS NULL OR jsonb_typeof(meta) = 'object'), source TEXT NOT NULL CHECK (source IN ('rules','live','ocr')), provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', prompt_version TEXT NOT NULL DEFAULT '', result_count INT NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT now())`; `internal/ai.Store` с `func (s *Store) Log(ctx context.Context, entry AuditEntry) error`; `type AuditEntry struct { ActorID int64; Role, Kind, InputHash, Source, Provider, Model, PromptVersion string; Meta []byte; ResultCount int; ErrorCode string }` (без полей сырого текста запроса/фактов/фото; `Meta` может быть nil); ADR-0005 фиксирует границы ИИ-объяснения и опционального OCR-скана (read-only, no writes, audit, modes, privacy, fact-check для объяснения, fallback, отсутствие NL-фильтра).

- [ ] **Step 1: Написать падающие тесты**: config `AI_MODE=off` без настроек → ok; `AI_MODE=live` без URL/key/model → ok false/failure; `AI_MODE=live` с https URL/данными → ok; миграция создаёт таблицу с ограничениями `kind` (`summary_brief`/`container_scan`), `source` (`rules`/`live`/`ocr`), `input_hash` 64 hex, `meta` object/null; `Store.Log` вставляет строки обоих видов и отвергает невалидный hash/kind/source; в структуре нет полей raw query/raw facts/photo (hash проверяется БД); `goose`/db tests используют реальный PostgreSQL testcontainer.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai -count=1`.
- [ ] **Step 3: Реализовать** ADR, config, миграцию, store, wiring в `cmd/kudabox/main.go` (передать AI-зависимости в `web.Deps`), обновить `.env.example`/`config.yaml`; не включать AI по умолчанию; OCR-настройки сюда не входят (появятся в опциональной задаче 19).
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add AI mode config, unified audit log and ADR-0005"`.

### Task 16: Live-адаптер и ИИ-объяснение «Что важно сейчас» с проверкой фактов и fallback

**Assignee:** Илья

**Files:**
- Create: `internal/ai/live.go`, `internal/ai/service.go`, `internal/ai/brief.go`
- Modify: `internal/web/handlers_summary.go`, `internal/web/server.go` (Deps AI), `internal/web/templates/summary.html`, `internal/web/static/styles.css`, `cmd/kudabox/main.go`
- Test: `internal/ai/live_test.go`, `internal/ai/service_test.go`, `internal/ai/brief_test.go`, `internal/web/handlers_summary_test.go` (создать/дополнить)

**Interfaces:**
- Consumes: `AIConfig`/`Store`/`AuditEntry`, `importantItem`/`summaryPageData` из задачи 13, `AI_MODE`, роль/сессия, `GET /summary`.
- Produces:
  - `type LiveClient struct { Client *http.Client; BaseURL, APIKey, Model, PromptVersion string }` — POST `<BaseURL>/chat/completions` с `Authorization: Bearer <key>`, `model`, `messages` (системная инструкция: пересказать только переданные факты, без новых чисел/ID/сумм и без советов-действий); таймаут из конфига, лимит размера ответа, строгий разбор JSON/content; ошибки `ErrProvider`/`ErrInvalidResponse`; API key не логируется; новых Go-зависимостей нет; в `off` live-клиент не вызывается и сервис создаётся без него;
  - `type BriefFact struct { Key, Label string; Count int }`; `func TemplateBrief(facts []BriefFact) string` — детерминированный русский шаблон («Требуют внимания: 2 записи на сверке, 5 контейнеров ждут осмотра, 1 повреждён…» / «Срочных пунктов нет.»); факты в `internal/web` формируются из `Important` (только `Key/Label/Count`, без сумм/клиентов/ПДн; финансовый пункт — только если `canViewExpense`);
  - `func (s *Service) ExplainBrief(ctx context.Context, actorID int64, role string, facts []BriefFact) (text, source string, err error)`: если `Mode!="live"` или `Live==nil` → `TemplateBrief(facts)`, `source="rules"`, аудит не пишется; в `live` — один вызов провайдера; ответ ограничен по длине; сервер извлекает все числа из текста и проверяет, что каждое есть среди `facts[].Count` (нормализация пробелов/форматов), а новых чисел/ID нет; при невалидном ответе/таймауте/ошибке/новом числе → `TemplateBrief(facts)`, `source="rules"`, ошибка не утекает в UI; при успехе/попытке live пишется `Store.Log` с `AuditEntry{Kind:"summary_brief", InputHash:sha256(canonical facts JSON), Source, Provider, Model, PromptVersion, ResultCount:len(facts), ErrorCode}` (сырые факты/текст не хранятся); вызов вне транзакции; `Store` nil-safe в тестах;
  - `handlers_summary.go`: блок «Что важно сейчас» всегда показывает детерминированные пункты и `TemplateBrief(facts)` с пометкой «шаблон»; при `AI_MODE=live` показывается кнопка/ссылка «Объяснить (ИИ)» (`GET /summary?explain=1`); обработчик при `explain=1` вызывает `h.ai.ExplainBrief` (только после `Authorize(ActionReadSummary)`), передаёт результат в `summaryPageData.BriefText/BriefSource/BriefError` и рендерит `role="status"`/`data-brief-source="rules|live"`; без параметра внешний вызов не делается; ошибки не раскрывают детали провайдера; шаблон/разметка без inline-стилей/скриптов; никаких изменений событий/проекции/расчётов.

- [ ] **Step 1: Написать падающие тесты**: httptest-провайдер: валидный ответ с теми же числами → `source=live`, текст показан; ответ с новым числом/суммой/ID → fallback шаблон/`rules`; невалидный JSON/500/таймаут → fallback; `AI_MODE=off` возвращает шаблон/`rules` и не вызывает провайдера (0 запросов); `ExplainBrief` пишет аудит `kind=summary_brief` с 64-hex hash канонических фактов, без raw facts/text; на `/summary` без `explain` внешний вызов не делается; с `explain=1` под `AI_MODE=live` (fake AI) показывается «Объяснить (ИИ)»/результат с `data-brief-source`, под `off` кнопки/внешнего вызова нет; под диспетчером/терминалом финансовый факт не уходит в факты/текст; инъекция в текст провайдера не меняет состояние; запрос не создаёт событий/не меняет проекцию; существующие тесты сводки/расходов/ролей зелёные.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/ai ./internal/web -run 'Brief|Summary|Live' -count=1`.
- [ ] **Step 3: Реализовать** `live.go`/`service.go`/`brief.go`, метод `ExplainBrief`, разметку/обработчик `explain=1`, стили `.important-brief`; не добавлять чат-пузыри/искры/новые маршруты; `AI_MODE=off` не делает внешних вызовов; аудит только для live-попытки объяснения; вызов провайдера вне транзакции.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`, `go test ./internal/web -run 'Summary|Brief' -count=1`, `go test ./...`.
- [ ] **Step 5: Commit** `git add internal/ai/live.go internal/ai/service.go internal/ai/brief.go internal/ai/live_test.go internal/ai/service_test.go internal/ai/brief_test.go internal/web/handlers_summary.go internal/web/server.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go cmd/kudabox/main.go && git commit -m "feat: add fact-checked AI explanation for important summary block"`.

## Phase 6 — Приёмка и документация

### Task 17: Браузерная/визуальная приёмка на заполненной синтетике

**Assignee:** Илья

**Files:**
- Create: `docs/development/ui-acceptance.md`
- Test: ручная/инструментальная проверка (Playwright MCP/браузер) без добавления Playwright в CI; при обнаружении дефектов — исправление в соответствующей задаче с регрессионным тестом.

**Interfaces:**
- Consumes: локальный Compose/Podman-стек из `docker-compose.yml`, `scripts/smoke.sh` (наполняет синтетический парк/события), роли из `docs/team-workflow.md`, `docs/web-app-audit.md`.
- Produces: заполненный `docs/development/ui-acceptance.md` с фактическими результатами/скриншотами/`PASS`/`NOT RUN` по матрице: страницы `/login`, `/containers`, `/containers/CSQU3054383`, `/summary`, `/accruals`, `/containers/.../survey`, `/imports/registry`, `/imports/events`; ширины 320/375/768/1280; роли dispatcher/lease_mgr/terminal/accountant; проверка оболочки/навигации/выхода/глобального поиска/переключателя темы/манифеста/нижней навигации/flash/пустых состояний/фокуса/контраста/отсутствия CSP-ошибок в консоли; проверка блока «Что важно сейчас» и ИИ-объяснения (при наличии live-провайдера; иначе честно `NOT RUN`/`rules`); отдельно `NOT RUN`: реальный телефон, live-1С, ручная репетиция втроём, backup/restore, 152-ФЗ. Поле «Опишите выборку» из примера не проверяется — оно исключено из объёма.

- [ ] **Step 1: Поднять чистый стенд и наполнить синтетикой**: поднять postgres/mock-1c/app, дождаться `/readyz`, прогнать `scripts/smoke.sh` под демо-учётками (или импортировать `testdata/demo_registry.xlsx` и `demo_events.xlsx` через UI/HTTP), не использовать реальные данные.
- [ ] **Step 2: Пройти матрицу** на 320/375/768/1280 и четырёх ролях, зафиксировать в `docs/development/ui-acceptance.md` фактические результаты, скриншоты/команды, все `NOT RUN`; проверить отсутствие горизонтального скролла страницы, видимость фокуса, контраст, CSP-консоль, работу форм/редиректов/flash.
- [ ] **Step 3: Исправить найденные дефекты** в соответствующих задачах/файлах с тестом (если дефект в объёме плана); повторить затронутые проверки.
- [ ] **Step 4: Проверить** `go test ./...`, `go vet ./...`, `go build ./...`, `gofmt -l .`, `govulncheck ./...`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add docs/development/ui-acceptance.md ... && git commit -m "test: record UI acceptance on synthetic fleet"`.

### Task 18: Документационный долг и фиксация доказательств

**Assignee:** Илья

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

## Phase 7 — Опционально: скан номера контейнера (после обязательной приёмки)

> Задачи 19–20 выполняются только при выбранном и доступном OCR-контуре; они не блокируют задачи 1–18, обязательную приёмку и защиту. По умолчанию `OCR_MODE=off`: форма скана скрыта, маршрут отключён. Если контур не выбран/недоступен, статус остаётся `NOT RUN`, а не «сделано наполовину».

### Task 19: OCR-конфиг, локальный адаптер распознавания и детерминированная проверка номера (опционально)

**Assignee:** Илья

**Files:**
- Create: `internal/ai/ocr.go`, `internal/ai/ocr_test.go` (создать)
- Modify: `internal/config/config.go`, `internal/config/config_test.go`, `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`, `internal/ai/store.go` (при необходимости типизация `kind=container_scan`)

**Interfaces:**
- Consumes: `Store`/`AuditEntry`, существующий валидатор ISO 6346 (формат `[A-Z]{3}U[0-9]{7}`, контрольная цифра с 10→0), существующие лимиты декодирования/очистки EXIF фото, `net/http`/`os/exec`.
- Produces:
  - `type OCRConfig struct { Mode, TesseractPath string; TimeoutSeconds int }`; `Config.OCR OCRConfig` (yaml `ocr`, env `OCR_MODE`, `OCR_TESSERACT_PATH`, `OCR_TIMEOUT_SECONDS`); режимы `off` (по умолчанию) и `local`; `local` проверяет наличие `tesseract` (указанный путь или `tesseract` в PATH) при загрузке конфига и fail-closed, если бинарник недоступен; облачный OCR в этот план не входит (нужна отдельная оценка приватности/договора);
  - `type NumberCandidate struct { RawText, Normalized string; ValidFormat, ValidCheckDigit, HomoglyphWarning bool; Confidence float64 }`; `type NumberReader interface { Read(ctx context.Context, image []byte) ([]NumberCandidate, error) }`;
  - `type OCRService struct { Reader NumberReader; Store *Store; Mode, Provider, Model string }` с `func (s *OCRService) Scan(ctx context.Context, actorID int64, role string, image []byte) ([]NumberCandidate, error)`: при `off` возвращает ошибку/запрет без вызова reader; проверяет размер/декодирует изображение теми же bounded-хелперами и перекодирует без EXIF, **не сохраняет фото**; вызывает `Reader.Read`; нормализует пробелы/регистр, дедуплицирует кандидатов; для каждого проверяет формат ISO 6346, контрольную цифру (включая 10→0), выставляет `HomoglyphWarning` при кириллических омоглифах (не исправляет молча); максимум 5 кандидатов; ошибки провайдера не раскрывают внутренние детали; пишет аудит `AuditEntry{Kind:"container_scan", InputHash:sha256(image), Source:"ocr", Provider, Model, ResultCount:len(candidates), ErrorCode}` (сырое фото/текст кандидатов в аудит не пишутся); `Store` nil-safe; вызов reader вне транзакции;
  - `LocalTesseractReader` — запуск `tesseract` через `os/exec` (stdin/stdout, `--psm 7`, `-l eng`, таймаут из конфига), без новых Go-зависимостей; `NumberReader` позволяет тестам подставить fake без внешних вызовов; новых миграций кроме `0005_ai_audit.sql` нет.

- [ ] **Step 0: Зафиксировать контур** в ADR-0005 (локальный `tesseract`, синтетические фото; без облака); если бинарник недоступен в среде — задача остаётся `NOT RUN` с честной пометкой, без фейкового OCR.
- [ ] **Step 1: Написать падающие тесты**: config `OCR_MODE=off` → ok без требований; `OCR_MODE=local` без tesseract → ошибка загрузки; с fake-путём/доступным бинарником (или инъекцией lookup) → ok; сервис в `off` не вызывает reader; fake reader возвращает «csqu 305438 3» → нормализованный `CSQU3054383`, `ValidFormat=true`, `ValidCheckDigit=true`; неверная контрольная цифра → `ValidCheckDigit=false` и кандидат не считается готовым к подстановке; кириллические омоглифы → `HomoglyphWarning=true` без молчаливой замены; больше 5 кандидатов обрезается/дедуплицируется; битое/слишком большое изображение → ошибка без паники; аудит `kind=container_scan` с 64-hex hash изображения, без raw image/candidate text; фото не сохраняется на диск; никаких событий/проекций не создаётся; внешних сетевых вызовов в тестах нет.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai -count=1`.
- [ ] **Step 3: Реализовать** `ocr.go`, конфиг, локальный адаптер, аудит; не добавлять Go-зависимости/CGO; не сохранять фото; не менять доменные валидаторы (переиспользовать существующий ISO 6346).
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai -count=1`, `go test ./...`.
- [ ] **Step 5: Commit** `git add internal/ai/ocr.go internal/ai/ocr_test.go internal/ai/store.go internal/config/config.go internal/config/config_test.go docs/decisions/ADR-0005-ai-assistant-boundaries.md cmd/kudabox/main.go config.yaml .env.example && git commit -m "feat: add optional local OCR container-number reader"`.

### Task 20: UI и обработчик «Сканировать номер» на странице «Парк» (опционально)

**Assignee:** Илья

**Files:**
- Modify: `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/static/styles.css`, `internal/web/server.go` (Deps OCR), `cmd/kudabox/main.go`, `docs/development/ui-acceptance.md`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `ai.OCRService`/`NumberCandidate` из задачи 19, `shellData`, `CSRFToken`, `Authorize(ActionReadCard)`, существующий поиск `/containers?q=`.
- Produces: `Deps.OCR *ai.OCRService` (nil/`off` → форма скрыта, маршрут не зарегистрирован или возвращает 404); при `OCR_MODE=local` на `/containers` рядом с поиском по номеру — форма `<form method="post" action="/containers/scan" enctype="multipart/form-data" class="scan-form">` с hidden `csrf_token`, file input `name="photo"` (`accept="image/jpeg,image/png"`), дополнительным input `capture="environment"` для камеры, кнопкой «Сканировать номер»; JS не требуется (никаких inline-скриптов); `handleContainerScan` проверяет CSRF, роль `ActionReadCard` (все 4 роли), multipart-лимит, вызывает `OCRService.Scan`, ошибки показывает понятным текстом без деталей провайдера; при кандидатах рендерит блок `data-scan-result` со списком: `Номер: CSQU3054383`, отметки «формат ISO 6346», «контрольная цифра пройдена/не пройдена», предупреждение об омоглифах, и ссылку/кнопку «Подставить в поиск» только для кандидата с пройденной КЦ и форматом (`href="/containers?q=CSQU3054383"`); для невалидного кандидата — «Введите номер вручную», без авто-подстановки; никакого автосоздания осмотров/событий/записей; фото не сохраняется; результаты не содержат финансовых полей; страница/формы сохраняют существующие `data-*`/контракты.
- [ ] **Step 1: Написать падающие тесты**: при `OCR_MODE=off`/nil OCR форма скана отсутствует на `/containers`, POST `/containers/scan` → 404/403 и ничего не меняется; при fake OCR: POST без CSRF → 403; POST с валидным synthetic JPEG/PNG (или fake через интерфейс) возвращает 200 и `data-scan-result` с кандидатом, ссылкой `/containers?q=CSQU3054383`; неверная КЦ не даёт ссылку подстановки и показывает предупреждение/ручной ввод; кириллический омоглиф даёт предупреждение; битое изображение/слишком большой файл → понятная ошибка без паники; все 4 роли могут сканировать (ActionReadCard), но не получают финансовых данных; запрос не создаёт событий/не меняет проекцию/revью/счётчики сущностей; аудит `kind=container_scan` записан; фото не сохранено на диск; внешних вызовов нет.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Scan|Container' -count=1`.
- [ ] **Step 3: Реализовать** маршрут/обработчик/метод `OCRService` в `Deps` и разметку/стили формы и результата; не менять обычный поиск/фильтры/URL; никаких inline-скриптов/стилей; форма скрыта при `off`; после успешного скана пользователь сам нажимает «Подставить в поиск».
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Container|Scan' -count=1`, `go test ./internal/ai -run 'OCR' -count=1`, `go test ./...`; при наличии tesseract/синтетического фото — ручная проверка и запись фактического результата в `docs/development/ui-acceptance.md` (иначе `NOT RUN`).
- [ ] **Step 5: Commit** `git add internal/web/handlers_containers.go internal/web/templates/containers.html internal/web/static/styles.css internal/web/server.go internal/web/handlers_containers_test.go internal/web/ui_contract_test.go cmd/kudabox/main.go docs/development/ui-acceptance.md && git commit -m "feat: add optional camera/photo container-number scan to fleet search"`.

---

## Backlog (не входит в этот план; отдельные решения/планы)

- T16/ярус 3: выгрузка отфильтрованного списка XLSX/CSV, полная очередь «требует внимания», обзор активных аренд — после T15/отдельного плана (компактный блок «Что важно сейчас» на сводке уже входит в задачу 13).
- NL-фильтр «подбор контейнеров по описанию» (поле «Опишите выборку» из дизайн-примера) — исключён владельцем, не реализуется.
- Скан номера контейнера — опциональные задачи 19–20 после обязательной приёмки (`OCR_MODE=local`, локальный tesseract, синтетические фото); без выбранного/доступного OCR-контура остаётся `NOT RUN`. Облачный OCR, распознавание повреждений/CEDEX по фото, разбор EIR/договоров, 1С-ассистент, generic-чат, размещение/next-move/ETA, голосовой ввод, черновики писем — пилоты/будущие планы; не подменять фейковым AI.
- Live-тенант 1С:Фреш, реальный телефон, совместная репетиция, backup/restore, 152-ФЗ-оценка — внешние/пилотные ворота.
- Self-hosted шрифты, Playwright/Node в CI, SPA, service worker/офлайн-кэш — вне принятого объёма.
