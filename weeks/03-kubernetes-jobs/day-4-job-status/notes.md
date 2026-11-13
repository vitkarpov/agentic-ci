# Заметки · День 4

## Что получилось

```
internal/runtoken              — токен run: HMAC-SHA256(RUN_TOKEN_KEY, run id), ничего не хранится
internal/api/result.go         — POST /runs/{id}/result: токен → worker.Result → Store.Finish
internal/run                   — Outcome, Store.Finish: running → финал + checks + result одной транзакцией
migrations/00002_run_result.sql — runs.result jsonb: полный отчёт worker'а
internal/worker/report.go      — Reporter: POST с ретраями, 4xx — окончательно
internal/worker/hide_linux.go  — токен не достаётся проверяемому коду
internal/jobs/executor.go      — только создаёт Job и возвращает running, не ждёт
internal/jobs/watcher.go       — informer на Jobs + workqueue: финал run, если отчёта нет
internal/dispatch              — StatusRunning от executor'а = «запущен, завершит кто-то другой»
internal/config                — CONTROL_PLANE_URL, RUN_TOKEN_KEY
internal/api/webhook.go        — repo из clone_url, а не full_name (баг, см. ниже)
```

```sh
make worker-load k8s-apply
make run-k8s     # теперь с Postgres: db-up + migrate + RUN_TOKEN_KEY
```

## Как результат попадает в базу

```
webhook → queued → Dispatcher.Claim → running → Executor: Jobs.Create → return running
                                                     (dispatcher свободен, берёт следующий)
Pod: worker → проверки → POST /runs/{id}/result (Bearer токен) → Store.Finish → succeeded/failed/timed_out
            → пишет /dev/termination-log → exit
Job: Complete / Failed → informer → watcher: run ещё running? → да: финал по Job / termination message
                                                              → нет: ничего (обычный случай)
```

Проверено в kind (control plane под токеном `agentic-ci-control-plane`, как на дне 3):

| Сценарий | Кто завершил | Итог |
|---|---|---|
| webhook → `google/uuid@0f11ee6` | отчёт worker'а | `succeeded` за 17 с, 4 checks, вывод `go test` в `result` |
| несуществующий коммит | отчёт (`error`); потом Job `Failed` — watcher видит, что run уже не running | `failed`, checkout=failed, остальные `cancelled` |
| `kubectl delete job` посреди проверки | watcher: `job deleted` | `failed`; worker получил SIGTERM, отчитался и получил **409** |
| `CONTROL_PLANE_URL` на мёртвый порт | отчёт сдался через 5 попыток / 8 с; watcher: termination message `passed` | `succeeded`, но `result: null`, checks остались `queued` |
| два задания, `DISPATCH_WORKERS=2` | — | оба Job'а шли параллельно |

### Решения

- **Callback, а не логи.** Читать логи Pod'а — нужен `pods/log`, разбор JSON из потока вперемешку со stderr, и логи пропадают вместе с Pod (TTL). Callback: worker сам отдаёт структуру, control plane принимает её как обычный HTTP-запрос. Минус — у Pod'а должен быть сетевой путь к control plane (сейчас `host.docker.internal`, неделя 4 — Service).
- **Два источника, оба compare-and-swap из `running`.** Отчёт — основной: только в нём шаги и вывод. Watcher — страховка на случаи, когда отчёта нет и не будет: Job упал (OOM, дедлайн, worker умер), удалён, отчёт не дошёл. Гонка между ними безопасна: `Finish` и `Transition` — `UPDATE … WHERE status = 'running'`, второй получает `ErrStatusConflict`.
- **Отчёт почти всегда первый — по построению.** Worker шлёт отчёт и ждёт ответа *до* выхода; Job станет `Complete` только после выхода. Поэтому watcher, увидев `Complete`, обычно находит run уже завершённым.
- **Executor больше не ждёт.** Возвращает `running` сразу после `Create`. Горутина dispatcher'а свободна — минус дня 3 («`DISPATCH_WORKERS=1` = один Job одновременно») закрыт. Сколько Job'ов идёт параллельно, теперь ограничивает квота namespace'а, а не число горутин.
- **Watcher — классический контроллер.** Informer (List + Watch, локальный кэш) → обработчики событий только кладут run id в workqueue → одна горутина достаёт и делает reconcile. Очередь схлопывает дубликаты (несколько событий одного Job'а — один reconcile) и даёт ретраи с backoff (`AddRateLimited`, до 10 раз).
  - Фильтр `app.kubernetes.io/name=agentic-ci-check` — на сервере (`WithTweakListOptions`), в кэш попадают только наши Jobs.
  - Update ставит в очередь только завершённый Job: у работающего `active`/`ready` меняются несколько раз.
  - Сначала `GetByID` run, потом Job: если отчёт уже всё сделал (обычный случай) — даже не смотрим в кэш и не ходим за Pod'ами.
  - **Перезапуск control plane.** Начальный List informer'а приходит как Add для каждого существующего Job: Job, завершившийся, пока нас не было, будет обработан при старте. Проверено тестом.
  - Resync 5 мин: каждый Job ещё раз в очередь, даже без изменений — второй шанс reconcile, который сдался.
  - Удалённый Job (в т. ч. tombstone `DeletedFinalStateUnknown`, если delete пропущен во время переподключения) при running run → `failed`.
- **`Failed` с `DeadlineExceeded` → `timed_out`**, любой другой `Failed` → `failed`. `Complete` без отчёта → termination message (мост дня 3 остался как запасной путь).
- **Маппинг статусов worker → run:** `passed` → `succeeded`, `failed`/`error` → `failed`, `timed_out` → `timed_out`. Шаг `skipped` → check `cancelled` (не выполнялся и не будет).
- **Checks = шаги worker'а.** `Finish` заменяет checks run'а шагами из отчёта (checkout/build/lint/test вместо дефолтных lint/test из API). Без отчёта checks не трогаются — видно, что деталей нет.
- **`runs.result jsonb`, а не колонки.** Формат принадлежит worker'у и будет расти (неделя 7 отдаст его агенту). jsonb меняет порядок ключей и пробелы — тесты сравнивают JSON по значению, не по байтам.

### Токен run

- **HMAC(ключ, run id), без хранения.** Control plane пересчитывает и сравнивает `hmac.Equal` (за постоянное время). Не нужна таблица токенов и миграция; токен годен только для своего run и только пока тот `running` (`Finish` требует `running`) — утёкший после завершения токен бесполезен. Доменная строка `"agentic-ci run result\0"` в MAC — чтобы ключ нельзя было переиспользовать для чего-то ещё.
- **Передаётся литералом в env Job'а**, не Secret'ом: секретов в `agentic-ci-runs` нет намеренно (политика дня 3). Литерал политика разрешает. Видно его тем, кто может читать Jobs там, — control plane и admin.
- **Не флагом**: командная строка видна всем на узле (`ps`), env — только своему пользователю.
- `RUN_TOKEN_KEY` обязателен при `EXECUTOR=kubernetes`, ≥ 16 байт. Без ключа `Valid` всегда `false` — control plane со stub executor'ом не принимает результаты вовсе.

### Проверяемый код не должен прочитать токен

Иначе тест может сам отправить `passed`. Проверяемый код — дети worker'а под **тем же uid**, а процесс может читать `/proc/<pid>/environ` и `/proc/<pid>/mem` других процессов своего пользователя.

1. `os.Unsetenv(AGENTIC_CI_RUN_TOKEN)` до запуска команд — дети не наследуют (`os/exec` передаёт `os.Environ()`).
2. `prctl(PR_SET_DUMPABLE, 0)` — `/proc/1/{environ,mem}` становятся `root:root`, ptrace своим uid запрещён. Детям флаг сбрасывается на exec — они обычные процессы, worker — нет. `CAP_SYS_PTRACE` в Pod сброшен (`drop: [ALL]`), обойти нечем.

Проверено `kubectl exec` в работающий Pod, uid 10001:

```
-r-------- 1 root root 0 … /proc/1/environ
cat: /proc/1/environ: Permission denied
/proc/27 git: no token
/proc/29 go: no token
/proc/597 compile: no token
/proc/613 sh: HAS TOKEN        ← это сам kubectl exec: runtime даёт exec'у env из спецификации контейнера
```

Чего это **не** даёт: проверяемый код может убить worker'а (тот же uid, `kill 1`) — тогда отчёта нет, worker выходит не 0, Job `Failed` → `failed`. Себе хуже сделать может, `passed` подделать — нет. Настоящее разделение — отдельный контейнер с другим uid для отправки отчёта (sidecar); пока не нужно.

## Тесты

- `runtest` (memory + Postgres): `Finish` записывает статус/checks/result; без checks не трогает их; только из `running` (queued/уже завершённый → `ErrStatusConflict`, ничего не меняется); невалидный outcome ничего не пишет; 10 конкурентных `Finish` — ровно один выигрывает, и checks только его.
- `api`: 204 + checks + result; повторная доставка → 409, статус не меняется; 401 без токена / с токеном другого run / под другим ключом; 400 на мусор, неизвестный статус, дубликат шага; 404; 409 для queued.
- `worker`: Reporter — 2xx, ретраи на 5xx, 4xx без ретрая, сдаётся по ctx.
- `jobs`: watcher на fake clientset + настоящем informer'е: deadline → `timed_out`, BackoffLimitExceeded → `failed`, Complete + termination message, Complete без Pod → `failed`, удалён → `failed`, завершился до старта watcher'а, уже завершённый отчётом run не трогается (0 Transition).
- `dispatch`: executor вернул `running` — run остаётся running, dispatcher идёт к следующему.

## Грабли

- **Webhook-задания никогда бы не прошли.** Webhook клал в `repo` `repository.full_name` (`google/uuid`), а worker принимает только `https://` URL — exit 2 до проверок и до отчёта. Через `POST /runs` с полным URL всё работало, поэтому не заметили. Теперь `repository.clone_url`. Нашлось только на сквозном сценарии с настоящим webhook'ом — ради этого он и в плане.
- **fake clientset теряет события между List и Watch.** Настоящий API-сервер продолжает watch с `resourceVersion` из List, fake — нет. Тест ждёт, пока в `c.Actions()` появится `watch`, и только потом меняет Job.
- **`host.docker.internal` из Pod'а kind работает** (Docker Desktop): CoreDNS форвардит на DNS узла-контейнера. На Linux без Docker Desktop его нет — там `CONTROL_PLANE_URL` на IP хоста в docker-сети kind.
- **`json.RawMessage(nil)` в pgx** — явно передаём `nil` как `any`, чтобы в jsonb лёг SQL `NULL`, а не JSON `null`.
- **`go mod tidy`** после `client-go/informers` и `workqueue`: одна новая косвенная зависимость (`go-difflib`) — основное client-go уже притащил на дне 3.

## Что осталось

- Reaper (неделя 5): run, у которого lease истёк, а Job так и не появился (ошибка `Create` после claim → сейчас `failed` сразу, но падение процесса между claim и create оставит `running`).
- `attempt` в имени Job (`run-<id>-<attempt>`) — тоже неделя 5.
- Неделя 4: control plane в кластере, `CONTROL_PLANE_URL` → Service; NetworkPolicy, чтобы Pod проверки ходил только к нему, DNS и наружу на 443.

## Шпаргалка

```sh
make run-k8s
curl -XPOST localhost:8080/runs -d '{"repo":"https://github.com/google/uuid","commit":"0f11ee6918f41a04c201eceeadf612a377bc7fbc"}'
curl -s localhost:8080/runs/<id> | jq '{status, checks, steps: [.result.steps[] | {name, status, exit_code}]}'
kubectl -n agentic-ci-runs get jobs -l app.kubernetes.io/name=agentic-ci-check
kubectl -n agentic-ci-runs logs job/run-<id> | grep report
# подписанный webhook
body='{"action":"opened","pull_request":{"head":{"sha":"0f11ee6918f41a04c201eceeadf612a377bc7fbc"}},"repository":{"clone_url":"https://github.com/google/uuid.git"}}'
sig="sha256=$(printf %s "$body" | openssl dgst -sha256 -hmac secret -hex | awk '{print $NF}')"
curl -XPOST localhost:8080/webhooks/github -H 'X-GitHub-Event: pull_request' -H "X-GitHub-Delivery: $(uuidgen)" -H "X-Hub-Signature-256: $sig" -d "$body"
```
