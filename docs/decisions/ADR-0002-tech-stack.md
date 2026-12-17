# ADR-0002 — Технологический стек

Статус: принято владельцем, 14.12.2026; уточнено по ревью 15.12.2026 (R-01, R-02, R-08, R-10, R-14); уточнено владельцем 17.12.2026 (исключение для устанавливаемой mobile-first PWA-оболочки, см. поправку ниже).
Обоснование и альтернативы по каждому пункту: `docs/research/tech-stack-go.md` (10 разделов, источники с датами), `DONE_REVIEW.md`.

## Решение

| Область | Выбор |
|---|---|
| Язык/сборка | Go 1.27.5 (закреплённый патч; Excelize v2.11 требует Go ≥ 1.26) |
| HTTP/шаблоны | `net/http` ServeMux (Go 1.22+), `html/template`, интерактивность — htmx 2.0.x (закреплённый артефакт с checksum в репо) |
| СУБД/доступ | PostgreSQL, pgx v5 (нативный API), SQL-запросы через sqlc; один путь миграций (goose, embed) |
| Excel | Excelize v2.11.1 (advisory GHSA-q5j5-6p94-4gwc закрыт в 2.11.0; v2.11.1 дополнительно чинит iterator/unbounded allocation): потоковое `Rows()`, собственные лимиты байт/строк/листов |
| Фото | Закрытый каталог `PHOTO_DIR` вне web-root, монтируемый volume; метаданные в БД; stdlib decode/re-encode JPEG/PNG с удалением EXIF/GPS. HEIC: преобразование только при проверенном конвейере, иначе явный отказ с сообщением; `accept="image/jpeg,image/png"`. `disintegration/imaging` не используется (не поддерживает HEIC, upstream не обновляется) |
| Аутентификация/RBAC | Cookie-сессии в PostgreSQL + серверная матрица command + record + field, 4 ролей (casbin/ory — оверкилл); сессия/роль перечитывается из БД на каждом запросе; CSRF на мутирующих формах; optimistic version/operation token для stale-форм |
| 1С:Фреш — режимы | `INTEGRATION_MODE=live|mock` — явная настройка старта, fail-closed: live без валидных настроек не стартует и никогда не падает в mock; mock видимо помечен в UI/логах/ответах; режим и correlation ID хранятся в записи обмена |
| 1С:Фреш — протокол | Mock: HTTP-контракт `POST /accruals`, `GET /invoices/by-accrual/{id}`, Idempotency-Key, canonical states, persistent DB/volume, first-observed invoice + append-only history. Live: стандартный HTTP+JSON OData-адаптер; стандартный OData 3 не имеет нативного `Idempotency-Key`/upsert — preflight lookup по утверждённому external-ID или провайдерскому расширению, сверка по `Ref_Key`, `Post()` отдельно, чтение `Number`/`Posted`; 2xx — только транспортное подтверждение; неоднозначность → `needs_reconciliation`, без авто-повтора при отсутствии уникальной сверки |
| Тестирование | stdlib `testing`; интеграционные — testcontainers-go (реальный PostgreSQL, не in-memory fake) |
| Развёртывание | docker-compose: app + postgres + mock-1c с запросами start-up readiness, named volumes для БД/фото/mock; `/healthz` (liveness) + `/readyz` (DB ping + migration state); CI: go vet, go test, govulncheck |
| Frontend | Серверные страницы; SPA отвергнут; service worker, офлайн-кэш и фоновая/офлайн-очередь отвергнуты; мобильная камера требует HTTPS (localhost — исключение разработки). Устанавливаемая mobile-first PWA-оболочка (manifest, иконки, `theme-color`, `viewport-fit=cover`, bottom nav) разрешена исключением владельца от 17.12.2026 — см. поправку ниже |

## Поправка от 17.12.2026 — устанавливаемая PWA-оболочка

Владелец одобрил 17.12.2026 явное исключение из первоначального запрета PWA: разрешена только **устанавливаемая mobile-first PWA-оболочка** — `manifest` (`/static/manifest.webmanifest`), иконки 192/512, `theme-color #162231`, `viewport-fit=cover`, `apple-mobile-web-app-capable`, мобильный topbar и нижняя навигация 58 px с `env(safe-area-inset-bottom)`. Серверная модель страниц не меняется: **SPA, service worker, офлайн-кэш, фоновая/офлайн-очередь записей и фото по-прежнему отвергнуты** и не реализуются. Основание — [дизайн программы доработки 17.12.2026, п. 2.3](../superpowers/specs/2026-12-17-kudabox-improvement-design.md) и [план доработки, Task 6](../superpowers/plans/2026-12-17-kudabox-improvement-plan.md); фактическая проверка оболочки на синтетическом парке — [ui-acceptance.md](../development/ui-acceptance.md) §2.2.

## Отвергнутые альтернативы (сводно)

chi/echo/gin (нет нужды при ServeMux 1.22+), templ (кодогенерация), ent/ORM, golang-migrate/atlas, S3/MinIO (вариант пилота), gorilla/sessions (не поддерживается), полноценный Event Sourcing, пересчёт состояния из журнала по запросу, disintegration/imaging для HEIC.
