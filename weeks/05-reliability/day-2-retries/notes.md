# Заметки · День 2

## Что получилось

```
migrations/00004_run_retries.sql — runs.failure_class (CHECK), runs.not_before
internal/run/                    — Attempt, FailureClass, RetryPolicy, Failure; Store.Fail; Reap(ctx, policy)
internal/run/runtest/            — контрактные тесты повторов для обоих хранилищ
internal/runtoken/               — токен = HMAC(id, attempt)
internal/jobs/                   — Job на попытку (JobName(id, attempt)), watcher очередью по имени Job
internal/api/result.go           — ?attempt=N в URL отчёта, класс из статуса worker'а
internal/dispatch/               — ошибка executor'а = infra_error; dispatch.Permanent
internal/reaper/, internal/status/, cmd/control-plane/ — политика, статус «Queued again»
```

Правило дня, одним абзацем: повторяется только `infra_error`. Это всё, что случилось не с кодом: Pod упал или его вытеснили, Job удалён, lease истёк, Job не создался, Job закончился без вердикта. `test_failed` (worker отчитался `failed`) и `timeout` (`DeadlineExceeded` или `-timeout` worker'а) не повторяются: тот же код упадёт так же, зависшая проверка зависнет снова. Попыток всего три (`MaxAttempts`), перед второй и третьей ждём случайное время до `min(2 мин, 10 с · 2^attempt)` — exponential backoff с full jitter (статья с первого дня).

| Что произошло | Класс | Дальше |
|---|---|---|
| worker: `failed` | `test_failed` | `failed`, без повтора |
| worker: `timed_out`, Job `DeadlineExceeded` | `timeout` | `timed_out`, без повтора |
| worker: `error` | `infra_error` | `failed`, без повтора (см. «Осталось») |
| Job `BackoffLimitExceeded` (Pod упал, OOM), Job удалён, Job complete без вердикта | `infra_error` | в очередь, `attempt + 1` |
| lease истёк (reaper) | `infra_error` | в очередь, а если попытки кончились — `timed_out` |
| `Execute` вернул ошибку | `infra_error` | в очередь; `IsInvalid` от кластера — `Permanent`, сразу `failed` |

## Решения

- **Первое, что пришлось решить, — вопрос из дня 1: возврат в очередь сталкивался с прошлой попыткой.** Имя Job выводилось из ID run'а, `Executor.create` при `AlreadyExists` брал существующий (уже завершённый) Job, а токен был один. Теперь попытка — единица ограждения везде: Job `run-<id>` для попытки 0 (как раньше) и `run-<id>-<n>` дальше, токен `HMAC(id, attempt)`, URL отчёта `/runs/{id}/result?attempt=n`. Старый Job никто не удаляет и не переиспользует: у новой попытки свой.
- **`attempt` уже был в схеме** (с первой миграции, `Transition` увеличивал его при `running → queued`), поэтому счётчик не новая колонка, а 0-based номер: 0 — первая попытка, `attempt` = число возвратов в очередь. Новые колонки — только `failure_class` и `not_before`.
- **`attempt` в URL, а не вычисляется по run'у.** Иначе обработчику пришлось бы читать run до проверки токена: 404 раньше 401 выдаёт, существует ли run. С `?attempt=` токен проверяется без базы, а ограждение — в `Finish`: `WHERE status = 'running' AND attempt = $n`. Отчёт попытки 0 после возврата и повторного `Claim` получает 409 и не закрывает попытку 1 (тест в `api` и в контракте `runtest`).
- **«Повторять или нет» решает один `UPDATE`.** `Store.Fail` (классифицированная неудача) и `Store.Reap` (lease истёк) в одном выражении выбирают `queued` или терминальный статус, увеличивают `attempt` и ставят `not_before`. Читать `attempt`, решать в Go и писать — гонка: два конкурента (reaper и watcher) прочитали бы 0, оба решили «повторять», и `attempt` вырос бы дважды. Compare-and-swap по `(status, attempt)`: из конкурирующих `Fail`/`Finish`/`Reap` одной попытки выигрывает ровно один (тест `concurrent fails, reaps and finishes`). Решение `retry` для `Fail` принимается в Go (класс известен вызывающему), для `Reap` — в SQL по `attempt` строки.
- **Jitter считает база.** `not_before = now() + random() · min(cap, base · 2^attempt)`. Время базы, как у lease; одно выражение на строку. `MemoryStore` повторяет это на `math/rand`. Тест проверяет только границу «час ожидания — run ещё не берётся» (вероятность ложного прохода 1/3600 за секунду теста).
- **Watcher: очередь по имени Job, не по ID run'а.** Раньше ключом был run ID, и событие старого Job (TTL, resync, tombstone) подняло бы reconcile при бегущей попытке 1; он искал бы Job попытки 1, ещё не попавший в кэш, получал `NotFound` = «job deleted» и сжигал бы попытку. Теперь ключ — имя Job, из него разбираются `id` и `attempt` (`ParseJobName`), и если run уже не на этой попытке, это не новость. Страховка вторая: даже без этой проверки `Fail` устарелой попытки отклонил бы `attempt = $n`.
- **Решает класс, а не статус.** `timed_out` от `DeadlineExceeded` — `timeout`, не `infra_error`. Lease истёк и попыток нет — тоже `timed_out`, но класс `infra_error`: так видно, что виноват не код.
- **Успех стирает прошлую неудачу.** Run, упавший на попытке 0 (`infra_error`, `lease expired`) и прошедший на попытке 1, не должен остаться с этим классом. `Finish` пишет `failure_class` и обнуляет `reason`, `Transition` в `succeeded` — тоже (его использует dispatcher; это нашёл тест). История попыток — в логе, не в строке run'а.
- **`failure_class` пишет и `Finish`.** Worker сообщает `failed` — это `test_failed`; это частично меняет решение дня 1 («причину пишет только control plane»): `reason` — по-прежнему только control plane, а класс есть у любого неуспешного run'а, по чьему бы отчёту он ни закончился.
- **`backoffLimit: 0` остаётся.** Kubernetes не повторяет сам: вся политика повторов в одном месте, видна в базе и под тестами. Иначе Job мог бы перезапустить Pod под тем же токеном, пока control plane считает попытку одной.
- **Политика — аргумент, а не поле хранилища.** `Reap(ctx, policy)` и `Fail(ctx, id, f, policy)`: контрактные тесты задают политику явно; нулевая политика не повторяет, поэтому старые тесты Reap остались как были.
- **Commit status.** Возвращённый в очередь run — снова `pending` («Queued again after an infrastructure failure (attempt 2)»), не «Timed out» и не «Failed»: PR не должен краснеть, пока попытка не последняя. Декоратор переопределяет `Fail` и новый `Reap` (та же ловушка со встраиванием, что в день 1).

Проверено: `make test`, `make test-integration` (Postgres в testcontainers), `make lint`. Сценарии из «Готово, если»: упавший Pod (`BackoffLimitExceeded` без отчёта) → run `queued`, `attempt = 1`, следующий `Claim` создаёт Job `run-<id>-1` с новым токеном (`TestWatcherRetries`, `TestWatcherRetryRunsOutOfAttempts`, `TestExecuteRetryGetsItsOwnJob`); worker отчитался `failed` → `failed`, попытка 0 (`TestWatcherRetries/tests_failed`, `TestDispatcher/an_executor_error...`). Завис worker: первая попытка висит до конца lease, reaper возвращает run в очередь, вторая проходит (`TestHungWorkerIsRetried`).

## Осталось

- **Отчёт worker'а со статусом `error` не повторяется**: он остаётся `failed` (класс `infra_error`), потому что `Finish` терминален, а отчёт (шаги, результат) нужно сохранить. А это как раз самая частая «инфраструктурная» ошибка (не удался `git clone`). Чтобы повторять и её, `Fail` должен уметь сохранять результат на терминальной ветке и стирать на ветке возврата.
- **OOMKilled считается `infra_error`** и повторяется (до трёх раз), хотя по сути это ошибка кода/лимитов. Различать нужно по статусу контейнера Pod'а, чего watcher сейчас не читает.
- **Старый Job при возврате по lease не удаляется.** Если lease истёк, а Job ещё жив, у попытки 1 появляется второй Job рядом. Он ограничен `activeDeadlineSeconds` (lease не короче его, так что почти всегда он уже мёртв), а его поздний отчёт отклоняется ограждением по `attempt`. Явное удаление придёт с отменой (день 3).
- **Гонка дня 1 больше не безвредна.** Reaper стартует сразу, возможно раньше, чем watcher синхронизирует кэш. После долгого простоя control plane run, чей Job кончился `DeadlineExceeded`, а lease тоже истёк, reaper закроет как `infra_error` и вернёт в очередь, а не как `timeout`, и правило «таймауты не повторяются» нарушится. Чинить можно, запуская reaper после `WaitForCacheSync`; не чиним.
- **`MaxAttempts`, `BaseDelay`, `MaxDelay`** — константа в `main.go`, не настройка, как `reapInterval`.
- **Старые Job'ы** (созданные до деплоя) не имеют `?attempt=` в URL и токена с `attempt`: их отчёты получат 401, run закроют watcher или reaper. Для учебного стенда — нормально; для настоящего деплоя нужно было бы принимать токен без `attempt` для попытки 0 на время миграции.
- **`not_before` без индекса.** Claim сканирует очередь по `runs_queued_idx` и пропускает строки с ожиданием; возвратов в очередь мало.
