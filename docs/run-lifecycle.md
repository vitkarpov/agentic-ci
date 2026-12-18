# Жизненный цикл run

Run — одна проверка одного коммита (`repo` + `commit_sha`). Статус run меняется только по переходам из этого документа. Любой другой переход — ошибка, и база должна его отклонить.

## Состояния

| Статус | Терминальный | Значение |
|---|---|---|
| `queued` | нет | Run создан и ждёт, пока его заберёт worker. |
| `running` | нет | Worker взял run (держит lease) и выполняет проверки. |
| `succeeded` | да | Все проверки прошли. |
| `failed` | да | Хотя бы одна проверка упала, или run не удалось запустить. |
| `cancelled` | да | Run больше не нужен: отменён вручную или вытеснен новым коммитом. |
| `timed_out` | да | Run не завершился за отведённое время, или worker пропал и попытки кончились. |

Из терминального состояния выйти нельзя. Повторный запуск уже завершённого run — это **новый run**, а не переход `failed → queued`. Автоматический повтор после инфраструктурной ошибки — тот же run на следующей попытке (`running → queued`), пока он не завершился.

## Диаграмма

```mermaid
stateDiagram-v2
    [*] --> queued: webhook / POST /runs

    queued --> running: worker забрал run
    queued --> cancelled: отмена / новый коммит
    queued --> failed: не удалось запустить

    running --> succeeded: проверки прошли
    running --> failed: проверка упала
    running --> cancelled: отмена / новый коммит
    running --> timed_out: истёк deadline или lease
    running --> queued: lease истёк, есть попытки

    succeeded --> [*]
    failed --> [*]
    cancelled --> [*]
    timed_out --> [*]
```

## Переходы

| Из → в | Кто инициирует | Когда | Неделя |
|---|---|---|---|
| `∅ → queued` | Control plane (API) | Webhook `pull_request` (`opened`, `synchronize`, `reopened`) или `POST /runs`. | 1 |
| `queued → running` | Worker | Забрал run из очереди (`FOR UPDATE SKIP LOCKED`) и взял lease. | 2 (д4), 3 |
| `queued → cancelled` | Control plane (API) | `POST /runs/{id}/cancel` или пришёл новый коммит в тот же PR. Run, ждущий backoff перед следующей попыткой, тоже `queued`. | 5 (д3) |
| `queued → failed` | Control plane | Не удалось создать Job (ошибка валидации, квоты и т. п.). | 3 |
| `running → succeeded` | Worker (`POST /runs/{id}/result`); job watcher, если отчёт не дошёл | Все проверки завершились успешно. | 3 |
| `running → failed` | Worker (`POST /runs/{id}/result`); job watcher; dispatcher | Проверка упала (`test_failed`) или не смогла выполниться; Job упал или удалён без отчёта, а попытки кончились (`infra_error`). | 3, 5 (д2) |
| `running → cancelled` | Control plane (API) | То же; control plane также удаляет Job'ы всех попыток run'а (`propagationPolicy: Background`). | 5 (д3) |
| `running → timed_out` | Worker (свой `-timeout`); job watcher (`DeadlineExceeded`); reaper | Истёк deadline проверок или Job (`timeout`, не повторяется); lease истёк, а попытки кончились (`infra_error`, `reason = 'lease expired'`). | 3, 5 (д1, д2) |
| `running → queued` | Control plane: reaper, job watcher, dispatcher | Инфраструктурная ошибка (`infra_error`: lease истёк, Pod упал, Job удалён без вердикта, Job не создался), попытки ещё есть: `attempt + 1`, `not_before` = backoff с jitter. | 5 (д2) |

## Решения

- **Кто владеет переходом.** Worker меняет статус только у run, на который держит lease, и только из `running`. Всё, что происходит без живого worker (отмена, тайм-аут, повтор после падения worker), делает control plane. Worker не может сам перевести себя в `timed_out`: если он завис или умер, сообщить об этом некому.
- **Два источника финала (неделя 3, день 4).** Worker в Pod сообщает результат в API с токеном run; job watcher (informer на Jobs) завершает run, если Job закончился без отчёта. Оба — compare-and-swap из `running`: кто первый, тот и прав, второй получает конфликт и ничего не меняет.
- **Терминальные состояния неизменяемы.** Ручной перезапуск завершённого run создаёт новый run; автоматический повтор (попытки) происходит до того, как run стал терминальным. История не переписывается, а граф переходов почти ацикличен: единственный цикл `running → queued` ограничен числом попыток.
- **Попытки и классы ошибок (неделя 5, день 2).** `runs.attempt` — номер попытки, с 0; каждый `running → queued` увеличивает его. Причина неудачи — `runs.failure_class`: `infra_error` (не код: Pod пропал, Job удалён, lease истёк, API кластера не отвечает), `test_failed` (проверки отработали и не прошли), `timeout` (не уложились во время). Повторяется только `infra_error`, не больше `MaxAttempts` попыток всего (3), с ожиданием `random(0, min(MaxDelay, Base·2^attempt))` — exponential backoff с full jitter. Решение «повторять или нет» принимает база в том же `UPDATE`, что и переход (`Store.Fail`, `Store.Reap`), поэтому два конкурента не могут увеличить `attempt` дважды.
- **Попытка — единица ограждения.** Job (`run-<id>`, `run-<id>-<n>`), токен worker'а (HMAC от `id` и `attempt`) и URL отчёта (`?attempt=n`) принадлежат одной попытке. `Finish` и `Fail` — compare-and-swap по `status = 'running' AND attempt = $n`: отчёт worker'а прошлой попытки, возвращённого в очередь run, получает 409 и не может закрыть следующую.
- **Отмена (неделя 5, день 3).** `Store.Cancel` — один `UPDATE ... WHERE status IN ('queued', 'running')`: отменяется run в любом незавершённом состоянии, в каком бы из двух он ни был в момент записи. `reason` говорит, кто отменил: `cancelled by request` (API) или `superseded by run <id>` (новый коммит в тот же PR, `Store.Supersede`); `failure_class` пуст — отмена не неудача. Run помнит свой PR (`runs.pr_number`, из поля `number` webhook'а); новый run отменяет только те run'ы того же `repo` и PR, что старше его.
- **Состояние — в базе, кластер догоняет.** Сначала run становится `cancelled`, потом удаляются Job'ы. Если удаление не удалось или Job появился позже отмены (отмена между `Claim` и созданием Job), его удалит job watcher: незавершённый Job, чей run отменён или ушёл на другую попытку, никому не нужен. Отчёт worker'а отменённого run'а получает 409.
- **`running → queued` — не повтор упавшей проверки.** Это восстановление после потери worker (инфраструктурная ошибка). Если упала сама проверка, run уходит в `failed`.
- **Гонки.** Отмена и завершение могут прийти одновременно. Переход применяется условным `UPDATE ... WHERE id = $1 AND status = $from`: выигрывает первый, второй видит 0 обновлённых строк (неделя 2, день 3). Победитель определяет run целиком: у отменённого нет отчёта, у завершившегося по отчёту — причины отмены, а его Job не удаляется (неделя 5, день 3).
- **Временные метки.** `started_at` ставится при `queued → running`, `finished_at` — при входе в терминальное состояние. Инвариант: `finished_at IS NOT NULL` тогда и только тогда, когда статус терминальный.
- **Три уровня тайм-аута.** Проверки в worker ограничены его `-timeout`; Job — `activeDeadlineSeconds` (`-timeout` + 30 с), его обеспечивает Kubernetes; run — lease (deadline Job + 1 мин), его обеспечивает reaper. Каждый следующий уровень шире предыдущего, поэтому обычно сначала срабатывает самый узкий и успевает сообщить причину. Reaper — страховка на случай, когда не сработали ни worker, ни watcher.
- **Lease — срок, а не забор.** Reaper переводит run в `timed_out` только по истёкшему lease, но и опоздавший отчёт worker'а принимается, пока reaper до run не добрался. Кто первый, тот и прав (compare-and-swap, как везде). Heartbeat не нужен: lease фиксирован и не короче deadline Job, а его соблюдает Kubernetes.
- **Причина.** `runs.reason` заполняет только control plane, когда завершает run сам (в том числе отменяет); для отчёта worker'а есть `result`. Пустая причина — run завершился отчётом или ещё не завершён.
- **Lease есть только у run, взятого через `Claim`.** Любой `Transition` и `Finish` его сбрасывают: run, запущенный без `Claim`, reaper не трогает, а устаревший lease не переживает возврат в очередь.
