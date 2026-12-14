# Kudabox — модель предметной области

Статус: черновик для согласования (14.12.2026). Основания: `docs/research/domain-and-standards.md`, `docs/web-app-audit.md §4`, ADR-0003, ADR-0004. Термины событий согласованы с DCSA Event Naming (GTIN/GTOT/PICK/DROP/INSP) — словарь, не EDI.

## 1. Сущности

| Сущность | Назначение | Ключевые поля |
|---|---|---|
| **Container** | Единица парка | `container_number` (ISO 6346, уникален, нормализован), `size_type_code`, `owner_code` (BIC, опц.) |
| **Facility** | Площадка | `name`, `type` (terminal/depo/contractor), `unlocode` (опц.), `facility_code` (опц.) |
| **ContainerEvent** | Журнал (источник истины) | `id`, `container_id`, `event_type`, `planned_or_actual`, `fact_time` (+точность: дата/время), `recorded_at`, `author_id`, `source` (form/import/inventory), `source_ref` (лист+строка или ID строки), `external_id` (ID строки источника), `reason`, `needs_review` (спорное), payload (типизированные поля события) |
| **ContainerState** | Проекция текущего состояния (ADR-0003) | 4 оси: `facility_id`+`facility_confirmed_at`, `load_status` (full/empty/unknown)+`confirmed_at`, `trip_number`+`trip_status` (none/assigned/in_transit/released), `tech_condition` (unknown/ok/damaged/awaiting_survey/in_repair)+`confirmed_at`; ссылка на последнее подтверждённое событие по каждой оси; флаг `availability_reason` |
| **Lease** | Аренда | `container_id`, `lessee`, `issued_on`, `returned_on` (NULL=активна), `daily_rate_minor`, `free_days`, `status` (active/closed), уникальность активной аренды на контейнер |
| **Accrual** | Начисление | `lease_id`, период (`from`/`to_exclusive`), `paid_days`, `free_days_applied`, `rate_minor`, `vat_rate`, `amount_minor`, статус обмена |
| **ExchangeRecord** | Обмен с 1С | `accrual_id`, `external_id` (Idempotency-Key), статус: created→sent→processing→accepted→invoice_received / failed / needs_reconciliation; `invoice_number`, `invoice_status`, `ref_key` |
| **Survey** | Осмотр | `container_id`, `linked_return_event_id`, verdict (wear/damage/bad_repair — словарь IICL), `damage_type` (короткий список SCF/IICL), `cedex_code` (опц.), `description` |
| **Photo** | Вложение осмотра | `survey_id`, `stored_path`, `status` (saved/sending/sent/failed), mime, размер; запись осмотра подтверждается только после успешного сохранения файла |
| **RepairJob** | Ремонт | `container_id`, `contractor_facility_id`, `dispatched_at`, `completed_at` (NULL=активен), `cost_minor`, `company_share_minor`, `result_condition`; единственный активный job на контейнер |
| **User/Role** | Доступ | 4 роли: dispatcher / lease_manager / terminal_worker / accountant; сессии в БД |

## 2. Типы событий журнала

| Тип (DCSA-совместимое имя) | Меняет оси | Поля payload |
|---|---|---|
| `GATE_IN` (actual) | место, гружёность | facility, load_status |
| `GATE_OUT` (actual) | место → «в пути», сохраняет последний терминал | — |
| `TRIP_ASSIGNED` (planned) | назначение | trip_number |
| `TRIP_RELEASED` (planned→actual) | назначение снято | trip_number, причина (отмена/выполнение/снято для аренды) |
| `LEASE_ISSUED` | доступность (аренда) | lease_id, условия |
| `LEASE_RETURNED` | место, гружёность, техсостояние → «ждёт осмотра» | facility, load_status, lease_id (закрывает аренду, создаёт Accrual той же транзакцией) |
| `SURVEY_COMPLETED` (INSP) | техсостояние | survey_id, verdict |
| `REPAIR_DISPATCHED` | техсостояние → «в ремонте» | repair_job_id, подрядчик, место (если известно) |
| `REPAIR_COMPLETED` | техсостояние → результат проверки | repair_job_id, стоимость, доля компании, результат. **Не перемещает контейнер** — место подтверждается отдельным `GATE_IN` |
| `INVENTORY_CONFIRMED` | начальная сверка остатков на дату | все оси на дату сверки |
| `CORRECTION` | любое исправление подтверждённого факта | типизированные новые значения осей + ссылка на исходное событие; исходная запись остаётся в журнале; отправленное в 1С начисление не трогается — расхождение показывается бухгалтеру |

Правила: событие уникально по паре `(source, external_id)`; повтор с теми же данными пропускается, тот же ID с другими данными — конфликт на сверку. Спорные события (`needs_review=true`: заднее число, меняющее подтверждённый итог; конфликт ID; неподтверждённые остатки; одновременные несовместимые признаки) **не меняют проекцию** — они попадают в списки «на сверке» и включаются в состояние подтверждением диспетчера. Расчёты (начисление) пересчитываются только по согласованным правилам, задние числа не переписывают отправленное в 1С.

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
    awaiting_survey --> ok : SURVEY_COMPLETED (исправен)
    awaiting_survey --> damaged : SURVEY_COMPLETED (повреждён)
    damaged --> in_repair : REPAIR_DISPATCHED
    in_repair --> ok : REPAIR_COMPLETED + GATE_IN
    ok --> at_terminal : свободен (сводка: простой)
    assigned --> released : TRIP_RELEASED
```

Важно: «at_terminal + assigned» — **одновременные** значения разных осей (контейнер стоит на терминале и уже назначен на перевозку). Схема выше — упрощение для чтения; фактически оси независимы и хранятся раздельно (ADR: четыре оси).

Матрица переходов — демо-допущения (утверждены владельцем по умолчанию 14.12.2026, подлежат сверке с оператором):

- `TRIP_ASSIGNED` запрещён при активной аренде, ремонте или ожидании осмотра (сначала закрыть/снять с причиной).
- «Простой» `GATE_IN` у арендованного контейнера допустим и меняет **только ось места** (аренда продолжается).
- `REPAIR_DISPATCHED` не меняет ось места; после `REPAIR_COMPLETED` отдельный `GATE_IN` нужен только при физическом вывозе за пределы площадки.
- `TRIP_RELEASED` с причиной «выполнение» закрывает назначение; `GATE_IN` не снимает назначение автоматически.

## 4. Бизнес-инварианты (проверяются в БД, не только в коде)

1. Активная аренда на контейнер — максимум одна (partial unique index).
2. Активная ремонтная работа — максимум одна.
3. Начисление — ровно одно на закрытую аренду (unique по lease_id).
4. Событие уникально по `(source, external_id)`.
5. Возврат раньше выдачи отклоняется; возврат в день выдачи → сумма 0, начисление сохраняется без отправки.
6. Выдача в аренду запрещена при: активной аренде, повреждении/ремонте/ожидании осмотра, действующем назначении на перевозку (сначала `TRIP_RELEASED` с причиной) — карточка показывает причину недоступности.
7. Запись осмотра создаётся только после успешного сохранения файла фото.
8. Повтор отправки в 1С с тем же `external_id` возвращает прежний результат; новое содержимое под тем же ID — конфликт (`needs_reconciliation`).
9. Исправление подтверждённого факта — только через `CORRECTION` с причиной; отправленное начисление не переписывается (исходное сохраняется, расхождение показывается бухгалтеру).

## 5. Ключевые процессы (инициатор → события → результат)

| Процесс | Инициатор | События | Результат |
|---|---|---|---|
| Импорт реестра | диспетчер | предпросмотр → подтверждение | карточки контейнеров; ошибки/дубли с причиной по строке |
| Начальная сверка | диспетчер | `INVENTORY_CONFIRMED` на дату | подтверждённые остатки; спорные — «на сверке» |
| Регистрация движения | диспетчер/Excel | `GATE_IN`, `GATE_OUT`, `TRIP_ASSIGNED`, `TRIP_RELEASED` | обновление осей той же транзакцией |
| Аренда | менеджер → терминал | `LEASE_ISSUED`, `LEASE_RETURNED` | закрытая аренда + Accrual |
| Осмотр | сотрудник с телефона | `SURVEY_COMPLETED` + Photo | вердикт → техсостояние |
| Ремонт | сотрудник | `REPAIR_DISPATCHED`, `REPAIR_COMPLETED` | затраты в сводке (доля компании, дата завершения) |
| Обмен с 1С | бухгалтер | ExchangeRecord lifecycle | номер и статус счёта в карточке начисления |
| Исправление | диспетчер/бухгалтер | `CORRECTION` | новая запись, история сохранена |

## 6. Сводка по парку (правила — те же условия, что фильтры списков)

- **Используется**: уникальные номера с действующим назначением, «в пути» или активной арендой.
- **Простой**: исправен + известный терминал + свободен от перевозки, аренды, ремонта.
- **В ремонте / на сверке**: списки с причиной.
- **Расходы на ремонт за период**: сумма `company_share_minor` по завершённым (`completed_at` в периоде).

## 7. Связь операционного и финансового учёта

Операционный контур: журнал → проекция → сводка. Финансовый: Lease → Accrual (правила ADR-0004) → ExchangeRecord → внешний документ 1С. Мост — `LEASE_RETURNED`: одной транзакцией закрывает аренду, фиксирует место/гружёность, ставит «ждёт осмотра» и создаёт начисление. Даты в расчёте — календарные в часовом поясе оператора; правило дней — конфигурация (ADR-0004).
