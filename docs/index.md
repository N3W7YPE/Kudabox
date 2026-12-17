# Kudabox — индекс документации

Навигационный указатель актуальных документов проекта. Создан 14.12.2026.

## Исследовательская база и дизайн

| Путь | Содержание |
|---|---|
| `docs/research/synthesis-findings.md` | Перекрёстный синтез пяти исследований + выбор концепции |
| `docs/research/domain-and-standards.md` | Классы систем, стандарты, жизненный цикл контейнера |
| `docs/research/market-addendum.md` | Конкуренты: RBS TOPS, Navis, GoFreight, LogPark, Krak Stack и др. |
| `docs/research/tech-stack-go.md` | Сравнение технических решений для Go (основание ADR-0002) |
| `docs/research/ux-user-evidence.md` | Свидетельства пользователей и UX-матрица |
| `docs/research/ui-ux-visual-benchmark.md` | Визуальный и UX-бенчмарк, антислоп-чеклист, WPA (черновик для обсуждения) |
| `docs/research/ui-ux-audit-and-directions.md` | Аудит текущего UI/UX, три направления редизайна, контракты и handoff (черновик для обсуждения) |
| `docs/research/ai-market-landscape.md` | ИИ в контейнерной логистике, российском B2B и 1С; Bitrix24 CoPilot/Марта, спрос, 152-ФЗ (черновик для обсуждения) |
| `docs/research/ai-opportunities-kudabox.md` | Карта ИИ-возможностей Kudabox: боли ролей, 10 кандидатов, guardrails, шорт-лист (черновик для обсуждения) |
| `docs/research/1c-fresh-and-accounting.md` | 1С:Фреш, OData, заглушка (с примерами), договорные правила аренды |
| `docs/research/operator-open-questions.md` | Открытые вопросы к оператору и порядок сверки (пробный запуск) |
| `docs/decisions/ADR-0001…0004` | Концепция, стек, журнал+проекция, настраиваемые правила |
| `docs/product/concept.md` | Утверждённая концепция (гибрид A + очередь исключений) |
| `docs/product/mvp-scope.md` | Границы объёма: 5 ярусов, срок ~3 дня |
| `docs/product/ui-ux-ai-nomination-brief.md` | Сводка UI/UX + ИИ + попадание под номинации; открытые решения для команды (черновик для обсуждения) |
| `docs/product/ui-ux-response.md` | Ответ-мозгоштурм на исследование `1a5f9b7`: что сохранить, что оспорить, контрактный пайплайн срезов (черновик для обсуждения) |
| `docs/domain/domain-model.md` | Сущности, типы событий, инварианты, процессы, матрица переходов |
| `docs/architecture/architecture.md` | Архитектура, структура репозитория, механизмы |
| `docs/development/roadmap.md` | Дорожная карта на 3 дня |
| `docs/development/development-workflow.md` | Ссылки на командный процесс, план MVP и график на три дня |
| `docs/development/main-stabilization.md` | Базовая проверка `main` после этапа 1 (снимок `2492d3e`, актуализация после T9), demo-вход и ограничения перед этапом 2 |
| `docs/superpowers/specs/2026-12-14-kudabox-mvp-design.md` | Сводная спецификация |
| `docs/superpowers/specs/2026-12-17-kudabox-improvement-design.md` | Дизайн программы доработки: загруженный дизайн-пример и токены, M1–M4, PWA-каркас, деньги, read-only ИИ-объяснение «Что важно» и опциональный скан номера контейнера (NL-фильтр исключён) |
| `docs/superpowers/plans/2026-12-14-kudabox-mvp.md` | План реализации (16 задач, TDD, контракты ревью) |
| `docs/superpowers/plans/2026-12-17-kudabox-improvement-plan.md` | План доработки для Ильи: UI/UX по дизайн-примеру, PWA-каркас, деньги, read-only ИИ-объяснение «Что важно», опциональный скан номера, приёмка и документация (20 задач; Анна не участвует; задачи 19–20 опциональны) |
| `DONE_REVIEW.md` (корень) | Внешнее архитектурное ревью: 16 находок R-01..R-16, принятые контракты |

## Рабочие документы хакатона

| Путь | Содержание |
|---|---|
| `docs/web-app-audit.md` | Приёмочная таблица §1 (Definition of Done), правила согласованности §4 |
| `docs/three-day-tasks.md` | KD-задачи первого сквозного прохода |
| `docs/team-workflow.md` | Зоны А/Б/В, контракты первого часа, порядок работы с агентами |

Удалены как дубли (14.12.2026, по решению владельца): `concept-roadmap.md` (поглощён `product/concept.md`, доменом и архитектурой; примеры заглушки перенесены в `research/1c-fresh-and-accounting.md`), `competitor-analysis.md` (заменён `research/market-addendum.md` + синтез), `research-brief.md` (вопросы оператору перенесены в `research/operator-open-questions.md`, выводы — в синтез).

## Внимание для AI-сессий

Активный рабочий поток — [Kudabox MVP](workstreams/mvp.md). В нём указаны порядок задач, их состояние и условия приёмки. Порядок запуска и восстановления описан в [`AGENTS.md`](../AGENTS.md), обязанности оркестратора — в [`orchestrator.md`](../orchestrator.md).

Инженерные правила и справочники — в `docs/engineering/` (процессные политики `policy/`, Go-руководство `go-style/`, правила реализации `DESIGN_GUIDELINES.md`). Бывший `docs/research-material/` удалён; его состав описан в `docs/engineering/README.md`.
