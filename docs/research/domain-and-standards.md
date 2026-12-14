# Kudabox — классы систем, стандарты и жизненный цикл контейнера

Срез открытых источников на 14 декабря 2026 года. Документ заполняет пробелы, которых нет в [operator-open-questions.md](../operator-open-questions.md), [../product/concept.md](../../product/concept.md), [market-addendum.md](../market-addendum.md) и [web-app-audit.md](../web-app-audit.md): как индустрия называет классы учётных систем, что из стандартов реально стоит взять для хакатона и как выглядит жизненный цикл контейнера у лессоров и депо.

**Уровни подтверждения, используемые ниже:**

- **[Стандарт]** — документация самого стандарта или его регистрационного органа (ISO, BIC, UNECE, DCSA, SMDG, IICL).
- **[Практика]** — подтверждённая отраслевая практика: определения поставщиков, должностные инструкции линий, гайды депо, академические работы.
- **[Гипотеза]** — собственный вывод Kudabox, требующий сверки с оператором.

Веб-поиск вёлся по каждому разделу. Где поиск не дал материала, это сказано явно.

---

## 1. Карта классов систем

### 1.1 Единой официальной классификации нет

Поиск не обнаружил единого признанного реестра классов учётных систем для контейнерного оборудования. Классификации публикуют: (а) поставщики ПО — в маркетинговых материалах, (б) аналитики вроде Gartner — но только для универсальных TMS и WMS, (в) отчёты маркетинговых агентств о «рынке TOS» — их качество низкое, цифры противоречат друг другу на порядок (см. 1.3), (г) DCSA — но он стандартизует **процессы и события**, а не классы программных продуктов, (д) отраслевые ассоциации (IICL, SMDG, BIC) — по кодам и критериям, не по классам систем. Вывод: любое «правильное» название класса — это соглашение поставщиков и пользователей, а не стандарт. [Гипотеза — сформулирована по итогам поиска; прямо в источниках не встречается как отдельное утверждение]

### 1.2 Классы и их границы

| Класс | Что это | Кто пользователь | Что автоматизирует | Чем отличается от соседних |
|---|---|---|---|---|
| **TMS** (Transportation Management System) | ПО для планирования и исполнения перевозок грузов: выбор перевозчика, тарифы, маршруты, документы на груз. Определение Gartner: «software that supports multimodal sourcing, planning and execution of the physical transport of goods». | Грузовладелец, экспедитор, 3PL. | Перевозки груза между точками, а не состояние единиц оборудования. | TMS отвечает на вопрос «как довезти груз», а не «где мой контейнер». Контейнер в TMS — попутный объект. [Практика] |
| **WMS** (Warehouse Management System) | ПО управления операциями склада: приём, размещение, подбор, отгрузка товара. | Склад, дистрибьютор. | Запасы товара внутри здания. | WMS не знает про единицы оборудования и транспорт; контейнер для него — контейнеры с товаром на полке, что не так. [Практика] |
| **TOS** (Terminal Operating System) | Операционное ядро контейнерного терминала: план судна и стивидорных работ, дворы (yard), ворота (gate), краны и техника в реальном времени. | Терминал, порт, крупный внутренний терминал. | Тысячи перемещений в сутки, оптимизация размещения, последовательность работы техники. | TOS управляет исполнением на конкретной площадке. Для оператора парка TOS избыточен: ему не нужен план судна и кранов, а учёт ведётся по всем площадкам сразу. [Практика] |
| **Container Depot Management System** | Учёт операций депо: приём и выдача порожних контейнеров, осмотр, ремонт, хранение, счета за услуги депо. | Депо (площадка), работающая по договору с линиями и лессорами. | Жизнь контейнера **на одной площадке или в сети площадок депо**, работа и выставление счетов оператору оборудования. | Депо смотрит на контейнер со стороны площадки-исполнителя услуг; владелец парка смотрит на тот же контейнер со стороны оборудования. Один контейнер имеет две разные учётные записи у двух сторон. [Практика] |
| **Container Fleet Management System** | Учёт парка контейнеров как активов: реестр, состояние, история, доступность, распределение по площадкам. У поставщиков это чаще всего «fleet management» для оператора парка. | Оператор парка (own fleet), линия, лессор. | Реестр, поиск по номеру, статусы, остатки по площадкам, резервы и разрешения на выдачу. | Это взгляд владельца на весь парк по всем площадкам, без операционного управления площадкой. [Практика] |
| **Equipment Control / Equipment Management System (EC/EMS)** | Функция или система «equipment control» у линий и лессоров: трекинг каждой единицы, учёт движений, D&D-биллинг, контроль overdue, инвойсы депо, утилизация старых и повреждённых контейнеров. | Отдел Equipment Control у линии (есть должностные инструкции ONE, Evergreen, Yang Ming) или лессор. | Трекинг + арендный биллинг (per diem) + M&R + инвентаризация по портам и депо. | EC/EMS — это fleet management, расширенный финансовым контуром (per diem, инвойсы депо) и распределением порожняка. [Практика] |
| **Container Leasing Management System** | Учёт арендных сделок: контракты, on-hire/off-hire, бесплатные дни, per diem, счета, претензии по повреждениям (DPP), redelivery. | Лессор (исходящая аренда) или арендатор (входящая). | Договор → даты → деньги, в масштабе сделок и пула контейнеров. | Ставит в центр сделку и её деньги; состояние и место контейнера нужны ровно настолько, чтобы посчитать счёт. Tank- leasing поставщики (MRI Intermodal) показывают тот же шаблон для цистерн. [Практика] |

Источники по классам:

- Gartner Peer Insights — определение TMS: https://www.gartner.com/reviews/market/transportation-management-systems (обновлено апрель 2026; определение вендора-аналитика, ограничение: рынок TMS описан в терминах грузовых перевозок, контейнерная специфика не затронута).
- G2 Glossary — TMS vs WMS: https://www.g2.com/glossary/transportation-management-system-definition (определение + явное различение «WMS — на площадке, TMS — между площадками»).
- TechTarget — определения TMS и WMS: https://www.techtarget.com/enterprise-software/definition/transportation-management-system-TMS и https://www.techtarget.com/enterprise-software/definition/warehouse-management-system-WMS (март 2024; редакторская публикация, определения консервативны).
- Portwise Consultancy — TOS vs port management system: https://www.portwiseconsultancy.com/blog/what-is-the-difference-between-a-port-management-system-and-a-terminal-operating-system (TOS = real-time исполнение на терминале).
- WHIZTEC Glossary — TOS и depot systems как «equivalent yard and depot-management systems … on a smaller scale» для депо: https://www.whiztec.com/glossary/terminal-operating-system ; WHIZTEC о CODECO и depot software: https://www.whiztec.com/glossary/codeco (поставщик; определение TOS консистентно с другими источниками).
- C3 Solutions — depot management software vs TOS/yard management: https://www.c3solutions.com/blog-c3/depot-management (поставщик складского ПО; полезно именно различение депо от терминала).
- RBS TOPS glossary — Equipment Control как функция терминала: https://rbs-tops.com/glossary/equipment-control-ec (узкое употребление: EC внутри TOS; для линий термин шире, см. вакансии ниже).
- Solverminds EMS — «Integrated equipment control that tracks every container in real time — and turns each movement into automated lease & per diem billing»: https://www.solverminds.com/liner/equipment-management-system (поставщик ПО для линий; подтверждает слияние трекинга, арендного биллинга и M&R в один класс EMS).
- Вакансии Equipment Control: ONE (https://bebee.com/sg/jobs/executive-equipment-control-ocean-network-express--theirstack-690653868), Evergreen America (https://www.evergreen-shipping.us/egsweb/download/DLS-LOG-ECS-2025003.jsp), Yang Ming (https://career.kean.edu/jobs/yang-ming-marine-transport-corp-equipment-control-coordinator) — обязанности: обновление статуса оборудования, трекинг overdue, сверка инвойсов депо, мониторинг инвентаря, планирование репозиции. [Практика; ограничение: вакансия описывает желаемое, не факт внедрения]
- MRI Intermodal (tank leasing software) — on-hire/off-hire в массе или по EDI, документы off-hire, счета из контракта: https://www.mriintermodal.com/solutions/tank-leasing-software (поставщик; цистерны, но модель аренды та же).
- Commeris — container leasing management внутри ERP: https://www.commeris.com/container-leasing-management (поставщик).

Отчёты «рынка TOS» (marketintelo, growthmarketreports, dataintelo и др.) дают оценки рынка от 0,6 до 5,8 млрд USD за один и тот же 2025 год — расхождение почти в 10 раз между агентствами, методология непрозрачна, выборка закупок неизвестна. Классификации в них скопированы друг у друга. [Практика о существовании публикаций; вывод о недостоверности цифр — Гипотеза] Пример: https://marketintelo.com/report/terminal-operating-systems-market и https://growthmarketreports.com/report/terminal-operating-systems-market.

### 1.3 К какому классу ближе Kudabox

**Kudabox — пересечение трёх классов с центром тяжести в Equipment/Fleet Management.** [Гипотеза, обоснованная ниже]

- **Ядро — Container Fleet Management / Equipment Management:** реестр с ISO 6346, карточка с историей, место, гружёность, состояние, сводка по парку. Это ровно функции EMS у Solverminds (трекинг + статусы по портам и депо) и FleetCont.
- **Второй контур — Leasing Management:** аренда с датами выдачи/возврата, ставка, бесплатные дни, начисление. Это подмножество leasing-класса, без претензий, DPP и международных сделок.
- **Третий контур — элементы Depot Management:** осмотр с фото, передача в ремонт, подрядчик, стоимость. Но Kudabox смотрит на них глазами **владельца оборудования**, а не депо-исполнителя: у Kudabox нет работы ворот, хранения и счетов услуг депо.

Чем Kudabox **не является**:

- **Не TOS** — нет плана судна, дворной оптимизации, исполнения на площадке в реальном времени.
- **Не TMS** — нет планирования перевозок, тарифов перевозчиков, документов на груз; внешний номер перевозки в Kudabox — просто ссылка.
- **Не WMS** — нет товарных запасов.
- **Не полная Leasing Management System** — расчёт есть, а контрактного контура (претензии, DPP, международные сделки) нет.

Для позиционирования перед жюри рабочая формулировка: «учётная система оператора парка контейнеров (Equipment/Fleet Management) с арендными расчётами и контуром осмотров — то, что у больших линий делает отдел Equipment Control, но без TOS, EDI и международного лизингового контрактового контура». [Гипотеза — формулировка наша, опирающиеся факты перечислены выше]

---

## 2. Стандарты: разбор и вердикты

| Стандарт | Вердикт для Kudabox | Одной строкой |
|---|---|---|
| ISO 6346 | **Применять** | Алгоритм контрольной цифры (включая случай 10→0) и категории U/J/Z — обязательная проверка импорта; коды размера/типа — справочник. |
| BIC owner codes | **Взять (справочник + API)** | Проверять owner code при импорте по официальному реестру BIC; сторонние таблицы префиксов ненадёжны. |
| DCSA Track & Trace | **Взять терминологию и модель planned/actual** | Не внедрять стандарты обмена; взять коды событий GTIN/GTOT/LOAD/DISC/PICK/DROP и разделение planned/estimated/actual. |
| UN/LOCODE | **Взять терминологию, не навязывать** | Хранить название площадки; LOCODE — опциональное поле; терминалам LOCODE по стандарту вообще не назначается. |
| EDIFACT CODECO/COARRI | **Взять терминологию** | Не строить EDI-обмен; взять смысл полей (gate-in/out report, статус, часовые метки) для журнала и шаблона Excel. |
| IICL / CEDEX | **Взять классификацию повреждений** | Категории «износ vs повреждение» IICL-6 и CEDEX-коды компонентов/повреждений — хороший каркас формы осмотра; полные критерии замеров не переносить. |

### 2.1 ISO 6346 — применять

Что подтверждено документацией и регистрирующим органом:

- **Состав номера:** 4 латинские буквы (owner code из 3 + категория) + 6 цифр серии + 1 контрольная цифра. Категория: **U** — freight container, **J** — detachable container-related equipment, **Z** — trailers/chassis. Номер должен быть на переднем торце, обеих боковинах, крыше и дверном торце. Источник: NMFTA Help Center, «Container Codes: Do you need a SCAC or a BIC Code?», https://help.nmfta.org/hc/en-us/articles/56895546954779 (08.10.2026; объяснение структуры со ссылкой на ISO 6346) и BIC: https://bic-code.org/identification-number/.
- **Алгоритм контрольной цифры:** буквам присваиваются значения с 10 (A) и далее по порядку **с пропуском кратных 11** (11, 22, 33 не присваиваются никому), поэтому V=34, Z=38; веса позиций 2⁰…2⁹ (1…512); сумма mod 11; **если остаток равен 10 — контрольная цифра записывается как 0**. Это единственный случай, когда контрольная цифра не равна остатку, и самая частая ошибка самодельных валидаторов. Источники: GainingDocx, «ISO 6346 Container Check Digit: Formula & Example», https://gainingdocx.com/guides/iso-6346-container-number-check-digit ; One Way Lease Guide, «ISO 6346», https://onewaylease.com/guides/iso-6346 (там же: ISO 6346 рекомендует не выделять серии с остатком 10, потому что одна ошибка символа может превратить один валидный номер в другой валидный); CargoMath калькулятор: https://cargomath.com/tools/check-digit-calculator-container; официальный калькулятор BIC: https://www.bic-code.org/check-digit-calculator/. [Стандарт — через разъяснения; для строгой проверки текста ISO 6346:2022 у команды его нет, отметим это ограничение]
- **Практическая реализация остатка 10:** многие источники записывают его как `remainder mod 10` после `mod 11` — это то же самое. Для импорта Kudabox: валидатор должен принимать результат «0» как корректный (в рабочей книге все 1 055 номеров уже прошли проверку, значит случай маловероятен, но тест на него нужен — тест с подделанной цифрой уже запланирован в web-app-audit.md §2). [Практика + Гипотеза о тесте]
- **Категории J и Z** — не контейнеры: номер шасси, введённый как контейнер, даёт несовпадение на терминале (edolines: «If the fourth letter is not U you are not holding a freight container», https://www.edolines.com/en/kb/container-number-iso-6346.html). Для Kudabox: импорт реестра отклоняет категории J/Z с объяснением, как уже записано в ../product/concept.md.
- **Коды размера и типа (4 знака после номера)** — часть ISO 6346: первые два знака — длина/высота, вторые два — тип. Справочник кодов публичен (например, GDV Container Handbook §3.4: https://containerhandbuch.de/chb_e/stra/stra_03_04_00.html). Для Kudabox: проверять формат 4 символов и вести справочник типов (20GP, 40HC и т. п.); полный словарь кодов типа нужен для читаемого отображения, а не для проверки допустимости. [Стандарт + Практика]

Вердикт: **применять в реестре полностью** — формат, категория, контрольная цифра (с обработкой 10→0), справочник размера/типа. Это прямое требование ТЗ и уже отражено в проектных документах; новое — только явная обработка случая «10→0» и тест на неё.

### 2.2 BIC owner codes — взять как справочник, проверять при импорте

- BIC (Bureau International des Containers) ведёт **международный реестр owner codes с 1970 года**; реестр принят в ISO 6346 в 1972; только коды, зарегистрированные в BIC, могут использоваться как маркировка владельца в международных транспортных и таможенных документах. Сейчас в реестре **3 149 владельцев в 127 странах**. Реестр доступен поиском на сайте бесплатно, бумажная копия публикуется ежегодно, электронная версия (eBIC) и **API** доступны участникам, терминалам и таможням. Источник: https://bic-code.org/bic-codes/ (без даты на странице; тарифы обновлены 01.2026 — https://bic-code.org/wp-content/uploads/2026/01/Schedule-of-Charges_Tariffs.pdf). [Стандарт — регистрирующий орган]
- **Польза для импорта Kudabox:** проверка owner code по реестру ловит опечатки, которые не ловит контрольная цифра (например, несуществующий префикс), и даёт владельца для карточки — полезно, когда парк оператора смешанный (свой/арендованный/чужой — открытый вопрос №1 в operator-open-questions.md). Часть номеров реестра оператор увидит как префиксы лессоров (TGHU/TEMU — Textainer, CAIU — CAI International, FCIU — Florens и т. д.), что сразу подсказывает, чей это контейнер. [Гипотеза о применении, опирающаяся на таблицы префиксов: https://contsize.com/container-prefix-lookup (проверено по реестру BIC 18.10.2026) и https://logistivo.com/en/container-number-checker-check-digit-owner-prefix (проверено 26.09.2026)]
- **Ограничение — сторонние таблицы ненадёжны.** Blue Water Facts в аудите 07.2026 нашёл 57 префиксов, приписанных двум и более перевозчикам одновременно, и в выборке 40 кодов у себя подтвердил только 2 совпадения с BIC; на этом основании удалил собственный реестр префиксов и рекомендует проверять по BIC. Источник: https://bluewaterfacts.com/accuracy (07.2026). Вывод для Kudabox: **единственный источник истины по префиксам — BIC**, через сайт или API (https://www.bic-code.org/api, BoxTech/BIC Codes API, SwaggerHub-спецификации открыты). [Практика — аудит независимого проекта]
- BIC ведёт и **реестр Facility Codes (BIC Locode)** для депо и складов — 4-знаковый код площадки поверх UN/LOCODE: https://bic-code.org/locodes/ (упомянут в SMDG Recommendation 06: https://smdg.org/wp-content/uploads/Recommendations/Recommendation-06-SMDG-Recommended-Messages-v1-20200220.pdf). Для Kudabox: если справочник терминалов оператора захочет стандартизовать, BIC Facility Codes — готовый справочник депо. [Стандарт]

Вердикт: **взять**. При импорте реестра: контрольная цифра обязательна, owner code — мягкая проверка (предупреждение «префикс не зарегистрирован в BIC»), при наличии сети — запрос к BIC API. Полный импорт реестра в базу для хакатона избыточен.

### 2.3 DCSA — взять модель событий и терминологию, не внедрять обмен

- **Структура модели:** DCSA различает три вида событий: Shipment events (статусы документов и букинга), Transport events (прибытие/отправление транспорта) и **Equipment events** (что произошло с самим контейнером). Каждый код события в Track & Trace сопровождается **classifier: planned / estimated / actual** — это документированное индустриальное разделение плана и факта, на которое уже опирается Kudabox. Источники: DCSA Event Naming Convention 1.0, https://dcsa-website.cdn.prismic.io/dcsa-website/65b0abfa615e73009ec3df18_DCSA-event-naming-convention-Publishing-1.0-1-.pdf ; DCSA Event Structure Definitions 2.2 (08.10.2021), https://dcsa.org/wp-content/uploads/2021/10/20210917_DCSA_Event_Structure_Definition_2.2.pdf ; разбор Tradlinx по T&T 2.2: https://blogs.tradlinx.com/when-container-timestamps-conflict-what-dcsa-track-trace-3-0-changes. [Стандарт]
- **Типы Equipment events** (Information Model 2024.Q1 / Event Structure 2.2): LOAD, DISC, GTIN (gate in), GTOT (gate out), STUF (stuffing), STRP (stripping), PICK (pick-up), DROP (drop-off), HOLD (on hold), INSP (inspected), RMVD, RSEA. Описание GTIN: «Gate in has been completed once the operator of the area is legally in possession of the container» — т. е. ворота фиксируют передачу владения, не просто физический проезд. Источники: https://reference.dcsa.org/files/content/standards/guidelines/information-model-2024-q1/dcsa-information-model-2024-q1.pdf ; https://dcsa-website.cdn.prismic.io/dcsa-website/65b0a86e615e73009ec3deee_20210917_DCSA_Event_Structure_Definition_2.2.pdf. [Стандарт]
- **Facility Types** (Information Model 3.4 / 2024.Q1): POTE (port terminal), INTE (inland terminal), DEPO («designated area where empty equipment is stored between use»), COYA (container yard), OFFD (off-dock storage), CULO (customer location), CFS. Место события в DCSA всегда описывается парой UN/LOCODE + код площадки (SMDG или BIC facility code). [Стандарт]
- **Equipment Journey** в Industry Blueprint описывает процессы оператора оборудования: nominate depot and empty equipment (назначение депо и порожняка под букинг), submit VGM, assign empty drop-off (назначение места возврата), return empty equipment (возврат, включая «subsequent update of equipment grade» — изменение грейда после осмотра), monitor equipment. Источники: https://reference.dcsa.org/content/standards/industry-blueprint/current/industry-blueprint-equipment-journey ; Process Catalogue 2023.4: https://dcsa-website.cdn.prismic.io/dcsa-website/65af5c7738f662e9dd212ac3_20231215_DCSA_Industry-Blueprint-2023.4-Process-Catalogue.pdf. [Стандарт — процессная модель]

**Соответствие событий Kudabox кодам DCSA:**

| Событие Kudabox | Ближайший код DCSA | Комментарий |
|---|---|---|
| Прибытие на терминал | **GTIN** (actual) | Точная семантика: ворота, передача владения площадке. Facility type: POTE/INTE/DEPO. |
| Убытие с терминала | **GTOT** (actual) | Поле «гружёность» события = Empty Indicator (laden/empty) в DCSA. |
| Назначение на перевозку | Нет прямого аналога в Equipment events | В DCSA назначение живёт на уровне Shipment/Transport; в Equipment Journey это процессы «nominate depot / assign drop-off». Для Kudabox: планируемое событие со своим источником, показываем как план. [Гипотеза о маппинге] |
| Снятие назначения | Аналог — HOLD / Released (added in T&T 2.2) | Status indicator «on hold» / release подтверждает идею блокировки без движения. [Стандарт кода, Гипотеза о маппинге] |
| Выдача в аренду | **GTOT** + контекст депо/CULO, ближе по смыслу **PICK** (pick-up at customer location) | Аренда как таковая не входит в DCSA Equipment Journey (это не перевозка). [Гипотеза] |
| Возврат от арендатора | **GTIN** (empty, DEPO) или **DROP** | Осмотр после возврата в DCSA частично отражён кодом **INSP** (inspected) и процессом «update of equipment grade». |
| Передача в ремонт / завершение | Прямого кода нет; ремонт и сметы в DCSA не стандартизованы | См. 2.6 — повреждения/ремонт стандартизует CEDEX (ISO 9897), а не DCSA. [Практика] |

Вердикт: **взять терминологию и разделение planned/actual** (уже сделано в проектных документах — confirmation в operator-open-questions.md). Не внедрять: форматы сообщений T&T API, JWT-подписи и т. п. Коды GTIN/GTOT/LOAD/DISC/PICK/DROP/INSP — хороший словарь для вида событий в журнале, включая будущий обмен, если терминал пришлёт DCSA-совместимые данные. События аренды и ремонта в DCSA не описаны — их семантику Kudabox определяет сам. [Гипотеза для последних двух пунктов]

### 2.4 UN/LOCODE — взять терминологию, не навязывать коды

- UN/LOCODE — коды UNECE для мест торговли и транспорта, 103 034 локаций в 249 странах, выпуски дважды в год. Используется большинством крупных судоходных компаний, экспедиторами, ЕС в статистике. Источник: https://unece.org/unlocode (обновлено 27.05.2026). [Стандарт]
- **Ключевая находка, прямо отвечающая на вопрос «применимо ли к терминалам»:** по UN/CEFACT Recommendation No. 16 Rev. 4 (2020) LOCODE назначается **административно-экономической области** (город, порт), а **не отдельным терминалам**: «UN/LOCODEs should not be assigned to container terminals». Терминал внутри порта идентифицируется **дочерним кодом**. Пример: Shanghai = CNSGH (город) + CNSHG (порт, альтернативный); терминал Bangkok Modern Terminal = THBKK + BMTP (SMDG Terminal Code). Источники: https://unece.org/DAM/cefact/recommendations/rec16/Rec16_LOCODE_ECE-TRADE-459E.pdf (30.10.2020); слайды SMDG #78 (24.04.2024) и #79 (09.04.2025) о Terminal Code List: https://smdg.org/documents/smdg-code-lists/smdg-terminal-code-list ; список SMDG TCL публикуется бесплатно (v20261201). [Стандарт]
- Функциональные коды LOCODE: 1 = порт, 2 = ж/д, 3 = автодорога, 6 = мультимодальный объект — и в определении функции 6 прямо есть «Container Depot: a multimodal transport facility which offers services for storage, repair and maintenance of containers» — т. е. депо оператора в UN/LOCODE классифицируется функцией 6. Источник: Recommendation 16 Rev. 4, см. выше. [Стандарт]
- DCSA в Information Model требует UN/LOCODE + facility code в каждом событии — но Kudabox не обязан этого требовать от своего журнала. [Стандарт о DCSA; вывод для Kudabox — Гипотеза]

**Стоимость/выгода для хакатона:** заставлять оператора вводить LOCODE для двух площадок — стоимость дороже выгоды; выгода появляется только при обмене с внешними системами. Рабочее решение: справочник терминалов Kudabox хранит название + опциональные поля `unlocode` и `facility_code` (SMDG для морских терминалов, BIC Facility для депо), заполнение добровольное. [Гипотеза]

Вердикт: **взять терминологию (город/площадка, функция 6 для депо), поле кода сделать опциональным**. Не делать проверку допустимости LOCODE в формах.

### 2.5 EDIFACT CODECO / COARRI — взять терминологию

- **CODECO** (Container gate-in/gate-out report): сообщение, которым терминал, депо или похожий объект подтверждает, что указанные контейнеры сданы или забраны наземным перевозчиком (авто, ж/д, баржа); может также сообщать внутренние перемещения и **изменения статуса без физического движения**. Отправители по стандарту: Container depot, Inland terminal, Container freight station. Источник: UN/EDIFACT спецификация CODECO (D95B и D01B): https://www.stylusstudio.com/edifact/D95B/CODECO.htm и https://www.stylusstudio.com/edifact/D01B/CODECO.htm. [Стандарт]
- **COARRI** (Container discharge/loading confirmation): подтверждение терминалом того, что фактически случилось при погрузке/выгрузке, контейнер за контейнером; **COPRAR** — предписание, **COPARN** — предварительное извещение о сдаче/заборе порожняка в депо. Рекомендованные версии — SMDG MIGs на директории D.00B (COPRAR/COARRI/COPARN/CODECO 2.1.3): https://smdg.org/documents/edifact-migs-message-implementation-guidelines/container-messages. [Стандарт]
- Кому что даёт CODECO на практике: линия по потоку CODECO сверяет, где каждый контейнер; депо выставляет счета за хранение и услуги; сообщение **запускает и останавливает часы demurrage/detention**. Источник: WHIZTEC glossary CODECO: https://www.whiztec.com/glossary/codeco. [Практика]
- **Использование в РФ:** подтверждено существование поставщиков, использующих CODECO в российском контуре — Steiza заявляет исходящие CODECO для линий и отдельную страницу интеграции (https://steiza.com/integrations/edi-codeco/, https://steiza.com/integrations/), Solvo.TOS декларирует EDIFACT-обмен (https://www.solvo.ru/products/solvo-tos/) — оба факта уже собраны в market-addendum.md. ЭТРАН-контур ж/д описан там же. Прямого поиска «статистики использования CODECO в РФ» не проводилось; объём использования неизвестен. [Практика об использовании поставщиками; масштаб в РФ — не измерен]

**Что взять для Kudabox:**
1. Терминологию: gate-in / gate-out, отчёт о въезде/выезде как отдельное от сводки остатков сообщение (уже применено в operator-open-questions.md со ссылкой на UNECE 97g109: https://unece.org/DAM/cefact/cf_plenary/plenary97/docs/97g109.pdf#page=3).
2. Смысл полей CODECO — почти прямое ТЗ на шаблон Excel-журнала Kudabox: номер, ISO size/type, full/empty, вид операции, время, статус повреждения (в CODECO-практике депо отмечает damaged при gate-in — пример Duisburg в https://www.ecom-specialist.com/resources/edifact/codeco). [Практика]
3. Идею «изменение статуса без движения» — CODECO прямо умеет сообщать статус без перемещения; это легитимизирует событие Kudabox «снятие назначения» как отдельное от движения. [Стандарт → Применение, Гипотеза о форме]

Вердикт: **взять терминологию и структуру полей; EDI-обмен не строить** — для хакатона это только словарь и оправдание разделения «сообщение о факте» vs «сводка».

### 2.6 IICL и CEDEX — взять классификацию повреждений для формы осмотра

- **IICL-6** (Guide for Container Equipment Inspection, 6th edition, 2016) — критерии осмотра сухих контейнеров: определения и типы wear / damage / non-conforming repair; пороги ремонта (например, наружная вмятина крыши более 40 мм — ремонт, внутренняя более 4 мм в куб и т. п.); отдельный Repair Manual for Steel Freight Containers для методов ремонта. IICL сертифицирует инспекторов (exam bulletin 2026 перечисляет IICL-6 как базу экзамена: https://testing.iicl.org/education/documents/2026_DRY_VAN_Exam_Information_Bulletin.pdf). Источники: https://www.iicl.org/technical-documents/iso-cedex-codes-css-ecs ; обзор uskont: https://uskont.com/en/blog/cedex-damage-codes ; примеры порогов: https://hz-containers.com/en/glossary/iicl-6 и https://hz-containers.com/en/news/what-does-the-iicl-abbreviation-mean-for-a-shipping-container. [Стандарт ассоциации — IICL не ISO, но де-факто отраслевая база споров о повреждениях]
- **Важное разграничение, полезное для Kudabox:** IICL определяет **что требует ремонта** и **что такое естественный износ vs повреждение**, но **кто платит — определяет договор** аренды или перевозки. Источник: SCF «IICL Repair Criteria», https://scf.com.au/terms-and-conditions/iicl-repair-criteria («Responsibility for Repair of Damage, Wear and Non-Conforming Repair»; перечень типов повреждений: bends, breaks, cargo debris, contamination-hazardous, graffiti/labels, persistent odour, tape/glue, vandalism и т. д.). Для Kudabox это значит: поле осмотра может опираться на IICL-словарь, а правило «доля компании» остаётся из договора — что уже зафиксировано в web-app-audit.md. [Практика]
- **CEDEX (ISO 9897, 1997)** — стандарт кодов для обмена данными об операциях с оборудованием: коды компонентов (component), повреждений (damage), ремонтов (repair), мест (location). Регистрационный орган кодовых списков — **BIC**. Именно CEDEX делает так, что владелец, лессор, депо и ремонтник описывают одно повреждение одним кодом. Сообщение о смете ремонта в EDIFACT — **DESTIM** (damage/repair estimate; ISO 9897 указывает на DESTIM для отчётов о повреждениях). Источники: https://uskont.com/en/blog/cedex-damage-codes ; BIS IS 13731:2003 (индийский аналог ISO 9897, полный текст: https://law.resource.org/pub/in/bis/S13/is.13731.2003.pdf) — подтверждает: «codes are assigned to pieces of information … commonly used in transactions relating to freight containers», «many operators will not require use of all CEDEX codes». [Стандарт]
- Бесплатные списки CEDEX публикует IICL: https://www.iicl.org/technical-documents/iso-cedex-codes-css-ecs ; учебные разборы кодовых строк с примерами «от IICL»: https://boxvera.ai/cedex-codes. [Практика]

**Рекомендация для формы осмотра Kudabox:** [Гипотеза, опирающаяся на перечисленное]
1. Взять трёхчастную кодовую строку CEDEX `место-компонент-повреждение` как опциональную разметку поля «описание повреждения» — свободный текст остаётся обязательным.
2. Взять из IICL различение **износ / повреждение / некондиционный ремонт** как обязательный вердикт осмотра («Исправен», «Повреждён», «Ждёт ремонта») — оно уже соответствует переходам в web-app-audit.md.
3. Не переносить пороги замеров (мм, глубины) в форму телефона — это работа сертифицированного инспектора, а не сотрудника терминала с фото.
4. Словарь типов повреждений для выпадающего списка взять из перечня SCF/IICL (bends, breaks, holes, contamination, labels, odour, …) — он короткий и покрывает реальные случаи.

Вердикт: **взять классификацию; не внедрять DESTIM/CEDEX-обмен**.

---

## 3. Жизненный цикл контейнера у оператора оборудования

### 3.1 Цикл по отраслевым источникам

Собранная последовательность (номера шагов — порядок, не строгий стандарт):

1. **Постройка/закупка → постановка в парк.** Контейнер получает номер, размер/тип, грейд.
2. **Распределение по депо.** Оператор оборудования назначает контейнер конкретному депо; в DCSA Equipment Journey это процессы «Nominate depot and empty equipment» и генерация equipment release message в депо. [Стандарт — процессная модель]
3. **On-hire survey + выдача (gate-out).** Перед выдачей в аренду депо проводит on-hire осмотр: фото, состояние, существующие повреждения — это база для спора при возврате. Выдача фиксируется **EIR** (Equipment Interchange Receipt) — документом, который подписывают обе стороны в момент передачи: номер, дата/время, состояние, кто и кому передал. С этого момента идёт арендный счётчик (per diem). Источники: Krak Stack, «Release order, EIR, Gate-In & Gate-Out»: https://krak-stack.com/guides/release-order-eir-gate-in-gate-out (обновлено 27.10.2026); ContainerHub, «Container On-Hire Survey»: https://containerhub.ai/blog/what-is-container-on-hire-survey (01.08.2026; рекомендация хранить on-hire отчёт с фото метаданными весь срок аренды + 2 года); UIIA/IANA определение EIR и правила recorded images: https://uiia.intermodal.org/documents/uiia/mc-pkt.pdf (раздел D.2: EIR обязателен при interchange; фото хранятся 1 год; счёт за ремонт — в течение 165/120 дней). [Практика]
4. **Работа у арендатора: гружёный рейс, порожний перегон.** Контейнер у арендатора может быть гружёным в перевозке, порожним у грузоотправителя, в ожидании загрузки (CULO в DCSA).
5. **Возврат (gate-in) → off-hire survey.** Возврат в **согласованное депо** — не в любое. EIR на входе фиксирует состояние; off-hire survey сравнивает с on-hire базой; repair charges сверх порога DPP выставляются арендатору; только после приёмки состояния лессор выпускает **off-hire confirmation** и аренда закрывается. Возврат в неправильное место = аренда **продолжает начисляться** до доставки в согласованное депо (плюс репозиционные расходы). Источники: One Way Lease Guide: https://onewaylease.com/guides/one-way-lease («The depot performs an off-hire inspection against the IICL-6 standard… Once accepted, the lease closes»); Ocean Cargo glossary «Area Off Hire Lease»: https://oceancargo.co.uk/shipping-terms/area-off-hire-lease («Returning a container to an incorrect location … continued per diem rental charges until it reaches the specified off-hire point»); Silversea, «Container return and off-hire checklist»: https://silverseacontainers.com/en/equipment-interchange-receipt-container-pickup-return (15.10.2026) — и отдельно: **EIR ≠ survey** («Is an EIR the same as an on-hire or off-hire survey? No»). [Практика]
6. **M&R: смета → согласование → ремонт → приёмка.** Депо готовит damage/repair estimate (электронно — DESTIM по ISO 9897/CEDEX), владелец/лессор согласует, ремонт выполняется, приёмка подтверждает результат; только после приёмки контейнер возвращается в доступный парк. Источники: uskont (CEDEX/DESTIM): https://uskont.com/en/blog/cedex-damage-codes ; BIS IS 13731:2003; пилот Solvo с фото работ и расчётом после приёмки — https://www.rzd-partner.ru/arkhiv/kompaniya-solvo-avtomatizirovala-podachu-zayavok-na-remont-konteynerov-na-gruzovom-terminale-/ (уже в market-addendum.md). [Стандарт (ISO 9897) + Практика (Solvo)]
7. **Хранение в депо → репозиция.** Порожний контейнер ждёт следующего использования в депо; репозиция — перемещение туда, где он понадобится, чаще порожним. Академический контур репозиции: обзор Chalmers по стратегиям снижения empty container repositioning (внутренние депо, street-turns, лизинг, замена, складные контейнеры; стратегии по Braekers et al. 2011): https://odr.chalmers.se/server/api/core/bitstreams/49afccf2-9b9c-4717-9206-b3a813175806/content (07.06.2021); Port Economics, Management and Policy о роли депо в репозиции: https://porteconomicsmanagement.org/pemp/contents/part6/containers-and-ports/container-repositioning-empty-container-depot (адаптировано из Boile, Theofanis, Golias, Mittal 2006). [Практика — академические работы]
8. **Цикл повторяется; в конце — продажа/утилизация.** Утилизация старых и повреждённых входит в обязанности Equipment Control у линий (вакансия Evergreen: «dispose of aged/damaged containers»). [Практика]

### 3.2 Депо vs терминал — разные «часы»

| Критерий | Депо | Терминал |
|---|---|---|
| Основная функция | хранение, осмотр, M&R, выдача порожняка | перевалка судно↔поезд↔авто |
| Типовые контейнеры | почти исключительно порожние | полные (и порожние) |
| Время хранения | недели/месяцы | 3–5 дней |
| Работает по расписанию | грузовиков | судов |
| Считает за | yard time | quay time |
| Бесплатный период | длиннее, гибче | короткий, demurrage растёт быстро |

Источники: HZ Containers, «Difference between a depot, terminal and transshipment hub»: https://hz-containers.com/en/news/what-is-the-difference-between-a-depot-terminal-and-transshipment-hub-for-shipping-containers (09.10.2025) и «Port vs Terminal vs Depot»: https://hz-containers.com/en/news/the-difference-between-a-container-port-terminal-and-depot (29.05.2026); MG Atlantic, «Inland Container Depots: How They Work»: https://mg-atlantic.com/en/resources/inland-container-depots (без даты; «A terminal works to a vessel schedule and charges for quay time; a depot works to a truck schedule and charges for yard time»); Cargo Handling Group: https://cargohandling.fi/en/what-is-the-difference-between-a-container-depot-and-a-container-terminal (08.10.2026; «Depots are essentially equipment management centers»). [Практика; формулировки поставщиков/контент-агентств — согласованы между собой]

Для Kudabox: «терминал» в ТЗ оператора фактически обозначает любую из его площадок; путаницы нет, если в справочнике хранить тип площадки (терминал/депо/ремонтный подрядчик). [Гипотеза]

### 3.3 Подсчёт дней аренды в практике лессоров

- **On-hire = день gate-out (pick-up), off-hire = день gate-in (возврат).** Счётчик идёт от выдачи до возврата; бесплатные дни принадлежат **каждому контейнеру**, а не сделке в целом; сверх бесплатных дней — per diem; счёт обычно выставляется помесячно за стоящие на hire контейнеры, закрытие — по возврату. Источник: Krak Stack, «Free days and per diem in container leasing: how to count them»: https://krak-stack.com/guides/free-days-and-per-diem (обновлено 27.10.2026). [Практика]
- **Расхождение с демо-правилом Kudabox:** большинство лессоров **считают и день выдачи, и день возврата** («Most lessors count both the pickup day and the return day» — Krak Stack, там же). Демо-правило Kudabox (возврат завершает период и не оплачивается, пример 3–10 декабря = 5 платных дней) — **другое правило**, допустимое, если таков договор оператора, но его нельзя выдавать за отраслевую норму. Это надо явно сверить с договором (открытый вопрос №4 в operator-open-questions.md) и в демо пометить правило как «согласовано с оператором». [Практика о норме; Гипотеза о допустимости правила Kudabox]
- MRI Intermodal: счета генерируются из контракта и on-hire/off-hire информации, выставляются авансом или постоплатой; off-hire notice порождает off-hire confirmation, survey и repair authorisations. https://www.mriintermodal.com/solutions/tank-leasing-software. [Практика]
- UIIA (США): счёт за ремонт предъявляется в течение 165 дней (manned gate) / 120 дней (recorded images) после interchange; ремонт ≤ $50 не выставляется. https://uiia.intermodal.org/documents/uiia/mc-pkt.pdf; разбор: https://www.nextedge.consulting/logistics-and-supply-chain/equipment-interchange-receipt (13.11.2026). [Практика — североамериканский стандарт, не универсальный]

### 3.4 Четыре оси состояния: подтверждение индустриальными примерами

Оси Kudabox: **физическое место**, **гружёность**, **действующее назначение (перевозка/аренда)**, **техническое состояние**. Независимость осей подтверждается тем, что в индустриальных моделях каждая ось передаётся своим полем/документом, а не общим статусом:

- **DCSA:** каждое Equipment event несёт отдельные поля facility type + UN/LOCODE (место), **Empty Indicator** (гружёность) как REQUIRED-поле события, classifier planned/estimated/actual (план vs факт), и назначение живёт на уровне Shipment, а не Equipment. Место и гружёность в DCSA — независимые атрибуты одного события. [Стандарт] Источники: T&T Interface Standard 1.0, свойства Equipment event: https://safety4sea.com/wp-content/uploads/2020/01/DCSA-Interface-Standard-for-Track-and-Trace-1.0-2020_01.pdf ; Event Structure Definitions 2.2.
- **Navis N4 (терминальный TOS):** контейнер имеет статус визита ACTIVE/ADVISED/DEPARTED/RETIRED (состояние визита), отдельно EC/In time (время въезда), отдельно dwell, отдельно **«master container list» / On Hire Containers** — список контейнеров лессора, известный терминалу независимо от того, стоит ли контейнер в этом дворе. Т. е. терминальная система уже различает «в парке лессора на hire» и «физически в моём дворе». Источник: PNCT N4 User Guide, раздел 19 и глоссарий: https://www.pnct.net/content/pdf/PNCTN4%20User%20Guide.pdf (2017). [Практика — документация продукта]
- **Арендная практика:** контейнер, возвращённый в неправильный депо, остаётся **on-hire** (назначение активно) при известном месте и порожним — три оси имеют значения, не сводимые к одному статусу. Возврат, но **не принятый** (off-hire не подтверждён) — тоже отдельно. Источники: oceancargo.co.uk (см. 3.1, шаг 5); Silversea («Do not assume that a gate-in receipt alone confirms the end of hire or final acceptance of condition»). [Практика]
- **Осмотр:** контейнер может стоять на известном терминале, быть порожним, свободным от перевозки — и всё же недоступен из-за незакрытого осмотра («Ждёт осмотра» в ../product/concept.md). IICL-словарь описывает состояние независимо от всего остального. [Практика о существовании критериев; маппинг на сводку Kudabox — Гипотеза]

Примеры одновременных разных значений четырёх осей (иллюстративные; собраны из приведённых источников): [Гипотеза — конкретные комбинации собраны нами, каждая опора — перечисленные источники]

| № | Место | Гружёность | Назначение | Состояние | Опора |
|---|---|---|---|---|---|
| 1 | Терминал (POTE) | Порожний | Назначен под вывоз (planned GTOT) | Исправен | DCSA planned/actual + GTOT; назначение в Shipment-уровне |
| 2 | Терминал | Гружёный | Прибыл, груз не выпущен (GTIN actual, hold) | Исправен | DCSA GTIN + HOLD; cargo release — Shipment Journey |
| 3 | Депо (DEPO) | Порожний | Возврат от арендатора, off-hire не подтверждён — аренда ещё активна | Повреждён, ждёт осмотра | oceancargo (per diem до off-hire), Silversea (EIR ≠ off-hire) |
| 4 | Неизвестно (в пути к подрядчику) | Порожний | Ремонт активен | В ремонте | Правило Kudabox «ремонт вне терминала требует подтверждения места» (web-app-audit.md §4) + практика Steiza |
| 5 | Депо | Порожний | Свободен | На сверке грейда после ремонта («update of equipment grade» DCSA) | Industry Blueprint 2.4 |

**Вывод:** разделение четырёх независимых осей **подтверждается** — и моделью событий DCSA, и терминальными системами, и арендной практикой. Для сводки Kudabox это означает, что «используется» и «простаивает» обязаны вычисляться конъюнкцией условий по всем осям (как и записано в ../product/concept.md), а не храниться как один статус. [Подтверждённая практика + Гипотеза о вычислении сводки — уже зафиксировано в проектных документах]

---

## 4. Сводная таблица источников

| # | Источник | Тип | Дата | Что подтверждает | Ограничения достоверности |
|---|---|---|---|---|---|
| 1 | Gartner Peer Insights, TMS | Аналитик (определение рынка) | обновл. 04.2026 | Определение TMS | Универсальное определение, без контейнерной специфики |
| 2 | G2 Glossary TMS/WMS | Платформа отзывов | б/д | TMS vs WMS границы | Контент для SEO, но определение консервативно |
| 3 | TechTarget TMS, WMS | Редакционное определение | 03.2024 | Определения и роли ERP/WMS/TMS | |
| 4 | Portwise Consultancy | Консультант портов | б/д | TOS = real-time исполнение терминала | Маркетинговый блог |
| 5 | WHIZTEC Glossary (TOS, CODECO) | Поставщик ПО депо | б/д | Определения TOS, CODECO, depot software | Интерес вендора; согласовано с другими источниками |
| 6 | C3 Solutions blog | Поставщик ПО | б/д | Depot management ≠ TOS/yard | |
| 7 | RBS TOPS glossary | Поставщик TOS | б/д | EC как функция терминала | Узкое употребление термина |
| 8 | Solverminds EMS | Поставщик ПО линий | б/д | EMS = трекинг + lease/per diem биллинг + M&R | Маркетинг; состав модулей не проверяем |
| 9 | ONE / Evergreen / Yang Ming вакансии EC | Работодатели | 2025–2026 | Состав функций Equipment Control у линий | Вакансия — желаемое, не факт системы |
| 10 | MRI Intermodal | Поставщик tank leasing ПО | б/д | On/off-hire, документы off-hire, счёт из контракта | Цистерны, не сухие контейнеры |
| 11 | Commeris | Поставщик ERP-модуля | б/д | Leasing management как класс | Маркетинг |
| 12 | Market research отчёты (marketintelo, growthmarketreports и др.) | SEO-агентства отчётов | 2025–2026 | Существуют сегментации рынка TOS | Цифры расходятся в ~10 раз; методология непрозрачна; не использовать |
| 13 | BIC bic-code.org (bic-codes, identification-number, check-digit, api, locodes) | Регистрирующий орган | тарифы 01.2026 | Реестр owner codes с 1970, 3149 владельцев/127 стран, API, facility codes | Полный текст ISO 6346 платный |
| 14 | NMFTA Help Center | Отраслевая ассоциация | 08.10.2026 | Структура номера, категории U/J/Z | |
| 15 | GainingDocx / One Way Lease / CargoMath / pier2pier | Отраслевые гайды | 2024–2026 | Алгоритм контрольной цифры, случай 10→0, рекомендация не выделять такие серии | Не первоисточник стандарта; согласованы между собой |
| 16 | edolines KB | Перевозчик | б/д | Практический смысл категории U, ловушки валидации | |
| 17 | GDV Container Handbook | Страховая ассоциация | б/д | Коды размера/типа | Справочник по ISO 6346 |
| 18 | contsize.com / logistivo.com | Независимые справочники префиксов | 09–10.2026 | Префиксы лессоров, проверка по BIC | Коммерческие партнёрские страницы; таблицы проверены по BIC указанными датами |
| 19 | Blue Water Facts accuracy | Независимый проект | 07.2026 | Ненадёжность сторонних реестров префиксов (57 двойных приписок) | Аудит одного проекта; сам вывод честно ограничен его выборкой |
| 20 | DCSA Event Naming Convention 1.0 / Event Structure 2.1–2.2 | Стандарт | 2020–2021 | Классификатор planned/estimated/actual; типы Equipment events; facility types | |
| 21 | DCSA Information Model 2.0 / 3.4 / 2024.Q1 | Стандарт | 2020–2024 | Описания GTIN, DEPO/POTE/INTE/COYA, поля события | |
| 22 | DCSA Industry Blueprint / Equipment Journey | Стандарт | 2021–тек. | Процессы nominate depot, assign drop-off, return, monitor, update of grade | Процессная модель, не требование к софту |
| 23 | Tradlinx blog | Логистический провайдер | б/д | Доступное изложение T&T 2.2 с таблицей кодов | Блог |
| 24 | UNECE Recommendation 16 Rev. 4 / unece.org/unlocode | Межправ. стандарт | 10.2020 / 05.2026 | LOCODE = область, не терминал; функция 6 = container depot | |
| 25 | SMDG TCL + слайды #78/#79 | Отраслевая группа | 2024–2025 | Terminal codes как child codes UN/LOCODE; примеры LOC-сегментов | |
| 26 | EMSA SSN LOCODE Guidelines | Регулятор ЕС | 02.2026 | Практика применения LOCODE и subsidiary locations | Специфика ЕС |
| 27 | UN/EDIFACT CODECO (D95B, D01B) via Stylus Studio | Стандарт (копии спецификаций) | директории 1995–2001 | Определение CODECO, отправители, «изменение статуса без движения» | Стороннее зеркало UN/EDIFACT |
| 28 | SMDG MIGs (container messages) | Отраслевая группа | D.00B, рек. версии | COARRI/COPRAR/COPARN/CODECO версии | |
| 29 | ECOM Specialist CODECO | EDI-интегратор | б/д | Практический сценарий CODECO (повреждение при gate-in) | |
| 30 | IICL (exam bulletin, ISO/CEDEX page) | Отраслевая ассоциация | 2016 (IICL-6), bulletin 2026 | IICL-6 как база инспекций; бесплатные списки CEDEX | Полные тексты IICL-6 платные |
| 31 | SCF IICL Repair Criteria | Лессор/оператор | б/д | Wear vs damage; перечень типов повреждений; платёж определяет договор | Австралийский оператор, адаптация IICL |
| 32 | uskont CEDEX blog / BIS IS 13731:2003 / boxvera.ai | Стандарт и разборы | 1997 (ISO 9897) / 2003 / б/д | CEDEX коды, DESTIM, регистрация кодов в BIC | ISO 9897 устарел (1997), ведётся новая редакция |
| 33 | Krak Stack guides (EIR, per diem) | Сервис депо-тарифов | 27.10.2026 | On/off-hire даты, оба крайних дня в счёте, EIR как основа споров | Поставщик услуг; практика, не стандарт |
| 34 | One Way Lease guide | Продавец аренды | б/д | On-hire EIR → free days → per diem → off-hire; IICL-6 при off-hire | Маркетинг, но согласован с 33 и 31 |
| 35 | oceancargo.co.uk (Area Off Hire Lease) | Фрахтовый глоссарий | б/д | Аренда продолжается до возврата в согласованное место | Контент-сайт |
| 36 | Silversea EIR checklist | Контейнерный оператор | 15.10.2026 | EIR ≠ survey; чек-лист возврата | |
| 37 | ContainerHub blog | Вендор инспекций | 01.08.2026 | On-hire survey, хранение фото-базы, окно споров 30–90 дней | Маркетинг вендора |
| 38 | UIIA/IANA MC Packet + Nextedge разбор | Ассоциация + консалтинг | 2021 / 13.11.2026 | EIR обязателен, фото 1 год, сроки предъявления ремонта | Североамериканская практика |
| 39 | PNCT N4 User Guide | Терминал (Navis N4) | 2017 | On-hire master list, dwell, статусы визита | Старая версия продукта |
| 40 | HZ Containers (depot/terminal/hub) | Дилер контейнеров | 2025–2026 | Депо vs терминал: функции, сроки, типы контейнеров | Контент-сайт дилера |
| 41 | MG Atlantic (ICD) | Дилер/арендатор | б/д | «Terminal — vessel schedule, depot — truck schedule» | |
| 42 | Cargo Handling Group | Консалтинг | 08.10.2026 | «Depots are essentially equipment management centers» | |
| 43 | Chalmers thesis (ECR strategies) / Porteconomicsmanagement | Академия | 2021 / 2020 | Репозиция порожняка, роль депо, стратегии (Braekers et al. 2011) | Теоретические модели |
| 44 | Steiza (integrations, EDI CODECO) | Российский поставщик | б/д | CODECO в российском контуре | Уже разобрано в market-addendum.md |
| 45 | Solvo.TOS | Российский поставщик TOS | б/д | EDIFACT-обмен у российских терминалов | Уже разобрано в market-addendum.md |

Что поиском **не найдено**: единой авторитетной таксономии классов систем (см. 1.1); независимой статистики использования CODECO в РФ; открытого полного текста ISO 6346:2022 и IICL-6 (оба платные — для хакатона достаточно вторичных разборов, отмеченных выше); стандартизованного маппинга арендных/ремонтных событий на коды DCSA (его не существует — это область Kudabox).

---

## 5. Что это меняет в ближайших задачах Kudabox

1. **Валидатор реестра:** явно обработать случай «остаток 10 → контрольная цифра 0» и добавить тест; owner code — мягкая проверка по BIC (предупреждение, не отказ). [Гипотеза о приоритете, опора — п. 2.1, 2.2]
2. **Форма осмотра:** три поля — вердикт (износ/повреждение/некондиционный ремонт — по словарю IICL), тип повреждения (короткий список SCF/IICL), опциональный CEDEX-код. [Гипотеза, опора — п. 2.6]
3. **Журнал событий:** дать событиям имена, совместимые с DCSA-кодами (gate-in/gate-out/pick/drop/insp) и хранить признак planned/actual — обмен с терминалом в будущем ляжет на те же поля. [Гипотеза, опора — п. 2.3]
4. **Справочник площадок:** название + тип (терминал/депо/подрядчик) + опциональные unlocode/facility_code; LOCODE не обязателен и не валидируется. [Гипотеза, опора — п. 2.4]
5. **Правило дней аренды:** пометить демо-правило «день возврата не оплачивается» как соглашение с оператором, а не отраслевую норму; в индустрии чаще считают оба крайних дня. [Практика + Гипотеза, опора — п. 3.3]
6. **Формулировка класса для показа:** «Equipment/Fleet Management для оператора парка с арендным расчётом и контуром осмотров» — и явно сказать, чем это не TOS/TMS/WMS. [Гипотеза, опора — п. 1.3]
