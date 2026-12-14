# Kudabox — стиль проектных текстов и кода

> **Адаптация к Kudabox (15.12.2026):** этот документ перенесён из проекта korobochka как инженерная политика. Применяется к Kudabox; упоминания другого проекта (ExerciseRun, OpenStack, `docs/references/`, три архитектурных файла) заменены ссылками на актуальные документы Kudabox: `docs/index.md`, `docs/decisions/`, `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, `docs/research/`.


Этот документ содержит только локальные правила проекта Kudabox поверх vendored Google Go guidelines:

- `docs/guidelines/google-go/guide.md`
- `docs/guidelines/google-go/decisions.md`
- `docs/guidelines/google-go/best-practices.md`

Общие правила Go не дублируются здесь. Если локальное правило явно отличается от Google Go guidance, для Kudabox применяется локальное правило.

## 1. Identifiers and machine-readable data

Programmatic identifiers должны быть на английском языке. Это относится к Go identifiers, package names, configuration keys, structured log fields, event names, protocol/API fields, enum/status values, metric names и machine-readable error codes.

Примеры:

```text
event=persona_login
result=success
request_id=...
```

Machine-readable contracts должны оставаться стабильными и не зависеть от локализации human-facing text.

## 2. Source comments and Go documentation

Комментарии в project-authored source code по умолчанию пиши на русском языке. Имена identifiers внутри комментариев не переводи.

Содержание и placement комментариев должны следовать vendored Google Go guidance: комментарий объясняет intent, rationale, invariant, constraint, security assumption, lifecycle, ownership или non-obvious behavior, а не пересказывает очевидный код.

Русский язык не отменяет Go documentation conventions. Exported declaration и package comments должны сохранять требуемую Go форму и начинаться с имени declaration или `Package <name>` соответственно.

Пример:

```go
// Config хранит параметры запуска симулятора.
type Config struct {
    // ...
}

// Package simulator реализует выполнение штатной офисной активности.
package simulator
```

## 3. Error text

Внутренние технические ошибки программы по умолчанию пиши на английском языке.

```go
return fmt.Errorf("load config %q: %w", path, err)
```

Это относится к wrapped errors, internal diagnostics, developer-facing failures, structured logs и library/internal package boundaries.

## 4. Human-facing CLI text

Human-facing CLI text может быть на русском языке.

```text
Конфигурация корректна.
Симулятор остановлен.
Не удалось загрузить сценарий.
```

Machine-readable mode должен использовать стабильные английские identifiers и не зависеть от локализованного текста.

## 5. TODO and BUG

Используй стандартные markers `TODO:` и `BUG:`. Пояснение после marker может быть на русском языке.

```go
// TODO: Убрать fallback после перехода всех сценариев на новый формат.
```

## 6. Project-authored text characters

В project-authored source comments, documentation, CLI/log messages, test descriptions и commit-adjacent generated text предпочитай обычные символы, доступные с русской или английской раскладки, и ASCII punctuation.

Предпочитай:

```text
-
--
->
<-
...
"text"
[PASS]
[FAIL]
[BLOCKED]
[NOT RUN]
```

Не используй декоративный Unicode только ради оформления: em/en dash, Unicode arrows, smart quotes, angle quotes, single-character ellipsis, decorative bullets, checkmark/cross symbols, box-drawing characters, emoji или non-breaking spaces.

Не изменяй Unicode, если он семантически необходим во входных данных, external protocol, upstream name, user-provided text, test case, fixture или данных, которые система обязана сохранить без изменений.

## 7. Local style decisions

При новом style вопросе сначала проверь vendored Google Go guidelines. Добавляй сюда только повторяемое Kudabox-specific правило, а не решение для единичной локальной ситуации. Изменение style policy не должно скрыто менять architecture.
