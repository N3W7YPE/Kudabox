# Стабилизация `main` — базовая проверка (2026-12-16)

> **Исторический снимок (16.12.2026).** Отчёт фиксирует состояние `main` на `2492d3e`/`6fe68d1` до этапа 2 и доработки UI/UX и **не отражает актуальные статусы на 17.12.2026**. Актуальные статусы и доказательства — в [workstreams/mvp.md](../workstreams/mvp.md), [acceptance-run.md](acceptance-run.md) и [ui-acceptance.md](ui-acceptance.md). Текст ниже сохранён как исторический.

**Область:** только стабилизация: проверка базовой версии `main`, тест demo-входа, синхронизация статусов и фиксация известных ограничений. Новые функции, миграции и изменения production-маршрутов в этот проход не входят.

- Ветка: `fix/main-stabilization` (PR в `main`, проверяющий — Илья).
- База снимка: `origin/main` `2492d3e5b55523c5e21528a922fb2e0aba6516e2790b78b029ce61b04e84b74e` (после слияния PR #2–#13); актуализация после слияния T9 PR #14 — `6fe68d1` (см. раздел ограничений ниже).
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

> Снимок базовой проверки — `main` `2492d3e`. После слияния PR #14 (T9) в `6fe68d1` отчёт актуализирован ниже.

- **T9 (снимок на `2492d3e`, актуально на `6fe68d1`):** на базовой дате `2492d3e` обработчики импорта существовали, но `internal/web/server.go` регистрировал только health/ready, login/logout, `/photos/{id}`, `/`, список/карточку контейнеров и `POST /containers/{number}/gate-in`, поэтому браузерный импорт и разбор ревью ещё не были подключены, а smoke проверял только базовые маршруты и вход. После слияния PR #14 (`6fe68d1`) в `main` подключены `GATE_OUT`/`TRIP_ASSIGNED`/`TRIP_RELEASED`/`INVENTORY_CONFIRMED`/`CORRECTION`, production-маршруты `/imports/registry*`, `/imports/events*`, `/reviews/{id}/accept|reject` и статика; T9 в `docs/workstreams/mvp.md` остаётся `IN PROGRESS` до браузерной desktop/mobile приёмки и T9-связки с T15.
- **Снимок веток на 2026-12-16 08:44 UTC (после T9 `6fe68d1`):** на remote есть обновлённые `feat/t4-rent-calculation` (`17c377e`), `feat/t13-mock1c-client` (`9328d74`), а также новые `feat/t10-leases-accruals` (`9263028`) и `feat/t14c-smoke-script` (`fdab0a4`); PR по ним ещё не открыты. Ветка T11/T12/T15 в снимке отсутствует.
- **T11/T12:** T11 должен отправлять `X-CSRF-Token` в заголовке для multipart, сам применять `http.MaxBytesReader` на 10 MiB и учесть `ReadTimeout=30s` из T6 до приёмки медленной загрузки фото; T12 зависит от T10/T11. T15 (`docs/development/acceptance-run.md`) остаётся за Анной; T14c имеет удалённую ветку `feat/t14c-smoke-script` без PR.
- **Документация:** статусы в `docs/workstreams/mvp.md` синхронизированы после слияния этапа 1 (`2492d3e`) и T8/T9 (`6fe68d1`): T8 — `PASS`, T9 — `IN PROGRESS` до браузерной приёмки; T4/T10/T11/T12/T13/T14c/T15/T16 остаются `TODO`/в работе.
