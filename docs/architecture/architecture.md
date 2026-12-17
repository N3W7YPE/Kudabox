# Kudabox — архитектура системы

Статус: согласовано 14.12.2026; уточнено по ревью 15.12.2026 (R-01..R-15); уточнено 17.12.2026 (исключение для устанавливаемой mobile-first PWA-оболочки; границы ИИ/OCR — ADR-0005). Основания: ADR-0002 (стек, включая поправку от 17.12.2026), ADR-0003 (журнал), ADR-0005 (границы ИИ-помощников), `docs/research/tech-stack-go.md`, `docs/web-app-audit.md`, `DONE_REVIEW.md`.

## 1. Общая схема

```mermaid
flowchart LR
    subgraph client["Браузер (ПК и телефон)"]
        UI["Серверные страницы + htmx 2.0.x"]
    end
    subgraph server["Go-сервис (один бинарник)"]
        HTTP["net/http ServeMux + middleware (сессия из БД, RBAC command+record+field, CSRF)"]
        MODS["Модули: парк/журнал · загрузки · аренда · осмотр/ремонт · 1С · сводка"]
    end
    DB[("PostgreSQL: журнал, event_reviews, проекция, аренда/начисления/обмены")]
    FS[("Закрытый PHOTO_DIR (volume)")]
    MOCK["mock-1c (режим mock, persistent volume)"]
    LIVE["1С:Фреш OData (режим live)"]
    HTTP --> MODS --> DB
    MODS --> FS
    MODS -->|только INTEGRATION_MODE=mock| MOCK
    MODS -->|только INTEGRATION_MODE=live| LIVE
    UI --> HTTP
```

Один сервис, один бинарник, docker-compose: app + postgres + mock-1c. Никаких очередей, микросервисов и отдельного фронтенд-билда. Устанавливаемая mobile-first PWA-оболочка (manifest, иконки, `theme-color`, bottom nav) разрешена владельцем 17.12.2026 как исключение из ADR-0002; **SPA, service worker, офлайн-кэш и офлайн-очередь записей/фото отвергнуты** и в архитектуру не входят.

## 2. Структура репозитория

```
cmd/kudabox/          main (/healthz liveness, /readyz DB+migration readiness)
cmd/mock1c/           заглушка 1С (отдельный бинарник, своя БД/volume)
internal/config/      config.yaml + env (INTEGRATION_MODE, DATABASE_URL, PHOTO_DIR, LISTEN_ADDR)
internal/db/          pgxpool, goose-миграции (embed, единственный путь: internal/db/migrations/)
internal/db/queries/  SQL для sqlc
internal/domain/      типы, ISO 6346, reducer переходов, расчёт аренды, классификация сводки
internal/containers/  командный gateway, журнал, reviews, проекция, реестр
internal/leases/      аренда, начисления
internal/inspections/ осмотр, ремонт
internal/photos/      очистка/перекодирование фото, in-memory helper для OCR
internal/exchange/    1С:Фреш клиент (mock/live), таблица обменов
internal/ai/          read-only ИИ-объяснение «Что важно», опциональный локальный OCR номера, аудит ai_audit_log
internal/web/         обработчики, шаблоны, htmx-фрагменты, RBAC
internal/web/static/  htmx 2.0.x (закреплённый файл), стили, theme.js/survey.js/scan.js, manifest и иконки PWA-оболочки
testdata/             генераторы синтетических xlsx, примеры (без рабочих данных)
```

## 3. Ключевые механизмы

**Командный gateway и транзакция записи.** Одна команда = одна транзакция PostgreSQL через общий gateway. Внутри: `SELECT ... FROM containers WHERE id = $1 FOR UPDATE` (строка реестра существует всегда; общий порядок блокировок: container → lease/repair → exchange) → authorize и validate внутри транзакции → `append_seq = max+1` для контейнера → `INSERT` события → обновление осей проекции (ссылки на событие-источник) → связанные записи (аренда, начисление) → `COMMIT`. Внешних HTTP-вызовов внутри транзакции нет. Никаких вложенных транзакций, дающих частичный коммит. БД-инварианты: FK, CHECK, UNIQUE, partial unique (одна активная аренда, один активный ремонт, один ORIGINAL-начисление на аренду, `(source, external_id)` непустой, `UNIQUE(container_id, append_seq)`, одно фото на осмотр). Dedup — по уникальному индексу, а не pre-select.

**Журнал, reviews, проекция.** Проекция строится детерминированным чистым reducer из журнала; ограниченный per-container rebuild/compare — тест сверки всех осей и ссылок. Конфликты и поздние факты — `event_reviews` со статусом pending/accepted/rejected; pending без побочных эффектов; accept/reject один раз под блокировкой. Conservative append evaluation: поздний факт, меняющий более новую по `append_seq` ось, — pending.

**Conflict reviews, коррекции и effective availability (T5/T8).** В `Gateway.WithCommand` после блокировки `containers` ставится savepoint команды. При позднем/identity-конфликте `AppendEvent` откатывает мутации команды к savepoint (включая `CreateRepairJob`), затем на чистом пути вставляет и коммитит только `pending`-ревью, возвращая `ErrConflict` с существующим `ReviewID`; обычный поздний факт также коммитит pending. Грязный путь (мутация после review/ошибка callback) откатывает всё и даёт `ErrInvalid`, не `ConflictError` с несуществующим ID. Pending/reject не меняют `container_state`; effective `availability_reason` читается из view `container_availability` (любой pending → `needs_review`) в одном SQL-запросе с данными контейнера; rebuild сравнивает базовую причину. Accept `CORRECTION` требует `target_event_id`, совпадающий с `candidate_payload.existing_event_id` (если задан) и принадлежащий тому же контейнеру; cross-container `external_id` конфликт reject-only (accept `ErrInvalid`, T9 скрывает accept по `ReviewRejectOnly` и показывает итоговый статус решённых ревью без форм). Provenance коррекции частичная: refs/timestamps обновляются только у изменённых осей. Повтор решения идемпотентен для blank/того же семантического payload; другой/битый payload или противоположное действие → `ErrReviewDecided`/409.

**Импорт Excel.** `http.MaxBytesReader` (10 МБ) + лимит распакованного размера + Excelize `Rows()` потоково (≤ 10 000 строк, ≤ лимита листов) → профиль листа с **именованными полями** (`ContainerNumber`, `SizeTypeRaw`), буквы колонок маппятся только после валидации раскладки (перепутанные B/C-профили падают на раскладке, не потоком ошибок строк) → валидация ISO 6346 (алгоритм + тест «10→0»; `[A-Z]{3}U[0-9]{7}`; владелец — мягко по BIC) → предпросмотр (лист, строка, оба поля, причина) → staged batch (сервер хранит строки; браузер присылает только batch id + выбранные строки) → подтверждение заново проверяет актора и данные, возвращает `ready/created/duplicate/conflict/invalid/not processed` по строке; повторный файл — SHA-256 + повторы по номеру/`(source, external_id)`, ноль новых записей. Один фиксированный шаблон событий v1 (GATE_IN, GATE_OUT, TRIP_ASSIGNED, TRIP_RELEASED) с producer namespace и persistent row ID.

**Режимы 1С и обмен.** `INTEGRATION_MODE=live|mock` проверяется на старте (fail-closed: live без валидных URL/учётных данных/режима не стартует; mock явно помечается в UI, ответах и логах; переключение вручную, старые записи сохраняют свой режим). Жизненный цикл обмена: локальная запись (durable) до HTTP; транспортные состояния `pending → request_in_progress → accepted_by_transport → document_known`, hold `needs_reconciliation`, подтверждённый `transport_failed`; состояния документа `unknown → pending → missing|issued|rejected` (pending ≠ missing; business rejection ≠ transport error). Первое наблюдённое `invoice_number`/`Ref_Key` сохраняется навсегда, изменения — в append-only историю; stale/out-of-order ответ не понижает транспортный статус. Idempotency-Key + canonical payload hash; повтор с тем же ключом и телом — replay; другое тело — 409/`payload_mismatch`. Mock — своя персистентная БД/volume; 24-часовое окно — только mock-контракт. Live: OData-адаптер без нативного Idempotency-Key — preflight lookup по утверждённому external-ID/расширению, сверка по `Ref_Key`, отдельный `Post()`, чтение `Number`/`Posted`; 2xx — только транспорт; неоднозначность → hold, без авто-повтора; mock не заменяет live.

**Фото и осмотр.** Последовательность: bounded multipart (≤ 10 МБ) → staging в том же файловом системе → проверка пикселей/мегапикселей до полного декодирования → decode/re-encode stdlib в JPEG/PNG с удалением EXIF/GPS → служебное имя → атомарный rename в приватный `PHOTO_DIR` → одна транзакция (survey + photo + `SURVEY_COMPLETED` + проекция) со стабильным `operation_id` и hash payload. Replay по `operation_id` возвращает существующее; другое тело — конфликт. Обрыв/ошибка: файл-сирота удаляется только after grace, если не виден в БД; завершённый осмотр без файла невозможен; одно фото на осмотр (UNIQUE). HEIC без проверенного конвейера — явный отказ; на форме `accept="image/jpeg,image/png"`.

**RBAC (command + record + field).** Матрица в коде, проверка на сервере для каждого запроса и каждой записи, включая строки Excel и прямые ссылки на фото. Сессия, роль и объект перечитываются из БД; мутирующие формы несут CSRF и optimistic version/operation token; stale-форма (смена роли/сессии/версии) отклоняется 409/403. Доступ к фото — `GET /photos/{id}` проверяет логин, `view_photo` и область объекта. Финансовые суммы видят `lease_manager` и `accountant` (`view_money`); подтверждение доли/плательщика ремонта и отправка/сверка 1С — только `accountant`; терминал и диспетчер финансовых сумм не видят.

**Сводка.** Классификация на чтении по единому приоритету (на сверке/конфликт → в ремонте → используется → простой → недоступен/остаток); сумма корзин = парк; плитка и drill-down — один предикат в одном снапшоте; при другом времени показывается as-of. Расход на ремонт — подтверждённая доля в полуинтервале `[from, to)` по часовому поясу оператора. Детерминированный блок «Что важно сейчас» считает правила/шаблон; в `AI_MODE=live` объяснение ИИ читает только агрегированные обезличенные факты, сервер запрещает цифры/валюты/даты/ID в ответе и при любом нарушении возвращает шаблон (`source=rules`); аудит `summary_brief` без сырого текста/фактов, записи в журнал/проекцию/1С нет.

**ИИ и OCR (ADR-0005).** `AI_MODE=off|live` (по умолчанию `off`, `live` fail-closed по https-настройкам); ИИ только объясняет уже рассчитанные факты и не пишет состояние. Опциональный скан номера: `OCR_MODE=off|local` (по умолчанию `off`, форма/маршрут скрыты), локальный `tesseract` вызывается через `os/exec` без shell, фото декодируется/очищается in-memory и **не сохраняется**; сервер нормализует кандидата, проверяет ISO 6346/контрольную цифру (включая 10→0) и омоглифы, пользователь вручную подставляет номер в поиск. `tesseract` не входит в `Dockerfile`/`docker-compose.yml`; реальный телефон/камера/HTTPS, качество на реальных фото, живой live-провайдер и облачный OCR — `NOT RUN`/вне объёма.

## 4. Тестирование и CI

- Юнит: ISO 6346 (включая остаток 10→0 и кириллические омоглифы), расчёт аренды (оба правила дней, оба режима НДС, округление, интервалы/пересечения), reducer переходов, классификация сводки.
- Интеграционные (testcontainers-go, реальный PostgreSQL): транзакция «событие+проекция», одновременная и последовательная выдачи, повтор/конфликт событий, reviews accept/reject один раз, rebuild/compare проекции, потеря ответа 1С, restart mock между send и refresh, потеря успешного ответа фото.
- CI (GitHub Actions): `go vet ./...`, `go test ./...`, `govulncheck ./...`; docker-compose smoke (liveness/readiness/DB down).

## 5. Безопасность (минимум демо, по OWASP)

Проверка прав на каждый запрос и запись; CSRF; лимиты байт/пикселей/строк с понятными ошибками; фото вне web-root, приватный volume, безопасные заголовки (`X-Content-Type-Options: nosniff`, `Content-Disposition`, контролируемый кэш); секреты вне репозитория; рабочие Excel и ключи live-1С в репозиторий не попадают; HTTPS для камеры на реальном телефоне (localhost — исключение разработки).

## 6. Сознательные ограничения (вне объёма)

Многопользовательские настройки, уведомления, автообновление доски, полнотекстовый поиск не по номеру, EDI, многопарковость/мультивалюта, SPA, service worker/офлайн-кэш/офлайн-очередь записей и фото, роль-админка. Устанавливаемая mobile-first PWA-оболочка (manifest/иконки/theme-color/bottom nav) разрешена исключением владельца от 17.12.2026. Effective-time suffix replay всего парка, S3/MinIO, полная 152-ФЗ/приватность-экспертиза и живой тенант 1С — пилот (описано в `DONE_REVIEW.md` и `docs/research/operator-open-questions.md`).
