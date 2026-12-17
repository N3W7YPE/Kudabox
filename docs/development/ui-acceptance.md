# Kudabox — браузерная/визуальная приёмка UI на синтетическом парке (Task 17)

**Дата:** 17.12.2026.

**Ветка Task 17:** `feat/ui-task17-acceptance` от `main` `af9be127f4065a27a20c5768407721d811cd50d411bdeb6d8ed2c308d6349718` (задачи плана 1–16 влиты); PR #43 (`93a717c`, merge `7a3ecfd`).

**Статус Task 19/20:** Task 19 — PR #44 (`3d0d6be`, merge `895bc74`); Task 20 — PR #45 (`0f9baf5`, merge `3335e3a`, ветка проверялась от `main` `7a3ecfd`).

**Объём:** Task 17 плана `2026-12-17-kudabox-improvement-plan` (и дополнительно §2.8 — локальная проверка опционального OCR Task 20); по ходу приёмки найдены и исправлены два UI-дефекта в объёме плана (см. §4). Новые функции вне плана не добавлялись, Playwright/Node в репозиторий и CI не добавлялись. Ручные и внешние ворота остаются `NOT RUN` (§6).

## 1. Методика, инструмент и стенд

### 1.1. Инструмент

- Использован **Chrome DevTools MCP** (инструменты `chrome-devtools`: `new_page` с изолированными контекстами на роль, `emulate`, `navigate_page`, `evaluate_script`, `take_screenshot`, `list_console_messages`, `list_network_requests`, `press_key`, `close_page`). Playwright MCP не использовался; в CI/репозиторий Playwright/Node не добавлялись (`go.mod`/`go.sum` не менялись, новых зависимостей нет).
- Для каждого сочетания «страница × роль × viewport»: навигация, снятие DOM-метрик через `evaluate_script` (результат сохранялся в `/tmp/opencode/kudabox-task17-run/metrics/<slug>.json`), снимок viewport через `take_screenshot` в `/tmp/opencode/kudabox-task17-screens/<slug>.png`, проверка консоли через `list_console_messages`.
- Viewport-эмуляция задавалась как CSS-viewport `WxHx1` без эмуляции устройства/камеры/сети: **320×640, 375×812, 768×1024, 1280×900**. Эмуляция viewport **не заменяет реальный телефон**, реальную камеру и HTTPS (см. §6).
- Доменный HTTP-слой дополнительно проверен `scripts/smoke.sh` на чистом стенде до браузерного прохода. Браузерные сценарии форм/редиректов/CSRF/flash и осмотра выполнялись на том же стенде.

### 1.2. Чистый стенд и синтетика

- Зарезервированные порты: приложение `127.0.0.1:18117`, PostgreSQL `127.0.0.1:55447`, mock-1C `127.0.0.1:18128`.
- PostgreSQL: podman-контейнер `kudabox-task17-postgres` (`postgres:16-alpine`, `POSTGRES_DB/USER=kudabox`, пароль демо-стенда из `.env.example`/`docker-compose.yml`).
- mock-1C: собранный локально `cmd/mock1c` с постоянным каталогом состояния (`MOCK1C_DATA_DIR=/tmp/opencode/kudabox-task17-run/mock1c-data`), `MOCK1C_LISTEN_ADDR=127.0.0.1:18128`.
- Приложение: собранный локально `cmd/kudabox` с `DATABASE_URL=postgres://kudabox:kudabox@127.0.0.1:55447/kudabox?sslmode=disable`, `LISTEN_ADDR=127.0.0.1:18117`, `PHOTO_DIR=/tmp/opencode/kudabox-task17-run/photos`, `INTEGRATION_MODE=mock`, `MOCK1C_URL=http://127.0.0.1:18128`, `AI_MODE=off`.
- Дождались `GET /healthz` → `{"status":"ok"}` и `GET /readyz` → `{"status":"ok"}`.
- Наполнение: полный `scripts/smoke.sh` под демо-учётками из [docs/team-workflow.md](../team-workflow.md) (пароль взят из документа, в отчёт не переносится; реальные данные/ключи не использовались):
  - `BASE_URL=http://127.0.0.1:18117 MOCK1C_URL=http://127.0.0.1:18128 DEMO_PASSWORD=<demo-pass из docs/team-workflow.md> ./scripts/smoke.sh`
  - Результат: **PASS**, 130 строк `OK:`, 0 `FAIL`, финал: `SMOKE CHECK COMPLETED: CSQU3054383 -> lease 1 -> accrual 1 -> invoice issued -> survey /photos/1 -> repair 1 -> summary 4 800,00 ₽`.
  - Создано 1000 контейнеров из `testdata/demo_registry.xlsx` (включая `CSQU3054383` и нетронутый `CSQU3054399`), события из `testdata/demo_events.xlsx`, аренда/возврат, начисление 1 (`7 320,00 ₽`, счёт `DEMO-`), осмотр с фото `/photos/1`, ремонт и подтверждённая доля `4 800,00 ₽`.
- Дополнительно браузерными действиями (не прямым SQL) на `CSQU3054383` оформлена вторая аренда (`lease_mgr`: выдача 12.12.2026), проверен конфликт позднего возврата и его отклонение диспетчером, затем возврат терминалом с корректной датой 18.12.2026 → состояние `awaiting_survey` для сценария осмотра; после сценария осмотра контейнер перешёл в `damaged`. Итоговое состояние БД: 1000 контейнеров; `CSQU3054383` — `at_facility/empty/none/damaged` (`availability_reason=damaged`), `CSQU3054399` не затронут (нет строки `container_state`, `unknown`); 2 начисления (`ORIGINAL`: `732000` и `585600` коп. = `7 320,00 ₽` и `5 856,00 ₽`); 2 осмотра и 2 фото (один осмотр из smoke + один успешный повтор после офлайн-ошибки; офлайн-попытка дубля не создала).
- После проверок процессы `kudabox`/`mock1c` остановлены, контейнер `kudabox-task17-postgres` остановлен и удалён; порты `18117`, `55447`, `18128` свободны, контейнеров с префиксом `kudabox-task17` нет. Логи/метрики остались в `/tmp/opencode/kudabox-task17-run/` (вне Git), снимки — в `/tmp/opencode/kudabox-task17-screens/` (вне Git); курируемый набор 28 PNG скопирован в [docs/development/ui-acceptance/](ui-acceptance/).

### 1.3. Матрица и объём

- 116 матричных сочетаний: `/login` (анонимно) × 4 viewport = 4; `/containers`, `/containers/CSQU3054383`, `/summary` — 4 роли × 4 viewport = 16 каждый; `/accruals`, `/containers/CSQU3054383/survey`, `/imports/registry`, `/imports/events` — 4 роли × 4 viewport = 16 каждый (включая ожидаемые/проверяемые 403).
- Плюс 16 повторных проверок карточки `CSQU3054383` после осмотра (все 4 роли × 4 viewport) — для подтверждения исправления дефекта №1 на состоянии с длинным описанием осмотра. Итого 132 JSON-метрики: **88 ответов HTTP 200 (`text/html`)** и **44 ответа HTTP 403 (`text/plain`)**.
- Снимков в локальном каталоге `/tmp/opencode/kudabox-task17-screens/`: **143 PNG** (116 матричных + 8 пост-осмотр + 19 дополнительных сценариев/тем/флешей); итоговый курируемый набор — 28 PNG в `docs/development/ui-acceptance/`.

### 1.4. Сводка матрицы (страница × роль × 4 viewport)

| Страница | Роли с HTTP 200 | Роли с HTTP 403 (`Доступ запрещён`, `text/plain`) | viewport | Результат |
|---|---|---|---|---|
| `/login` (анонимно) | все (без оболочки) | — | 320×640, 375×812, 768×1024, 1280×900 | **PASS** |
| `/containers` | dispatcher, lease_mgr, terminal, accountant | — | все 4 | **PASS** |
| `/containers/CSQU3054383` | dispatcher, lease_mgr, terminal, accountant | — | все 4 | **PASS** |
| `/summary` | dispatcher, lease_mgr, terminal, accountant | — | все 4 | **PASS** |
| `/accruals` | lease_mgr, accountant | dispatcher, terminal | все 4 | **PASS** (403 — ожидаемо, ноль форм/оболочки) |
| `/containers/CSQU3054383/survey` | terminal (в состоянии `awaiting_survey`) | dispatcher, lease_mgr, accountant | все 4 | **PASS** (403 — ожидаемо) |
| `/imports/registry` | dispatcher | lease_mgr, terminal, accountant | все 4 | **PASS** (403 — ожидаемо) |
| `/imports/events` | dispatcher | lease_mgr, terminal, accountant | все 4 | **PASS** (403 — ожидаемо) |

Во всех 132 комбинациях:
- `document.documentElement.scrollWidth <= window.innerWidth` — **0 нарушений**; `document.body.scrollWidth <= window.innerWidth` — **0 нарушений**; горизонтального скролла страницы нет ни на одной ширине (таблица парка на мобильных раскладывается в карточки, широкая хронология/таблицы — внутри `.table-wrap` с `overflow-x: auto`).
- HTML-страницы (88): ровно один `<main>`, `inlineStyles=0`, `inlineHandlers=0`, внешние скрипты/стили только same-origin `/static/...` (`/static/styles.css`, `/static/htmx.min.js`, `/static/theme.js`, на осмотре `/static/survey.js`), `forms`/`csrf` соответствуют шаблонам, `Опишите выборку` и фиктивный `Сеть: Онлайн` отсутствуют (0 совпадений).
- 403-ответы (44): `text/plain`, ровно `Доступ запрещён`, `mainCount=0`, `forms=0`, оболочки/ссылок/скрытых полей нет; в консоли — 1 ожидаемая ошибка загрузки самого документа 403 (не CSP).
- CSP-заголовок на всех ответах: `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`; **0 CSP-ошибок/нарушений inline-политики** в консоли; `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin` присутствуют.
- Предсуществующий `/favicon.ico` → `404 text/plain` (ссылки на favicon в шаблоне нет) отмечен отдельно: на первом открытии новой вкладки браузер пишет `Failed to load resource: 404`; к CSP/вёрстке не относится, не исправлялся в рамках Task 17.

## 2. Проверенные требования и фактические результаты

### 2.1. `/login` и аутентификация

- Форма входа без оболочки: `aside.sidebar`, `.topbar`, `.mobile-bottom-nav`, `.app-shell` отсутствуют (`shell=false`), `main count=1`.
- Центрирование: `centerOffset=0` на всех 4 viewport; ширина формы `292.8px` (320), `347.8px` (375), `420px` (768 и 1280) — поля и кнопка не растягиваются на всю страницу.
- Ошибочный вход через форму: HTTP `401`, `role="alert"` с текстом «Неверный логин или пароль», введённый логин сохраняется (`dispatcher`), пароль очищается, оболочка отсутствует.
- CSRF: `POST /login` без `csrf_token` → `403` «Недействительный CSRF-токен»; успешный вход через форму → `303` на `/` → `/containers`, оболочка и роль отображаются.
- Выход: форма `POST /logout` с скрытым `csrf_token`; `POST /logout` без токена и с неверным токеном → `403`; штатный выход через форму → `303 /login`, после чего `GET /containers` → `401 text/plain` «Требуется вход».
- Все поля/кнопки входа имеют видимый фокус (см. §2.7), размер 44px.

### 2.2. Оболочка, навигация, поиск, PWA-мета, тема

- Desktop: sidebar виден на 1280 (224px), скрыт на 320/375/768; нижняя навигация скрыта на 1280 и видна на 320/375/768 (58px + `env(safe-area-inset-bottom)` в CSS).
- Наборы ссылок sidebar по ролям (фактические):
  - dispatcher: `Парк, Загрузки, Импорт событий, Сводка`;
  - lease_mgr: `Парк, Начисления, Сводка`;
  - terminal: `Парк, Сводка`;
  - accountant: `Парк, Начисления, Сводка`.
- Нижняя навигация по ролям: dispatcher — `/containers, /imports/registry, /summary`; lease_mgr/accountant — `/containers, /accruals, /summary`; terminal — `/containers, /summary` (на странице осмотра — `Парк/Осмотр`). На импортных страницах доступна поднавигация «Реестр / События» (оба пункта присутствуют; `/imports/events` доступен с мобильного).
- Глобальный поиск в topbar (`form.topbar-search`, `#shell_q`) присутствует на всех 84 HTML-страницах с оболочкой; отправка формы из браузера привела на `/containers?q=CSQU3054383` с 1 строкой. На 320 поиск переносится отдельной полноширинной строкой (метрики/скриншот 320).
- Выход: форма с CSRF присутствует на всех 84 страницах с оболочкой (`logoutForm=true`, `logoutCsrf=true`); на login/403 — отсутствует.
- PWA-мета на всех 88 HTML-страницах: `link rel="manifest" href="/static/manifest.webmanifest"`, `meta theme-color="#162231"`, `viewport="width=device-width, initial-scale=1, viewport-fit=cover"`, `apple-mobile-web-app-capable=yes`, `mobile-web-app-capable=yes`.
- Статика: `/static/manifest.webmanifest` → `200 application/manifest+json` (валидный JSON: `name/short_name=Kudabox`, `display=standalone`, `start_url=/containers`, `theme_color=#162231`, иконки 192/512), `/static/icon-192.png` → `200 image/png` (1295 B), `/static/icon-512.png` → `200 image/png` (6434 B), `/static/styles.css` → `200 text/css`, `/static/theme.js` → `200 text/javascript`, `/static/survey.js` → `200 text/javascript`. Service worker не зарегистрирован (`navigator.serviceWorker.getRegistrations().length=0`), файлов SW/офлайн-кэша нет.
- Тема: переключатель в topbar (`data-theme-toggle`, внешний `theme.js`, без inline-скриптов/стилей):
  - начально `data-theme="light"`, метка «Тёмная», `aria-pressed="false"`;
  - клик → `data-theme="dark"`, метка «Светлая», `aria-pressed="true"`, cookie `kudabox_theme=dark`, фон canvas `rgb(15, 20, 26)`, sidebar `rgb(11, 16, 22)`;
  - перезагрузка → сервер рендерит `data-theme="dark"` из cookie; на 375 то же самое;
  - обратный клик → `data-theme="light"`, cookie `kudabox_theme=light`, перезагрузка сохраняет светлую тему.
- Счётчики «Статусы парка» в sidebar присутствуют на 76 из 88 HTML-страниц (все страницы с оболочкой, кроме 8 страниц импорта; на 4 `/login` оболочки и счётчиков нет), а счётчики доступности `/containers` и корзины `/summary` — на соответствующих страницах; все они совпадают: `{on_review:0, in_repair:0, in_use:0, idle:0, unavailable:1000}` (до завершения осмотра — `awaiting_survey` входил в `unavailable`; после осмотра `damaged` также остаётся в `unavailable`). `fleet_total=1000`, `bucket_sum=1000`. В 44 ответах `403 text/plain` счётчиков нет (метрики пустые).

### 2.3. Формы, редиректы, CSRF и flash

- Реальные браузерные отправки форм (с CSRF из шаблонов):
  - `lease_mgr`: выдача аренды `CSQU3054383` → `303` на карточку, flash «Аренда сохранена» (`role="status"`), повторный GET карточки — flash отсутствует (одноразовый).
  - `terminal`: возврат по аренде 2 с датой 16.12.2026 → `409`, запись ушла на сверку (поздний/неоднозначный факт относительно завершённого ремонта 17.12.2026), состояние не изменилось; `dispatcher` отклонил запись сверки через форму карточки → `303` на карточку, flash «Решение по конфликту сохранено», `pendingReviews` 1→0, доступность «В аренде»; повторный GET — flash отсутствует.
  - `terminal`: повторный возврат с датой 18.12.2026 → `303` на карточку, flash «Аренда сохранена», состояние `awaiting_survey` («Ждёт осмотра»), появилась кнопка/ссылка «Оформить осмотр»; повторный GET — flash отсутствует.
  - `terminal`: осмотр через htmx (`HX-Redirect`) после офлайн-ошибки и повтора → `303`-эквивалентный переход на карточку, flash «Осмотр сохранён», состояние `damaged` («Повреждён»); повторный GET — flash отсутствует.
- `POST /logout` без/с неверным CSRF → `403` (см. §2.1). Все проверенные POST защищены CSRF; на 403-страницах форм нет.

### 2.4. `/containers`: поиск, фильтры, пустые состояния

- Полный парк 1000 строк рендерится на всех ширинах без горизонтального скролла страницы; таблица на ≤719px превращается в карточки с подписями `data-label`, на десктопе — ведомость в `.table-wrap`. Поиск нормализует регистр/пробелы: `q="csqu 3054383"` → 1 строка `CSQU3054383`.
- Пустой результат фильтра `q="ZZZ NOPE"`: 0 строк, `rowCount=0`, блок «Ничего не найдено» + ссылка «Сбросить фильтры» (`/containers`), на 320/375 без переполнения.
- Ссылка из «Что важно сейчас» `/containers?tech=awaiting_survey` (до осмотра) → 1 строка `CSQU3054383`, tech=`awaiting_survey`; после осмотра `/containers?tech=damaged` → 1 строка `CSQU3054383` (паритет с блоком важного).
- Пустой парк (0 контейнеров) в браузере на заполненном стенде не воспроизводился (см. §6); пустой результат поиска/фильтра проверен.

### 2.5. `/summary`, «Что важно сейчас» и ИИ

- Все 4 роли видят `/summary`: `data-fleet-total=1000`, `data-bucket-sum=1000`; корзины `{on_review:0, in_repair:0, in_use:0, idle:0, unavailable:1000}`; блок «Что важно сейчас» с шаблонным объяснением:
  - до осмотра: `important = {awaiting_survey: 1}`, ссылка `/containers?tech=awaiting_survey`, `data-brief-source="rules"`, метка «шаблон» (CSS `text-transform: uppercase` → отображается «ШАБЛОН»), текст «Требуют внимания: контейнеры, ждущие осмотра — 1.», ошибок нет;
  - после осмотра: `important = {damaged: 1}`, ссылка `/containers?tech=damaged`, текст «Требуют внимания: повреждённые контейнеры — 1.» (паритет со списком — 1 строка).
  - `AIExplainAvailable`/кнопка «Объяснить (ИИ)» отсутствуют (`AI_MODE=off`); `GET /summary?explain=1` возвращает шаблон (`data-brief-source="rules"`, без ошибки), внешних вызовов нет, `ai_audit_log` содержит 0 строк.
- Расходы на ремонт: видны `accountant` и `lease_mgr` (в текущей RBAC-матрице), скрыты от `dispatcher`/`terminal`; у финансовых ролей `data-repair-expense-total="480000"` → «4 800,00 ₽», подтверждённых 1, ожидающих 0, 1 строка ремонта; пустой период `from=2026-12-01&to=2026-12-02` → «За выбранный период завершённых ремонтов нет.», сумма `0,00 ₽`, 0 строк.
- Live-ИИ-объяснение внешним провайдером **NOT RUN** (см. §6); в базисе честно показан шаблон «шаблон».

### 2.6. `/containers/CSQU3054383`, `/accruals`, `/containers/CSQU3054383/survey`, импорт

- Карточка контейнера (все 4 роли × 4 viewport): номер-табличка, 4 оси состояния с кликабельными provenance-ссылками, история событий, аренда/начисления; для `terminal`/`dispatcher`/`accountant` видны ссылки на фото осмотров (`photoLinks=2`: `/photos/1`, `/photos/2`), для `lease_mgr` ссылки на фото скрыты (`photoLinks=0`), но финансовые поля видны (`financeVisible=true`, `financeBlocks=2`); финансовые поля `lease_mgr`/`accountant` содержат ставку `1 200,00 ₽`, стоимость `6 000,00 ₽`, долю `4 800,00 ₽` (`hasRateText/hasShareText/hasRepairCostText=true`); у `dispatcher` и `terminal` финансовые поля и суммы скрыты (`financeVisible=false`, `rate/share/cost=false`), первичное действие `terminal` — «Оформить осмотр» при `awaiting_survey`.
- `/accruals`: 403 `dispatcher`/`terminal` (plain text); `lease_mgr`/`accountant` видят бейдж «Режим 1С: mock (демо-заглушка)» (`data-integration-mode="mock"`), 2 карточки начислений (`7 320,00 ₽` и `5 856,00 ₽`), разложение (период, дни, ставка, база, НДС, итог, события), запрос/ответы 1С (`requestPayloadDetails=1`, `responsePayloadDetails=2`, 3 записи истории, 1 «ответ не сохранён» для ещё не отправленного начисления). У `lease_mgr` формы отправки/обновления скрыты (только чтение), у `accountant` — 2 формы `exchange/send` и 1 `exchange/refresh`. Фильтр без совпадений `?container=NOEXIST` показывает пустое состояние и ссылку сброса.
- Страница осмотра (`terminal`, состояние `awaiting_survey`): 200, 11 полей, 3 крупные карточки вердикта со штампами `OK/DMG/CHK` (`wear/damage/bad_repair`), CEDEX-поле `name="cedex_code"`, описание `maxlength=4000`, основной file input `accept="image/jpeg,image/png"`, камера `capture="environment"`, `<noscript>`-предупреждение, preview по умолчанию скрыт; поля «Опишите выборку» нет. После завершения осмотра повторный GET даёт `409` с ошибкой (форма недоступна для повторного осмотра) — это ожидаемое поведение.
- Браузерный сценарий осмотра (375×812, `terminal`):
  1. Выбран вердикт `damage`, реальный JPEG (`/photos/1`, 1350 B) подан в основной `#survey_photo` через `DataTransfer` + `change`: `FileReader.readAsDataURL` дал `preview.src = data:image/jpeg;base64,...`, **без `blob:`**, статус «Выбрано: sample.jpg (2 КБ)», preview видим (`previewUsesData=true`, `previewHasBlob=false`).
  2. Сбой `DataTransfer` камеры (честная симуляция: `camera.files` задан, `window.DataTransfer` временно бросает исключение при создании в обработчике): ложного превью нет — `previewHidden=true`, `src` снят, `main.files=0`, `camera.files=0`, статус «Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.».
  3. Крупные поля: `damage_type="SCF-10 SCF-20"`, `cedex_code="CEDEX-42"`, описание 826 символов с длинным неразрывным токеном; на 375 и 320 `docScrollWidth==innerWidth`, textarea/поля не создают горизонтального скролла (после исправления дефекта №1; см. §4).
  4. Офлайн-отправка (`emulate networkConditions=Offline`): `MutationObserver` зафиксировал точную цепочку статусов `["Выбрано: sample.jpg (2 КБ)", "Отправляется…", "Ошибка отправки. Проверьте соединение и повторите отправку."]`; форма и введённые значения сохранены, preview остался data-URL, кнопка снова активна, `#survey_error` не подменяет транспортную ошибку. В консоли при этом ожидаемо появились сообщения htmx `sendError`/`ERR_INTERNET_DISCONNECTED` (симуляция обрыва сети, не CSP).
  5. Восстановление сети и повторная отправка той же формы: успех, переход на `/containers/CSQU3054383`, flash «Осмотр сохранён», `tech=damaged`, в БД 2 осмотра/2 фото (офлайн-попытка не создала запись и не задублировала успешный осмотр).
- Импорт: `/imports/registry` и `/imports/events` доступны только `dispatcher` (200), остальным — 403 plain text без форм (проверено все 4 роли × 4 viewport). У диспетчера на обеих страницах оболочка, поднавигация «Реестр/События», форма загрузки XLSX (`methods=post`, htmx multipart с CSRF-заголовком, hidden `csrf_token`), `<noscript>`-предупреждение, ссылки возврата в парк; фактическая загрузка/предпросмотр/подтверждение реестра и событий проверены полным `scripts/smoke.sh` (HTTP).

### 2.7. Доступность: фокус и контраст (WCAG 2.2 AA)

- **Видимый фокус клавиатуры** (Chrome `Tab` + `:focus-visible` + computed `box-shadow`/`outline`): проверены 16 остановок на `/containers` 1280 (skip-link, бренд/sidebar-ссылки, счётчики, поиск topbar, переключатель темы, выход, поиск/фильтры), 12 остановок на `/containers` 375, 5 на `/login` 375, 8 на `/survey` 375. У всех интерактивных контролов `focusVisible=true`, кольцо `0 0 0 2px #FFFFFF, 0 0 0 4px #1D4ED8`, `outline: solid 2px`; высота input/select/button — 44px. Skip-link появляется вверху при фокусе.
- **Контраст**: расчёт по фактическим computed `color`/`background-color` (эффективный фон с композицией слоёв) в браузере; норматив 4.5:1 для обычного текста и 3:1 для крупного (≥24px или ≥18.66px bold). Проверено:
  - светлая тема: 14 страниц/состояний (`/login`, `/containers`, карточка, `/summary`, `/accruals`, `/survey` 409, `/imports/registry`, `/imports/events`) на 375 и 1280: **0 нарушений**, минимум `4.61:1` (до исправления placeholder; после исправления placeholder `6.00:1` на `--bg-surface`), основные токены: `--ink-muted` на canvas `5.45:1`, на surface `6.00:1`;
  - тёмная тема: 11 страниц/состояний на 375 и 1280: **0 нарушений** после исправления дефекта №2, минимум `5.49:1` (на 375 — `6.02:1`), placeholder `6.62:1`;
  - точечная проверка классов/токенов в обеих темах (computed styles): `status-badge` ok/warn/danger/info/neutral — `4.79–6.87:1` (light), `6.02–9.47:1` (dark); `badge-mock/live/info/danger` — `4.79–5.91:1` (light), `6.14–9.47:1` (dark); flash info/ok/error — `4.79–5.91:1` (light), `6.14–8.96:1` (dark); `button.primary`/`.button-link.primary` — `6.70:1` (light), `7.02:1` (dark); secondary — `17.74:1` / `15.49:1`; `important-brief-badge` — `6.00:1` / `6.62:1`; `availability-badge` — `17.74:1` / `15.49:1`.
  - Все проверенные пары проходят WCAG 2.2 AA (обычный текст ≥4.5:1, крупный/жирный ≥3:1).

### 2.8. Опциональный скан номера контейнера (Task 20, `OCR_MODE=local`, локальный tesseract)

- **Статус и ветка.** OCR-адаптер Task 19 влит в `main` (`895bc74`, PR #44; коммит `3d0d6be`); форма/обработчик Task 20 проверены на ветке `feat/ui-task20-scan` от `main` `7a3ecfd` и влиты PR #45 (`0f9baf5`, merge `3335e3a`). По умолчанию `OCR_MODE=off`: на `/containers` отсутствуют `form.scan-form`, `#scan_photo`, `#scan-result` и `<script src="/static/scan.js">`; `/static/scan.js` → `404`; `POST /containers/scan` с валидным заголовком `X-CSRF-Token` → `404`, а без заголовка → `403` от CSRF-middleware; обычные поиск/фильтры/таблица не изменены.
- **Локальный стенд.** Зарезервированные порты `18130` (приложение), `55450` (PostgreSQL), `18131` (mock-1C); podman-контейнер `kudabox-task20-postgres` (`postgres:16-alpine`), после проверки остановлен и удалён. Приложение запущено с `OCR_MODE=local OCR_TESSERACT_PATH=/home/adlf/.local/bin/tesseract`, `AI_MODE=off`; `scripts/smoke.sh` — **PASS** (130 `OK:`, 0 `FAIL`). Локальный `tesseract 5.5.5` (языки `eng`/`osd`) установлен на хосте; **в `Dockerfile`/Compose он не запечён**, путь в репозитории не хардкодился (только переменная окружения стенда).
- **Синтетическое изображение.** PNG `760×260` с текстом `CSQU3054383` (сгенерирован ImageMagick локально): `/tmp/opencode/kudabox-task20-run/scan.png`; `tesseract ... --psm 7 -l eng` распознаёт `CSQU3054383`.
- **Chrome DevTools MCP, роль `dispatcher`, реальный локальный `tesseract`:**
  - `1280×900`: форма видна; `DataTransfer`-перенос файла из `#scan_photo_camera` в `#scan_photo` сработал (`main.files=1`, `scan.png`, 9311 B); htmx-отправка `POST /containers/scan` с `HX-Request: true` и заголовком `X-CSRF-Token` → HTTP `200`, htmx-фрагмент `data-scan-result`: «Номер: CSQU3054383», «формат ISO 6346 подтверждён», «контрольная цифра пройдена», ссылка «Подставить в поиск» `href="/containers?q=CSQU3054383"`; клик по ссылке → `/containers?q=CSQU3054383`, 1 строка `CSQU3054383`; `document.documentElement.scrollWidth==innerWidth` (1280).
  - `375×812` и `320×640`: форма и результат без горизонтального скролла (`scrollWidth==innerWidth` 375/320), высота file input/кнопки/ссылки 44 px; существующие поиск/фильтры/счётчики/таблица сохранены.
  - Сбой `DataTransfer` (JS-подмена конструктора при выбранном файле камеры): `#scan_photo` и `#scan_photo_camera` очищены (`files=0`), ложного переноса нет, в `#scan-result` показан статус `role="alert"`: «Не удалось перенести фото с камеры. Выберите файл JPEG или PNG вручную.».
  - Сеть/консоль/CSP: только same-origin запросы (`/containers`, `/static/*`, `POST /containers/scan`); CSP-заголовок не менялся (`default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`), CSP/console-ошибок нет; `inlineStyles=0`, внешние скрипты только `/static/htmx.min.js`, `/static/scan.js`, `/static/theme.js`.
  - Аудит и отсутствие записи: в `ai_audit_log` 3 строки `kind=container_scan`, `source=ocr`, `provider=tesseract`, `model=eng`, `result_count=1`, `actor_id=1`/`dispatcher`, `error_code=''`, `input_hash` = SHA-256 синтетического PNG (`5244ca1a…ade2ebfa`, 64 hex), без сырого фото/текста; `PhotoDir` содержит только одно фото smoke-осмотра и пустой `.staging` (`photos=1` в БД), новых файлов скан не создал.
- **`OCR_MODE=off` на локальном стенде:** после перезапуска приложения `/containers` не содержит форму/`#scan_photo`/`#scan-result` и не подключает `/static/scan.js`; `/static/scan.js` → `404`; `POST /containers/scan` с валидным `X-CSRF-Token` → `404`; поиск/фильтры/таблица сохранены; `scrollWidth==innerWidth` на 1280 и 375.
- **Автотесты:** `go test ./internal/web -run 'Scan|Container' -count=1` и `go test ./internal/ai -run 'OCR' -count=1` — **PASS** (fake `NumberReader`, CSRF/все 4 роли, невалидная КЦ/омоглифы/битые/HEIC/oversized, отсутствие мутаций/файлов, аудит, `data-scan-result` фрагмент и полная страница, CSS-контракт). Тесты не делают внешних вызовов и не требуют tesseract.
- **Снимки (viewport-эмуляция, не реальный телефон):** `/tmp/opencode/kudabox-task20-screens/`: `scan-form-desktop-1280x900.png`, `scan-result-desktop-1280x900.png`, `scan-form-mobile-375x812.png`, `scan-result-mobile-375x812.png`, `scan-form-mobile-320x640.png`, `scan-result-mobile-320x640.png`, `scan-camera-dt-failure-320x640.png`, `scan-off-desktop-1280x900.png`, `scan-off-mobile-375x812.png`. На снимке `scan-off-mobile-375x812.png` видна верхняя часть формы поиска/фильтров; отсутствие формы скана на мобильном подтверждено DOM-метриками и автотестами, а не областью кадра.

## 3. Что видно на курируемых снимках в `docs/development/ui-acceptance/`

Курируемый набор (28 PNG, 2.1 МБ) — снимки viewport (не full-page) с локального синтетического стенда Chrome DevTools MCP; это не baseline/референсы. В таблице описано только то, что визуально присутствует в кадре соответствующего PNG; DOM/браузерные проверки, не попавшие в кадр (превью data-URL, статус офлайн-ошибки, пустые состояния, `<noscript>`, payload-детали и т. п.), приведены в §2.

| Файл | Что видно на снимке |
|---|---|
| `login-anonymous-1280x900.png` | `/login` без оболочки: заголовок «Вход в Kudabox», компактная форма «Логин/Пароль/Войти» по центру по горизонтали, поля не растянуты на всю ширину |
| `login-anonymous-375x812.png` | То же на 375: без оболочки, компактная форма по центру, поля/кнопка помещаются по ширине |
| `login-anonymous-320x640.png` | То же на 320: без оболочки, компактная форма, поля/кнопка не переполняют экран |
| `login-wrong-password-375x812.png` | Ошибка входа: красное сообщение «Неверный логин или пароль», сохранён логин `dispatcher`, поле пароля пустое, оболочки нет |
| `containers-dispatcher-1280x900.png` | `/containers` (1280): sidebar с меню и счётчиками «Статусы парка», форма поиска/фильтров, «Найдено: 1000», счётчики доступности и первые строки таблицы (`CSQU3054383` — «повреждён», остальные — «неизвестно/недоступен») |
| `containers-dispatcher-768x1024.png` | `/containers` (768): верхняя панель без sidebar, форма фильтров, «Найдено: 1000», таблица в прокручиваемой обёртке (последний столбец обрезан правым краем области просмотра); карточная раскладка начинается только ≤719px |
| `containers-dispatcher-375x812.png` | `/containers` (375): мобильная оболочка (topbar, нижняя навигация) и верхняя часть формы поиска/фильтров; список/карточки ниже сгиба |
| `containers-dispatcher-320x640.png` | `/containers` (320): мобильная оболочка и начало формы поиска/фильтров (Поиск, Площадка, Гружёность, начало Перевозки); список/карточки ниже сгиба |
| `containers-filter-empty-dispatcher-375x812.png` | Форма фильтров `/containers` на 375 с запросом `ZZZ NOPE`; блок «Ничего не найдено» и ссылка сброса в кадр не попали (проверка — §2.4) |
| `card-accountant-1280x900.png` | Карточка `CSQU3054383` (1280, роль «Бухгалтер»): «Доступность: Повреждён», кнопка «Открыть начисления», 4 оси состояния с provenance-ссылками «Событие №…», блок «Фото осмотров» (фото №2 с длинным описанием и начало фото №1) |
| `card-terminal-375x812.png` | Карточка на 375 (роль «Сотрудник терминала»): одноколоночная мобильная раскладка, «Доступность: Повреждён», кнопка «Передать в ремонт», начало блока «Состояние контейнера» (Местонахождение, Гружёность с provenance); остальные блоки ниже сгиба |
| `card-terminal-survey-photos-wrap-375x812.png` | Блок «Фото осмотров» на 375: длинное описание в карточке «Фото осмотра №2» (включая `LONGDESCRIPTIONTOKEN…`) переносится по строкам и не выходит за ширину карточки; ниже видно начало «Фото осмотра №1» |
| `summary-accountant-1280x900.png` | Сводка (1280, роль «Бухгалтер»): «Что важно сейчас» с меткой «ШАБЛОН» и текстом «Требуют внимания: повреждённые контейнеры — 1.», «Распределение парка» (1000/1000, корзины 0/0/0/0/1000), внизу — только заголовок «Расходы на ремонт» (суммы/период ниже сгиба, проверка — §2.5) |
| `summary-dispatcher-375x812.png` | Сводка на 375 (роль «Диспетчер»): «Что важно сейчас» с меткой «ШАБЛОН» и текстом про повреждённые контейнеры, ниже — начало «Распределения парка»; корзины и блок расходов не в кадре |
| `accruals-accountant-1280x900.png` | `/accruals` (1280, роль «Бухгалтер»): бейдж «Режим 1С: mock (демо-заглушка)», фильтр, карточка `A-0002` (5 856,00 ₽) с разложением (период, дни 4/2, ставка 1 200,00 ₽, база, НДС, правила, события), блок «Обмен с 1С» — «Не отправлялось» с кнопкой «Передать в 1С»; внизу начало `A-0001` (7 320,00 ₽) |
| `imports-registry-dispatcher-1280x900.png` | `/imports/registry` (1280, диспетчер): оболочка, поднавигация «Реестр/События», заголовок, описание листа/колонок, поле выбора XLSX («No file chosen») и кнопка «Проверить файл» |
| `imports-events-dispatcher-375x812.png` | `/imports/events` (375, диспетчер): мобильная оболочка, поднавигация «Реестр/События» (активны «События»), описание шаблона, поле выбора XLSX и кнопка «Проверить файл», нижняя навигация |
| `imports-registry-terminal-375x812.png` | Ожидаемый `403 text/plain`: только текст «Доступ запрещён» без оболочки и форм |
| `dispatcher-containers-dark-1280x900.png` | Тёмная тема `/containers` (1280): тёмные поверхности/текст, sidebar со счётчиками, форма фильтров и таблица, видимый placeholder «Например, CSQU3054383» (контраст и источник темы — §2.2, §2.7) |
| `dispatcher-containers-dark-375x812.png` | Тёмная тема `/containers` (375): мобильная оболочка, форма фильтров и нижняя навигация, видимые placeholder-поля |
| `lease_mgr-lease-issue-flash-1280x900.png` | Flash «Аренда сохранена» вверху карточки, роль «Менеджер по аренде», «Доступность: В аренде», счётчик «Используется 1», раскрытая форма «Выдать в аренду» (одноразовость flash — §2.3) |
| `survey-terminal-375x812.png` | Верх страницы осмотра на 375: заголовок «Оформить осмотр», карточка «Подтверждённый возврат», начало «Данные осмотра» — вердикт OK и верх карточки DMG; поля, CEDEX, фото/камера и кнопка сохранения ниже сгиба (проверка — §2.6) |
| `survey-terminal-320x640.png` | Верх страницы осмотра на 320: заголовок/контейнер/роль и карточка «Подтверждённый возврат»; остальная форма ниже сгиба (проверка — §2.6) |
| `survey-preview-375x812.png` | Верх страницы осмотра на 375 (та же область: заголовок, карточка возврата, начало вердиктов); превью и статус «Выбрано…» в кадр не попали (браузерная проверка data-URL — §2.6) |
| `survey-camera-dt-failure-375x812.png` | Поля формы осмотра после сбоя выбора камерой: пустые описание и оба file input («No file chosen»), превью отсутствует, сообщение «Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.», кнопка «Сохранить осмотр» (сценарий DataTransfer — §2.6) |
| `survey-filled-large-320x640.png` | Заполненные крупные поля на 320: тип повреждения `SCF-10 SCF-20`, `CEDEX-42`, многострочное описание, выбранный `sample.jpg`; длинный неразрывный токен и 826 символов в кадре не видны (проверка отсутствия переполнения — §2.6) |
| `survey-offline-error-375x812.png` | Заполненные поля (`SCF-10 SCF-20`, `CEDEX-42`, описание) и превью выбранного `sample.jpg` в форме осмотра на 375; текст офлайн-ошибки, повтор и кнопка сохранения ниже сгиба (проверка — §2.6) |
| `terminal-survey-saved-flash-375x812.png` | После успешного повтора: flash «Осмотр сохранён», карточка `CSQU3054383` с «Доступность: Повреждён» и кнопкой «Передать в ремонт»; отсутствие дубля в БД — §2.6 |

Снимки формы и сценария осмотра сняты до CSS-правки `::placeholder` (светлый placeholder уже проходил AA 4.61:1; разметка не менялась).

**Полный локальный набор снимков и метрик (вне Git):**
- `/tmp/opencode/kudabox-task17-screens/<page>-<role>-<W>x<H>.png` — матрица (`login-anonymous-*`, `containers-*`, `card-*`, `summary-*`, `accruals-*`, `survey-*`, `imports-registry-*`, `imports-events-*`), 116 файлов; `card-postsurvey-*` — 8 файлов постролевой проверки после осмотра; дополнительные сценарии/темы/флеши (19): `login-wrong-password-375x812.png`, `containers-filter-empty-dispatcher-375x812.png`, `containers-search-normalized-dispatcher-375x812.png`, `containers-important-awaiting-survey-dispatcher-375x812.png`, `accruals-empty-filter-accountant-375x812.png`, `summary-empty-period-accountant-375x812.png`, `dispatcher-containers-dark-1280x900.png`, `dispatcher-containers-dark-375x812.png`, `dispatcher-review-reject-flash-1280x900.png`, `lease_mgr-lease-issue-flash-1280x900.png`, `terminal-lease-return-flash-1280x900.png`, `terminal-lease-return-ok-flash-1280x900.png`, `survey-preview-375x812.png`, `survey-camera-dt-failure-375x812.png`, `survey-filled-large-375x812.png`, `survey-filled-large-320x640.png`, `survey-offline-error-375x812.png`, `terminal-survey-saved-flash-375x812.png`, `card-terminal-survey-photos-wrap-375x812.png`; `final/` — 28 курируемых снимков (скопированы в репозиторий).
- `/tmp/opencode/kudabox-task17-run/metrics/<slug>.json` — 132 JSON с DOM-метриками; `/tmp/opencode/kudabox-task17-run/` — `smoke.log` (130 OK / 0 FAIL), `go-test.log`, `govulncheck.log`, конфигурационные логи стенда (без паролей/ключей).

## 4. Найденные дефекты и исправления

По ходу приёмки найдены два реальных UI-дефекта в объёме плана; оба исправлены минимально, с регрессионными тестами по циклу RED → GREEN.

### Дефект 1: горизонтальное переполнение карточки на мобильном после сохранения осмотра с длинным описанием

- **Симптом:** после успешного осмотра с описанием 826 символов (включая длинный неразрывный токен) на `/containers/CSQU3054383` при 375px `document.documentElement.scrollWidth = 1757` при `innerWidth = 375`. Виноват элемент `.survey-photo-list li` шириной 1730px и `<p class="hint">` без переноса: grid-элемент имел `min-width: auto`, а длинный токен раздвигал колонку и всю карточку.
- **Исправление:** в `internal/web/static/styles.css` добавлено `min-width: 0` для `.survey-photo-list li` и `overflow-wrap: anywhere` для `.survey-photo-list .hint`.
- **Регрессионный тест:** `TestSurveyStaticAssetsUseDataURLPreviewAndNoLegacyBlobURLs` в `internal/web/handlers_survey_test.go` проверяет оба объявления. RED до правки: `styles.css missing ...` / `got "display: flex; ..."` и `got "margin: 0;"`; GREEN после правки: `ok`.
- **Проверка в браузере после пересборки/перезапуска:** все 4 роли × 4 viewport на карточке после осмотра (16 метрик `card-postsurvey-*`) имеют `docScrollWidth == innerWidth` (320/375/768/1280), список фото `li` шириной 322px, `.hint` 296px; снят снимок `card-terminal-survey-photos-wrap-375x812.png`.

### Дефект 2: недостаточный контраст placeholder в тёмной теме (WCAG 2.2 AA)

- **Симптом:** в тёмной теме placeholder полей поиска/фильтров/осмотра рендерился браузерным цветом `rgb(117, 117, 117)` на фоне `--bg-surface` `#161D26` → контраст **3.68:1** (<4.5:1). Причина: правило `::placeholder` в `styles.css` отсутствовало, браузер использовал UA-цвет; в светлой теме он давал 4.61:1, в тёмной — недостаточно.
- **Исправление:** добавлено правило `::placeholder { color: var(--ink-muted); opacity: 1; }` (работает в обеих темах, подавляет Firefox-затемнение).
- **Регрессионный тест:** `TestStylesDefineContractClasses` в `internal/web/ui_contract_test.go` проверяет наличие правила `::placeholder` с `var(--ink-muted)` и `opacity: 1`, а также контраст `--ink-muted` на `--bg-canvas`/`--bg-surface` в обеих темах. RED до правки: `styles.css missing ::placeholder declaration block`; GREEN после правки: `ok`.
- **Проверка в браузере после пересборки/перезапуска:** в тёмной теме placeholder теперь `rgb(148, 163, 184)` (`--ink-muted`) на `rgb(22, 29, 38)` → **6.62:1**; повторный аудит 11 страниц тёмной темы — 0 нарушений, минимум `5.49:1`. В светлой теме placeholder `6.00:1`.

Других дефектов в рамках проверенной матрицы не выявлено.

## 5. Проверки и фактические команды

| Команда | Результат |
|---|---|
| `scripts/smoke.sh` на чистом стенде (`BASE_URL=http://127.0.0.1:18117 MOCK1C_URL=http://127.0.0.1:18128 DEMO_PASSWORD=<demo-pass>`) | **PASS**: 130 `OK:`, 0 `FAIL`, `SMOKE CHECK COMPLETED ... 4 800,00 ₽` |
| `gofmt -l .` | **PASS**: пустой вывод (exit 0) |
| `go vet ./...` | **PASS** (exit 0) |
| `go build ./...` | **PASS** (exit 0) |
| `bash -n scripts/smoke.sh` | **PASS** (exit 0) |
| `DOCKER_HOST=unix:///run/user/1000/podman/podman.sock TESTCONTAINERS_RYUK_DISABLED=true go test ./...` | **PASS** (exit 0): `cmd/kudabox`, `cmd/mock1c`, `internal/ai`, `internal/config`, `internal/containers`, `internal/db`, `internal/domain`, `internal/exchange`, `internal/imports`, `internal/inspections`, `internal/leases`, `internal/web` — все `ok`; `internal/photos` — `[no test files]` |
| `govulncheck ./...` | **PASS** (exit 0), `govulncheck` v1.11.0 установлен локально в `/tmp/opencode/kudabox-task17-run/bin` (в PATH изначально отсутствовал): `No vulnerabilities found. ... 0 vulnerabilities in project code; 3 in modules required, not called` |
| `git status` после коммита | чистый; изменены только `docs/development/ui-acceptance.md`, `docs/development/ui-acceptance/*.png`, `internal/web/static/styles.css`, `internal/web/handlers_survey_test.go`, `internal/web/ui_contract_test.go` |

Playwright/Node в CI не добавлялись; `go.mod`/`go.sum` не менялись.

## 6. Что осталось `NOT RUN` (честно, с причинами)

1. **Live-ИИ-объяснение «Что важно сейчас»** — `NOT RUN`: в стенде `AI_MODE=off`, внешний live-провайдер не подключался (секреты/внешние вызовы не использовались); проверен только детерминированный шаблон `rules`/«шаблон» и `GET /summary?explain=1` без внешнего вызова и без записи в `ai_audit_log`.
2. **OCR-скан на реальном телефоне/камере и на реальных фото** — `NOT RUN`: локальный OCR-контур Task 20 проверен на синтетическом PNG с локальным `tesseract 5.5.5` через Chrome DevTools MCP (см. §2.8), но не проверялись реальная камера/мобильная галерея/HEIC с устройства, HTTPS и качество распознавания на реальных фото. `tesseract` не входит в образ `Dockerfile`/Compose (нужен на хосте для `OCR_MODE=local`); по умолчанию `OCR_MODE=off`, и форма/`scan.js` скрыты.
3. **Реальный телефон/камера/HTTPS** — `NOT RUN`: все проверки выполнены в Chrome DevTools MCP с CSS-viewport-эмуляцией 320/375/768/1280; это не заменяет реальный iOS/Android, камеру/галерею, HEIC, реальный HTTPS/TLS и `Secure`-cookie, установку PWA на устройство, касания/жесты и реальную сеть.
4. **Живой тенант 1С:Фреш (OData)** — `NOT RUN`: проверен только постоянный mock-1C на `127.0.0.1:18128` (`INTEGRATION_MODE=mock`); live-подключение к тестовому тенанту требует доступа/секретов и вне объёма локального стенда.
5. **Пустой парк (0 контейнеров) в браузере** — `NOT RUN` на заполненном синтетическом стенде (1000 контейнеров): пустой результат поиска/фильтра и пустой период расходов проверены в браузере; пустой парк покрыт автотестами (`handlers_*_test.go`), но не воспроизводился очисткой рабочей БД.
6. **Backup/restore drill, ручная репетиция втроём, 152-ФЗ/юридическая оценка, реальные данные оператора и рабочие Excel/фото** — `NOT RUN`: вне объёма Task 17/локального синтетического стенда; см. также [acceptance-run.md](acceptance-run.md).

## 7. Отчёт и артефакты

- Полный отчёт задачи: `/tmp/opencode/kudabox-ui-task17/.superpowers/sdd/2026-12-17-kudabox-improvement-plan/task-17-report.md` (вне Git).
- Снимки: `/tmp/opencode/kudabox-task17-screens/` (143 PNG), курируемые — `docs/development/ui-acceptance/` (28 PNG).
- Метрики и логи прогона: `/tmp/opencode/kudabox-task17-run/` (132 JSON метрик, `smoke.log`, `go-test.log`, `govulncheck.log`).
- Task 20 (опциональный OCR-скан): отчёт `/tmp/opencode/kudabox-ui-task20/.superpowers/sdd/2026-12-17-kudabox-improvement-plan/task-20-report.md` (вне Git); снимки `/tmp/opencode/kudabox-task20-screens/` (9 PNG); синтетическое фото и логи стенда `/tmp/opencode/kudabox-task20-run/` (вне Git).
- Статусы MVP и доработки/ссылки на PR — [workstreams/mvp.md](../workstreams/mvp.md) и [acceptance-run.md](acceptance-run.md); границы ИИ/OCR — [ADR-0005](../decisions/ADR-0005-ai-assistant-boundaries.md).
