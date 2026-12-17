# Kudabox Improvement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Довести Kudabox от технического прототипа до понятного рабочего инструмента по загруженному владельцем дизайн-примеру и подготовить доказательную базу для защиты: безопасный визуальный фундамент и PWA-каркас оболочки, вертикальные срезы экранов, рублёвый контракт денег, read-only ИИ-объяснение блока «Что важно сейчас» и опциональный финальный скан номера контейнера, браузерная приёмка и честная документация.

**Architecture:** Один Go-сервис, PostgreSQL и серверные страницы (`html/template` + htmx) без SPA. Этапы идут инкрементально: M1 фундамент → M2 оболочка/PWA-каркас → M3 вертикальные срезы → M4 деньги → AI (объяснение «Что важно» по готовым фактам с опциональным live-провайдером) → приёмка/документация → опциональный скан номера контейнера. Журнал событий и проекция остаются единственным источником истины; ИИ только пересказывает готовые факты, а OCR только предлагает кандидата номера и ничего не пишет.

**Tech Stack:** Go 1.27.5, `net/http` ServeMux, `html/template`, htmx 2.0.11, `internal/web/static/styles.css`, vanilla JS (`survey.js`/`theme.js`, опционально `scan.js`), PostgreSQL + pgx v5, Excelize v2.11.1, testcontainers-go, mock-1C, GitHub Actions CI.

**Spec:** `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md` (все решения по дизайну, ИИ, деньгам и объёму зафиксированы там; план аргументирует задачи им).

## Global Constraints

- Go module `kudabox`; новых Go/Node зависимостей нет. ИИ-клиент — стандартный `net/http`.
- Стек: серверные шаблоны + htmx 2.0.11; один `internal/web/static/styles.css`; без SPA, CDN и self-hosted шрифтов. PWA-каркас — только устанавливаемая mobile-first оболочка (manifest, иконки 192/512, `theme-color`, `viewport-fit=cover`, bottom nav 58 px + safe-area); service worker/офлайн-кэш/офлайн-очередь в этот план не входят.
- Строгий CSP остаётся `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`; inline `<style>`/`style=`/инлайн-скрипты в HTML не добавляются (инлайн-стили/скрипты дизайн-примера не копируются); htmx не вставляет индикаторные стили (`meta htmx-config` c `includeIndicatorStyles:false`); переключение темы — внешний `theme.js` + cookie `kudabox_theme` + `[data-theme="dark"]` на `<html>`.
- Деньги в домене — `int64` копейки (`*_minor`); правила аренды/НДС/округления не меняются. Вывод единый: `formatMoneyMinor` → `7 320,00 ₽`; ввод принимает рубли (`rate_rub`, `cost_rub`, `company_share_rub`) и legacy `*_minor`: если видимое поле присутствует в POST (даже пустое), legacy-поле не используется; пустой ввод допустим только там, где поле optional по доменному контракту (завершение ремонта), для confirm-share пустая доля отклоняется; рубли — `type="text" inputmode="decimal"`, введённая строка сохраняется при ошибке.
- Сохранять `data-*`, маршруты, имена/значения полей и тексты, на которые опираются существующие тесты и `scripts/smoke.sh`, либо синхронно обновлять тесты/smoke в том же PR. Legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` должны оставаться в HTML разрешённых форм (тесты проверяют их наличие/отсутствие по ролям).
- RBAC/CSRF/optimistic `operation_version`/`form_token`, серверное скрытие финансов/фото/payload по ролям не ослабляются. 403-страницы импорта не содержат `<form>`.
- ИИ: только read-only объяснение готовых фактов блока «Что важно сейчас» (`kind=summary_brief`) и опциональный скан номера контейнера (`kind=container_scan`). NL-фильтр «подбор по описанию» и поле «Опишите выборку» исключены владельцем и не реализуются. Для объяснения: `AI_MODE=off|live` (пустое значение = `off`), `live` fail-closed требует `AI_BASE_URL` (https), `AI_API_KEY`, `AI_MODEL`; `AI_TIMEOUT_SECONDS` по умолчанию 10 (диапазон 1–60); `Mode=""` нормализуется в `off`; при ошибке/таймауте/невалидном JSON/любых цифрах, валютах, датах или ID в тексте — fallback на шаблон с пометкой; `source` аудита — фактически использованный источник (`rules` при fallback, `live` при успехе), причина fallback — в `error_code`; аудит без сырого текста/фактов; никаких записей в журнал/проекцию/аренду/начисления/1С. Во внешний live-вызов уходят только синтетические/обезличенные агрегированные ключи/подписи/числа без сумм, клиентов и ПДн. Для скана: только опционально после обязательной приёмки, `OCR_MODE=off|local` (по умолчанию `off`, форма скрыта; `local` требует `tesseract` в PATH, fail-closed); фото не сохраняется, кандидат только подставляется в поиск после явного действия пользователя, никаких автосозданий событий/записей.
- Единственная разрешённая миграция — `internal/db/migrations/0005_ai_audit.sql` (таблица `ai_audit_log` с `kind` IN (`summary_brief`,`container_scan`), `input_hash` 64 hex, `source` IN (`rules`,`live`,`ocr`), провайдером/моделью/версией промпта/результатом/ошибкой; колонки `meta` нет, сырого текста/фактов/фото в схеме нет); доменная схема не меняется.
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
6. ИИ: `AI_MODE=off` показывает шаблон с пометкой; `live` при сбое/невалидном JSON/любых цифрах, валютах, датах или ID в тексте откатывается на шаблон; аудит не хранит сырой текст/факты, `source` отражает фактический источник; нет изменений событий/проекции/1С; RBAC и серверное скрытие финансов соблюдаются. Опциональный OCR-скан (при включённом `OCR_MODE=local`): кандидат + ISO 6346/КЦ/омоглифы, только «Подставить в поиск», фото не сохраняется и не пишется на диск (in-memory helper), автосоздания записей нет; multipart-форма использует htmx `X-CSRF-Token`; при `off` формы и маршрута нет.

---

## Phase 1 — M1: безопасный визуальный фундамент и контрактные исправления

### Task 1: CSS-токены из дизайн-примера, темы и недостающие классы

**Assignee:** Илья

**Files:**
- Modify: `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go` (создать)

**Interfaces:**
- Consumes: существующие классы шаблонов (`.summary-*`, `.badge*`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-*`, `.snapshot-as-of`, `.field`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.menu`, `.top-nav`, `.flash`, `.skip-link`).
- Produces: токены из загруженного дизайн-примера (`stitch_kudabox_ui_ux_design_system`): светлый набор `--bg-canvas:#F3F4F6`, `--bg-surface:#FFFFFF`, `--bg-surface-alt:#F8F9FA`, `--bg-hover:#F1F5F9`, `--sidebar-bg:#162231`, `--sidebar-border:#243447`, `--sidebar-ink:#CBD5E1`, `--sidebar-ink-muted:#8B9BB0`, `--sidebar-active-bg:#1E3A5F`, `--sidebar-active-accent:#38BDF8`, `--ink-primary:#111827`, `--ink-secondary:#374151`, `--ink-muted:#6B7280`, `--ink-on-accent:#FFFFFF`, `--border-subtle:#E2E8F0`, `--border-strong:#CBD5E1`, `--accent:#1D4ED8`, `--accent-hover:#1E40AF`, `--accent-soft:#EFF6FF`, `--accent-border:#BFDBFE`, `--ok-ink:#15803D`/`--ok-bg:#F0FDF4`/`--ok-border:#BBF7D0`, `--warn-ink:#B45309`/`--warn-bg:#FFFBEB`/`--warn-border:#FDE68A`, `--danger-ink:#B91C1C`/`--danger-bg:#FEF2F2`/`--danger-border:#FECACA`, `--info-ink:#0369A1`/`--info-bg:#F0F9FF`/`--info-border:#BAE6FD`, `--neutral-ink:#4B5563`/`--neutral-bg:#F3F4F6`/`--neutral-border:#D1D5DB`, `--font-sans`, `--font-mono` (`ui-monospace`, `tabular-nums`), `--r-xs:2px`, `--r-sm:3px`, `--r-md:4px`, `--focus-ring`, `--sidebar-w:224px`, `--topbar-h:52px`, `--nav-bottom-h:58px`; полный тёмный набор `[data-theme="dark"]` из §2.2 дизайна (`--bg-canvas:#0F141A`, `--bg-surface:#161D26`, `--bg-surface-alt:#1C2530`, `--bg-hover:#1F2A37`, `--sidebar-bg:#0B1016`, `--sidebar-border:#1E2936`, `--sidebar-active-bg:#1B3048`, `--sidebar-active-accent:#60A5FA`, `--ink-primary:#F1F5F9`, `--ink-secondary:#CBD5E1`, `--ink-muted:#94A3B8`, `--ink-on-accent:#0F172A`, `--border-subtle:#263241`, `--border-strong:#37475B`, `--accent:#60A5FA`, `--accent-hover:#93C5FD`, `--accent-soft:#172536`, `--accent-border:#2B4C73`, `--ok-ink:#4ADE80`/`--ok-bg:#12281B`/`--ok-border:#225435`, `--warn-ink:#FBBF24`/`--warn-bg:#2B2110`/`--warn-border:#664917`, `--danger-ink:#F87171`/`--danger-bg:#2E1517`/`--danger-border:#6E292D`, `--info-ink:#38BDF8`/`--info-bg:#132838`/`--info-border:#255273`, `--neutral-ink:#9CA3AF`/`--neutral-bg:#1F262E`/`--neutral-border:#374151`, `--focus-ring:0 0 0 2px #161D26, 0 0 0 4px #60A5FA`); `@media (prefers-reduced-motion: reduce)`; правила для всех перечисленных классов и новых `.app-shell`/`.sidebar`/`.topbar`/`.mobile-bottom-nav`/`.status-badge`/`.plate`/`.row-review`/`.important-now`/`.login-form` (последние могут уточняться в задачах 6/9/13).

- [ ] **Step 1: Написать падающий тест** `TestStylesDefineContractClasses`: GET `/static/styles.css` без сессии; проверить **CSS-селекторы и токены** (не только наличие классов в HTML): светлые токены `--bg-canvas: #F3F4F6`, `--sidebar-bg: #162231`, `--accent: #1D4ED8`, `--font-mono`, `ui-monospace`, `font-variant-numeric: tabular-nums`; блок `[data-theme="dark"]` и **все** тёмные токены из §2.2 дизайна (`--bg-canvas:#0F141A`, `--bg-surface:#161D26`, `--bg-surface-alt:#1C2530`, `--bg-hover:#1F2A37`, `--sidebar-bg:#0B1016`, `--sidebar-border:#1E2936`, `--sidebar-active-bg:#1B3048`, `--sidebar-active-accent:#60A5FA`, `--ink-primary:#F1F5F9`, `--ink-secondary:#CBD5E1`, `--ink-muted:#94A3B8`, `--ink-on-accent:#0F172A`, `--border-subtle:#263241`, `--border-strong:#37475B`, `--accent:#60A5FA`, `--accent-hover:#93C5FD`, `--accent-soft:#172536`, `--accent-border:#2B4C73`, `--ok-ink:#4ADE80`, `--ok-bg:#12281B`, `--ok-border:#225435`, `--warn-ink:#FBBF24`, `--warn-bg:#2B2110`, `--warn-border:#664917`, `--danger-ink:#F87171`, `--danger-bg:#2E1517`, `--danger-border:#6E292D`, `--info-ink:#38BDF8`, `--info-bg:#132838`, `--info-border:#255273`, `--neutral-ink:#9CA3AF`, `--neutral-bg:#1F262E`, `--neutral-border:#374151`, `--focus-ring: 0 0 0 2px #161D26, 0 0 0 4px #60A5FA`); селекторы `.summary-tile-list`, `.summary-tile`, `.summary-tile-count`, `.summary-tile-label`, `.summary-expense-total`, `.badge`, `.badge-mock`, `.badge-live`, `.data-table`, `.container-card`, `.timeline-section`, `.repair-job`, `.snapshot-as-of`, `.fleet-table`, `.review`, `.scroll`, `.error`, `.ok`, `.skip-link`, `.flash`, `.plate`, `.status-badge`, `.row-review`, `.important-now`, `.mobile-bottom-nav`, `.login-form`. Дополнительно GET `/summary` под диспетчером и проверить, что разметка содержит `.summary-page`, `.summary-tile-list`, `.summary-tile` (сам тест стилей проверяет CSS-правила, а не только эти классы в HTML).
- [ ] **Step 2: Запустить тест и убедиться, что он падает** на отсутствующих классах/токенах: `go test ./internal/web -run TestStylesDefineContractClasses -count=1`.
- [ ] **Step 3: Реализовать токены и стили** в `internal/web/static/styles.css`: перенести палитру/метрики загруженного дизайн-примера (светлая тема по умолчанию, полный `[data-theme="dark"]` вместо старого `@media (prefers-color-scheme: dark)`; старые имена переменных при необходимости оставить алиасами); системный UI-стек + `ui-monospace`/`tabular-nums` для номеров/ID/дат/денег; стили `.summary-*` (плитки/корзины/расходы/таблица), `.badge*`, `.data-table`, карточек/таймлайна/ремонтов, `.field*`, `.fleet-table`, импортных `.review/.scroll/.error/.ok`, `.flash`, `.skip-link`, `.plate`, `.status-badge`, `.row-review`, `.important-now`, `.mobile-bottom-nav`, `.login-form` (ограниченная по ширине центрированная форма входа), фокус (`--focus-ring`), 44px цели, `prefers-reduced-motion`, адаптивные таблицы/формы. Не менять HTML-контракты и существующие селекторы тестов; inline-стили/скрипты из примера не копировать.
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
- Produces: `type importStatusCount struct { Status, Label string; Count int }`; helper `func importStatusCounts(statuses []string) []importStatusCount`, возвращающий ненулевые группы в порядке `ok, duplicate, conflict, error, invalid` с существующими статус-лейблами; `StatusCounts []importStatusCount` в обеих page-моделях; `Selected: row.Status == imports.StatusOK`; все чекбоксы строк остаются в DOM с прежними `name="row_id"`/`name="row_ids"` и `value`.

- [ ] **Step 1: Написать падающие тесты**: юнит-тест `importStatusCounts` на срезе статусов проверяет точный порядок `ok, duplicate, conflict, error, invalid`, ненулевые группы и подписи; для preview использовать **отдельные маленькие синтетические книги** (не `testdata/demo_registry.xlsx`, где 1000 ok + 1 дубль + 1 ошибка, и не `demo_events.xlsx`, где 4 ok и в preview событий нет `duplicate`): реестр — 4 строки (`2 ok, 1 duplicate, 1 error`) → `Готова: 2`, `Дубль: 1`, `Ошибка: 1`; события — preview (`2 ok, 1 invalid, 1 error`) без `duplicate` до confirm, отдельный confirm-тест проверяет duplicate как раньше; у `ok`-строк чекбокс имеет `checked`, у `error`/`duplicate`/`conflict`/`invalid` — нет; при этом `name="row_id"`/`name="row_ids"` присутствует у всех строк (проверять разбором строк/HTML); таблица реестра обёрнута в `.scroll`; на upload/preview/confirm есть ссылка `href="/containers"`; существующие тесты прав и smoke-контракты сохранить.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Test.*Import' -count=1`.
- [ ] **Step 3: Реализовать**: в обработчиках собрать `[]string` статусов строк, вызвать `importStatusCounts`, выставить `Selected` только для `StatusOK` (без изменения `ConfirmRegistry`/`ConfirmEvents`), в шаблонах вывести сводку `data-import-summary`/`data-import-count`, добавить `<div class="scroll">` вокруг таблицы реестра, ссылки «← К парку контейнеров» на всех этапах; сохранить все формы/поля/`data-status`/тексты. Убедиться, что `scripts/smoke.sh` (извлекающий все `row_id` без учёта `checked`) по-прежнему проходит без изменений.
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
- Produces: крупные карточки вердикта со штампами OK/CHK/DMG по макету осмотра: `<fieldset id="survey_verdict" class="verdict-grid">` + radio `id="survey_verdict_wear|damage|bad_repair"` `name="verdict"` со значениями `wear|damage|bad_repair`, `required`, `checked` для выбранного значения; существующие тесты, проверяющие `value="damage" selected`/`value="bad_repair" selected` в `handlers_survey_test.go:494,536`, синхронно обновляются на `value="damage" checked`/`value="bad_repair" checked`; серверный контракт поля `verdict` не меняется; крупные поля `damage_type`/`cedex_code`/`description`, заметная кнопка «Сохранить осмотр»; `FileReader.readAsDataURL` для превью (без `URL.createObjectURL`/`blob:`); при сбое `DataTransfer` — очистка `camera.value`, статус «Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.», без ложного превью; статусы «Выбрано: …», «Отправляется…» на `htmx:beforeRequest`, ошибка с предложением повторить; `<noscript>` в форме осмотра с текстом про CSRF/htmx; серверная ошибка формы осмотра `id="survey_error"` переносится внутрь формы (убирается дублирующий внешний блок) и имеет `role="alert"`, при наличии ошибки форма получает `aria-describedby="survey_error"`, не теряя введённые поля и вердикт; стили формы/ошибок доступны на 320/375 px; инлайн-скрипты/стили из примера не копируются, `survey.js` остаётся внешним. Сбой `DataTransfer`, превью и статусы дополнительно проверяются браузерным сценарием в задаче 17 (статического grep недостаточно).

- [ ] **Step 1: Написать падающие тесты**: GET формы осмотра содержит `<noscript>` с предупреждением о JavaScript/CSRF, поля `verdict`/`damage_type`/`cedex_code`/`description`/`photo` с прежними именами, `<fieldset id="survey_verdict">` и radio `name="verdict"` со значениями `wear/damage/bad_repair`; обновить существующие ожидания `handlers_survey_test.go:494,536` на `value="damage" checked`/`value="bad_repair" checked`; GET `/static/survey.js` содержит `FileReader` и `readAsDataURL`, не содержит `createObjectURL`/`blob:`; при ошибке POST форма содержит `id="survey_error"`/`role="alert"` и `aria-describedby="survey_error"`, причём `#survey_error` находится внутри `<form>`, при сохранённых verdict/description; существующие проверки полей/htmx/сохранения введённого при ошибке остаются зелёными.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Survey' -count=1`.
- [ ] **Step 3: Реализовать** изменения в `survey.js`, `survey_form.html` и `handlers_survey.go`; сохранить серверные имена, значения, htmx-атрибуты, `hx-target="body"`, `hx-encoding`, `hx-headers`, `hx-disabled-elt`, `role="status"`/`aria-live`, id предпросмотра; не обещать офлайн; ошибки отправки по-прежнему показывать в `#survey_photo_status`; ошибку формы перенести внутрь формы и связать `aria-describedby`; серверный контракт не меняется.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Survey' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/static/survey.js internal/web/templates/survey_form.html internal/web/handlers_survey.go internal/web/handlers_survey_test.go && git commit -m "feat: restyle survey with CSP-safe photo preview and upload states"`.

---

## Phase 2 — M2: аутентифицированная оболочка и навигация

### Task 6: Единый app-shell по дизайн-примеру, навигация по ролям, поиск, тема и PWA-каркас

**Assignee:** Илья

**Files:**
- Create: `internal/web/static/theme.js`, `internal/web/static/manifest.webmanifest`, `internal/web/static/icon-192.png`, `internal/web/static/icon-512.png`
- Modify: `internal/web/templates/layout.html`, `internal/web/templates/login.html`, `internal/web/templates/containers.html`, `internal/web/templates/container_card.html`, `internal/web/templates/accruals.html`, `internal/web/templates/summary.html`, `internal/web/templates/survey_form.html`, `internal/web/handlers_login.go`, `internal/web/handlers_containers.go` (включая `staticFileServer` и `staticFiles` embed), `internal/web/handlers_leases.go`, `internal/web/handlers_summary.go`, `internal/web/handlers_survey.go`, `internal/web/server.go` (или новый `internal/web/shell.go`), `internal/web/static/styles.css`
- Test: `internal/web/ui_contract_test.go`, `internal/web/handlers_*_test.go`

**Interfaces:**
- Consumes: `CurrentAuthor(r)`, `CSRFToken(r)`, `optionalCSRFToken(r)` (из импортных обработчиков), `Can(role, action)`, `FieldVisible`, `POST /logout` (обработчик `handleLogout` уже проверяет CSRF), существующие счётчики корзин `container_availability`; `renderLoginPage` сейчас принимает только `csrfToken/username/message` и должен получить `r` (или `theme`) для `data-theme`.
- Produces:
  - `type shellCounter struct { Key, Label string; Count int; Href string }` (ссылки/счётчики «Статусы парка» по тем же корзинам: `on_review`, `in_repair`, `in_use`, `idle`, `unavailable`; загрузка одним запросом через `loadShellCounters(ctx, db)`, nil-safe при `db==nil`/ошибке — счётчики опускаются, страница не падает);
  - `type shellData struct { ShowShell, ShowLogout, IncludeSurveyJS bool; Role, RoleLabel, CSRFToken, Theme string; CanReadAccrual, CanImport bool; Flash string; ParkCounters []shellCounter }`;
  - общий конструктор `func shellDataFor(role, roleLabel, csrf, theme string, counters []shellCounter) shellData`, который выставляет права по `role`, нормализует `theme` (`dark` → `"dark"`, иначе `"light"`), `IncludeSurveyJS=false` по умолчанию и безопасно принимает nil-счётчики; `func newShellData(r *http.Request) shellData` для middleware-аутентифицированных страниц использует `CurrentAuthor(r)`/`CSRFToken(r)`/cookie `kudabox_theme` и вызывает `shellDataFor`; **изолированные импортные обработчики не вызывают `newShellData(r)`/`CurrentAuthor(r)` из контекста** (у них CurrentAuthor внедрён и middleware отсутствует) — они вызывают `shellDataFor(role, ruRole(role), optionalCSRFToken(r), cookieTheme(r), nil)` уже после успешной проверки прав; helper `cookieTheme(r)` читает cookie `kudabox_theme`;
  - `renderLoginPage(w, r, status, csrfToken, username, message string)` (обновить все call sites) заполняет `loginPageData.Shell` через `shellDataFor("", "", "", cookieTheme(r), nil)` с `ShowShell:false`, `ShowLogout:false`, `IncludeSurveyJS:false`; login не содержит sidebar/nav/logout/поиск, но имеет ограниченную по ширине центрированную форму `.login-form` (`.login-form-container`); `ShowShell=false` в layout гарантирует отсутствие shell-форм logout/search (нужно для 403 импорта);
  - поле `Shell shellData` в `containerListPage`, `containerCardPage`, `accrualsPageData`, `summaryPageData`, `surveyPageData`, `loginPageData`; в `layout.html`: `<html lang="ru" data-theme="{{.Shell.Theme}}">`, manifest/theme-color/viewport-fit/apple-meta, skip-link, `<div class="app-shell">` с `<aside class="sidebar">` (десктоп ≥1024px: бренд KB/KUDABOX, «Разделы» — Парк `/containers`, Загрузки `/imports/registry` и `/imports/events` только при `CanImport`, Начисления `/accruals` только при `CanReadAccrual`, Сводка `/summary`; «Статусы парка» — `ParkCounters`), `<header class="topbar">` с глобальным поиском `<form action="/containers" method="get"><input id="shell_q" name="q" …></form>`, ролью, кнопкой темы `type="button" data-theme-toggle`, `<main id="main" class="app-main">`, `<nav class="mobile-bottom-nav" aria-label="Нижняя навигация">` по правам (диспетчер: Парк/Загрузки/Сводка; финансовые роли: Парк/Начисления/Сводка; терминал: Парк/Сводка; на осмотре — Парк/Осмотр); форма `POST /logout` с hidden `csrf_token` при `ShowLogout`; `{{if .Shell.IncludeSurveyJS}}<script src="/static/survey.js" defer></script>{{end}}`; `theme.js` подключается внешним `<script src="/static/theme.js" defer>`;
  - `theme.js`: по клику `[data-theme-toggle]` переключает `document.documentElement.dataset.theme` (`light|dark`), обновляет подпись кнопки и ставит cookie `kudabox_theme` (`path=/; max-age=31536000; samesite=lax`), без inline-скриптов;
  - `manifest.webmanifest`: `name`/`short_name` Kudabox, `start_url:"/containers"`, `display:"standalone"`, `background_color:"#F3F4F6"`, `theme_color:"#162231"`, иконки 192/512 PNG (`icon-192.png` — ровно 192×192, `icon-512.png` — ровно 512×512, тёмно-синяя плитка с монограммой KB, файлы коммитятся); `staticFileServer` в `handlers_containers.go` явно отдаёт `.webmanifest` с `Content-Type: application/manifest+json` (не полагаться на MIME Alpine/stdlib); новые файлы (`theme.js`, `manifest.webmanifest`, обе иконки) добавить в `go:embed` `staticFiles` в `handlers_containers.go`; layout ссылается на manifest, meta `theme-color #162231`, `viewport-fit=cover`, `apple-mobile-web-app-capable=yes`;
  - страницы без дублирующей локальной `top-nav`; `IncludeSurveyJS=false` на login и импорте; 403 импорта сохраняют отсутствие `<form>` (Task 7).

- [ ] **Step 1: Написать падающие тесты**: под каждой из 4 ролей проверить наличие/отсутствие ссылок навигации (`dispatcher` видит `/imports/registry`, `/imports/events`, не видит `/accruals`; `lease_mgr`/`accountant` видят `/accruals`, не видят импорт; `terminal` не видит ни импорт, ни начисления), роль, форму logout с hidden `csrf_token`, глобальный поиск `/containers` (input `shell_q`), кнопку `data-theme-toggle` и внешний `<script src="/static/theme.js"`; проверить, что при cookie `kudabox_theme=dark` `<html … data-theme="dark">`, по умолчанию `light`; `GET /static/theme.js` содержит `kudabox_theme` и не содержит inline; `GET /static/manifest.webmanifest` → 200/`Content-Type: application/manifest+json`, тело — валидный JSON (`json.Unmarshal`) с `display=standalone`, `theme_color=#162231`, иконками 192/512; `GET /static/icon-192.png`/`icon-512.png` → 200 и `image.DecodeConfig` даёт ровно 192×192/512×512; в layout есть `<link rel="manifest">`, `theme-color`, `viewport-fit=cover`; `POST /logout` без CSRF → 403, с CSRF → 303 `/login`; login не содержит sidebar/nav/logout/`survey.js`, форма входа лежит в `.login-form`/`.login-form-container` и ограничена по ширине; на `/containers` нет `<script src="/static/survey.js">`, на `/containers/{number}/survey` есть; на фикстурах sidebar показывает ссылки «Статусы парка» и счётчики, совпадающие с корзинами; после логина заголовки/формы страниц не дублируются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'TestShell|TestNavigation|TestLogout|TestTheme|TestManifest' -count=1` (новые тесты назвать явно).
- [ ] **Step 3: Реализовать** `shellDataFor`/`newShellData`/`cookieTheme`/`loadShellCounters`, `theme.js`, manifest/иконки, обновить `renderLoginPage` и call sites, обновить `layout.html` и page-модели/шаблоны; убрать дублирующие `top-nav` из контентных шаблонов, сохранив заголовки/роли/ссылки тестов; не менять маршруты и обработчики команд, кроме добавления полей shell; `login.html` не получает nav/logout и получает центрированную форму; `staticFiles` embed и `Content-Type` manifest; стили sidebar/topbar/bottom nav/темы/логина добавить в `styles.css`; не добавлять service worker и фиктивный индикатор «Сеть: Онлайн».
- [ ] **Step 4: Проверить** `go test ./internal/web -count=1` (включая существующие тесты ролей/карточек/сводки).
- [ ] **Step 5: Commit** `git add … && git commit -m "feat: add design-system app shell, theme toggle and PWA manifest"`.

### Task 7: Импорт в общем shell без формы на 403 и условный survey.js

**Assignee:** Илья

**Files:**
- Modify: `internal/web/handlers_import.go`, `internal/web/handlers_import_events.go`, `internal/web/templates/import_registry.html`, `internal/web/templates/import_events.html`, `internal/web/templates/layout.html`
- Test: `internal/web/handlers_import_test.go`, `internal/web/handlers_import_events_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: `shellDataFor`, `optionalCSRFToken(r)`, `cookieTheme(r)`, `hx-target="main"`, `hx-select="main"`, тесты `must not render upload form` на 403; импортные обработчики имеют внедрённый `CurrentAuthor`, но не проходят auth-middleware и не обязаны иметь сессию/БД для рендера.
- Produces: импортные страницы используют `layout.html` + контентный шаблон: в `handlers_import.go`/`handlers_import_events.go` обновить `//go:embed`, чтобы в FS входил `templates/layout.html`, парсеры разбирают `layout` + `import_*`, а page-модели передают `.Title`/`.Shell`; диспетчер получает shell через `shellDataFor(role, ruRole(role), optionalCSRFToken(r), cookieTheme(r), nil)` (счётчики nil-safe), nav/role/logout/CSRF; на этапе ошибки/403 `Shell.ShowShell=false` и `IncludeSurveyJS=false`, при этом layout **не рендерит ни одной `<form>`** (ни logout, ни search); контентные шаблоны импорта не содержат собственного `<main>` — только `<div class="import-page">`/контейнер, чтобы не было вложенного `<main>` и `hx-target="main"`/`hx-select="main"` попадали в единственный `<main id="main">` layout; форма/предпросмотр/подтверждение сохраняют `hx-target="main"`/`hx-select="main"` и все id/поля.

- [ ] **Step 1: Написать падающие тесты**: диспетчер GET `/imports/registry` и `/imports/events` содержит nav/роль/logout/ссылку `/containers` и upload form; lease_manager/оператор без прав получает 403 и тело без `<form` (существующий тест сохраняется); в отрисованной странице ровно один `<main` (импортный контент не вкладывает свой); после preview/confirm разметка остаётся внутри `<main id="main">`; htmx `hx-select="main"` и `hx-target="main"` присутствуют; на импортных страницах нет `survey.js`, `IncludeSurveyJS=false`; изолированный тест импортного обработчика без middleware-сессии проходит (shell берёт роль/CSRF из внедрённого `CurrentAuthor`/`optionalCSRFToken` и не падает на nil-счётчиках).
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Import' -count=1`.
- [ ] **Step 3: Реализовать**: перевести оба импортных обработчика на `layout.html`; расширить page-модели полем `Shell`, заполняя его через `shellDataFor` (не через `newShellData(r)`); для ошибок/403 выставлять `ShowShell=false`, `IncludeSurveyJS=false`; обновить `<title>`/структуру (layout ожидает `.Title`/`.Shell`); убрать собственные `<main>` из импортных контентных шаблонов; сохранить все существующие статусы, таблицы, формы и тесты 403.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Import' -count=1`; проверить smoke-контракты (формы/селекторы не сломаны).
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: render import pages inside app shell"`.

### Task 8: Короткая обратная связь после действий через allowlist-cookie

**Assignee:** Илья

**Files:**
- Create: `internal/web/flash.go`
- Modify: `internal/web/server.go` (middleware), `internal/web/templates/layout.html`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_repair.go`, `internal/web/handlers_survey.go`, `internal/web/handlers_exchange.go`, `internal/web/handlers_import_events.go`
- Test: `internal/web/ui_contract_test.go`, `internal/web/handlers_*_test.go`

**Interfaces:**
- Consumes: `shellData.Flash`, `http.SetCookie`, `http.Redirect` 303, `withMiddleware`, `secureRequest(r, env)` из `handlers_login.go`, `HX-Redirect` в `handlers_survey.go`.
- Produces: `const flashCookieName = "kudabox_flash"`; allowlist map кодов → русские сообщения (`event_saved`: «Изменение сохранено», `lease_saved`: «Аренда сохранена», `repair_saved`: «Ремонт сохранён», `share_saved`: «Доля компании подтверждена», `survey_saved`: «Осмотр сохранён», `exchange_sent`: «Начисление передано в 1С`, `exchange_refreshed`: «Статус обмена обновлён», `review_saved`: «Решение по конфликту сохранено»); `setFlash(w, r, code)` ставит httpOnly/SameSite=Lax/Path=/ cookie `MaxAge=30` с `Secure`, соответствующим `secureRequest(r, env)` (как login-cookies), и помечает в контексте запроса, что новый flash выставлен; middleware читает cookie **до** `next.ServeHTTP`, кладёт код в context, а после `next.ServeHTTP` выставляет истёкшую cookie **только если обработчик не выставил новый flash** (флаг в context), чтобы при старой cookie + новом `setFlash` не появлялось двух `Set-Cookie` с одним именем и новый код не терялся; `newShellData(r)`/`shellDataFor` заполняет `Flash` только для allowlist-кода; в layout `{{if .Shell.Flash}}<p class="flash" role="status">{{.Shell.Flash}}</p>{{end}}`; успешные ответы `handlers_survey.go` с `HX-Redirect` (htmx-ветка) и с обычным `303` оба вызывают общий `setFlash` до записи заголовков; ошибки/409 flash не ставят.

- [ ] **Step 1: Написать падающие тесты**: успешный gate-in/lease issue/survey POST (303) ставит cookie `kudabox_flash` с allowlist-кодом; следующий GET карточки показывает сообщение `role="status"` и очищает cookie; произвольный код в cookie игнорируется; Location существующих 303-ответов не меняется; ошибки/409 flash не ставят; **гонка**: запрос со старой cookie `kudabox_flash=old` + успешный handler с `setFlash(new)` даёт ровно один `Set-Cookie` с `new` (нет второго истёкшего `Set-Cookie`), следующий GET показывает новое сообщение и очищает; htmx-успех осмотра (`HX-Request: true`, ответ `HX-Redirect`, без `http.Redirect`) ставит `kudabox_flash=survey_saved`; при TLS/`secureRequest` cookie flash получает `Secure` (как login-cookie).
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Flash' -count=1`.
- [ ] **Step 3: Реализовать** `flash.go` и middleware с флагом «flash уже выставлен» и очисткой только при отсутствии нового; расставить `setFlash(w, r, code)` перед успешными `http.Redirect` и `HX-Redirect` (общий helper), включая `handlers_survey.go`; cookie не содержит пользовательский текст; не менять коды ответов/адреса; `Secure` — по `secureRequest`.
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
- Consumes: `<tr data-container-number>`, `fleetSnapshotRow.HasPendingReview`, существующие `containerListRow` и `buildListRow` (сейчас `HasPendingReview` в `containerListRow` отсутствует — его нужно добавить), `data-axis`/`data-value`/`data-availability`/`data-reason`, фильтры и чипы, счётчики, `data-row-count`.
- Produces: поле `HasPendingReview bool` в `containerListRow`, копируемое в `buildListRow` из `fleetSnapshotRow.HasPendingReview` (без изменения предикатов/данных); строка получает класс `.row-review` **только по `HasPendingReview`**, а не по `bucket == on_review` (в `on_review` также попадают конфликты осей/классификация); у ячеек `<td>` атрибуты `data-label` («Местонахождение», «Гружёность», «Перевозка», «Техсостояние», «Доступность»); номер в `<th scope="row">` оформлен как табличка `.plate` (моно-шрифт, рамка, `data-container-number` на `<tr>` сохранён); все статусные значения — штампы `.status-badge` + модификатор (`status-ok|warn|danger|info|neutral`) с текстом и формой, не только цветом; `.row-review` (жёлтая подсветка/левая полоса) и пояснение под таблицей (текст с ссылкой на ревью/фильтр `availability=on_review`); таблица в `.table-wrap` со скроллом только внутри; мобильный CSS (<720px) превращает строки в карточки-слипы, сохраняя DOM `<tr>`; поиск/фильтры визуально упорядочены (поиск первичен, вторичные поля компактны); все существующие `data-*`, id полей, колонки и тексты сохранены, включая текст/`href` действия осмотра, который проверяет `handlers_survey_test.go:247-252` («Оформить осмотр»/`/containers/.../survey`); НЕ добавлять чекбоксы выгрузки (T16 вне плана) и демо-кнопки «Пустой парк»/«Демо 404» из примера.

- [ ] **Step 1: Написать падающий тест**: GET `/containers` содержит `data-label` у ячеек, классы `.plate`/`.status-badge`/модификаторы статусов, `data-container-number` на `<tr>`, прежние счётчики/чипы/поля фильтров; юнит-тест `buildListRow` проверяет, что `HasPendingReview` копируется из `fleetSnapshotRow`; для строки с pending review есть `.row-review` и пояснение; строка с `bucket == on_review`, но `HasPendingReview == false` (например, конфликт оси) **не** получает `.row-review`; на странице нет вложенных горизонтально растягивающих элементов вне `.table-wrap`; нет чекбоксов выгрузки и демо-кнопок; существующие тесты парка/фильтров и действия осмотра сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** поле `HasPendingReview` в `containerListRow`/`buildListRow`, разметку `data-label`/`.plate`/`.status-badge`/`.row-review` и CSS-правила для десктопа/телефона; не менять предикаты/данные и не добавлять новые колонки (provenance-ссылки остаются в карточке/таймлайне).
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Container' -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/templates/containers.html internal/web/static/styles.css internal/web/handlers_containers.go internal/web/ui_contract_test.go && git commit -m "feat: turn fleet list into design-system ledger with status stamps"`.

### Task 10: Карточка контейнера — номер-табличка, provenance-ссылки, главное действие и раскрытие форм

**Assignee:** Илья

**Files:**
- Modify: `internal/web/templates/container_card.html`, `internal/web/handlers_containers.go`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: `containerCardPage` (`Role`, `AvailabilityLabel`, `LocationAxis` и др. с `EventID`, `Can*`, `ActiveLease`, `ActiveRepair`, `FormErrors`), якоря `#event-{id}`, id заголовков форм (`gate-in-heading`, `gate-out-heading`, `trip-assigned-heading`, `trip-released-heading`, `inventory-heading`, `correction-heading`, `lease-issue-heading`, `lease-return-heading`, `repair-dispatch-heading`, `repair-complete-heading`), RBAC (`ActionReturnLease` разрешён только `terminal_worker`, `rbac.go:116-117`).
- Produces: `type cardPrimaryAction struct { Label, Href string; Visible bool }`; поле `PrimaryAction cardPrimaryAction` в `containerCardPage`; helper `primaryCardAction(role string, page containerCardPage) cardPrimaryAction` со строгой матрицей: `dispatcher` — прибытие/назначение/сверка по состоянию; `lease_manager` — **только выдача** (возврат ему RBAC запрещает); `terminal_worker` — возврат/осмотр/ремонт; `accountant` — подтверждение доли/начисления; никаких чужих действий у роли; в шапке карточки ссылка/кнопка главного действия; provenance-ссылки `<a href="#event-{ID}">` для каждой оси с подтверждающим событием; все формы и id сохранены в DOM, обёрнуты в `<details class="action-panel">` с `<summary>`/заголовком (главная форма может быть `open`), технические коды/JSON остаются в закрытых `<details>`; сырой `availability reason` не показывается как обычный текст (остаётся в `data-availability-reason`).

- [ ] **Step 1: Написать падающие тесты**: для ролей проверить наличие `PrimaryAction` с ожидаемой ссылкой/якорем; **негативный тест**: у `lease_manager` нет основного действия возврата (`lease-return-heading` не выбирается как primary), у `terminal_worker` нет выдачи, у ролей нет чужих primary-действий (матрица совпадает с `rbac.go`); у осей с событием есть `href="#event-{id}"`; все формы/поля/id остаются в HTML (существующие тесты форм сохраняются); сырой код `availability_reason` не выводится как видимый `<code>` (при этом `data-availability-reason` на месте); `<details>` не удаляет формы из DOM.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** helper/поле и шаблон/CSS; сохранить RBAC-скрытие финансов/фото/payload и все `data-*`; главное действие — ссылка/якорь, не отправка команды в обход формы; матрица действий не расширяет права `lease_manager`.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'ContainerCard|Card|T9' -count=1`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add container card actions, provenance links and collapsible forms"`.

### Task 11: Импорт событий — структурированная форма разбора конфликта

**Assignee:** Илья

**Files:**
- Modify: `internal/web/handlers_import_events.go`, `internal/web/templates/import_events.html`
- Test: `internal/web/handlers_import_events_test.go`

**Interfaces:**
- Consumes: `reviews/{id}/accept`, поля `reason`, `correction_payload`, доменный формат `{"target_event_id":…,"location_mode":…,"facility_id":…,"last_facility_id":…,"load_status":…,"trip_status":…,"trip_number":…,"tech_condition":…}` (`domain.CorrectionPayload`), список площадок из БД (его нужно добавить в `importEventsPage` — сейчас полей площадок нет; select `facility_id`/`last_facility_id` строится из справочника).
- Produces: `importEventsPage.Facilities` (id/display name, только для accept-формы pending-конфликта); в блоке pending-конфликта (кроме reject-only) — **две отдельные формы** с одним `action="/reviews/{id}/accept"` и hidden-полями (`csrf_token` и нужные токены): (1) основная структурированная форма без `correction_payload`: `target_event_id` (number required), `location_mode` (select unknown/at_facility/in_transit), `facility_id` (select из справочника, пустое значение = optional; при `location_mode != at_facility` поле disabled/скрыто, чтобы не отправлять лишнее и не блокировать browser validity), `last_facility_id` (select из справочника, пустое = optional), `load_status` (select full/empty/unknown), `trip_status` (select none/active), `trip_number` (text; при `trip_status=active` требуется, иначе пустое), `tech_condition` (select unknown/ok/damaged/awaiting_survey/in_repair), `reason` (required); (2) JSON-фолбэк в закрытом `<details>`: отдельная `<form>` с `correction_payload` textarea `required` + `reason`/hidden-полями. `required` одной формы не блокирует отправку другой; handler `handleReviewAccept` выбирает режим: если пришёл непустой `correction_payload` — парсит/валидирует JSON как раньше; иначе собирает JSON из structured-полей (пустые optional `facility_id`/`last_facility_id` не отправлять как `""` — omit/null; `facility_id` обязателен только при `at_facility`, `trip_number` — при `active`; сверить с `domain.CorrectionPayload`/доменным валидатором; отсутствующие `tech_condition` брать из значения формы, по умолчанию — значение из кандидата/пустое, но итоговый payload валиден); reject-only по-прежнему без accept-формы.

- [ ] **Step 1: Написать падающие тесты**: pending same-container conflict содержит обе формы accept с action `/reviews/{id}/accept`; в structured-форме нет `correction_payload`, а в JSON-форме нет обязательных structured-полей, при этом `facility_id`/`last_facility_id` — select из справочника с пустым optional-значением; в structured-форме есть поля `location_mode`/`load_status`/`trip_status`/`trip_number`/`tech_condition`; HTML-проверка: `required` не мешает отправить ни structured-only, ни JSON-only набор; POST только structured-полей (включая `location_mode=unknown`, пустой `facility_id`, `load_status=full`, `trip_status=none`, `tech_condition=unknown`) создаёт принятую коррекцию и меняет проекцию как раньше; structured с `at_facility` без `facility_id` или с пустым `facility_id`-строкой → 400; POST только `correction_payload` (JSON) продолжает работать; невалидный JSON/противоречивые значения → 400 и запись не меняется; reject-only accept недоступен.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** загрузку справочника площадок в `importEventsPage`, две формы (structured + JSON fallback), выбор режима в `handleReviewAccept` по непустому `correction_payload`, сборку JSON из structured-полей с валидацией соответствия `location_mode`/`facility_id`/`trip_status`/`trip_number`/`tech_condition` и без `""` в optional-полях; сохранить все существующие тесты/JSON-фолбэк.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Review|ImportEvents' -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_import_events.go internal/web/templates/import_events.html internal/web/handlers_import_events_test.go && git commit -m "feat: add structured conflict review form with JSON fallback"`.

### Task 12: Начисления и 1С — расчётная карточка и журнал обмена с payloads

**Assignee:** Илья

**Files:**
- Modify: `internal/exchange/client.go`, `internal/exchange/store.go`, `internal/exchange/live.go`, `internal/web/handlers_leases.go`, `internal/web/templates/accruals.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_leases_test.go`, `internal/web/handlers_exchange_test.go`, `internal/exchange/exchange_test.go`, `internal/exchange/client_test.go` (или новые тесты в них)

**Interfaces:**
- Consumes: таблицы `exchange_records` (`request_payload`) и `exchange_record_history` (`observed_at`, `transport_state`, `document_state`, `invoice_number`, `ref_key`, `correlation_id`, `response_payload`); существующий `exchange.HistoryEntry` (`client.go:150-157`, используется в `Record.History` — **новый view-тип обязан иметь другое имя**); `Observation` (`client.go:177-188`), `MockClient.Send/RefreshStatus` и live-клиент; `accrualRowView` поля периода/дней/ставки/НДС/итога/событий; `data-integration-mode`.
- Produces:
  - bounded-ответ в `Observation`: поле `ResponsePayload []byte` (или эквивалент) с лимитом (например 64 KiB), заполняемое mock/live клиентами при получении HTTP-ответа; все существующие INSERT/UPDATE в `exchange_record_history` (`store.go` пути claim/update/insert) пишут `response_payload` как валидный JSON (не-JSON тело — bounded JSON-строка) или NULL (для old NULL-строк view показывает «ответ не сохранён»);
  - в `internal/exchange` новые view-типы с уникальными именами: `type ExchangeHistoryRow struct { ObservedAt time.Time; TransportState TransportState; DocumentState DocumentState; InvoiceNumber, RefKey, CorrelationID string; ResponsePayload []byte }`, `type ExchangeDetails struct { Record Record; History []ExchangeHistoryRow; RequestPayload []byte }` и метод `func (s *Service) DetailsByAccrualIDs(ctx context.Context, accrualIDs []int64) (map[int64]ExchangeDetails, error)` (один запрос/пакет без N+1; история сортируется `ORDER BY observed_at, id`; вызывается только после проверки финансовой роли на сервере — `Can`/`FieldVisible` в web-слое; payloads не отдаются в JSON API — поля view с `json:"-"` или отдельная view-модель);
  - `accrualRowView` добавляет `Details *ExchangeDetails`; шаблон показывает расчётную цепочку (период, бесплатные/платные дни, ставка, база, НДС, итог, ссылки на события), заметный бейдж `mock/live`, correlation ID, историю попыток и раскрываемые `request_payload`/`response_payload` в `<details>` (или «ответ не сохранён» для NULL); широкая таблица заменяется/дополняется адаптивными карточками `article.accrual-card` с сохранением всех текстов/форм/action-адресов.

- [ ] **Step 1: Написать падающие тесты**: после реального mock send/refresh GET `/accruals?container=...` содержит историю обмена, номер/статус счёта, correlation ID, pretty JSON запроса **и сохранённый bounded ответ** в `<details>`, mock-бейдж; для строки с `response_payload IS NULL` показывается «ответ не сохранён»; `Observation`/store-тест проверяет, что mock и live клиенты кладут bounded ответ в `Observation.ResponsePayload` и SQL пишет его в `exchange_record_history` (включая лимит размера); `DetailsByAccrualIDs` сортирует историю по `observed_at, id` и не смешивает типы с `exchange.HistoryEntry`; без отправки блок примеров показывает состояние «не отправлялось»; формула/период/ставка/итог присутствуют; все существующие формы отправки/обновления и smoke-извлечения (`action="/accruals/{id}/exchange/..."`, `Счёт: DEMO-…`, `Выставлен`) сохранены; данные недоступны не-финансовым ролям (403 на `/accruals` сохраняется), и сервер не отдаёт payloads вне финансовой роли/в JSON API.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** `Observation.ResponsePayload`/bounded-ответ, запись `response_payload` во всех исторических INSERT/UPDATE, `ExchangeHistoryRow`/`ExchangeDetails`/`DetailsByAccrualIDs`, view-поля и шаблон/CSS; не менять state machine/идемпотентность/формат exchange-таблиц; payloads выводить только в HTML для финансовых ролей, экранирование `html/template` сохранять; проверить роль на сервере и сортировку истории.
- [ ] **Step 4: Проверить** `go test ./internal/exchange ./internal/web -run 'Accrual|Exchange|Lease' -count=1`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add accrual breakdown and exchange history with response payloads"`.

### Task 13: Сводка — стили по дизайну и детерминированный блок «Что важно сейчас»

**Assignee:** Илья

**Files:**
- Modify: `internal/web/handlers_summary.go`, `internal/web/templates/summary.html`, `internal/web/static/styles.css`
- Test: `internal/web/handlers_summary_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `summaryPageData`, `h.cards.loadFleetSnapshotWithTime(ctx)`, `summaryExpenseView` (`PendingCount`, `From`, `To`), `CanReadAccrual`/`canViewExpense`, `domain.Bucket*`, существующие маршруты `/containers?availability=...`/`/containers?tech=...`/`/summary`.
- Produces: `type importantItem struct { Key, Label string; Count int; Href string }`; поле `Important []importantItem` в `summaryPageData`; helper `buildImportantItems(snapshot, counts, expense, canViewExpense) []importantItem`, который считает по уже загруженному снимку/расходам без новой схемы и без новых запросов по строкам: `on_review` (корзина `on_review` → `/containers?availability=on_review`, подпись «контейнеры на сверке/конфликте» — корзина может включать конфликты осей), `awaiting_survey` (строки снимка с `TechCondition=awaiting_survey` → `/containers?tech=awaiting_survey`, подпись «контейнеры, ждущие осмотра»), `damaged` (`TechCondition=damaged` → `/containers?tech=damaged`, «повреждённые контейнеры»), `in_repair` (корзина `in_repair` → `/containers?availability=in_repair`, «контейнеры в ремонте»), `repairs_pending` (только при `canViewExpense` и `Expense.PendingCount>0` → `/summary?from=<Expense.From>&to=<Expense.To>#summary-expenses-heading` (или без параметров, если пусты), подпись «ремонты, ожидающие подтверждения доли, за выбранный период»); **пункты по разным осям могут пересекаться по одному контейнеру** — это счётчики по осям, не сумма уникальных контейнеров (документируется в `aria-describedby`/hint и тесте), подписи «контейнеры» соответствуют фактическому счёту корзин/снимка; нулевые пункты в разметку не выводятся; если пунктов нет — показывается «Срочных пунктов нет». В шаблоне блок `<section class="important-now" data-important-now aria-labelledby="important-now-heading">` с заголовком «Что важно сейчас», списком ссылок (`data-important-key`, `data-important-count`) и подписью «Считается по данным парка и сводки; ИИ-объяснение появится в задаче 16»; стили `.important-now` по дизайн-системе.

- [ ] **Step 1: Написать падающие тесты**: на фикстурах с контейнерами `availability=on_review`, `tech=awaiting_survey`, `tech=damaged`/`in_repair` (включая случай, когда один контейнер попадает в несколько пунктов) и ремонтом с неподтверждённой долей GET `/summary?from=...&to=...` содержит `data-important-now`, пункты с `data-important-key`/`data-important-count`, числа совпадают с корзинами сводки/ожидающими ремонтами; ссылка `repairs_pending` сохраняет `from`/`to` периода (или якорь без них, если период пуст) и подпись явно говорит «за выбранный период»; подписи «записи»/«контейнеры» соответствуют счётчикам; под диспетчером/терминалом пункт `repairs_pending` отсутствует, под бухгалтером присутствует; на пустом парке блок показывает «Срочных пунктов нет»; существующие тесты сводки/расходов сохраняются.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Summary|Important' -count=1`.
- [ ] **Step 3: Реализовать** helper/поле и шаблон/CSS; не менять расчёт корзин/расходов и RBAC; никаких внешних вызовов и ИИ в этой задаче; ссылку `repairs_pending` строить через `url.Values` с текущими `Expense.From`/`Expense.To`.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Summary' -count=1` и `go test ./internal/web -count=1`.
- [ ] **Step 5: Commit** `git add internal/web/handlers_summary.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go internal/web/ui_contract_test.go && git commit -m "feat: add deterministic important-now block to summary"`.

### Task 14: Рубли в формах, совместимость с `*_minor` и единый формат вывода

**Assignee:** Илья

**Files:**
- Create: `internal/web/money.go`
- Modify: `internal/web/templates/container_card.html`, `internal/web/handlers_containers.go`, `internal/web/handlers_leases.go`, `internal/web/handlers_repair.go`, `internal/web/templates/accruals.html`, `internal/web/templates/summary.html`, `scripts/smoke.sh`
- Test: `internal/web/money_test.go` (создать), `internal/web/handlers_leases_test.go`, `internal/web/handlers_repair_review_test.go`, `internal/web/handlers_summary_test.go`, `internal/web/handlers_t9_full_test.go`

**Interfaces:**
- Consumes: поля форм `rate_minor`, `cost_minor`, `company_share_minor` (legacy), тесты/smoke, отправляющие эти поля; `formatMoneyMinor(minor int64, currency string) string`; `formatMinorRUB`; `secure`/RBAC скрытие полей денег по ролям.
- Produces: `func parseRubleAmount(raw string) (int64, error)` (неотрицательная строка рублей: цифры, пробелы-разделители, запятая или точка, не более 2 знаков после разделителя; пусто/мусор/минус/3+ знака → ошибка); `func parseMoneyInput(rubRaw string, rubPresent bool, minorRaw string, required bool) (minor int64, err error)`: если `rubPresent` (поле есть в POST) — приоритет у видимого поля: непустой `rubRaw` парсится как рубли, пустой `rubRaw` при `!required` даёт `0,nil` (очистка optional-доли, legacy игнорируется), пустой при `required` → ошибка; если `rubPresent==false` — legacy-режим: непустой `minorRaw` парсится как целое число копеек, пустой при `required` → ошибка; `func formatRubInput(minor int64) string` (например `1 200,00` без `₽`) для предзаполнения видимых полей; видимые поля `name="rate_rub"`, `name="cost_rub"`, `name="company_share_rub"` имеют `type="text" inputmode="decimal"` (не number, чтобы принимать запятую/пробелы), а hidden/legacy `name="rate_minor"`, `name="cost_minor"`, `name="company_share_minor"` остаются в DOM разрешённых ролей; на свежей форме hidden legacy пустой, а при ошибке форма сохраняет введённые строки `RateRub`/`CostRub`/`CompanyShareRub`; пустая доля допустима только там, где поле optional по доменному контракту (завершение ремонта), для `confirm-share` пустая доля отклоняется; все `formatMinorRUB` заменяются на `formatMoneyMinor` (вывод `7 320,00 ₽`), тесты/smoke обновляются (`7320,00 ₽` → `7 320,00 ₽` и т.д., включая `1 320,00 ₽`/`1 081,97 ₽`); в `scripts/smoke.sh` отрицательная проверка `assert_not_contains ... "1200,00 ₽"` обновляется на `"1 200,00 ₽"` и проверяются все остальные отрицательные ожидания старых форматов.

- [ ] **Step 1: Написать падающие тесты**: `parseRubleAmount("1200")==120000`, `"1 200,50"`/`"1200.5"=="120050"`, `"0"=="0"`, `""/"abc"/"-1"/"1,234"` → ошибка; `parseMoneyInput("1200",true,"",true)==120000`; `parseMoneyInput("","",false,true)==120000`; `parseMoneyInput("1200",true,"999999",true)==120000` (видимое поле имеет приоритет); `parseMoneyInput("",true,"120000",false)==0,nil` (очистка optional-доли не подменяется legacy); `parseMoneyInput("",false,"",false)==0,nil`; `parseMoneyInput("",true,"999999",true)` → ошибка (пустое required-поле не берёт legacy); lease issue с `rate_rub=1200` даёт ставку `120000`; legacy `rate_minor=120000` без `rate_rub` продолжает работать; repair complete/confirm share с `cost_rub`/`company_share_rub` и с legacy `cost_minor`/`company_share_minor`; пустая доля: допустима в complete repair, отклоняется в confirm-share; HTML разрешённой формы содержит видимые поля `type="text" inputmode="decimal"` и legacy-имена; у запрещённых ролей поля денег отсутствуют; при ошибке ввода введённая строка сохраняется; карточка/сводка/начисления выводят `7 320,00 ₽`, `6 000,00 ₽`, `1 320,00 ₽`, `4 800,00 ₽` единообразно; smoke-скрипт обновлён (включая `1 200,00 ₽` в отрицательной проверке) и его проверки проходят.
- [ ] **Step 2: Запустить и увидеть падение**.
- [ ] **Step 3: Реализовать** `money.go`, заменить разбор в `handleIssueLease`, `handleCompleteRepair`, `handleConfirmShare`, передавать `rubPresent` из `r.Form`/`Has`, добавить видимые поля/подсказки/ошибки в шаблоны и form states; скрытые legacy-поля не должны предзаполняться так, чтобы мешать очистке optional-доли; заменить `formatMinorRUB` на `formatMoneyMinor` (или удалить дубль), обновить `accruals.html`/`summary.html`; обновить тесты и `scripts/smoke.sh`, проверить все отрицательные `assert_not_contains` на старые форматы (`1200,00 ₽` → `1 200,00 ₽`). Ошибка ввода сохраняет введённую строку и не создаёт запись.
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Money|Lease|Repair|Summary' -count=1`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: accept ruble inputs and unify money formatting"`.

---

## Phase 5 — AI: read-only объяснение «Что важно»

### Task 15: ADR-0005, конфиг AI и миграция аудита

**Assignee:** Илья

**Files:**
- Create: `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `internal/db/migrations/0005_ai_audit.sql`, `internal/ai/store.go`
- Modify: `internal/config/config.go`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`
- Test: `internal/config/config_test.go`, `internal/ai/store_test.go` (создать); обновить списки миграций в изолированных тестах, где перечислены `0001–0004`, чтобы они включали `0005` (или использовали общий helper)

**Interfaces:**
- Consumes: `config.Load`, env override pattern `INTEGRATION_MODE`, pgxpool, миграции goose.
- Produces: `type AIConfig struct { Mode string; BaseURL, APIKey, Model string; TimeoutSeconds int }`; `Config.AI AIConfig` (yaml `ai`, env `AI_MODE`, `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL`, `AI_TIMEOUT_SECONDS`); режимы `off` (пусто/`off`) и `live`; `Mode` нормализуется: пустая строка/пробелы → `off`; `TimeoutSeconds`: 0 → значение по умолчанию **10**, допустимый диапазон 1–60, вне диапазона/отрицательное → ошибка конфига; `live` без валидных https `AI_BASE_URL`, `AI_API_KEY`, `AI_MODEL` → ошибка загрузки конфига; `off` не требует настроек; миграция `0005_ai_audit.sql` создаёт `ai_audit_log (id BIGSERIAL PRIMARY KEY, actor_id BIGINT NOT NULL REFERENCES users(id), role TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('summary_brief','container_scan')), input_hash TEXT NOT NULL CHECK (input_hash ~ '^[0-9a-f]{64}$'), source TEXT NOT NULL CHECK (source IN ('rules','live','ocr')), provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', prompt_version TEXT NOT NULL DEFAULT '', result_count INT NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT now())`; **колонки `meta` нет**; `internal/ai.Store` с `func (s *Store) Log(ctx context.Context, entry AuditEntry) error`; `type AuditEntry struct { ActorID int64; Role, Kind, InputHash, Source, Provider, Model, PromptVersion string; ResultCount int; ErrorCode string }` (без полей сырого текста запроса/фактов/фото и без `Meta`); ADR-0005 фиксирует границы ИИ-объяснения и опционального OCR-скана (read-only, no writes, audit, modes, privacy, fact-check для объяснения, fallback, отсутствие NL-фильтра).

- [ ] **Step 1: Написать падающие тесты**: config `AI_MODE=off` без настроек → ok; `AI_MODE=""`/пробелы → `off`; `AI_MODE=live` без URL/key/model → ok false/failure; `AI_MODE=live` с https URL/данными → ok; `TimeoutSeconds=0` → 10, `1..60` ok, `-1`/`61` → ошибка; миграция создаёт таблицу с ограничениями `kind` (`summary_brief`/`container_scan`), `source` (`rules`/`live`/`ocr`), `input_hash` 64 hex; в таблице **нет колонки `meta`**; `Store.Log` вставляет строки обоих видов, читает строку и проверяет все колонки (включая отсутствие raw-полей), отвергает невалидный hash/kind/source; изолированные миграционные тесты видят `0005`; `goose`/db tests используют реальный PostgreSQL testcontainer.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai -count=1`.
- [ ] **Step 3: Реализовать** ADR, config, миграцию, store, wiring в `cmd/kudabox/main.go` (передать AI-зависимости в `web.Deps`), обновить `.env.example`/`config.yaml`; не включать AI по умолчанию; OCR-настройки сюда не входят (появятся в опциональной задаче 19); обновить списки миграций `0001–0004` в тестах.
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai -count=1` и `go test ./...`.
- [ ] **Step 5: Commit** `git add ... && git commit -m "feat: add AI mode config, unified audit log and ADR-0005"`.

### Task 16: Live-адаптер и ИИ-объяснение «Что важно сейчас» с проверкой фактов и fallback

**Assignee:** Илья

**Files:**
- Create: `internal/ai/live.go`, `internal/ai/service.go`, `internal/ai/brief.go`
- Modify: `internal/web/handlers_summary.go`, `internal/web/server.go` (Deps AI), `internal/web/templates/summary.html`, `internal/web/static/styles.css`, `cmd/kudabox/main.go`
- Test: `internal/ai/live_test.go`, `internal/ai/service_test.go`, `internal/ai/brief_test.go`, `internal/web/handlers_summary_test.go` (создать/дополнить)

**Interfaces:**
- Consumes: `AIConfig`/`Store`/`AuditEntry` из задачи 15, `importantItem`/`summaryPageData` из задачи 13, `AI_MODE`/таймаут (по умолчанию 10 с), роль/сессия, `GET /summary`.
- Produces:
  - `web.Deps.AI *ai.Service`; конструктор `func NewService(cfg AIConfig, store *Store) *Service` нормализует `Mode==""→"off"`, nil-safe `Store` (nil → не пишет аудит в тестах), в `off` Live не создаётся/не вызывается; `nil` `*Service` в `Deps`/`h.ai` тоже означает `off` (шаблон без внешнего вызова), поэтому существующие web-тесты без AI продолжают работать; `AI_TIMEOUT_SECONDS` берётся из конфига (default 10, 1..60);
  - `type LiveClient struct { Client *http.Client; BaseURL, APIKey, Model, PromptVersion string; Timeout time.Duration }` — POST `<BaseURL>/chat/completions` с `Authorization: Bearer <key>`, `model`, `messages` (системная инструкция: пересказать только переданные факты, **без единой цифры/валюты/даты/ID** и без советов-действий); таймаут из конфига, лимит размера ответа, строгий разбор JSON/content; ошибки `ErrProvider`/`ErrInvalidResponse`; API key не логируется; новых Go-зависимостей нет;
  - `type BriefFact struct { Key, Label string; Count int }`; `func TemplateBrief(facts []BriefFact) string` — детерминированный русский шаблон («Требуют внимания: 2 на сверке/конфликте, 5 ждут осмотра, 1 повреждён…» / «Срочных пунктов нет.»); факты в `internal/web` формируются из `Important` (только `Key/Label/Count`, без сумм/клиентов/ПДн; финансовый пункт — только если `canViewExpense`);
  - `func (s *Service) ExplainBrief(ctx context.Context, actorID int64, role string, facts []BriefFact) (text, source string, err error)`: если `s==nil`/`Mode!="live"`/`Live==nil` → `TemplateBrief(facts)`, `source="rules"`, аудит не пишется; в `live` — один вызов провайдера; ответ ограничен по длине; **fact-check запрещает любые цифры (Unicode-категория Nd), знаки валют (`₽`, `$`, `€` и т.п.), даты и ID-паттерны (`#…`, длинные числовые последовательности)** — поэтому отклоняются и новые числа, и перепутанные числа между фактами, и `2 ₽`, и даты, и ID; при невалидном ответе/таймауте/ошибке/нарушении fact-check → `TemplateBrief(facts)`, `source="rules"`, ошибка не утекает в UI; `source` в аудите — **фактически использованный источник** (`live` при успехе, `rules` при fallback), а причина live-сбоя пишется в `error_code` (`live_provider_error`/`live_invalid_response`/`live_fact_check_failed`); при live-попытке/успехе пишется `Store.Log` с `AuditEntry{Kind:"summary_brief", InputHash:sha256(canonical facts JSON), Source, Provider, Model, PromptVersion, ResultCount:len(facts), ErrorCode}` (сырые факты/текст не хранятся); вызов вне транзакции;
  - `handlers_summary.go`: блок «Что важно сейчас» всегда показывает детерминированные пункты и `TemplateBrief(facts)` с пометкой «шаблон»; при `AI_MODE=live` (и не nil сервисе) показывается кнопка/ссылка «Объяснить (ИИ)» (`GET /summary?explain=1`); обработчик при `explain=1` вызывает `h.ai.ExplainBrief` (только после `Authorize(ActionReadSummary)`), передаёт результат в `summaryPageData.BriefText/BriefSource/BriefError` и рендерит `role="status"`/`data-brief-source="rules|live"`; без параметра внешний вызов не делается; при nil/off кнопки и внешнего вызова нет; ошибки не раскрывают детали провайдера; шаблон/разметка без inline-стилей/скриптов; никаких изменений событий/проекции/расчётов.

- [ ] **Step 1: Написать падающие тесты**: httptest-провайдер: валидный ответ без цифр/валют/дат/ID → `source=live`, текст показан; ответ с новой цифрой, **перепутанными числами между фактами**, `2 ₽`, датой `17.12.2026`, ID `#42` → fallback шаблон/`rules`; невалидный JSON/500/таймаут → fallback; `AI_MODE=off`, `Mode=""`, `nil` `Deps.AI`/`Service` возвращают шаблон/`rules` и не вызывают провайдера (0 запросов) и не ломают существующие web-тесты; `ExplainBrief` пишет аудит `kind=summary_brief` с 64-hex hash канонических фактов, без raw facts/text; при успехе `source=live`, при fallback `source=rules` и непустой `error_code`; на `/summary` без `explain` внешний вызов не делается; с `explain=1` под `AI_MODE=live` (fake AI) показывается «Объяснить (ИИ)»/результат с `data-brief-source`, под `off`/nil кнопки/внешнего вызова нет; под диспетчером/терминалом финансовый факт не уходит в факты/текст; инъекция в текст провайдера не меняет состояние; запрос не создаёт событий/не меняет проекцию; существующие тесты сводки/расходов/ролей зелёные.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/ai ./internal/web -run 'Brief|Summary|Live' -count=1`.
- [ ] **Step 3: Реализовать** `NewService`/`live.go`/`service.go`/`brief.go`, метод `ExplainBrief`, разметку/обработчик `explain=1`, стили `.important-brief`; передать `Deps.AI` из `main`; не добавлять чат-пузыри/искры/новые маршруты; `AI_MODE=off`/nil не делает внешних вызовов; аудит только для live-попытки/успеха объяснения с фактическим `source` и `error_code`; вызов провайдера вне транзакции.
- [ ] **Step 4: Проверить** `go test ./internal/ai -count=1`, `go test ./internal/web -run 'Summary|Brief' -count=1`, `go test ./...`.
- [ ] **Step 5: Commit** `git add internal/ai/live.go internal/ai/service.go internal/ai/brief.go internal/ai/live_test.go internal/ai/service_test.go internal/ai/brief_test.go internal/web/handlers_summary.go internal/web/server.go internal/web/templates/summary.html internal/web/static/styles.css internal/web/handlers_summary_test.go cmd/kudabox/main.go && git commit -m "feat: add fact-checked AI explanation for important summary block"`.

## Phase 6 — Приёмка и документация

### Task 17: Браузерная/визуальная приёмка на заполненной синтетике

**Assignee:** Илья

**Files:**
- Create: `docs/development/ui-acceptance.md`, `docs/development/ui-acceptance/` (каталог для выбранных скриншотов/команд, если размер позволяет; иначе в отчёте фиксируются точные пути локальных снимков и команды)
- Test: ручная/инструментальная проверка через Chrome DevTools MCP/Playwright (как в ревью) **без добавления Playwright/Node в CI**; при обнаружении дефектов — исправление в соответствующей задаче с регрессионным тестом.

**Interfaces:**
- Consumes: локальный Compose/Podman-стек из `docker-compose.yml`, `scripts/smoke.sh` (наполняет синтетический парк/события), роли из `docs/team-workflow.md`, `docs/web-app-audit.md`, `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md`.
- Produces: заполненный `docs/development/ui-acceptance.md` с **MCP-методикой и путями скриншотов**: чистый стенд с синтетикой (`scripts/smoke.sh` или `testdata/demo_registry.xlsx`/`demo_events.xlsx` через UI/HTTP), страницы `/login`, `/containers`, `/containers/CSQU3054383`, `/summary`, `/accruals`, `/containers/.../survey`, `/imports/registry`, `/imports/events`; ширины **320/375/768/1280**; роли dispatcher/lease_mgr/terminal/accountant; снимаются **скриншоты реализованного интерфейса**, не baseline/референсы; в отчёте — команда/инструмент (`Chrome DevTools MCP`/Playwright), имена файлов и пути. Проверяется: отсутствие горизонтального скролла (`document.documentElement.scrollWidth <= window.innerWidth` для каждого viewport), консоль без CSP-ошибок, видимый фокус, контраст (WCAG 2.2 AA), центрированная форма login без shell, оболочка/навигация/выход/глобальный поиск/переключатель темы/манифест/нижняя навигация/flash/пустые состояния; работа форм/редиректов; блок «Что важно сейчас» и ИИ-объяснение (при наличии live-провайдера; иначе честно `NOT RUN`/`rules`); браузерный сценарий осмотра (превью через `FileReader` без `blob:`, сбой `DataTransfer`/камеры не даёт ложного превью, статусы «Выбрано/Отправляется/ошибка с повтором»); опциональный скан: если `OCR_MODE=local`/tesseract доступен — проверить htmx-загрузку, превью/камеру `scan.js` и результат, иначе `NOT RUN`. Отдельно подписать: **эмуляция viewport ≠ реальный телефон**; реальный телефон/камера/HTTPS остаются `NOT RUN`. Поле «Опишите выборку» из примера не проверяется — оно исключено из объёма.

- [ ] **Step 1: Поднять чистый стенд и наполнить синтетикой**: поднять postgres/mock-1c/app, дождаться `/readyz`, прогнать `scripts/smoke.sh` под демо-учётками (или импортировать `testdata/demo_registry.xlsx` и `demo_events.xlsx` через UI/HTTP), не использовать реальные данные.
- [ ] **Step 2: Пройти матрицу** на 320/375/768/1280 и четырёх ролях через Chrome DevTools MCP/Playwright; записать в `docs/development/ui-acceptance.md` методику, пути/имена скриншотов, фактические результаты, команды и все `NOT RUN`; проверить `scrollWidth`, CSP-консоль, фокус/контраст, формы/редиректы/flash, браузерный сценарий осмотра (превью/`DataTransfer`/статусы) и опциональный скан при доступном OCR. Зафиксировать, что viewport-эмуляция не заменяет реальный телефон (он `NOT RUN`).
- [ ] **Step 3: Исправить найденные дефекты** в соответствующих задачах/файлах с тестом (если дефект в объёме плана); повторить затронутые проверки.
- [ ] **Step 4: Проверить** `go test ./...`, `go vet ./...`, `go build ./...`, `gofmt -l .`, `govulncheck ./...`, `bash -n scripts/smoke.sh`.
- [ ] **Step 5: Commit** `git add docs/development/ui-acceptance.md docs/development/ui-acceptance … && git commit -m "test: record UI acceptance on synthetic fleet"`.

### Task 18: Документационный долг и фиксация доказательств

**Assignee:** Илья

**Files:**
- Modify: `docs/workstreams/mvp.md`, `docs/development/acceptance-run.md`, `docs/index.md`, `docs/development/main-stabilization.md` (при необходимости), `docs/development/ui-acceptance.md`, `docs/product/ui-ux-response.md`, `docs/product/ui-ux-ai-nomination-brief.md`, `docs/research/ui-ux-audit-and-directions.md`, `docs/decisions/` (ADR при необходимости)
- Test: проверка ссылок/статусов; финальные команды проекта.

**Interfaces:**
- Consumes: фактические результаты PR/CI/локальных прогонов, `docs/web-app-audit.md`, `acceptance-run.md`, `workstreams/mvp.md`, `docs/index.md`.
- Produces:
  - актуальные статусы: T9 PASS, T10 PASS, T11 IN PROGRESS (реальный телефон NOT RUN), T12 PASS, T13 PASS (mock demo; live pilot NOT RUN), T14c PASS, T15 IN PROGRESS (ручная репетиция/телефон NOT RUN — до их прохождения); убрать устаревшие фразы «впереди», зафиксировать ссылку на этот план/дизайн;
  - `docs/index.md`: ссылки на дизайн/план `2026-12-17-*` уже добавлены в PR26 — **проверить и не дублировать**; обновить строку ADR (`ADR-0001…0004` → включить ADR-0005 после его появления); убедиться, что индекс отражает актуальный дизайн/план;
  - старые материалы, противоречащие новому решению, помечаются как superseded/исторические: `docs/product/ui-ux-response.md` и `docs/product/ui-ux-ai-nomination-brief.md` (там всё ещё «дизайн не утверждён» и рекомендуется NL-фильтр), `docs/research/ui-ux-audit-and-directions.md` (старое направление A как рекомендация); в `docs/development/main-stabilization.md` — обновить или явно пометить историческим снимком; ADR-0001…0005 при необходимости синхронизировать с фактическими решениями (включая границы ИИ/OCR);
  - в `docs/workstreams/mvp.md` явно зафиксировать, что в доработке от 17.12.2026 участвует только Илья, Анна исключена; не оставлять противоречия с назначениями открытых пунктов доработки (исторические строки MVP можно пометить историческими, не переписывая факты прошлых этапов); приёмку/документацию в объёме доработки ведёт Илья;
  - в `acceptance-run.md` обновить базу/CI-факты **только реальными SHA/run ID после новых PR** (без выдуманных номеров; текущие существующие ориентиры `d257694…`/`b8a1672…` — исторические, актуальный `main` до реализации `3546c43`, T15 остаётся `IN PROGRESS`); проверить все относительные ссылки.

- [ ] **Step 1: Сверить факты** с git log/CI/acceptance-run и фактическими результатами этапов; составить список изменений статусов; проверить реальные SHA/run ID.
- [ ] **Step 2: Обновить документы**; не ставить PASS там, где проверка не выполнялась; явно перечислить `NOT RUN` (реальный телефон, live-1С, репетиция втроём, backup/restore, 152-ФЗ); пометить старые документы superseded, обновить ADR/индекс/workstream без дублирования строк.
- [ ] **Step 3: Проверить ссылки** скриптом по всем изменённым docs и прогнать финальные проверки проекта (`gofmt -l`, `go build ./...`, `go vet ./...`, `go test ./...`, `govulncheck ./...`, `bash -n scripts/smoke.sh`, smoke на mock-стенде).
- [ ] **Step 4: Commit** `git add docs/... && git commit -m "docs: reconcile improvement evidence and MVP statuses"`.

---

## Phase 7 — Опционально: скан номера контейнера (после обязательной приёмки)

> Задачи 19–20 выполняются только при выбранном и доступном OCR-контуре; они не блокируют задачи 1–18, обязательную приёмку и защиту. По умолчанию `OCR_MODE=off`: форма скана скрыта, маршрут отключён. Если контур не выбран/недоступен, статус остаётся `NOT RUN`, а не «сделано наполовину».

### Task 19: OCR-конфиг, локальный адаптер распознавания и детерминированная проверка номера (опционально)

**Assignee:** Илья

**Files:**
- Create: `internal/ai/ocr.go`, `internal/ai/ocr_test.go` (создать)
- Modify: `internal/photos/photos.go` (экспортируемый in-memory helper), `internal/photos/photos_test.go` (при необходимости), `internal/config/config.go`, `internal/config/config_test.go`, `docs/decisions/ADR-0005-ai-assistant-boundaries.md`, `cmd/kudabox/main.go`, `config.yaml`, `.env.example`, `internal/ai/store.go` (при необходимости типизация `kind=container_scan`)

**Interfaces:**
- Consumes: `Store`/`AuditEntry`, существующий `domain.ValidateContainerNumber` (`domain/iso6346.go`: `ErrFormat`, `ErrCategory`, `ErrCheckDigit{Expected}`, проверка КЦ включая 10→0) через `errors.Is`/`errors.As` (не дублировать формулу КЦ), существующие лимиты декодирования/очистки EXIF фото, `net/http`/`os/exec`.
- Produces:
  - в `internal/photos` новый экспортируемый **in-memory** helper (например `func ValidateAndReencodeImage(data []byte, maxBytes int64) ([]byte, error)`), который переиспользует существующие проверки формата/размера/декодирования и перекодирует без EXIF/GPS, **не создавая файлов на диске** (внутренние helpers сейчас не экспортированы; `Store.SaveTemp` для OCR не использовать); тест helper/OCR проверяет, что каталог staging/temp остаётся пустым;
  - `type OCRConfig struct { Mode, TesseractPath string; TimeoutSeconds int }`; `Config.OCR OCRConfig` (yaml `ocr`, env `OCR_MODE`, `OCR_TESSERACT_PATH`, `OCR_TIMEOUT_SECONDS`); режимы `off` (по умолчанию) и `local`; `local` проверяет наличие `tesseract` (указанный путь или `tesseract` в PATH) при загрузке конфига и fail-closed, если бинарник недоступен; для тестов config предусмотреть инъектируемый lookup/путь; `Dockerfile`/`docker-compose.yml` **не меняются** (tesseract не входит в образ по умолчанию) — без установленного локально `tesseract` задача остаётся `NOT RUN`; облачный OCR в этот план не входит (нужна отдельная оценка приватности/договора);
  - `type NumberCandidate struct { RawText, Normalized string; ValidFormat, ValidCheckDigit, HomoglyphWarning bool; Confidence float64 }`; `type NumberReader interface { Read(ctx context.Context, image []byte) ([]NumberCandidate, error) }`;
  - `type OCRService struct { Reader NumberReader; Store *Store; Mode, Provider, Model string }` с `func (s *OCRService) Scan(ctx context.Context, actorID int64, role string, image []byte) ([]NumberCandidate, error)`: при `off` возвращает ошибку/запрет без вызова reader; валидирует/перекодирует изображение через новый in-memory helper `internal/photos`, **не сохраняет фото на диск**; вызывает `Reader.Read`; нормализует пробелы/регистр, дедуплицирует кандидатов; для каждого кандидата использует `domain.ValidateContainerNumber` и различает ошибки через `errors.Is`/`errors.As` (`ErrFormat` → `ValidFormat=false`; `ErrCheckDigit` → `ValidCheckDigit=false`/`Expected`; успех → оба true), а `HomoglyphWarning` вычисляет **отдельно по исходному тексту до/вместе с валидатором** (кириллические омоглифы, которые валидатор не сворачивает и возвращает `ErrFormat`), не исправляя молча; максимум 5 кандидатов; ошибки провайдера не раскрывают внутренние детали; пишет аудит `AuditEntry{Kind:"container_scan", InputHash:sha256(image), Source:"ocr", Provider, Model, ResultCount:len(candidates), ErrorCode}` (сырое фото/текст кандидатов в аудит не пишутся); `Store` nil-safe; вызов reader вне транзакции;
  - `LocalTesseractReader` — запуск `tesseract` через `os/exec` (stdin/stdout, `--psm 7`, `-l eng`, таймаут из конфига), без новых Go-зависимостей; `NumberReader` позволяет тестам подставить fake без внешних вызовов; новых миграций кроме `0005_ai_audit.sql` нет; `Dockerfile`/Compose не меняются.

- [ ] **Step 0: Зафиксировать контур** в ADR-0005 (локальный `tesseract`, синтетические фото; без облака; Dockerfile/Compose не меняются — ручная установка/хост); если бинарник недоступен в среде — задача остаётся `NOT RUN` с честной пометкой, без фейкового OCR.
- [ ] **Step 1: Написать падающие тесты**: config `OCR_MODE=off` → ok без требований; `OCR_MODE=local` без tesseract → ошибка загрузки; с fake lookup/доступным бинарником → ok; сервис в `off` не вызывает reader; fake reader возвращает «csqu 305438 3» → нормализованный `CSQU3054383`, `ValidFormat=true`, `ValidCheckDigit=true`; неверная контрольная цифра → `ValidCheckDigit=false` и кандидат не считается готовым к подстановке; кириллические омоглифы → `HomoglyphWarning=true` без молчаливой замены (даже если `ValidFormat=false`); проверка использует `domain.ValidateContainerNumber`/`errors.Is`/`errors.As` без дублирования формулы; больше 5 кандидатов обрезается/дедуплицируется; битое/слишком большое изображение → ошибка без паники; после Scan в staging/temp-каталогах нет новых файлов (фото не сохраняется); аудит `kind=container_scan` с 64-hex hash изображения, без raw image/candidate text; никаких событий/проекций не создаётся; внешних сетевых вызовов в тестах нет.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/config ./internal/ai ./internal/photos -count=1`.
- [ ] **Step 3: Реализовать** in-memory helper в `internal/photos`, `ocr.go`, конфиг, локальный адаптер, аудит; не добавлять Go-зависимости/CGO; не сохранять фото/SaveTemp; не менять доменные валидаторы (переиспользовать `domain.ValidateContainerNumber`); Dockerfile/Compose не трогать.
- [ ] **Step 4: Проверить** `go test ./internal/config ./internal/ai ./internal/photos -count=1`, `go test ./...`.
- [ ] **Step 5: Commit** `git add internal/photos/photos.go internal/photos/photos_test.go internal/ai/ocr.go internal/ai/ocr_test.go internal/ai/store.go internal/config/config.go internal/config/config_test.go docs/decisions/ADR-0005-ai-assistant-boundaries.md cmd/kudabox/main.go config.yaml .env.example && git commit -m "feat: add optional local OCR container-number reader"`.

### Task 20: UI и обработчик «Сканировать номер» на странице «Парк» (опционально)

**Assignee:** Илья

**Files:**
- Create: `internal/web/static/scan.js`
- Modify: `internal/web/handlers_containers.go`, `internal/web/templates/containers.html`, `internal/web/templates/layout.html` (при необходимости `IncludeScanJS`), `internal/web/static/styles.css`, `internal/web/server.go` (Deps OCR/shellData), `cmd/kudabox/main.go`, `docs/development/ui-acceptance.md`
- Test: `internal/web/handlers_containers_test.go`, `internal/web/ui_contract_test.go`

**Interfaces:**
- Consumes: `ai.OCRService`/`NumberCandidate` из задачи 19, `shellData`, `CSRFToken`, `Authorize(ActionReadCard)`, существующий поиск `/containers?q=`, `protectMutatingRequest` (`auth.go`: любой `multipart/form-data` обязан нести `X-CSRF-Token` в заголовке).
- Produces: `Deps.OCR *ai.OCRService` (nil/`off` → форма скрыта, маршрут `/containers/scan` не зарегистрирован или возвращает 404); при `OCR_MODE=local` на `/containers` рядом с поиском по номеру — форма с htmx: `<form class="scan-form" method="post" action="/containers/scan" enctype="multipart/form-data" hx-post="/containers/scan" hx-encoding="multipart/form-data" hx-headers='{"X-CSRF-Token":"{{.CSRFToken}}"}' hx-target="#scan-result" hx-swap="innerHTML">`, hidden `csrf_token`, основной file input `id="scan_photo" name="photo"` (`accept="image/jpeg,image/png"`, required), дополнительный input `id="scan_photo_camera" type="file" capture="environment"` для камеры, `<button>Сканировать номер</button>`, блок `#scan-result`, `<noscript>` с предупреждением, что JS/htmx нужен для CSRF-заголовка и переноса фото камеры; внешний `scan.js` (подключается через `IncludeScanJS`/`shellData`, embed в `staticFiles`) переносит выбранный камерой файл в `scan_photo` через `DataTransfer` (как survey.js), при сбое очищает camera и показывает понятный статус, без inline-скриптов; `handleContainerScan` проверяет CSRF (middleware по `X-CSRF-Token`), роль `ActionReadCard` (все 4 роли), multipart-лимит (`http.MaxBytesReader`), вызывает `OCRService.Scan`, ошибки показывает понятным текстом без деталей провайдера; при кандидатах рендерит (htmx-фрагмент при `HX-Request: true`, иначе страницу) блок `data-scan-result` со списком: `Номер: CSQU3054383`, отметки «формат ISO 6346», «контрольная цифра пройдена/не пройдена», предупреждение об омоглифах, и ссылку/кнопку «Подставить в поиск» только для кандидата с пройденной КЦ и форматом (`href="/containers?q=CSQU3054383"`); для невалидного кандидата — «Введите номер вручную», без авто-подстановки; никакого автосоздания осмотров/событий/записей; фото не сохраняется (in-memory helper задачи 19); результаты не содержат финансовых полей; страница/формы сохраняют существующие `data-*`/контракты; при `off` формы скана и `scan.js` нет.

- [ ] **Step 1: Написать падающие тесты**: при `OCR_MODE=off`/nil OCR форма скана отсутствует на `/containers` и нет `<script src="/static/scan.js"`, POST `/containers/scan` → 404/403 и ничего не меняется; при fake OCR: POST multipart c hidden `csrf_token`, но **без заголовка `X-CSRF-Token`** → 403 (middleware); POST с заголовком `X-CSRF-Token` + валидным synthetic JPEG/PNG (или fake через интерфейс) возвращает 200 (`HX-Request: true` — фрагмент) и `data-scan-result` с кандидатом, ссылкой `/containers?q=CSQU3054383`; HTML формы содержит `hx-post`, `hx-encoding="multipart/form-data"`, `hx-headers` с токеном, `scan_photo`, `scan_photo_camera` с `capture="environment"`, `<noscript>`; GET `/static/scan.js` содержит `DataTransfer`/перенос в `scan_photo` и не содержит inline; неверная КЦ не даёт ссылку подстановки и показывает предупреждение/ручной ввод; кириллический омоглиф даёт предупреждение; битое изображение/слишком большой файл → понятная ошибка без паники; все 4 роли могут сканировать (ActionReadCard), но не получают финансовых данных; запрос не создаёт событий/не меняет проекцию/revью/счётчики сущностей; аудит `kind=container_scan` записан; фото не сохранено на диск; внешних вызовов нет.
- [ ] **Step 2: Запустить и увидеть падение**: `go test ./internal/web -run 'Scan|Container' -count=1`.
- [ ] **Step 3: Реализовать** `scan.js` (внешний, htmx + DataTransfer), маршрут/обработчик/метод `OCRService` в `Deps`, `IncludeScanJS`/embed `staticFiles`, разметку/стили формы и результата; не менять обычный поиск/фильтры/URL; никаких inline-скриптов/стилей; форма и `scan.js` скрыты/не подключаются при `off`; после успешного скана пользователь сам нажимает «Подставить в поиск».
- [ ] **Step 4: Проверить** `go test ./internal/web -run 'Container|Scan' -count=1`, `go test ./internal/ai -run 'OCR' -count=1`, `go test ./...`; при наличии tesseract/синтетического фото — ручная браузерная проверка (Chrome DevTools MCP) htmx-загрузки/камеры/результата и запись фактического результата в `docs/development/ui-acceptance.md` (иначе `NOT RUN`).
- [ ] **Step 5: Commit** `git add internal/web/static/scan.js internal/web/handlers_containers.go internal/web/templates/containers.html internal/web/templates/layout.html internal/web/static/styles.css internal/web/server.go internal/web/handlers_containers_test.go internal/web/ui_contract_test.go cmd/kudabox/main.go docs/development/ui-acceptance.md && git commit -m "feat: add optional camera/photo container-number scan to fleet search"`.

---

## Backlog (не входит в этот план; отдельные решения/планы)

- T16/ярус 3: выгрузка отфильтрованного списка XLSX/CSV, полная очередь «требует внимания», обзор активных аренд — после T15/отдельного плана (компактный блок «Что важно сейчас» на сводке уже входит в задачу 13).
- NL-фильтр «подбор контейнеров по описанию» (поле «Опишите выборку» из дизайн-примера) — исключён владельцем, не реализуется.
- Скан номера контейнера — опциональные задачи 19–20 после обязательной приёмки (`OCR_MODE=local`, локальный tesseract, синтетические фото); без выбранного/доступного OCR-контура остаётся `NOT RUN`. Облачный OCR, распознавание повреждений/CEDEX по фото, разбор EIR/договоров, 1С-ассистент, generic-чат, размещение/next-move/ETA, голосовой ввод, черновики писем — пилоты/будущие планы; не подменять фейковым AI.
- Live-тенант 1С:Фреш, реальный телефон, совместная репетиция, backup/restore, 152-ФЗ-оценка — внешние/пилотные ворота.
- Self-hosted шрифты, Playwright/Node в CI, SPA, service worker/офлайн-кэш — вне принятого объёма.
