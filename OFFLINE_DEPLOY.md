# Kudabox — оффлайн-развёртывание через npm

Одна команда `npm run deploy` собирает Go-бинарники из `vendor/` и поднимает весь локальный контур:
PostgreSQL + mock-1C + приложение Kudabox. Интернет, `npm install` и базовые Docker-образы
приложения для этого не нужны.

## Как проверить проект (для жюри)

Краткая инструкция: с чего начать, что нажать и какой результат ожидать. Используются только
синтетические демо-данные из репозитория.

1. **Подготовка (офлайн).** Нужны Node.js 18+, Go 1.27.5 и PostgreSQL с системными утилитами
   `initdb`, `pg_ctl`, `createdb`, `psql`, `pg_isready` (либо заранее загруженный локальный образ
   `postgres:16-alpine` в podman/docker — см. раздел ниже). Все Go-зависимости уже лежат в `vendor/`,
   `npm install` не требуется, сеть не используется.
2. **Запуск.** Из корня репозитория выполните:
   ```bash
   npm run deploy
   ```
   Ожидаемый результат: команда собирает `kudabox` и `mock1c`, запускает PostgreSQL, mock-1C и
   приложение и печатает адреса. Приложение готово по адресу <http://127.0.0.1:8080>
   (`GET /readyz` возвращает `{"status":"ok"}`).
3. **Вход.** Откройте <http://127.0.0.1:8080>. Демо-пользователи:
   `dispatcher`, `lease_mgr`, `terminal`, `accountant`. Общий синтетический демо-пароль описан
   в [docs/team-workflow.md](docs/team-workflow.md) и намеренно не дублируется в этом файле,
   скриптах и логах. Введите логин и пароль из документации репозитория.
4. **Демо-данные (синтетика).**
   - Войдите как `dispatcher` → раздел **«Импорт реестра»** (`/imports/registry`) → выберите файл
     `testdata/demo_registry.xlsx` → «Проверить файл» → подтвердите импорт.
     Ожидаемый результат: в парке 1000 контейнеров (`/containers`), включая `CSQU3054383` и
     `CSQU3054399`; повторный импорт того же файла не создаёт новых карточек.
   - Откройте карточку `CSQU3054383` (`/containers/CSQU3054383`): видны оси состояния и история.
   - В разделе **«Импорт событий»** (`/imports/events`) загрузите `testdata/demo_events.xlsx`,
     проверьте предпросмотр и подтвердите. Ожидаемый результат: в карточке `CSQU3054383` появляются
     события `GATE_IN`, `TRIP_ASSIGNED`, `TRIP_RELEASED`, `GATE_IN`, а `CSQU3054399` не изменён.
   - Откройте `/summary` (сводка парка) и `/accruals` под подходящей ролью (`lease_mgr`/`accountant`);
     в шапке виден признак режима 1С: mock (демо-заглушка).
5. **Автопроверка всего сценария (опционально).** На чистом стенде:
   ```bash
   DEMO_PASSWORD=<демо-пароль из docs/team-workflow.md> npm run smoke
   ```
   Скрипт `scripts/smoke.sh` использует `testdata/demo_registry.xlsx`, `testdata/demo_events.xlsx`
   и `testdata/sample.jpg`, проходит импорт, аренду/возврат, осмотр с фото, ремонт, обмен с mock-1C
   и сводку. Ожидаемый результат: 130 строк `OK:`, 0 `FAIL`, итог
   `SMOKE CHECK COMPLETED ... 4 800,00 ₽`. Пароль передаётся только через переменную окружения
   `DEMO_PASSWORD` и не хранится в скриптах/документации; в отчёт копировать его не нужно.
   Для повторного чистого прогона остановите стенд и удалите каталог данных:
   `npm run down && rm -rf .kudabox-offline` (или отдельные `pgdata/`, `pgdata-container/`,
   `photos/`, `mock1c/`).
6. **Остановка.** `npm run down`. Проверка состояния — `npm run status`, логи — `npm run logs`.
7. В материалах для жюри не указывайте пароли, ключи и персональные данные. В репозитории и
   документации используются только синтетические демо-данные и тестовые значения из `.env.example`;
   реальные данные оператора и ключи 1С не требуются.

## Требования

- **Node.js 18+** (проверено на Node 26) — только встроенные модули, внешних npm-зависимостей нет.
- **Go 1.27.5** — оффлайн-сборка из `vendor/`.
- **PostgreSQL** — системные утилиты `initdb`, `pg_ctl`, `createdb`, `psql`, `pg_isready` в `PATH`
  (или каталог в `PG_BIN_DIR`). Запуск под непривилегированным пользователем (не root).
- **Альтернатива PostgreSQL** — локально закэшированный образ `postgres:16-alpine` в podman или
  docker. Образ не скачивается: проверяется только наличие локальной копии (`--pull=never`).
- **Не требуются:** доступ в интернет, `npm install`, Docker-образы приложения (`Dockerfile`,
  `Dockerfile.mock1c`), реальный тенант 1С, ключи ИИ/OCR. AI и OCR выключены по умолчанию
  (`AI_MODE=off`, `OCR_MODE=off`); интеграция с 1С работает в режиме `INTEGRATION_MODE=mock`.

## Быстрый старт

```bash
npm run deploy      # алиасы: npm run up, npm run hub
npm run status
npm run logs
npm run down
```

`npm run deploy` можно запускать повторно: существующий управляемый стек корректно останавливается
и поднимается заново с сохранением данных в `.kudabox-offline/`. Скрипт `scripts/deploy.mjs`
сам определяет корень репозитория от своего пути, поэтому запуск через `npm run` работает из корня
репозитория, а `node scripts/deploy.mjs` — из любого каталога.

После успешного запуска печатаются:

- `App: http://127.0.0.1:8080`
- `Mock-1C: http://127.0.0.1:18081`
- `Logs: <repo>/.kudabox-offline/logs`
- `Stop: npm run down`
- `Smoke: DEMO_PASSWORD=<demo-password> npm run smoke`

Команда не печатает секреты и не записывает пароль демо-пользователя в state/логи.

## Команды

| Команда | Действие |
| --- | --- |
| `npm run deploy` / `npm run up` / `npm run hub` | Оффлайн-сборка `cmd/kudabox` и `cmd/mock1c`, запуск PostgreSQL, mock-1C и приложения, ожидание `/healthz` и `/readyz` |
| `npm run down` | Остановка app и mock-1C (SIGTERM, затем SIGKILL по таймауту), останов PostgreSQL или удаление контейнера-фолбэка, удаление `run/state.json`; данные сохраняются |
| `npm run status` | Проверка state, PID и HTTP-эндпоинтов; печать статусов и URL; код возврата `0`, только если приложение готово |
| `npm run logs` | Последние 80 строк `app.log`, `mock1c.log`, `postgres.log` (если файлы есть) |
| `npm run smoke` | Запуск `bash scripts/smoke.sh` с `BASE_URL` и `MOCK1C_URL` из state; требует `DEMO_PASSWORD`; код возврата пробрасывается |

## Переменные окружения и порты

| Переменная | По умолчанию | Назначение |
| --- | --- | --- |
| `APP_PORT` | `8080` | Порт приложения Kudabox (только loopback-хост из `HOST`) |
| `PG_PORT` | `55432` | Порт локального PostgreSQL (`127.0.0.1`) |
| `MOCK1C_PORT` | `18081` | Порт mock-1C |
| `HOST` | `127.0.0.1` | Адрес привязки app и mock-1C (для wildcard-адреса URL печатаются на `127.0.0.1`) |
| `PG_BIN_DIR` | не задан | Каталог с системными утилитами PostgreSQL; иначе поиск в `PATH` |
| `DEMO_PASSWORD` | не задан | Только для `npm run smoke`; значение берётся из [docs/team-workflow.md](docs/team-workflow.md) |

Порты проверяются на целостность (1–65535), уникальность и занятость до запуска. Пример с другими
портами:

```bash
APP_PORT=18080 PG_PORT=55433 MOCK1C_PORT=18082 npm run deploy
```

Внутренние подключения по умолчанию:

- Приложение: `LISTEN_ADDR=127.0.0.1:<APP_PORT>`
- PostgreSQL: `postgres://` на `127.0.0.1:<PG_PORT>/kudabox` с доверенной локальной аутентификацией
  и демо-параметрами из `.env.example` (только для локального стенда; наружу порт не публикуется)
- Mock-1C: `MOCK1C_URL=http://127.0.0.1:<MOCK1C_PORT>`, данные в `.kudabox-offline/mock1c`
- Приложение: `INTEGRATION_MODE=mock`, `AI_MODE=off`, `OCR_MODE=off`, фото в `.kudabox-offline/photos`
- Миграции БД применяются приложением автоматически при старте; начальный seed содержит только
  4 демо-пользователя и демо-площадки, без контейнеров.

## Где хранятся данные, состояние и логи

Всё создаётся в каталоге `.kudabox-offline/` в корне репозитория (добавлен в `.gitignore`):

```text
.kudabox-offline/
  bin/                  # собранные kudabox и mock1c
  pgdata/               # данные системного PostgreSQL
  pgdata-container/     # данные PostgreSQL при контейнерном фолбэке
  pgsocket/             # unix-сокет системного PostgreSQL
  mock1c/               # персистентное состояние mock-1C
  photos/               # загруженные фото осмотров
  logs/
    app.log
    mock1c.log
    postgres.log
  run/state.json        # режим, порты, PID, пути, URL; без секретов
```

## Оффлайн-гарантии

- **Go-зависимости вендорены:** все зависимости лежат в `vendor/`. Сборка выполняется с окружением
  `GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOFLAGS=-mod=vendor CGO_ENABLED=0` и флагами
  `-trimpath -ldflags=-s -w`. При отсутствии `vendor/` команда завершается понятной ошибкой и не
  пытается скачивать модули или toolchain.
- **Нет npm-зависимостей:** в `package.json` только скрипты, без `dependencies`/`devDependencies`;
  `scripts/deploy.mjs` использует только встроенные модули Node (`child_process`, `fs`, `http`,
  `net`, `path`, `url`). `npm install` не нужен.
- **Нет сетевых загрузок:** не выполняются `docker pull`/`podman pull`; контейнерный фолбэк
  запускается только при наличии локального образа и с `--pull=never`.
- **Только локальные адреса:** PostgreSQL, mock-1C и приложение слушают loopback; наружу ничего
  не публикуется. Демо-учётные данные БД предназначены только для локального доверенного стенда.
- **Без Docker-образов приложения:** `Dockerfile`, `Dockerfile.mock1c`, `docker-compose.yml` и
  базовые образы приложения для `npm run deploy` не требуются.
- **AI/OCR выключены:** `AI_MODE=off`, `OCR_MODE=off`; внешние ИИ- и OCR-вызовы не выполняются.
- **Секреты не хардкодятся:** пароль демо-пользователя для `smoke` передаётся только через
  `DEMO_PASSWORD`; state, summary и сообщения об ошибках не содержат паролей (аргументы с
  `PASSWORD=` маскируются).

## PostgreSQL: системные бинарники или локальный контейнер

1. **Основной путь — системный PostgreSQL.** Если в `PATH` (или `PG_BIN_DIR`) есть `initdb`,
   `pg_ctl`, `createdb`, `psql`, `pg_isready` и процесс запущен не от root:
   - `initdb --username=kudabox --auth=trust --encoding=UTF8 -D .kudabox-offline/pgdata` выполняется
     один раз;
   - сервер стартует через
     `pg_ctl -D .kudabox-offline/pgdata -l .kudabox-offline/logs/postgres.log -o "-p <PG_PORT> -h 127.0.0.1 -k <pgsocket>" -w start`;
   - база `kudabox` создаётся через `createdb`, если её ещё нет;
   - ожидание готовности — `pg_isready`; остановка — `pg_ctl -D ... -m fast stop`.
2. **Фолбэк — локальный podman/docker.** Используется только если системных утилит нет (или запуск
   от root). Скрипт проверяет наличие образа `postgres:16-alpine` локально в podman (`podman image
   exists`) или docker (`docker image inspect`) и запускает контейнер с `--pull=never`, пробросом
   `127.0.0.1:<PG_PORT>:5432`, демо-переменными `POSTGRES_DB/USER/PASSWORD` и каталогом
   `.kudabox-offline/pgdata-container`. Готовность проверяется `pg_isready` внутри контейнера и
   TCP-подключением к loopback-порту. При `npm run down` контейнер останавливается и удаляется,
   каталог данных остаётся.
3. Если нет ни системного PostgreSQL, ни локального образа, команда завершается с понятной
   инструкцией по устранению неполадки и **не** обращается в сеть.

## Диагностика

- **`Offline build ... failed` / нет `vendor/`** — убедитесь, что каталог `vendor/` присутствует в
  репозитории, а `go version` доступна в `PATH` (нужен Go 1.27.5, без загрузки toolchain).
- **`Port ... is already in use`** — остановите занявший порт процесс или задайте свободные
  `APP_PORT`, `PG_PORT`, `MOCK1C_PORT`.
- **`No usable local PostgreSQL backend found`** — установите PostgreSQL-клиент/сервер с
  `initdb`/`pg_ctl` или укажите `PG_BIN_DIR`; либо заранее загрузите образ
  `postgres:16-alpine` в podman/docker оффлайн (`podman load < postgres16-alpine.tar`).
  Запуск системного `initdb` от root запрещён самим PostgreSQL — используйте обычного пользователя
  или контейнерный фолбэк.
- **Приложение не стало ready за отведённое время** — команда печатает последние строки
  `.kudabox-offline/logs/app.log` (и лог PostgreSQL при сбое старта БД). Полные логи:
  `npm run logs`.
- **`DEMO_PASSWORD is required`** — передайте демо-пароль из
  [docs/team-workflow.md](docs/team-workflow.md) переменной окружения:
  `DEMO_PASSWORD=<demo-пароль> npm run smoke`.
- **Устаревший state/PID** — `npm run status` покажет фактическое состояние; `npm run down` не
  завершает чужие процессы (PID сверяются по `/proc/<pid>/cmdline`), повторный `npm run deploy`
  безопасно перезапускает управляемый стек.
- **Полный сброс демо-стенда:** `npm run down && rm -rf .kudabox-offline`, затем `npm run deploy`.
  Каталог `.kudabox-offline/` игнорируется git.

## Остановка и очистка

```bash
npm run down                       # остановить стек, данные сохранить
npm run down && rm -rf .kudabox-offline  # удалить также данные, логи и собранные бинарники
```

`npm run down` идемпотентна: повторный вызов без запущенного стека завершается без ошибки.
Каталоги данных и логи при обычной остановке не удаляются.
