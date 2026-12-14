# ADR-0002 — Технологический стек

Статус: принято владельцем, 14.12.2026.
Обоснование и альтернативы по каждому пункту: `docs/research/tech-stack-go.md` (10 разделов, источники с датами).

## Решение

| Область | Выбор |
|---|---|
| Язык/сборка | Go 1.27.x (последний стабильный минор; Excelize v2.11 требует Go ≥ 1.26) |
| HTTP/шаблоны | `net/http` ServeMux (Go 1.22+), `html/template`, интерактивность — htmx 2.x |
| СУБД/доступ | PostgreSQL, pgx v5 (нативный API), SQL-запросы через sqlc |
| Миграции | goose (транзакция на миграцию, embed в бинарник) |
| Excel | Excelize v2.11: потоковое `Rows()`, лимиты строк и размера, advisory CVE-2026-59161 учтён контуром защиты |
| Фото | Файловая система (закрытый каталог) + метаданные в БД; resize — disintegration/imaging |
| Аутентификация/RBAC | Cookie-сессии в PostgreSQL + матрица 4 ролей в коде (casbin/ory — оверкилл) |
| 1С:Фреш | Обычный HTTP-клиент + JSON; таблица обменов с уникальным external ID; Idempotency-Key |
| Тестирование | stdlib `testing`; интеграционные — testcontainers-go (PostgreSQL) |
| Развёртывание | docker-compose: app + postgres + mock-1c; CI: go vet, go test, govulncheck |
| Frontend | Серверные страницы; SPA и PWA отвергнуты |

## Отвергнутые альтернативы (сводно)

chi/echo/gin (нет нужды при ServeMux 1.22+), templ (кодогенерация), ent/ORM, golang-migrate/atlas, S3/MinIO, gorilla/sessions (не поддерживается), полноценный Event Sourcing, пересчёт состояния из журнала по запросу.
