# Kudabox — модель предметной области

Статус: согласовано 14.12.2026; уточнено по ревью 15.12.2026 (R-04, R-05, R-06, R-07, R-09, R-11). Основания: `docs/research/domain-and-standards.md`, `docs/web-app-audit.md §4`, ADR-0003, ADR-0004, `DONE_REVIEW.md`. Термины событий согласованы с DCSA Event Naming (GTIN/GTOT/PICK/DROP/INSP) — словарь, не EDI.

## 1. Сущности

| Сущность | Назначение | Ключевые поля |
|---|---|---|
| **Container** | Единица парка (строков реестра; всегда существует — на неё берётся блокировка) | `container_number` (ISO 6346, уникален, нормализован), `size_type_code`, `owner_code` (BIC, опц.) |
| **Facility** | Площадка | `name_normalized`, `name_display`, `type` (terminal/depo/contractor), `unlocode` (опц.), `facility_code` (опц.) |
| **ContainerEvent** | Принятое событие журнала (источник истины) | `id`, `container_id`, `append_seq` (монотонный per-container), `event_type`, `planned_or_actual`, `fact_time` (+`time_precision`: date/datetime), `recorded_at`, `author_id`, `source` (form/import/inventory), `source_ref` (лист+строка или ID формы), `external_id` (ID источника; непустой для принятых), `reason`, payload (typed jsonb), `payload_hash`; `UNIQUE(container_id, append_seq)`, `UNIQUE(source, external_id) WHERE external_id <> ''` |
| **EventReview** | Спорная входящая запись (отдельная сущность, не «событие с пустым ID») | `id`, `container_id`, `candidate_payload` (immutable; содержит `payload_hash`, `existing_event_id`, `pending_reason`), `source`, `external_id`, `status` (pending/accepted/rejected), `reviewed_by`, `reviewed_at`, `reason`, `accepted_event_id` (NULL до accept) |
| **ContainerState** | Проекция текущего состояния (ADR-0003, производна от журнала) | Оси: `location_mode` (unknown/at_facility/in_transit) + `facility_id` + `last_facility_id` + `location_event_id` + `at`; `load_status` (full/empty/unknown) + `load_event_id` + `at`; `trip_status` (none/active) + `trip_number` + `trip_event_id` + `at` (release-история — в журнале); `tech_condition` (unknown/ok/damaged/awaiting_survey/in_repair) + `tech_event_id` + `at`; `availability_reason` (вычисляется) |
| **Lease** | Аренда | `container_id`, `lessee`, `issued_on`, `returned_on`, `daily_rate_minor`, `free_days`, `day_rule`, `vat_mode`, `vat_rate_bps`, `rounding_mode`, `currency`, `timezone`, `terms_version`, `status` (active/closed); partial unique — максимум одна активная на контейнер; интервалы не пересекаются |
| **Accrual** | Начисление | `lease_id`, `kind` (ORIGINAL/ADJUSTMENT), `adjusts_accrual_id` (для корректировки), `date_from`/`date_to_exclusive`, `period_days`, `paid_days`, `free_days_applied`, `rate_minor`, `vat_mode`, `vat_rate_bps`, `base_minor`, `vat_minor`, `total_minor`, `events` (ID выдачи/возврата), `terms_version`; `UNIQUE(lease_id) WHERE kind='ORIGINAL'` |
| **ExchangeRecord** | Обмен с 1С | `accrual_id`, `external_id` (уникален), `mode` (live/mock), `correlation_id`, transport_state (pending/request_in_progress/accepted_by_transport/document_known/transport_failed/needs_reconciliation), document_state (unknown/pending/missing/issued/rejected), `first_invoice_number`, `first_ref_key`, `first_observed_at`, `current_invoice_number`, `current_ref_key`, `history` (append-only наблюдения) |
| **Survey** | Осмотр | `container_id`, `return_event_id`, `verdict` (wear/damage/bad_repair — словарь IICL), `damage_type` (SCF/IICL), `cedex_code` (опц.), `description`, `author_id` |
| **Photo** | Вложение осмотра (одно на осмотр в демо) | `survey_id` (UNIQUE), `stored_path` (private `PHOTO_DIR`), `mime`, `size_bytes`, `operation_id` (уникален; replay по нему) |
| **RepairJob** | Ремонт | `container_id`, `contractor_facility_id`, `dispatched_at`, `completed_at`, `dispatched_by`, `completed_by`, `cost_minor`, `payer`, `company_share_minor` (NULL = не подтверждено), `share_confirmed_by`, `share_confirmed_at`, `result_condition` (ok/damaged); partial unique — один активный job; `0 <= company_share_minor <= cost_minor` |
| **User/Role** | Доступ | 4 роли: dispatcher / lease_manager / terminal_worker / accountant; сессии в БД |

## 2. Типы событий журнала

| Тип (DCSA-совместимое имя) | Меняет оси | Поля payload |
|---|---|---|
| `GATE_IN` (actual) | место (`location_mode=at_facility`), гружёность | facility, load_status |
| `GATE_OUT` (actual) | место (`location_mode=in_transit`), `last_facility` сохраняется | — |
| `TRIP_ASSIGNED` (planned) | назначение (`trip_status=active`) | trip_number |
| `TRIP_RELEASED` (planned или actual) | назначение снято (`trip_status=none`) | trip_number, причина (отмена/выполнение/снято для аренды) |
| `LEASE_ISSUED` (actual) | аренда (не ось состояния) | lease_id, условия (снапшот) |
| `LEASE_RETURNED` (actual) | место, гружёность, техсостояние → awaiting_survey | facility, load_status, lease_id (закрывает аренду, создаёт ORIGINAL-начисление той же транзакцией) |
| `SURVEY_COMPLETED` (INSP, actual) | техсостояние | survey_id, verdict: wear→ok; damage/bad_repair→damaged |
| `REPAIR_DISPATCHED` (actual) | техсостояние → in_repair | repair_job_id, подрядчик; **место не меняет** |
| `REPAIR_COMPLETED` (actual) | техсостояние → result_condition (ok/damaged) | repair_job_id, стоимость, плательщик, предлагаемая доля; финансовая доля подтверждается бухгалтером отдельно; **не перемещает контейнер** |
| `INVENTORY_CONFIRMED` (actual) | начальная сверка остатков на дату | оси на дату сверки (location, load, condition, trip) |
| `CORRECTION` (actual) | явная исправленная коррекция подтверждённого факта | типизированные новые значения осей + ссылка на исходное событие + причина; исходная запись остаётся в журнале; отправленное в 1С начисление не трогается |

Матрица `planned_or_actual`: `GATE_IN`, `GATE_OUT`, `LEASE_ISSUED`, `LEASE_RETURNED`, `SURVEY_COMPLETED`, `REPAIR_DISPATCHED`, `REPAIR_COMPLETED`, `INVENTORY_CONFIRMED`, `CORRECTION` — только `actual`; `TRIP_ASSIGNED` — только `planned`; `TRIP_RELEASED` — `planned` или `actual`. Пустое или иное значение отклоняется reducer'ом (`ErrTransition`).

Правила: `append_seq` выделяется под блокировкой строки `containers`; порядок применения — по `append_seq`. Принятое событие уникально по `(source, external_id)` (непустой). Повтор с теми же данными (совпал `payload_hash`) — replay, без новой записи; тот же ID с другими данными — запись `EventReview` (pending), а не событие. Спорные записи (`pending`: заднее число, которое может изменить более новую ось; конфликт ID; неподтверждённые остатки) **не меняют проекцию, аренду, начисление и 1С**. Accept/reject — один раз под блокировкой контейнера, идемпотентно, с фиксацией автора и причины; accept фиксирует явную коррекцию текущего состояния (`CORRECTION`), reject не меняет ничего. Диспетчер разбирает операционные конфликты движения; подтверждение сырых финансовых фактов диспетчером запрещено — корректировки аренды/начислений ведёт бухгалтер. Даты без времени хранятся как интервалы даты и не превращаются в полночь.

### Reviews, коррекции и effective availability (T5/T8)

- `pending`-ревью не пишет `container_state`; `reject` не меняет проекцию. Карточка, реестр и сводка T9/T12 читают effective `availability_reason` из view `container_availability` в том же SQL-запросе, что и данные контейнера: при любом pending-ревью возвращается `needs_review`, иначе базовая причина `container_state`. Rebuild/compare сверяет базовую причину, а не effective-значение view.
- `target_event_id` accept-коррекции должен быть положительным ID существующего события того же контейнера; если в `candidate_payload` задан `existing_event_id > 0`, `target_event_id` обязан с ним совпадать, иначе `ErrInvalid` до записи. Конфликт `external_id` между контейнерами (`existing_event_id` указывает на событие другого контейнера) — **reject-only**: accept отклоняется `ErrInvalid`, ревью остаётся `pending`, reject доступен; T9 показывает для такого ревью подсказку и только reject-форму (флаг `ReviewRejectOnly`), без accept.
- `CORRECTION` передаёт полное типизированное состояние осей, но provenance частичная: в append, replay и rebuild `*_event_id`/`*_at` обновляются только для осей, значение которых реально изменилось относительно предыдущего состояния; неизменённые оси сохраняют прежние ссылки и время. Сервер может добавить в pending-payload диспетчера текущий `tech_condition` для полноты состояния, не меняя факт provenance.
- Повтор решения проверяет статус и действие до валидации payload. Accepted-повтор с пустым/`null` или тем же семантическим payload (порядок ключей не важен; отсутствие серверного `tech_condition` при его наличии в сохранённой коррекции эквивалентно) идемпотентен и не создаёт записей; другой/битый payload, пустой объект/массив или противоположное действие — `ErrReviewDecided` (409). Rejected-повтор идемпотентен; accept после reject — `ErrReviewDecided`.
- Поздний или identity-конфликтный `REPAIR_DISPATCHED` в команде, где `Tx.CreateRepairJob` уже создал заявку: gateway откатывает мутации команды к savepoint (заявка, событие, проекция не сохраняются), затем на чистом conflict-пути коммитит только `pending`-ревью и возвращает `ErrConflict` с существующим `ReviewID`; effective availability — `needs_review`. Грязный путь (мутации после вставки ревью/ошибка callback) откатывает транзакцию целиком и возвращает типизированную `ErrInvalid`, а не `ConflictError` с несуществующим ID. Обычный поздний факт без предшествующих мутаций также коммитит pending-ревью.
- Конфликтный `LEASE_RETURNED` (поздняя или однодневная неоднозначная дата при возврате из аренды) также переходит в `pending`-ревью со статусом контейнера `needs_review`, не закрывает аренду и не создаёт начисление; контракт **reject-only**: `AcceptReview` запрещён (`ErrForbidden`), а диспетчер отклоняет запись (`RejectReview` через карточку контейнера `POST /reviews/{id}/reject`), снимая `needs_review`. Для валидного позднего возврата, который невозможно провести из-за более позднего подтверждённого события по осям `location`/`load`/`tech`, в MVP после отклонения `pending`-ревью аренду закрывают согласованной датой без конфликта, а разницу периода при необходимости учитывают отдельной корректировкой начисления (`ADJUSTMENT`) у бухгалтера.

## 3. Состояние контейнера (производная сводка осей)

```mermaid
stateDiagram-v2
    [*] --> unknown : реестр импортирован
    unknown --> at_terminal : INVENTORY_CONFIRMED / GATE_IN
    at_terminal --> assigned : TRIP_ASSIGNED
    assigned --> in_transit : GATE_OUT
    at_terminal --> leased : LEASE_ISSUED
    leased --> awaiting_survey : LEASE_RETURNED
    in_transit --> leased : LEASE_ISSUED (возврат вне парка)
    awaiting_survey --> ok : SURVEY_COMPLETED (wear)
    awaiting_survey --> damaged : SURVEY_COMPLETED (damage/bad_repair)
    damaged --> in_repair : REPAIR_DISPATCHED
    in_repair --> ok : REPAIR_COMPLETED (ok) + GATE_IN если вывозили
    ok --> at_terminal : свободен (сводка: простой)
    assigned --> released : TRIP_RELEASED
```

Важно: «at_terminal + assigned» — **одновременные** значения разных осей (контейнер стоит на терминале и уже назначен на перевозку). Схема — упрощение; оси независимы и хранятся раздельно. `location_mode=in_transit` не требует активного назначения; `TRIP_RELEASED` не отменяет физический «в пути»; прибытие не снимает назначение; ремонт может быть на месте (без GATE_OUT) или вне (с отдельными GATE_OUT/GATE_IN).

Матрица переходов — демо-допущения (утверждены владельцем, подлежат сверке с оператором):

- `TRIP_ASSIGNED` запрещён при активной аренде, ремонте или ожидании осмотра.
- «Простой» `GATE_IN` у арендованного контейнера допустим и меняет **только ось места** (аренда продолжается).
- `REPAIR_DISPATCHED` не меняет ось места; физический вывоз за пределы площадки — отдельные `GATE_OUT`/`GATE_IN`.
- `REPAIR_COMPLETED` не перемещает контейнер.
- `TRIP_RELEASED` закрывает назначение; `GATE_IN` не снимает назначение автоматически.
- Поздний факт, который мог бы изменить ось, уже изменённую более поздним `append_seq`, — `pending` (conservative append evaluation), даже если формально валиден.

## 4. Бизнес-инварианты (проверяются в БД, не только в коде)

1. Активная аренда на контейнер — максимум одна (partial unique index); интервалы аренд не пересекаются (включая backdated); смежность — только при подтверждённом возврате предыдущей.
2. Активная ремонтная работа — максимум одна (partial unique); dispatch только из подтверждённого `damaged`.
3. Начисление `ORIGINAL` — ровно одно на аренду (`UNIQUE(lease_id) WHERE kind='ORIGINAL'`); корректировки ссылаются на оригинал и не переписывают его.
4. Принятое событие уникально по `(source, external_id)` (непустой); один и тот же `append_seq` невозможен (`UNIQUE(container_id, append_seq)`).
5. Возврат раньше выдачи отклоняется; возврат в день выдачи даёт 0 платных дней по `return_day_free` и 1 день по `both_edge_days` (правило — часть снапшота условий).
6. Выдача в аренду запрещена при: активной аренде, повреждении/ремонте/ожидании осмотра, действующем назначении на перевозку — карточка показывает причину.
7. Запись осмотра появляется только после успешной записи файла фото (staging → rename → одна транзакция); незавершённая загрузка не выглядит завершённым осмотром; завершённый осмотр не ссылается на отсутствующий файл.
8. Повтор отправки в 1С с тем же `external_id` / тем же каноническим телом возвращает прежний результат; новое содержимое под тем же ключом — `needs_reconciliation`. Первое наблюдённое значение номера/`Ref_Key` не перезаписывается, изменения идут в историю.
9. Исправление подтверждённого факта — только `CORRECTION` с причиной; отправленное начисление не переписывается; после возможной отправки в 1С начисление и тело запроса заморожены.
10. Завершение ремонта: `completed_at` позже dispatch, результат `ok|damaged`, `0 <= company_share_minor <= cost_minor`; неизвестная доля — pending, не ноль; долю/плательщика подтверждает бухгалтер.

## 5. Ключевые процессы (инициатор → события → результат)

| Процесс | Инициатор | События | Результат |
|---|---|---|---|
| Импорт реестра | диспетчер | предпросмотр → подтверждение | карточки контейнеров; ошибки/дубли/конфликт типа с причиной по строке |
| Начальная сверка | диспетчер | `INVENTORY_CONFIRMED` на дату | подтверждённые остатки; спорные — «на сверке» |
| Регистрация движения | диспетчер/Excel | `GATE_IN`, `GATE_OUT`, `TRIP_ASSIGNED`, `TRIP_RELEASED` | обновление осей той же транзакцией |
| Аренда | менеджер → терминал | `LEASE_ISSUED`, `LEASE_RETURNED` | закрытая аренда + Accrual |
| Осмотр | сотрудник с телефона | `SURVEY_COMPLETED` + Photo | вердикт → техсостояние |
| Ремонт | терминал + бухгалтер | `REPAIR_DISPATCHED`, `REPAIR_COMPLETED`, подтверждение доли | затраты в сводке (подтверждённая доля, дата завершения) |
| Обмен с 1С | бухгалтер | ExchangeRecord lifecycle | номер и статус счёта в карточке начисления |
| Исправление | диспетчер (операционное) / бухгалтер (финансовое) | `CORRECTION` | новая запись, история сохранена |

## 6. Сводка по парку (классификация на чтении, один приоритет, сумма корзин = парк)

Каждый уникальный контейнер попадает ровно в одну корзину в порядке приоритета:
1. **На сверке / конфликт** — высший приоритет: только неразрешённое pending-ревью (`hasPendingReview=true`), неразрешённый конфликт, противоречивые или невалидные оси (например, `at_facility` без `facility_id`, активный рейс без `trip_number`, недопустимый enum); accepted/rejected-ревью решены и не удерживают контейнер в `on_review`; валидные согласованные unknown-оси сюда не относятся;
2. **В ремонте** (активный RepairJob / состояние in_repair);
3. **Используется**: активное назначение, или `location_mode=in_transit`, или открытая аренда;
4. **Простой**: известная гружёность `full` или `empty`, подтверждённое `ok`, `location_mode=at_facility` с валидным `facility_id` на площадке оператора (`onOperatorSite=true` по тому же снапшоту `facilities`, что и состояние, в T9/T12), нет активных перевозки/аренды/ремонта/ожидания осмотра; `load_status=unknown` на площадке оператора сюда не попадает;
5. **Недоступен / остаточная корзина**: `awaiting_survey`, неизвестная гружёность (`unknown`), прочее недоступное, включая неполное, но согласованное состояние с `unknown` location/load/condition, — показывается явно, не теряется.

`Classify` принимает `onOperatorSite` из того же снимка площадок, что и состояние (T9/T12). Число в плитке и drill-down используют один и тот же предикат в одном снапшоте; drill-down с другим временем показывает as-of время. Расход на ремонт — подтверждённая `company_share_minor` завершённых ремонтов в полуинтервале `[from, to)` часового пояса оператора; неизвестная доля — pending, не ноль; метрика называется расходом на ремонт, отдельно от аренды и 1С.

## 7. Связь операционного и финансового учёта

Операционный контур: журнал → проекция → сводка. Финансовый: Lease → Accrual (правила ADR-0004) → ExchangeRecord → внешний документ 1С. Мост — `LEASE_RETURNED`: одной транзакцией закрывает аренду, фиксирует место/гружёность, ставит «ждёт осмотра» и создаёт ORIGINAL-начисление. Даты в расчёте — календарные в часовом поясе оператора; правило дней, НДС и округление — снапшот конфигурации в аренде (ADR-0004).
