# Спецификация разработки ReviewLoop v1

Статус — проект спецификации для реализации и ревью. Дата — 18 ноября 2026 года.

[Дополнение к контрактам ревью, памяти и eval](docs/evidence-review.md) определяет обязательное покрытие и проверку ссылок, условия воспроизведения, границы использования истории и режим сравнения моделей.

## Цель и принятые решения

Создать локальный инструмент, который получает задачу и репозиторий, составляет план, проверяет его четырьмя независимыми ревью, реализует изменение, выполняет проверки и доводит собственный MR до подтверждённой готовности. Пользователь видит состояние, доказательства, расходы и причины остановок через CLI и браузер.

Основание — [исходный архитектурный план](ARCHITECTURE-plan.md). Текущая реализация описана в [ARCHITECTURE.md](ARCHITECTURE.md). Эта спецификация уточняет контракты новой реализации. При изменении продуктового объёма сначала согласуются и обновляются соответствующие документы.

- Go-версия создаётся с чистого листа с собственными форматами и командами. Обратная совместимость, импорт и продолжение Python-runs исключены по решению пользователя.
- Первая версия работает на macOS и Linux, с одним пользователем и несколькими задачами на локальной машине.
- Команды проектов и тесты выполняются на хосте в отдельных рабочих копиях с правами пользователя. Проекты и команды считаются доверенными.
- Поддерживаются `codex` через Codex CLI и `openai` через HTTP. Локальная модель подключается через OpenAI-compatible endpoint адаптера `openai`.
- Первая версия включает одиночный цикл, восстановление, GitLab, batch и dashboard. Первый поставляемый срез проходит одиночный цикл до `verified_local`.
- Container runtime — следующий этап. Контракт исполнителя предусматривает его добавление.

Полный профиль, названия операций, начальные лимиты и роли ниже являются предложенными техническими решениями этой спецификации. Конкретные модели выбирает пользователь. Примеры задают контракт будущей реализации, их команды и файлы создаются при разработке.

## Карта возможностей

Модули развивают ответственность, принятую в архитектуре. Идентификаторы используются в требованиях и приёмке.

| ID | Ответственность | Зависимости | Спецификация |
|---|---|---|---|
| `process` | Исполнение на хосте, вывод, отмена и принадлежность процессов | — | [SPEC-process.md](SPEC-process.md) |
| `store` | Состояние, артефакты, события и транзакции | — | [SPEC-store.md](SPEC-store.md) |
| `workspace` | Рабочая копия, снимки, входы и проверки проекта | `process` | [SPEC-workspace.md](SPEC-workspace.md) |
| `provider` | Codex, OpenAI, локальные endpoint и инструменты моделей | `process`, `workspace` | [SPEC-provider.md](SPEC-provider.md) |
| `publication` | Проверяемые операции GitLab и CI | `store`, `workspace`, `process` | [SPEC-publication.md](SPEC-publication.md) |
| `run` | Переходы, ревью, budgets, gates и восстановление цикла | `store`, `workspace`, `provider`, `publication` | [SPEC-run.md](SPEC-run.md) |
| `batch` | Очередь и допуск к исполнению | `store`, `run` | [SPEC-batch.md](SPEC-batch.md) |
| `control` | Общие операции управления через CLI и HTTP | `store`, `run`, `batch` | Этот документ |
| `dashboard` | Интерфейс, граф и поток обновлений | `control` | [SPEC-dashboard.md](SPEC-dashboard.md) |

Общие DTO, перечисления и идентификаторы принадлежат `internal/contract`. Этот пакет содержит типы контрактов и используется модулями без обратных импортов. Чистые правила переходов принадлежат `run`.

## Объём v1

Обязательны готовая задача в UTF-8 Markdown, профиль JSON, замороженные входы, отдельная рабочая копия, план, четыре ревью плана, автор, обязательные проверки, четыре ревью кода, арбитраж, ограниченные исправления, ручные управляющие действия, восстановление и доказательства результата.

Публикация включается пользователем при старте либо отдельной командой после локальной готовности. Batch и dashboard используют те же операции движка. Локальные модели доступны любой роли при соответствии её требованиям.

Пользовательское одобрение плана включается настройкой профиля. Публикация задачи в Jira, автоматический merge, deployment, поддержка других протоколов провайдеров, Python-совместимость и контейнерный исполнитель находятся за пределами v1.

Навигация по репозиторию включает перечень отслеживаемых файлов, правила и поиск. Семантическая индексация всего репозитория и интеграция SWE Helper рассматриваются отдельным развитием. Лёгкие ревью и автоматическое переключение на сильные модели также требуют отдельной спецификации. В v1 состав четырёх ревью и выбранные модели фиксированы профилем.

## Общие сущности

| Сущность | Обязательные данные |
|---|---|
| Run | UUID, key, source, base SHA, candidate SHA, phase, status, revision, input version, profile version, budgets, timestamps |
| Job | UUID, run ID, kind, role, round/cycle ID, input version, status, current attempt ID |
| Attempt | UUID, job ID, connection/model, request digest, status, deadline, execution identity, usage, error, artifact IDs |
| Artifact | UUID, run/job/attempt IDs, kind, относительный путь, SHA-256, размер |
| Finding | UUID, review target, reviewer, title, severity, location, scenario, evidence, impact, suggested fix |
| Decision | Finding ID, verdict, evidence, adjudication target и artifact ID |
| Gate | Kind, exact target, supporting result IDs и время принятия |
| Control | UUID операции, run/batch ID, expected revision, действие, payload, причина и результат |
| Event | Глобальный возрастающий sequence, scope ID, revision, type, payload и UTC-время |

Статусы Run — `queued`, `running`, `attention_required`, `interrupted`, `verified_local`, `delivered`, `already_fixed`, `cancelled`, `failed`. Успешный локальный результат и подтверждённая публикация различаются.

Статусы Job и Attempt — `pending`, `running`, `succeeded`, `failed`, `interrupted`, `cancelled`. При неизвестном исходе Attempt хранит `outcome_unknown=true` и известные факты. История попыток сохраняется.

Phase принимает значения `prepare`, `plan`, `plan_review`, `implement`, `checks`, `code_review`, `publish`, `await_ci`, `verify_delivery`. Дополнительная работа, например диагностика, хранится как Job с точкой продолжения текущего этапа.

`revision` Run увеличивается при значимом для управления изменении агрегата. Progress и heartbeat работ имеют собственные события и сохраняют управляющую revision Run. `input_version` идентифицирует содержательные входы. Изменение управляющей revision само по себе сохраняет применимость доказательств с тем же target.

## Вход задачи и полный профиль

Задача — непустой UTF-8 Markdown-файл. `key` — пользовательская метка длиной до 80 символов. В путях хранения используется UUID запуска. `repo`, `task` и `profile` разрешаются в абсолютные пути до создания Run. Git ref `base` разрешается в полный SHA один раз.

Схема профиля имеет `schema_version=1`. Неизвестные поля отклоняются с путём до поля. Подключения задаются отдельно от назначения моделей ролям. Лимит параллельности принадлежит подключению.

Ниже приведён полный пример для одиночного локального цикла через Codex. `MODEL_ID` заменяется доступной пользователю моделью. Команда проверки заменяется на реальную команду проекта.

```json
{
  "schema_version": 1,
  "connections": {
    "codex-main": {
      "provider": "codex",
      "binary": "codex",
      "max_concurrency": 2
    }
  },
  "models": {
    "planner": {"connection": "codex-main", "model": "MODEL_ID"},
    "author": {"connection": "codex-main", "model": "MODEL_ID"},
    "adjudicator": {"connection": "codex-main", "model": "MODEL_ID"},
    "diagnostician": {"connection": "codex-main", "model": "MODEL_ID"},
    "review_correctness": {"connection": "codex-main", "model": "MODEL_ID"},
    "review_compatibility": {"connection": "codex-main", "model": "MODEL_ID"},
    "review_minimalism": {"connection": "codex-main", "model": "MODEL_ID"},
    "review_consistency": {"connection": "codex-main", "model": "MODEL_ID"}
  },
  "execution": {"mode": "host", "env": {}, "secret_env": {}},
  "checks": {
    "setup": [],
    "before": [],
    "required": [
      {"id": "unit", "argv": ["go", "test", "./..."], "skip_patterns": []}
    ],
    "after": []
  },
  "limits": {
    "plan_rounds": 3,
    "code_rounds": 3,
    "check_cycles": 3,
    "provider_attempts_per_job": 3,
    "api_turns_per_attempt": 32,
    "tool_calls_per_attempt": 100
  },
  "timeouts": {
    "model_seconds": 900,
    "check_seconds": 900,
    "tool_seconds": 120,
    "ci_wait_seconds": 3600
  },
  "human_validate_plan": false,
  "commit_policy": {},
  "context_files": []
}
```

Все восемь ролей обязательны. Положительные лимиты и сроки проверяются до запуска. Для подключений HTTP обязательны `provider`, `base_url`, `api`, `max_concurrency` и при необходимости `auth_env`. Поддерживаемые протоколы и примеры определены в [SPEC-provider.md](SPEC-provider.md).

`checks.required` содержит минимум одну команду. Каждый элемент списков проверок имеет уникальный в пределах списка `id` и непустой `argv`. `skip_patterns` применим к required-проверке. `commit_policy` допускает `require_key`, `subject_pattern`, `forbidden_patterns`. Пустой объект использует соглашения проекта без дополнительных регулярных выражений.

Для публикации добавляется объект `gitlab` с `base_url`, `project_id`, `auth_env`, `target_branch`, `required_jobs`, `pipeline_kind` и `target_policy`. Его контракт определён в [SPEC-publication.md](SPEC-publication.md). Для локального цикла этот объект необязателен. `context_files` содержит явно переданные файлы, которые замораживаются вместе с задачей.

Настройки лимитов и сроков отделяются от содержательного контракта. Учётные данные читаются из окружения контроллера по ссылке `auth_env` и привязаны к подключению. Изменение значения секрета применяется при перезапуске контроллера. Передача секретов дочерним работам определяется соответствующим адаптером.

`execution.env` содержит обычные переменные сборки и окружения. `execution.secret_env` сопоставляет имя переменной дочерней команды с названием переменной окружения контроллера. В профиль сохраняются ссылки, значения разрешаются перед запуском разрешённой команды. Переменные credentials в обычном env отклоняются с указанием механизма secret_env. Все значения проверяются на NUL. Ссылки на секреты и ревизия окружения участвуют в проверке применимости результатов.

## CLI и операции управления

Команды ниже являются обязательным интерфейсом v1. Глобальные флаги `--data-dir` и `--json` доступны всем командам.

```sh
reviewloop serve --data-dir /absolute/data --listen 127.0.0.1:8787
reviewloop doctor --profile /absolute/profile.json
reviewloop run start --repo /absolute/repo --base main --key DEMO-1 --task /absolute/task.md --profile /absolute/profile.json
reviewloop run start --repo /absolute/repo --base main --key DEMO-2 --task /absolute/task.md --profile /absolute/profile.json --publish
reviewloop run status RUN_ID --json
reviewloop run refresh RUN_ID --remote
reviewloop run revalidate RUN_ID
reviewloop run re-review RUN_ID
reviewloop run metrics RUN_ID
reviewloop run list --json
reviewloop run events RUN_ID --after 0 --follow
reviewloop run resume RUN_ID --reason "Причина устранена"
reviewloop run cancel RUN_ID --reason "Остановить работу"
reviewloop run answer RUN_ID --file /absolute/clarification.md
reviewloop run approve-plan RUN_ID --plan-version PLAN_VERSION
reviewloop run extend RUN_ID --budget code_rounds --add 2
reviewloop run extend RUN_ID --budget provider_attempts --job-id JOB_ID --add 1
reviewloop run publish RUN_ID
reviewloop batch start --manifest /absolute/batch.json
reviewloop batch status BATCH_ID --json
reviewloop batch pause BATCH_ID
reviewloop batch resume BATCH_ID
reviewloop dashboard
```

`start` возвращает идентификатор и исходную revision после сохранения Run. CLI при необходимости запускает фоновый контроллер и подключается через Unix-сокет. Одновременные старты согласуются блокировкой. `serve` работает до явного завершения. `dashboard` открывает URL действующего контроллера.

`run start` поддерживает необязательный `--branch`, при его отсутствии действует правило workspace. Canonical CreateRun содержит `operation_id`, `key`, `repo`, `base`, `task_text`, `task_source_label`, полный объект `profile`, `publish` и необязательный `branch`. CLI читает переданные файлы и передаёт их содержимое с абсолютными путями context_files. HTTP принимает тот же CreateRun. При создании batch пути manifest разрешаются контроллером и содержимое фиксируется до постановки задач.

Остановка CLI после принятия команды сохраняет фоновую работу. `cancel` относится к выбранному Run, сохраняет его результаты и позволяет явное продолжение после проверки исполнителей. `resume` сохраняет расход бюджета. При исчерпанном лимите возвращается допустимое действие `extend`. `approve-plan` применим только к ожидающему одобрению точной версии. `answer` создаёт новую версию задачи с историей и пересчитывает затронутые gates.

При создании Run поле `review_mode` задаёт `strict` или `standard`. По умолчанию используется `strict`. Действие `set_review_mode` принимает `params.review_mode` до завершения ревью и сохраняется в истории. Старые Run без поля продолжают использовать стандартный режим до явного переключения.

Params действий заданы явно. `resume` и `cancel` принимают `reason`, `answer` — `text` и `source_label`, `approve_plan` — `plan_version`. `publish`, `refresh_remote`, `revalidate` и `re_review` используют пустой params. Действие `refresh_remote` только читает GitLab. Действия `revalidate` и `re_review` продолжают цикл с проверок и ревью кода соответственно. Действие `extend` принимает одну прибавку либо список `extensions`. Параметр `reason` необязателен. Каждая прибавка задаёт `budget` и `add` от 1 до 1000. Бюджеты `plan_rounds`, `code_rounds`, `check_cycles` относятся к Run. Для `provider_attempts` требуется `job_id`. Список должен включать бюджет, вызвавший остановку. Каждый бюджет запуска и лимит отдельной работы можно указать один раз. Все прибавки и постановка в очередь сохраняются в одной транзакции. Лимиты turns/tools относятся к отдельной попытке. После answer, approve_plan или extend Run ставится в очередь, если остальные условия продолжения соблюдены. Обычный resume оставляет содержательные blockers для соответствующего управляющего действия.

Во время await_ci отмена Run завершает локальное наблюдение и работы контроллера. Уже созданный GitLab pipeline сохраняет собственный жизненный цикл и остаётся доступен по сохранённой ссылке.

Каждая изменяющая команда получает UUID операции. CLI создаёт его один раз для сетевого повтора. Общие флаги `--request-id` и `--expected-revision` позволяют передать их явно. Если revision опущена, клиент получает актуальную перед отправкой. Конфликт возвращается пользователю вместе с текущим состоянием.

Результат операции содержит `operation_id`, `accepted`, `run_id` или `batch_id`, `revision` и снимок либо структурированную ошибку. Для стартов одинаковый UUID с тем же payload возвращает прежний результат. Повтор UUID с другим payload отклоняется.

JSON ошибки содержит `code`, `message`, `retryable`, `details` и `operation_id` при наличии. Базовые коды — `invalid_input`, `revision_conflict`, `invalid_transition`, `budget_exhausted`, `provider_unavailable`, `evidence_stale`, `outcome_unknown`, `not_found`, `internal_error`. При `--json` stdout содержит только JSON результата, диагностические сообщения направляются в stderr.

Exit codes CLI — `0` для успешно выполненной операции чтения или принятой команды, `1` для ошибки команды, `2` для конфликта revision. Состояние запущенного Run передаётся в результате `status`. Команда `run events --follow` завершает наблюдение при терминальном результате либо остановке, требующей действия пользователя.

## HTTP и события

CLI и HTTP вызывают общие операции `control`. Контракт HTTP имеет префикс `/api/v1`.

| Метод и путь | Назначение |
|---|---|
| `GET /runs` | Список с фильтрами и cursor-пагинацией |
| `POST /runs` | Создание Run |
| `GET /runs/{id}` | Снимок, revision, gates, budgets и доступные действия |
| `POST /runs/{id}/actions` | Управляющее действие |
| `GET /runs/{id}/graph` | Граф, версия представления и необязательный at_sequence |
| `GET /runs/{id}/artifacts` | Каталог доступных артефактов |
| `GET /artifacts/{id}` | Содержимое или ограниченный диапазон |
| `GET /snapshot` | Согласованный снимок dashboard и последний sequence |
| `GET /events` | Единый SSE-поток с фильтром scope и cursor |
| `GET /batches`, `POST /batches` | Список и создание batch |
| `GET /batches/{id}` | Состояние batch и его задач |
| `POST /batches/{id}/actions` | Pause и resume очереди |

Payload действия содержит `operation_id`, `expected_revision`, `action` и `params`. Значения action для Run — `resume`, `cancel`, `answer`, `approve_plan`, `extend`, `publish`, `refresh_remote`, `revalidate`, `re_review`. Для batch — `pause`, `resume`. HTTP возвращает `400` для невалидных данных, `404` для отсутствующего ресурса, `409` для конфликта, `503` при временной недоступности контроллера. Записанная команда возвращает `200` или `201` с квитанцией принятия.

Run snapshot содержит `id`, `key`, `phase`, `status`, `revision`, `input_version`, `candidate_sha`, `gates`, `budgets`, `stop`, `allowed_actions`, `active_jobs`, `publication`, `readiness`, `updated_at`. `stop` при остановке содержит `category`, `message`, `job_id`, нужные доказательства и следующую допустимую операцию.

События имеют `schema_version=1`, `sequence`, `type`, `run_id`/`batch_id`, `revision`, `occurred_at` и `data`. SSE использует sequence как `id`. Поток поддерживает `Last-Event-ID` и начальный параметр `after`. При утрате доступной истории сервер отправляет `resync_required`, клиент получает новый `/snapshot`.

Снимок и его sequence читаются в одной транзакции. Публикация событий происходит после commit. Типы событий включают `run.created`, `run.changed`, `job.started`, `job.progress`, `job.finished`, `check.finished`, `review.finished`, `finding.decided`, `control.applied`, `publication.changed`, `batch.changed`.

## Структура проекта и сборка

Проектная структура расширяет архитектуру конкретными местами хранения контрактов и тестов.

```text
cmd/reviewloop/          CLI и точка сборки зависимостей
internal/contract/      общие DTO, перечисления и идентификаторы
internal/control/       общий интерфейс управления и локальный RPC
internal/run/           переходы и исполнение цикла
internal/store/         SQLite, миграции и артефакты
internal/process/       host-исполнитель
internal/workspace/     Git, снимки и команды проверок
internal/provider/      codex, HTTP-протоколы и инструменты
internal/publication/   GitLab и CI
internal/batch/         очередь
internal/dashboard/     HTTP и SSE
web/src/                React, TypeScript и граф
web/embed.go            Go-пакет для go:embed dist
web/dist/               результат frontend-сборки
tests/integration/      временные Git-репозитории и фиктивные CLI/HTTP
tests/e2e/              сценарии CLI и браузера
schemas/                JSON Schema профиля, событий и ответов
prompts/                версионированные инструкции ролей
```

Версии Go, Node.js, pnpm и зависимостей фиксируются в `go.mod`, `go.sum`, `web/package.json` и `web/pnpm-lock.yaml` при инициализации. Для Go используются стандартные пакеты, Cobra, SQLite-драйвер из архитектуры и готовый валидатор JSON Schema. Frontend использует React, TypeScript, Vite и TanStack Query. Тесты frontend используют Vitest и Playwright.

Обязательные команды разработки после инициализации проекта задаются следующим контрактом. Frontend-сборка предшествует Go-сборке и тестам, которые включают embedded-ресурсы.

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build -o bin/reviewloop ./cmd/reviewloop
go test ./...
go test -race ./...
go vet ./...
pnpm --dir web check
pnpm --dir web test --run
pnpm --dir web test:e2e
go run ./cmd/reviewloop serve --data-dir /absolute/dev-data --listen 127.0.0.1:8787
pnpm --dir web dev --host 127.0.0.1
```

`web` scripts `check`, `test`, `test:e2e`, `build`, `dev` создаются с соответствующим назначением. Dev-server проксирует `/api/v1` на контроллер. Production-бинарник раздаёт встроенную статику одного origin.

## Стиль кода и границы разработки

Go-код форматируется `gofmt`, принимает `context` первым аргументом для внешней работы, оборачивает ошибки через `%w` и передаёт зависимости конструктору. Доменные переходы проверяются до побочных действий. Общие типы содержатся в `contract`, SQL локализован в `store`.

Пример стиля контракта операции и явной проверки версии.

```go
type ResumeCommand struct {
	OperationID      string
	RunID            string
	ExpectedRevision int64
	Reason           string
}

func CheckRevision(actual, expected int64) error {
	if actual != expected {
		return fmt.Errorf("revision conflict: expected %d, got %d", expected, actual)
	}
	return nil
}
```

TypeScript использует strict-режим, устойчивые идентификаторы и общий клиент HTTP. Серверные данные хранятся в Query cache, состояние выбора и просмотра — локально. Имена требований и тестовых сценариев сохраняются при изменении внутренней структуры.

Всегда проверяются входы, версии, бюджеты, ответы моделей и результаты внешних операций. Перед поставкой выполняются относящиеся к изменению проверки. Согласование требуется для изменения принятого продуктового объёма, добавления других провайдеров, изменения гарантий завершения и переноса container runtime в v1. Импорт Python-состояний, автоматический merge/deploy, скрытая смена модели или endpoint и сохранение секретов в артефактах исключены.

## Сквозная приёмка

| ID | Сценарий | Ожидаемый результат |
|---|---|---|
| AC-01 | Задача с проверяемым изменением | План, четыре ревью плана, автор, проверки, четыре ревью кода и `verified_local` |
| AC-02 | Один ревьюер завершился ошибкой | Успешные отчёты сохранены, при продолжении повторяется нужная работа |
| AC-03 | Контроллер остановлен во время автора | Частичные изменения сохранены, старый исполнитель установлен, продолжение учитывает текущие файлы |
| AC-04 | Сбой между сохранением файла и commit БД | Восстановление различает зарегистрированный артефакт и оставшийся файл |
| AC-05 | GitLab выполнил запись, ответ потерян | Readback устанавливает результат, повторный MR сохраняет единственную идентичность |
| AC-06 | Локальный сервер с отдельным лимитом | Соблюдены max_concurrency, права роли и схема результата |
| AC-07 | Ветка или target изменились во время CI | Применимость pipeline перепроверена, устаревшая готовность показана явно |
| AC-08 | Тот же SHA с изменённым окружением проверки | Старое доказательство переоценивается и при необходимости создаётся новый check cycle |
| AC-09 | Разные endpoint и credential refs | Каждое подключение получает только свои данные авторизации |
| AC-10 | Batch с пересечением репозиториев | Соблюдены очередь, лимиты и pause/resume без дублирования Run |
| AC-11 | Разрыв SSE и повторные события | После переподключения UI согласован со снимком и сохраняет положение просмотра |
| AC-12 | Исчерпан лимит и выполнен resume | Расход сохранён, следующий платный этап ожидает разрешённого extend |
| AC-13 | Сообщение модели already_fixed без доказательств | Успешный исход отклонён |
| AC-14 | Таймаут команды с дочерним процессом | Остановлена вся принадлежащая попытке группа и сохранён результат |

Модульные тесты покрывают переходы и вычисление применимости gates. Интеграционные тесты используют реальный SQLite, временный Git, фиктивный Codex CLI и HTTP-серверы. Браузерные тесты проходят через обычный контроллер и HTTP-контракты. Доступ к реальным моделям проверяется отдельными opt-in smoke-сценариями с явно выбранным профилем. Функциональная приёмка включает полный сквозной цикл на каждой поддерживаемой ОС.

## Этапы поставки

| Этап | Результат | Проверка |
|---|---|---|
| 1 | CLI, хранилище, host-исполнитель, Codex и одиночный цикл | AC-01, AC-03, AC-04, AC-12, AC-14 |
| 2 | OpenAI Responses и локальный Chat Completions, общий tool loop | AC-06, AC-09 и сценарии provider |
| 3 | Полное восстановление ревью и GitLab-публикация | AC-02, AC-05, AC-07, AC-08, AC-13 |
| 4 | Batch и dashboard | AC-10, AC-11 и сценарии интерфейса |
| 5 | Container runtime | Следующая версия и отдельная спецификация исполнителя |

v1 принимается после этапов 1–4. У каждого этапа есть работающий вход через CLI. Продуктовые вопросы для старта закрыты. Конкретные model IDs, GitLab URL, credentials и команды проекта задаются пользователем при настройке запуска.
