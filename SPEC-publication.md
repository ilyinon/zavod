# Спецификация модуля publication

ID модуля — `publication`. Зависимости — `store`, `workspace`, `process`. Общие контракты — [SPEC.md](SPEC.md).

## Цель и профиль

Опубликовать проверенный candidate в собственный MR и подтвердить точные CI-доказательства. Разрешение публикации задаётся `--publish` при старте либо отдельным действием после `verified_local`.

Проектный пример секции профиля.

```json
{
  "gitlab": {
    "base_url": "https://gitlab.example.org",
    "project_id": 123,
    "auth_env": "GITLAB_TOKEN",
    "target_branch": "main",
    "required_jobs": ["unit", "lint"],
    "pipeline_kind": "branch",
    "target_policy": "refresh_mergeability"
  }
}
```

`pipeline_kind` принимает `branch` или `merged_result`. `target_policy` принимает `refresh_mergeability` или `require_same_target`. Первый вариант повторно проверяет актуальный target и возможность слияния при сохранении candidate. Второй сохраняет остановку, если target отличается от зафиксированного при публикации. Политика выбирается в профиле явно.

GitLab base URL не содержит credentials. Project ID — положительное целое. Required jobs — непустой список точных имён. Empty required_jobs при разрешённой публикации отклоняется до внешней записи. Ссылки на MR, pipeline и jobs сохраняются из ответов GitLab с принадлежностью ожидаемому origin и проекту.

## Требования

| ID | Контракт |
|---|---|
| PUB-01 | Перед записью действуют локальные gates и чистый candidate |
| PUB-02 | Авторизация и владение MR проверяются свежим readback |
| PUB-03 | Запись имеет сохраняемый intent и ожидаемое удалённое состояние |
| PUB-04 | Потерянный ответ приводит к сверке результата перед повтором |
| PUB-05 | CI относится к выбранному MR, candidate и типу pipeline |
| PUB-06 | Каждая required job реально успешна |
| PUB-07 | Ready подтверждается после CI повторным чтением |
| PUB-08 | Изменённый remote candidate делает прежний результат устаревшим |
| PUB-09 | Already-fixed имеет собственный полный набор доказательств |

## Идентичность и права

Перед повторным push контроллер сверяет открытый MR по IID и проверяет исходную ветку по последнему подтверждённому SHA. Закрытый MR или исчезновение опубликованной ветки останавливает доработку до записи.

Перед записью выполняется чтение текущего пользователя GitLab и целевого проекта. User ID фиксируется как владелец публикации. При дальнейшей работе его изменение вызывает адресную остановку до установления ожидаемого владельца.

Для существующего MR проверяются project ID, IID, author ID, source branch, target branch и состояние. Запись в чужой MR и его branch отклоняется. Новый Run создаёт собственную уникальную source branch и MR. В v1 пользователь может сопоставить уже созданный тем же запуском MR по сохранённой операции.

Worker получает рабочую копию без сетевых remotes. GitLab credentials принадлежат publication. Секрет для Git передаётся только этому процессу через ограниченный credential mechanism, исключающий его попадание в argv и логи.

## Публикация и повторы

До push или изменения MR сохраняется operation intent с operation ID, run ID, candidate, идентичностью MR при наличии и ожидаемым remote SHA. Проверяется отсутствие постороннего изменения source branch. Обновление, которому нужна lease-проверка, использует точный ожидаемый SHA.

При создании branch ожидается её отсутствие. После успешной записи выполняется readback фактического SHA. Для MR поиск по source/target, автору и сохранённой идентичности устанавливает результат прежней попытки. Неоднозначный результат сохраняется как outcome_unknown с конкретными найденными объектами.

Первое создание MR использует draft-состояние, summary задачи, проверенный SHA и разрешённые правилами проекта поля описания. Репозиторные требования к CI и deployment opt-out берутся из профиля и замороженных правил. Публикация разрешает только согласованный MR-процесс. Автоматический merge, deployment и выполнение manual deploy jobs исключены.

Модуль возвращает подтверждённую MR identity и выбранный pipeline ID для await_ci. Транзакция фиксирует readback и событие публикации. Восстановление использует тот же intent и кандидат до разрешения неизвестного результата.

## Ожидание и проверка CI

Во время await_ci сохраняются project/pipeline IDs, candidate, target SHA, MR identity и последнее наблюдение. По умолчанию интервал чтения — 5 секунд с backoff до 30 секунд при временных сетевых ошибках. Ожидание освобождает модельные слоты.

Для branch pipeline его SHA равен candidate и pipeline связан с ожидаемой source branch/MR. Для merged_result pipeline проверяются source и target, использованные при построении merge commit. SHA merge commit сохраняется отдельно от source candidate. Смена candidate требует новых локальных доказательств.

Обязательная job принимается при status=success и подтверждённой принадлежности проверяемому pipeline. Для принятия CI также требуется status=success у выбранного pipeline. При повторных попытках job учитывается актуальная неретрайд-версия. Неоднозначные имена требуют уточнения профиля. Skipped, manual, pending, cancelled и failed не дают pass. При необходимых jobs из child pipeline сохраняется проверенная связь с родительским pipeline.

Неуспешный кодовый CI-результат передаётся в диагностику и далее автору. Инфраструктурный сбой сохраняет конкретную причину, ссылку и нужное действие восстановления. По истечении ci_wait_seconds устанавливается attention с сохранённой идентичностью ожидания. Явный resume начинает следующий ограниченный период наблюдения и сохраняет прежнюю длительность в истории.

## Ready, stale и already_fixed

Verify_delivery повторно читает candidate source branch, MR identity, author, target и required jobs. При подтверждённой возможности продолжения переводит собственный MR из draft в ready и проверяет полученное состояние. Required approvals GitLab остаются действиями соответствующих участников ревью.

Перед обновлением ветки существующего MR контроллер подтверждает Draft на прежнем SHA. После чтения графа CI он сверяет обе ветки и MR, повторяет проверку после снятия Draft и перед записью результата. При расхождении после записи в GitLab контроллер повторно проверяет владельца и пытается вернуть открытый MR в Draft. Внешняя запись и локальная транзакция не атомарны. Если после снятия Draft обязательная job отсутствует, контроллер возвращает Draft уже во время ожидания CI. Перед фиксацией delivered и already_fixed он сверяет последний подходящий pipeline, его статус и идентификаторы обязательных jobs. Повторный запуск job требует нового подтверждения даже при неизменном SHA.

При проверке внешних требований контроллер повторно сверяет граф обязательных jobs после чтения Jira и Confluence. Признак незавершённого снятия Draft сохраняется до транзакции доставки. При остановке, отмене и восстановлении после перезапуска контроллер проверяет владельца и идентичность MR и пытается вернуть Draft. Если GitLab не подтвердил возврат, признак сохраняется для повторной попытки.

Delivered evidence содержит candidate SHA, target SHA, тип и SHA pipeline, job IDs/statuses, MR identity, ready и observed_at. Последующее обнаруженное изменение significant fields формирует stale readiness с сохранением прежнего исторического результата. В локальном status отображается время последнего remote readback. Явное обновление удалённого состояния доступно через control.

Пустой diff определяется по равенству деревьев Git, включая изменения с последующим откатом. Already_fixed возможен при отсутствии требуемого нового diff и доказанной реализации задачи на текущем target. Требуются точный target SHA, локальные gates для этого содержимого, проверяемые acceptance-сценарии и актуальные required CI jobs target по профилю публикации. Для этого исхода проверяется pipeline целевой ветки на точном target SHA. Контроллер повторно сверяет target после чтения CI и перед фиксацией результата. Итог модели при отсутствии этих данных сохраняет attention. Пустой MR для такого исхода не создаётся.

## Приёмка

- AC-05 теряет ответ после создания branch/MR, восстанавливает единственную публикацию и сохраняет operation history.
- Несовпадение remote SHA с lease вызывает остановку до записи.
- Чужой author ID предотвращает изменения MR и ветки.
- Успешный pipeline с пропущенной required job не даёт delivered.
- Branch и merged_result fixtures подтверждаются по своим правилам.
- AC-07 обнаруживает изменение source/target во время ожидания.
- Ready-флаг без актуального readback и локальных gates не даёт завершения.
- AC-13 отклоняет already_fixed без требуемых доказательств.

Основные тесты используют HTTP-фикстуры GitLab и временный remote Git. Реальная публикация проверяется отдельно в явно выбранном пользователем тестовом проекте.

## Matching required jobs

A bare name must match exactly once across all reachable current jobs. To disambiguate, use a logical key in required_jobs and map it to a job name, project ID and ordered trigger names. An empty path selects the root. For example,

```json
{
  "required_jobs": ["root-unit", "integration"],
  "job_scopes": {
    "root-unit": {"name": "unit", "project_id": 42, "bridge_path": []},
    "integration": {"project_id": 84, "bridge_path": ["test-services"]}
  }
}
```

The controller checks up to 100 pipelines and 100 pages per list. Missing access or incomplete evidence blocks readiness. CI traces are capped at 32 MiB each. Only redacted excerpts from up to four failed jobs reach diagnosis. A cancellation or infrastructure failure requires attention. A readback after removing Draft checks the complete graph again. Approval remains a separate GitLab decision.
