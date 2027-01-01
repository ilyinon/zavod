# ReviewLoop

Локальный контроллер реализации задач с независимым ревью. Go хранит состояние в SQLite, запускает команды в отдельной Git-копии и раздаёт встроенный React dashboard.

## Сборка

Для сборки нужны Make, Go 1.26, Node.js 22.12+, pnpm 12.3.4 и Git. Для подключения `codex` нужен установленный Codex CLI с флагами `--ephemeral`, `--ignore-user-config`, `--output-schema` и `--output-last-message`.

```sh
make build
```

Frontend собирается перед Go, его статика включается в бинарник.

## Запуск dashboard

```sh
make run
```

Открой `http://127.0.0.1:8787`. Контроллер работает в терминале и использует стандартный каталог состояния. `make run` использует готовый бинарник и собирает его при первом запуске. После изменений в коде запусти `make build`.

Для отдельного контроллера можно указать адрес и каталог состояния.

```sh
make run LISTEN=127.0.0.1:8788 DATA_DIR="/absolute/reviewloop-data"
```

`make open` открывает дашборд в браузере. Можно передать тот же `DATA_DIR`. Если контроллер остановлен, команда запускает его в фоне на свободном порту.

Форма нового запуска принимает путь к репозиторию, базовую ветку, текст задачи и JSON профиля. Dashboard показывает граф, план, ревью, решения арбитра, вывод работ, историю и GitLab CI. Доступные управляющие действия определяет контроллер.

## Профиль и задача

`run start` и `doctor` по умолчанию читают `${XDG_CONFIG_HOME:-$HOME/.config}/reviewloop/profiles/default.json`. Параметр `--profile` задаёт другой файл. Скопируй [шаблон профиля Codex](examples/profile.codex.json), замени `MODEL_ID` для восьми ролей и настрой команды проекта в `checks.required`. Поле `reasoning_effort` задаёт усилие модели. Профиль проверяется до модельных вызовов. Команды выполняются на хосте с правами пользователя в рабочей копии запуска.

Для OpenAI и локального сервера секции подключения описаны в [SPEC-provider.md](SPEC-provider.md). Подключение `openai` поддерживает `responses` и `chat_completions`, собственные `base_url`, `auth_env` и `max_concurrency`. Секреты задаются переменными окружения контроллера по ссылкам профиля.

```sh
./bin/reviewloop run start \
  --data-dir /absolute/reviewloop-data \
  --repo /absolute/project \
  --base main \
  --key TASK-1 \
  --task /absolute/task.md \
  --profile /absolute/profile.json
```

Путь выполнения проходит через подготовку, план, четыре ревью плана, реализацию, обязательные проверки и четыре ревью кода. Арбитр разбирает найденные замечания. Локальный результат получает статус `verified_local`.

Новые запуски используют строгий режим. Подтверждённые замечания в рамках задачи возвращают работу на доработку независимо от серьёзности. Стандартный режим блокирует только существенные. Выбор доступен в форме запуска и в карточке до завершения ревью. Смена режима влияет на ближайшее решение, включая ревью, которое уже выполняется. В CLI используй `run start --review-mode standard` или `run set-review-mode RUN_ID --review-mode strict`.

Проверка реального модельного подключения выполняет небольшой вызов модели и чтение файла-маркера.

```sh
./bin/reviewloop doctor --profile /absolute/profile.json
```

## Управление

```sh
./bin/reviewloop run list --data-dir /absolute/reviewloop-data --json
./bin/reviewloop run status RUN_ID --data-dir /absolute/reviewloop-data --json
./bin/reviewloop run events RUN_ID --data-dir /absolute/reviewloop-data --follow
./bin/reviewloop run approve-plan RUN_ID --plan-version PLAN_VERSION
./bin/reviewloop run answer RUN_ID --file /absolute/clarification.md
./bin/reviewloop run extend RUN_ID --budget code_rounds --add 2 --reason "Дополнительное исправление"
./bin/reviewloop run resume RUN_ID --reason "Причина остановки устранена"
./bin/reviewloop run cancel RUN_ID --reason "Задача остановлена"
```

Если автор сохранил изменения, а запуск на этапе реализации ожидает уточнения, действие «Проверить изменения» запускает обязательные проверки сохранённой работы. В CLI это `run check-changes RUN_ID --reason "Запустить проверки на хосте"`.

Используй одинаковый `--data-dir` во всех командах выбранного контроллера. Параметры `--request-id` и `--expected-revision` позволяют явно управлять повторами и конфликтами версий. История попыток и расход бюджетов сохраняются при продолжении.

При потере контроллера worker завершает принадлежащую ему группу процессов и сохраняет результат. После перезапуска выполнявшиеся запуски получают `interrupted`. Явный `resume` проверяет прежних исполнителей и продолжает работу с сохранёнными файлами.

## GitLab и batch

Для GitLab добавь секцию `gitlab` по [SPEC-publication.md](SPEC-publication.md). Публикация разрешается флагом `--publish` при старте или действием после локальной готовности.

```sh
./bin/reviewloop run publish RUN_ID
./bin/reviewloop run refresh RUN_ID --remote
./bin/reviewloop batch start --manifest /absolute/batch.json
./bin/reviewloop batch status BATCH_ID
./bin/reviewloop batch pause BATCH_ID
./bin/reviewloop batch resume BATCH_ID
```

Контроллер сверяет владельца MR, ветки, candidate SHA, pipeline и обязательные CI jobs. `delivered` формируется после повторного чтения GitLab и проверки ready-состояния MR. Для `already_fixed` проверяются точный target SHA, локальные gates и CI целевой ветки.

Batch использует тот же движок, сохраняет Run IDs и учитывает лимиты запусков, репозитории, подключения и именованные эксклюзивные ресурсы. Формат manifest приведён в [SPEC-batch.md](SPEC-batch.md).

## Проверки разработки

```sh
make test
make test-e2e
go test -race ./...
go vet ./...
pnpm --dir web check
```

Браузерные тесты используют Chrome, временный контроллер на `127.0.0.1:8799` и фиктивный Codex. Backend-тесты создают временные Git-репозитории, SQLite-файлы, HTTP-провайдеры и GitLab с Git HTTP remote.

Текущая проверка реализации выполняется на macOS ARM64. Реальные модельные подключения и GitLab проверяются отдельно с выбранным пользователем профилем. Приёмка на Linux и нагрузочный замер dashboard остаются отдельными проверками перед выпуском v1.

Спецификация и критерии приёмки находятся в [SPEC.md](SPEC.md). Схемы ответов и инструкции ролей встроены в Go-код адаптера и движка.
