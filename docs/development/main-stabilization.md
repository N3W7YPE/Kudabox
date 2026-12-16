# Стабилизация `main` — базовая проверка (2026-12-16)

**Область:** только стабилизация: проверка базовой версии `main`, тест demo-входа, синхронизация статусов и фиксация известных ограничений. Новые функции, миграции и изменения production-маршрутов в этот проход не входят.

- Ветка: `fix/main-stabilization` (PR в `main`, проверяющий — Илья).
- База: `origin/main` `2492d3e5b55523c5e21528a922fb2e0aba6516e2790b78b029ce61b04e84b74e` (после слияния PR #2–#13).
- Дата проверки: 2026-12-16 UTC.
- Demo-пароль: синтетический demo-only, описан в [docs/team-workflow.md](../team-workflow.md); в этом отчёте не дублируется. Миграция `0005` не требовалась: все четыре хеша в `0002_seed_users_facilities.sql` соответствуют этому паролю.

## Проверки

| Команда | Результат |
|---|---|
| `gofmt -l cmd internal` | пусто, exit 0 |
| `go build ./...` | exit 0 |
| `go vet ./...` | exit 0 |
| `DOCKER_HOST=unix:///run/user/1000/podman/podman.sock TESTCONTAINERS_RYUK_DISABLED=true go test -count=1 -p 1 ./...` | exit 0: `cmd/kudabox` 0.006s, `internal/config` 0.005s, `internal/containers` 8.947s, `internal/db` 12.179s, `internal/domain` 0.006s, `internal/imports` 12.599s, `internal/web` 64.925s |
| `TestDemoSeedUsersLogin` (в составе `internal/web`) | PASS: вход всех четырёх seed-ролей с demo-паролем и отказ 401 при неверном пароле |
| `git diff --check` | пусто, exit 0 |
| Одноразовый HTTP smoke (`postgres:16-alpine`, локальный бинарник `cmd/kudabox`, `INTEGRATION_MODE=mock`) | `/healthz` 200 `{"status":"ok"}`; `/readyz` 200 `{"status":"ok"}`; `POST /login` seed-пользователем → 303 `Location: /` и cookie сессии; `GET /containers` → 200 (пустой реестр); контейнер и временные файлы удалены |
| GitHub Actions, `main` `2492d3e` | push CI успешен: https://github.com/N3W7YPE/Kudabox/actions/runs/49691026903 |

## NOT RUN

- `govulncheck@v1.9.0` локально — утилита не установлена в среде; шаг `Vulnerability check` зелёный в CI на `2492d3e`.
- `docker compose --env-file .env.example config --quiet` локально — в среде нет Docker/compose-провайдера; шаг `Compose clean-start smoke` зелёный в CI.

## Известные ограничения и критерии входа в этап 2

- **T9 не завершена:** `internal/web/handlers_import.go` и `handlers_import_events.go` существуют, но `internal/web/server.go` пока регистрирует только health/ready, login/logout, `/photos/{id}`, `/`, список/карточку контейнеров и `POST /containers/{number}/gate-in`. Браузерный импорт реестра/событий и разбор ревью требуют полной T9; текущий smoke проверяет только базовые маршруты и вход.
- **Ветки Анны устарели и без PR:** `feat/t4-rent-calculation` (`45136af`, behind 67) содержит `internal/domain/lease.go` и тесты; `feat/t13-mock1c-client` (`1ca26b9`, behind 67) — частичная T13 (`cmd/mock1c`, `internal/exchange/client.go`/`live.go`), без `store.go`, `handlers_exchange.go`, шаблона начислений и compose-сервиса. T10/T14c/T15 веток пока нет.
- **T11/T12:** T11 должен отправлять `X-CSRF-Token` в заголовке для multipart, сам применять `http.MaxBytesReader` на 10 MiB и учесть `ReadTimeout=30s` из T6 до приёмки медленной загрузки фото; T12 зависит от T10/T11. T14c (`scripts/smoke.sh`) и T15 (`docs/development/acceptance-run.md`) остаются за Анной.
- **Документация:** статусы в `docs/workstreams/mvp.md` синхронизированы с фактом слияний этапа 1; задачи этапа 2/3 остаются `TODO` до фактической проверки.
