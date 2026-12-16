# Kudabox MVP — отчёт приёмочного прогона (T15)

**Задача:** T15 — чистый запуск, приёмка, отказы и репетиция ([план MVP](../superpowers/plans/2026-12-14-kudabox-mvp.md#task-15-приёмка-отказы-репетиция-анна-ведёт-проверяют-все)).  
**Дата:** 2026-12-16 UTC.  
**База `main`:** `d257694c586c928f57e4afa596620eeb47cf62d4c835944c16eed8df8e876392` (все задачи этапов 1–2 и T14c влиты: PR #2–#23).  
**Ветка T15:** `feat/t15-acceptance-run`.  
**Режим интеграции:** `INTEGRATION_MODE=mock` (`MOCK1C_URL=http://mock-1c:8081`, постоянная заглушка с томом `mockdata`).  
**Демо-данные:** только синтетические (`testdata/demo_registry.xlsx`, `testdata/demo_events.xlsx`, `testdata/sample.jpg`; учётные данные из [docs/team-workflow.md](../team-workflow.md), в отчёте не дублируются).

---

## 1. Команды и результаты автоматических проверок

| Проверка | Где выполнена | Результат |
|---|---|---|
| `go build ./...` | Локально (`feat/t15-acceptance-run`) + CI | **PASS** (exit 0) |
| `go vet ./...` | Локально (`feat/t15-acceptance-run`) + CI | **PASS** (exit 0) |
| `govulncheck ./...` | Локально (`govulncheck@v1.11.0`) + CI (`v1.9.0`) | **PASS** (0 vulnerabilities in project code) |
| `go test -count=1 ./...` (с PostgreSQL 16 testcontainers) | GitHub Actions CI (`main` `d257694`: [run 49910610744](https://github.com/N3W7YPE/Kudabox/actions/runs/49910610744)) | **PASS** (все пакеты `cmd/*`, `internal/*`) |
| `bash -n scripts/smoke.sh` + fail-fast без `DEMO_PASSWORD` / `--verify-persistence` | Локально (`feat/t15-acceptance-run`) | **PASS** (exit 0 / exit 1 с понятным сообщением) |
| `TestT15SmokeScriptEndToEndAndRestartPersistence` (`internal/web/smoke_script_test.go`: PG16 testcontainer + реальный `cmd/mock1c` + HTTP-сервер + `./scripts/smoke.sh` + рестарт `app`/`mock-1c` + `./scripts/smoke.sh --verify-persistence`) | GitHub Actions CI (`feat/t15-acceptance-run` `b8a1672`: [run 49914667484](https://github.com/N3W7YPE/Kudabox/actions/runs/49914667484)) | **PASS** (11 шагов + рестарт `app` и `mock-1c` + `--verify-persistence`, все 4 проверки CI зелёные) |
| Локальный `docker compose` / `testcontainers-go` | Локальная машина агента | **NOT RUN** (в среде нет `docker`) |

---

## 2. Матрица приёмки по `docs/web-app-audit.md §1` (ярусы 1–2)

| Раздел ТЗ | Что проверено | Статус | Доказательство |
|---|---|---|---|
| **Реестр** | Импорт `demo_registry.xlsx` (1000 валидных включая `CSQU3054383` и `CSQU3054399`, 1 дубль, 1 ошибка КЦ); предпросмотр + подтверждение; повторная загрузка создаёт 0 новых карточек (`data-fleet-total="1000"`). Поиск и фильтры по локации/статусу. | **PASS** (авто + HTTP smoke) | `internal/imports/*_test.go`, `internal/web/handlers_t9_full_test.go`, `scripts/smoke.sh` (шаги 3, 3b) |
| **Карточка и история** | Ручная сверка `INVENTORY_CONFIRMED` (`2026-11-30`), импорт событий `demo_events.xlsx` (`GATE_IN`, `TRIP_ASSIGNED`, `TRIP_RELEASED`, `GATE_IN`). Карточка и список читают одну проекцию; второй контейнер `CSQU3054399` не затронут. | **PASS** (авто + HTTP smoke) | `internal/containers/*_test.go`, `internal/web/handlers_containers_test.go`, `scripts/smoke.sh` (шаги 3b, 4, 5) |
| **Аренда** | Выдача `lease_mgr` (`2026-12-03`, 2 бесплатных дня, ставка `120000` коп./день), возврат `terminal` (`2026-12-10` → 5 платных дней, база `6000,00 ₽`, НДС 22% `1320,00 ₽`, итог `7320,00 ₽`). Запрет второй активной аренды и дубля начисления; запрет выдачи повреждённого контейнера (`409`). | **PASS** (авто + HTTP smoke) | `internal/domain/rent_test.go`, `internal/leases/*_test.go`, `internal/web/handlers_leases_test.go`, `scripts/smoke.sh` (шаги 6, 8, 10) |
| **Осмотр и ремонт** | Мобильный осмотр `terminal` (`verdict=damage` + `testdata/sample.jpg` через `X-CSRF-Token`), прямой URL `/photos/{id}` (`403` без сессии и для `lease_mgr`, `200 image/jpeg` для `terminal`/`dispatcher`/`accountant`). Передача в ремонт (`terminal`), завершение (`cost_minor=600000`, `result_condition=ok`), подтверждение доли компании бухгалтером (`480000` = `4 800,00 ₽`). Фото и ремонт переживают `docker compose restart app mock-1c`. | **PASS** (авто + HTTP smoke); **NOT RUN** на реальном телефоне | `internal/inspections/*_test.go`, `internal/web/handlers_survey_test.go`, `internal/web/handlers_repair_review_test.go`, `scripts/smoke.sh` (шаги 10, 11, `--verify-persistence`) |
| **1С:Фреш (mock)** | Отправка начисления бухгалтером (`POST /accruals/{id}/exchange/send`), видимый бейдж `data-integration-mode="mock"` («Режим 1С: mock (демо-заглушка)»), получение номера `DEMO-` и статуса `Выставлен`, `refresh` до и после рестарта `mock-1c` возвращает тот же счёт. Потеря ответа, concurrent send, payload mismatch, zero accrual и fail-closed `live` покрыты интеграционными тестами. | **PASS** (mock demo); **NOT RUN** (live 1C:Fresh tenant — Pilot) | `cmd/mock1c/main_test.go`, `internal/exchange/*_test.go`, `internal/web/handlers_exchange_test.go`, `scripts/smoke.sh` (шаг 9, `--verify-persistence`) |
| **Сводка** | `GET /summary` для `dispatcher`/`terminal`/`accountant`: `data-fleet-total="1000"`, `data-bucket-sum="1000"`, `idle=1`; подтверждённые расходы на ремонт `4 800,00 ₽` (`data-repair-expense-total="480000"`) видны бухгалтеру и скрыты от `dispatcher`/`terminal`. | **PASS** (авто + HTTP smoke) | `internal/web/handlers_summary_test.go`, `scripts/smoke.sh` (шаг 11, `--verify-persistence`) |
| **Роли и защита форм** | 4 демо-роли (`dispatcher`, `lease_mgr`, `terminal`, `accountant`), `401` на защищённых маршрутах без сессии, `403` для чужих ролей на чтение/запись и прямой `/photos/{id}`, `403` при отсутствии/подмене `csrf_token`, `409` при stale `operation_version`/`form_token`, скрытие финансовых полей от `terminal`. | **PASS** (авто + HTTP smoke) | `internal/web/auth_test.go`, `internal/web/demo_credentials_test.go`, `internal/web/handlers_*_test.go`, `scripts/smoke.sh` (шаги 2, 7, 8, 9, 10, 11) |

---

## 3. Проверка отказов и контрактов (`DONE_REVIEW.md` R-01–R-16)

| ID | Контракт / сценарий отказа | Статус | Где подтверждено |
|---|---|---|---|
| **R-01 / R-02** | Явные режимы `mock`/`live`, fail-closed валидация `LEGACY_1C_*` (включая `LEGACY_1C_EXTERNAL_FIELD`), без молчаливого fallback; live OData preflight/create/post/read-back с сохранением `Ref_Key` при сбое. | **PASS** (mock + unit/store); **NOT RUN** (live tenant) | `internal/exchange/client_test.go`, `cmd/kudabox/main_test.go` |
| **R-03 / R-04 / R-05 / R-06** | Единый шлюз команд в одной транзакции PostgreSQL, монотонный `append_seq`, детерминированный reducer + rebuild/compare, `event_reviews` (pending без побочных эффектов, reject-only где требуется), 4 независимые оси, приоритетная классификация сводки (`bucket_sum == fleet_total`). | **PASS** | `internal/containers/*_test.go`, `internal/imports/*_test.go`, `internal/web/handlers_summary_test.go` |
| **R-07** | Снапшот правил аренды, эталон 3–10 дек = 5 платных дней (`600000` + НДС 22% = `732000`), целочисленное округление в копейках, `UNIQUE(lease_id)` для `ORIGINAL` начисления, одновременная выдача (один успех). | **PASS** | `internal/domain/rent_test.go`, `internal/leases/*_test.go` |
| **R-08** | Постоянная заглушка 1С (`mockdata`), разделение `transport_state`/`document_state`, монотонность `missing`, потеря ответа + повтор, concurrent claim без дублей HTTP, рестарт `mock-1c` между send и refresh. | **PASS** | `cmd/mock1c/main_test.go`, `internal/exchange/exchange_test.go`, `scripts/smoke.sh --verify-persistence` |
| **R-09** | Матрица RBAC по командам/полям, CSRF, `operation_version`/`form_token`, отказ stale-формы после смены роли/версии, прямой URL `/photos/{id}`. | **PASS** | `internal/web/handlers_*_test.go`, `scripts/smoke.sh` |
| **R-10** | Граница коммита фото (bounded bytes/pixels, декод + перекодировка без EXIF/GPS, temp → atomic rename → DB tx), повтор без дубля осмотра, отказ spoofed MIME/HEIC, закрытый `PHOTO_DIR`. | **PASS** (авто + HTTP); **NOT RUN** (реальный смартфон) | `internal/inspections/photos_test.go`, `internal/web/handlers_survey_test.go`, `scripts/smoke.sh` |
| **R-11** | Переходы осмотр → ремонт → подтверждение доли бухгалтером (`4 800,00 ₽`), неизвестная доля не обнуляется, `dispatch` не перемещает контейнер, расходы на ремонт отделены от аренды. | **PASS** | `internal/inspections/repair_test.go`, `internal/web/handlers_repair_review_test.go`, `internal/web/handlers_summary_test.go`, `scripts/smoke.sh` |
| **R-12 / R-13** | Профиль листа `БПК Репозиция` (`B=type`, `C=number`), ошибка раскладки при перепутанном B/C, пустой реестр при чистом старте (`4,4,0`), повтор импорта = 0 created. | **PASS** | `internal/imports/*_test.go`, `.github/workflows/ci.yml`, `scripts/smoke.sh` |
| **R-14 / R-15** | Один путь миграций (`internal/db/migrations`), `/healthz` + `/readyz`, healthchecks и тома `pgdata`/`photos`/`mockdata`, перезапуск `app`/`mock-1c` без потери данных. | **PASS** (CI Compose clean-start + `TestT15SmokeScriptEndToEndAndRestartPersistence`); **NOT RUN** (backup/restore drill — Pilot) | `.github/workflows/ci.yml`, `docker-compose.yml`, `internal/web/smoke_script_test.go`, `scripts/smoke.sh --verify-persistence` |
| **R-16** | Правовая/152-ФЗ проверка и выбор поставщика перед пилотом. | **NOT RUN** (Pilot / вне объёма демо-кода) | Зафиксировано в `DONE_REVIEW.md` |

---

## 4. Что осталось `NOT RUN` (требует людей / внешних условий)

1. **Мобильный осмотр на реальном телефоне (HTTPS / localhost):** загрузка реального фото с камеры/галереи iOS/Android, проверка HEIC-отказа, сохранение введённого текста при ошибке загрузки и удобство на экране 320–375 CSS px.
2. **Совместная живая репетиция втроём (Данил + Илья + Анна):** ручной проход всех 4 ролей в браузере на одном стенде (Данил — импорт и журнал, Илья — роли, телефон и сводка, Анна — расчёт, счёт и заглушка) и финальное подтверждение готовности к показу.
3. **Пилотные проверки (вне границ хакатонного демо):**
   - Тестовый тенант 1С:Фреш (OData read-only PoC, создание, `Post()`, обратное чтение `Number`/`Posted`, сверка после обрыва).
   - Отдельный прогон резервного копирования и восстановления (`pg_dump`/`pg_restore` + восстановление `PHOTO_DIR`) отдельно от обычного рестарта Compose.
   - Замер времени отклика на целевом стенде при 1 000 контейнеров / 10 000 событий.
   - Ротация демо-учётных данных, TLS-терминация и проверка 152-ФЗ.
