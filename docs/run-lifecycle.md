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

Из терминального состояния выйти нельзя. Повтор (retry) — это **новый run**, а не переход `failed → queued`.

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
| `queued → cancelled` | Control plane (API) | `POST /runs/{id}/cancel` или пришёл новый коммит в тот же PR. | 5 |
| `queued → failed` | Control plane | Не удалось создать Job (ошибка валидации, квоты и т. п.). | 3 |
| `running → succeeded` | Worker (`POST /runs/{id}/result`); job watcher, если отчёт не дошёл | Все проверки завершились успешно. | 3 |
| `running → failed` | Worker (`POST /runs/{id}/result`); job watcher | Проверка упала или не смогла выполниться; Job упал или удалён без отчёта. | 3 |
| `running → cancelled` | Control plane (API) | Отмена; control plane также удаляет Job. | 5 |
| `running → timed_out` | Worker (свой `-timeout`); job watcher (`DeadlineExceeded`); reaper | Истёк deadline проверок или Job; lease истёк и попытки кончились (неделя 5). | 3, 5 |
| `running → queued` | Reaper (control plane) | Lease истёк (worker пропал), попытки ещё есть: `attempt + 1`. | 5 |

## Решения

- **Кто владеет переходом.** Worker меняет статус только у run, на который держит lease, и только из `running`. Всё, что происходит без живого worker (отмена, тайм-аут, повтор после падения worker), делает control plane. Worker не может сам перевести себя в `timed_out`: если он завис или умер, сообщить об этом некому.
- **Два источника финала (неделя 3, день 4).** Worker в Pod сообщает результат в API с токеном run; job watcher (informer на Jobs) завершает run, если Job закончился без отчёта. Оба — compare-and-swap из `running`: кто первый, тот и прав, второй получает конфликт и ничего не меняет.
- **Терминальные состояния неизменяемы.** Повтор создаёт новый run. История не переписывается, а граф переходов почти ацикличен: единственный цикл `running → queued` ограничен числом попыток.
- **`running → queued` — не повтор упавшей проверки.** Это восстановление после потери worker (инфраструктурная ошибка). Если упала сама проверка, run уходит в `failed`.
- **Гонки.** Отмена и завершение могут прийти одновременно. Переход применяется условным `UPDATE ... WHERE id = $1 AND status = $from`: выигрывает первый, второй видит 0 обновлённых строк (неделя 2, день 3).
- **Временные метки.** `started_at` ставится при `queued → running`, `finished_at` — при входе в терминальное состояние. Инвариант: `finished_at IS NOT NULL` тогда и только тогда, когда статус терминальный.
