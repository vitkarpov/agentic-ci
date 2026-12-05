# Заметки · День 1

## Что получилось

```
internal/reaper/                — цикл: раз в 10 с Store.Reap, лог на каждый закрытый run
internal/run/                   — Store.Reap, Run.Reason; MemoryStore теперь помнит lease
internal/run/runtest/           — контрактные тесты Reap (для обоих хранилищ)
internal/status/                — Reap в декоратор: PR получает статус «Timed out»
migrations/00003_run_reason.sql — runs.reason
cmd/control-plane/main.go       — reaper запускается при любом executor'е
```

Тайм-аут получился трёхуровневым, и каждый следующий шире предыдущего:

| Уровень | Кто обеспечивает | Срок |
|---|---|---|
| Проверки внутри worker | сам worker (`-timeout`) | `RUN_TIMEOUT`, 5 мин |
| Job | Kubernetes (`activeDeadlineSeconds`) | `-timeout` + 30 с |
| Run | reaper по lease | deadline Job + 1 мин |

Первые два уже были с третьей недели. Новое — третий: страховка на случай, когда не сработали ни worker, ни watcher (control plane упал между `Claim` и созданием Job, Job удалили, пока watch был оборван).

`Store.Reap` — один `UPDATE ... WHERE status = 'running' AND lease_expires_at < now() RETURNING ...`. Тот же compare-and-swap, что у `Transition` и `Finish`: конкурентный отчёт worker'а ждёт блокировку строки, перечитывает `WHERE` и видит, что run уже `timed_out` (получает 409). И наоборот.

Проверено: `make test`, `make test-integration` (Postgres в testcontainers), `make lint`. Сценарий «worker завис»: executor блокируется до конца lease, больше run никто не завершает → reaper ставит `timed_out` с `reason = 'lease expired'` (`internal/reaper`, `TestHungWorkerTimesOut`). Мутация проверена руками: без сброса lease в `Transition` тест «a requeued run doesn't keep its old lease» падает.

## Решения

- **Только `timed_out`, без возврата в очередь.** В README дня сказано «`timed_out` или на повтор», но повтор — тема дня 2. Причина не формальная: имя Job выводится из ID run'а, а `Executor.create` при `AlreadyExists` берёт существующий Job. Вернём run в очередь — второй `Claim` «запустит» run на уже завершённом Job первой попытки, а токен run'а тот же, и поздний отчёт первой попытки завершит вторую. Пока этого нет, повтор не нужен. Перед днём 2 это придётся решить: удалять Job при возврате в очередь или добавить `attempt` в имя Job и в токен.
- **Heartbeat не нужен.** Lease фиксирован и не короче deadline Job, а Job гарантированно кончается силами Kubernetes. Heartbeat нужен, когда срок работы заранее неизвестен; у нас он ограничен сверху.
- **Lease — срок, а не забор.** Опоздавший отчёт worker'а принимается, пока reaper до run'а не добрался; после — 409. Отдельный тест на оба порядка. Забор («после lease отчёт не принимать») дал бы только лишний отказ: результат настоящий, выкидывать его незачем.
- **`reason` — отдельная колонка, не `result`.** `result` — отчёт worker'а «как пришёл» (так написано в `Run.Result`). Причину, по которой run закрыл сам control plane, туда не кладём. Пустая причина — run завершился отчётом или ещё идёт.
- **Lease сбрасывают `Transition` и `Finish`.** Иначе run, вернувшийся в очередь и запущенный заново без `Claim`, унаследовал бы просроченный lease и был бы тут же закрыт. Заодно инвариант: lease есть только у run'а, взятого `Claim`. Run, запущенный через `Transition` (в тестах), lease не имеет, `NULL < now()` — никогда, reaper его не трогает.
- **Время — часы базы.** `lease_expires_at < now()` в самом `UPDATE`, как и при `Claim`. Часы control plane в сравнении не участвуют, перекос между ними ничего не ломает.
- **`MemoryStore` теперь хранит lease.** До этого `Claim` возвращал `Expires` и забывал. Без этого общий контракт `runtest` не мог проверить `Reap`, а fake перестал бы быть «таким же строгим, как Postgres».
- **Декоратор статусов переопределяет `Reap`.** Он встраивает `run.Store`, поэтому новый метод прошёл бы насквозь без вызова GitHub: PR навсегда остался бы на «Running checks». Для этого и тест.
- **Reaper не завязан на `DISPATCH_WORKERS`.** Control plane без диспетчеров всё равно должен подчищать за собой.

## Осталось

- Reaper стартует сразу, возможно раньше, чем watcher синхронизирует кэш Job'ов. Для run'а с истёкшим lease Job давно кончился, и watcher дал бы более точный статус (`failed` вместо `timed_out`). Гонка безвредна, но причина будет менее точной; не чиним.
- Watcher не пишет свой `why` в `reason`: по статусу `timed_out` не отличить `DeadlineExceeded` от истёкшего lease, это видно только в логе. Если понадобится — один параметр в `Transition`.
- Reaper не удаляет Job. Достаточно `activeDeadlineSeconds` и TTL; явное удаление придёт с отменой (день 3).
- Период `reapInterval` (10 с) — константа, не настройка. Run закрывается через ≤10 с после истечения lease.
- Run в состоянии `running` ничего не знает о том, что его проверки не закончились: статусы `checks` остаются как были. Для `timed_out` без отчёта шагов нет, это то же самое, что у watcher'а.
