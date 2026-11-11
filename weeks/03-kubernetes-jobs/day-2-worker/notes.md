# Заметки · День 2

## Что получилось

```
cmd/worker/main.go            — флаги, SIGTERM, JSON в stdout, код выхода
internal/worker/worker.go     — шаги, статусы, Result
internal/worker/exec.go       — запуск команды: группа процессов, kill по ctx
internal/worker/tail.go       — хвост вывода, не больше N байт
deploy/worker/Dockerfile      — многоэтапная сборка образа
deploy/examples/worker-job.yaml
```

```sh
make worker-load                                    # docker build + kind load docker-image
kubectl create -f deploy/examples/worker-job.yaml
kubectl -n agentic-ci-runs logs job/worker-v6nxd | grep -v '"msg"' | jq .
```

## Результат: JSON

Одна строка JSON в stdout (в примере сокращено):

```json
{
  "repo": "https://github.com/google/uuid",
  "commit": "0f11ee6918f41a04c201eceeadf612a377bc7fbc",
  "status": "passed",
  "started_at": "2026-11-11T12:30:41Z",
  "duration_ms": 17595,
  "steps": [
    {"name": "checkout", "commands": ["git init --quiet .", "git fetch --quiet --depth 1 … …", "git checkout --quiet FETCH_HEAD"],
     "status": "passed", "exit_code": 0, "duration_ms": 725, "output": ""},
    {"name": "build", "commands": ["go build ./..."], "status": "passed", "exit_code": 0, "duration_ms": 10943, "output": "…"},
    {"name": "lint",  "commands": ["go vet ./..."],   "status": "passed", "exit_code": 0, "duration_ms": 2203,  "output": ""},
    {"name": "test",  "commands": ["go test ./..."],  "status": "passed", "exit_code": 0, "duration_ms": 3722,
     "output": "ok  \tgithub.com/google/uuid\t0.011s\n"}
  ]
}
```

- **Длительность — `duration_ms`, целое число**, а не строка `"10.9s"`: машине не нужно парсить формат Go.
- **`output` — последние 16 КиБ** (`-max-output`) stdout+stderr шага, флаг `output_truncated`. Ошибка обычно в конце; весь вывод `go test` большого проекта в JSON и в базу тащить незачем. Обрезка — по границе символа UTF-8, иначе JSON превратил бы половинку символа в `U+FFFD`.
- **`exit_code: -1`** — процесс не завершился сам: не запускался, убит по сигналу.
- **`commands`** — для человека, чтобы было видно, что именно запускалось.

### Статусы

| Статус | Шаг | Значение |
|---|---|---|
| `passed` | прошёл | |
| `failed` | проверка нашла проблему в коде: тест, сборка, vet | **вердикт** |
| `timed_out` | убит по дедлайну | вердикта нет |
| `error` | не смог выполниться: не скачался коммит, нет бинарника, пришёл SIGTERM | вердикта нет |
| `skipped` | не запускался: checkout не прошёл или кончилось время | вердикта нет |

Итоговый `status`: `timed_out`, если хоть один шаг `timed_out`; иначе `error`, если хоть один `error`/`skipped`; иначе `failed`, если хоть один `failed`; иначе `passed`. **Неполная проверка важнее упавшей:** «failed» при не дошедших до конца шагах скрыл бы, что остальное не проверено.

Маппинг на статусы run (день 4) получается почти один к одному: `passed → succeeded`, `failed → failed`, `timed_out → timed_out`, `error → failed`? — открытый вопрос, `error` ближе к «повторить», чем к «код плохой».

### Код выхода

Вывод дня 1: код выхода Pod — плохой канал для результата. Поэтому:

| Код | Когда | Job |
|---|---|---|
| 0 | проверки дошли до конца, `passed` **или** `failed` | `Complete` |
| 1 | вердикта нет: `error`, `timed_out` | `Failed` |
| 2 | неверные аргументы, JSON нет | `Failed` |

Упавший тест → Job `Complete`, а вердикт в JSON. `Failed` у Job значит «проверка не состоялась».

## Шаги

1. **checkout** — `git init` + `git fetch --depth 1 <repo> <sha>` + `checkout FETCH_HEAD`, как на дне 1. Ненулевой код здесь — `error`, а не `failed`: не скачался коммит ≠ плохой код. Если checkout не прошёл, остальные `skipped`.
2. **build** — `go build ./...`. Первым: самый дешёвый сигнал.
3. **lint** — `go vet ./...`.
4. **test** — `go test ./...`.

- **Шаги идут дальше, даже если build упал.** Их вывод может сказать больше, а время на сломанной сборке всё равно маленькое: все падают на компиляции.
- **lint = `go vet`, не golangci-lint.** `go vet` есть в любом образе golang и работает в любом репозитории без конфига. golangci-lint — ещё один бинарник в образе, и у каждого проекта свой `.golangci.yml` и версия; это вопрос «настраиваемых шагов», не сегодняшний.
- **`go test` сам запускает часть vet** (`printf`, `atomic`, `bool`, …). Поэтому ошибка формата `%d` для строки роняет и lint, и test — поймали это тестом.
- Шаги **зашиты в коде**, а не приходят снаружи. Из внешнего мира в команды попадают только `repo` и `commit`, и они проверяются (`Options.Validate`): commit — ровно 40 hex-символов, repo — URL со схемой `https` (или `file` для тестов). Иначе `-repo=--upload-pack=…` стал бы опцией git, а `ssh://` потребовал бы ключей.

## `os/exec`, контексты и тайм-ауты

```go
cmd := exec.CommandContext(ctx, args[0], args[1:]...)
cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
cmd.WaitDelay = time.Second
```

- **`CommandContext` по умолчанию убивает только сам процесс.** `go test` запускает тестовый бинарник дочерним процессом. Убьём `go` — бинарник живёт дальше, держит открытым pipe stdout, и `Wait` ждёт его вечно.
- **`Setpgid: true`** — команда в своей группе процессов; **`Kill(-pid)`** — сигнал всей группе. Тест `TestRunDeadline` это проверяет: тестовый код запускает `sleep 3601` и висит; после дедлайна `pgrep` его не находит.
- **`cmd.Cancel`** (Go 1.20+) — что делать при отмене ctx вместо `Process.Kill`. **`WaitDelay`** — сколько ещё ждать закрытия pipe после этого, если кто-то сбежал из группы (`setsid`). Без него `Wait` может зависнуть навсегда.
- **SIGKILL сразу, а не SIGTERM**: проверке нечего сохранять, а наш собственный grace period короткий.
- **Таймаут — один на все шаги** (`-timeout`, по умолчанию 10 мин), а не на каждый. Отличаем дедлайн от отмены через `context.Cause`: `DeadlineExceeded` → `timed_out`, иначе → `error` с причиной.
- **`signal.NotifyContext` в Go 1.27 кладёт сигнал в `context.Cause`** — в JSON видно `"go: interrupted: terminated signal received"`.

### SIGTERM в кластере

На дне 1 `sh` как PID 1 игнорировал SIGTERM, и Job становился `Failed` на 31 с позже дедлайна. Теперь worker ловит SIGTERM сам. Проверили Job с `activeDeadlineSeconds: 8` (build идёт 11 с):

```
12:35:02.419  step started   build
12:35:09.026  step finished  build  error   "go: interrupted: terminated signal received"
12:35:09.026  checked        error
Job: DeadlineExceeded 12:35:09
```

JSON вышел в ту же секунду, Job завершился без 30 с ожидания. Но **Pod при дедлайне удаляется, и JSON вместе с ним** — поймали его только через `kubectl logs -f`, запущенный заранее. Вопрос дня 4.

В манифесте `terminationGracePeriodSeconds: 10`: worker'у нужна доля секунды, держать Pod 30 с незачем. `activeDeadlineSeconds: 330` > `-timeout=5m`: свой дедлайн worker должен встретить раньше Kubernetes и отдать нормальный `timed_out`.

## Docker: многоэтапная сборка

```dockerfile
FROM golang:1.27 AS build          # 1: собираем бинарник worker
COPY go.mod go.sum ./ ; go mod download
COPY cmd/worker/ internal/worker/  # только то, из чего собирается worker
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=…"

FROM golang:1.27                   # 2: где выполняются проверки
RUN useradd --uid 10001 worker
COPY --from=build /out/worker /usr/local/bin/worker
USER 10001
```

- **Финальный образ — `golang`, а не distroless.** Worker проверяет чужой Go-код, ему нужны `go` и `git`. Выигрыш многоэтапной сборки здесь не в размере (904 МБ — по сути сам `golang:1.27`), а в том, что **наши исходники, кэш модулей и кэш сборки остались в первом этапе**.
- **Копируем только `cmd/worker` и `internal/worker`**: правка control plane не инвалидирует слои worker. Если worker начнёт импортировать другой пакет — сборка упадёт, и это будет видно сразу.
- **`--mount=type=cache`** для `/go/pkg/mod` и кэша сборки — пересборка за секунды.
- **Не root** (`USER 10001`, в Job `runAsNonRoot: true`, `allowPrivilegeEscalation: false`): проверяемый код запускается от этого пользователя. Числовой UID — чтобы `runAsNonRoot` мог проверить его без `/etc/passwd`.
- `.dockerignore`: без `.git`, `bin`, `weeks` — меньше контекст.

### kind load

`make worker-load` = `docker build` + `kind load docker-image --name agentic-ci agentic-ci-worker:dev`. У узла kind свой containerd (день 1), образ с хоста он не видит. В Job `imagePullPolicy: Never`: попытка скачать `agentic-ci-worker:dev` из Docker Hub дала бы `ErrImagePull`, а так — сразу понятный `ErrImageNeverPull`, если забыли загрузить.

## Цифры

google/uuid v1.6.0 в kind, 1 CPU: Job 20 с, из них build **11 с**, vet 2 с, test 4 с, checkout 0,7 с. Build — это компиляция stdlib в пустой кэш: `GOCACHE` пустой в каждом Pod. Общий кэш сборки между Job'ами (том или прогретый образ) — кандидат на оптимизацию, не сейчас.

## Грабли

- **Kubernetes «No space left on device».** Первый Job упал за секунду: `mkdir /tmp/checkout-…: no space left on device`. Диск VM Docker Desktop (59 ГБ) был забит на 100 %, из них 20 ГБ — build cache. `docker builder prune -f` → 25 ГБ свободно. Узел kind — контейнер на том же диске, что и всё остальное в Docker.
- **`kubectl wait --for=condition=complete` по упавшему Job ждёт до тайм-аута**, а не падает сразу: `Failed` — другое условие. Ждать либо цикл по `.status.conditions`, либо `--for=jsonpath`.
- **`defer`, меняющий результат, работает только с именованным результатом.** `runStep` заполнял `Output` и `DurationMS` в `defer`, но возвращал `st` по значению — `return st` копирует до `defer`. Тесты показали пустой вывод и 0 мс. Решение — `func runStep(...) (st Step)`.
- **`kubectl logs` смешивает stdout и stderr.** JSON результата — единственная строка без `"msg"`, логи worker — JSON-строки slog. Сейчас разделяем `grep -v '"msg"'` — костыль. Для дня 4: termination message (`/dev/termination-log`, лимит 4 КиБ — весь вывод не влезет), отдельный файл, или worker сам отправляет результат в control plane.

## Шпаргалка

```sh
make build-worker && ./bin/worker -repo file:///path/to/repo -commit <sha>    # локально
make worker-load                                                             # образ в kind
kubectl create -f deploy/examples/worker-job.yaml
kubectl -n agentic-ci-runs logs job/<job> | grep -v '"msg"' | jq '{status, steps: [.steps[] | {name, status, duration_ms}]}'
docker exec agentic-ci-control-plane df -h /                                 # место на узле kind
```
