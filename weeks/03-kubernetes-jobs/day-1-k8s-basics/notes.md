# Заметки · День 1

## Шаг 1: кластер kind

```sh
brew install kind                                   # v0.33.0
kind create cluster --config deploy/kind/cluster.yaml
```

`deploy/kind/cluster.yaml` — один узел `control-plane`, имя кластера `agentic-ci`, контекст kubectl — `kind-agentic-ci`. Kubernetes v1.37, containerd внутри Docker-контейнера.

- **kind — это узлы-контейнеры.** Каждый «узел» — Docker-контейнер, внутри которого kubelet и containerd. Поэтому образы с хоста кластер не видит: у containerd узла свой кэш. Свои образы — через `kind load docker-image` (день 2) или локальный registry (неделя 4).
- Конфиг в репозитории, а не флаги в голове: на неделе 4 к нему добавятся registry и `make cluster-up`.
- Узел сразу после создания — `NotReady`: ещё не поднялся CNI. Через несколько секунд — `Ready`.

## Pod, Job, Deployment, namespace

| | Что это | Когда Pod завершился |
|---|---|---|
| **Pod** | Один или несколько контейнеров на одном узле с общей сетью и томами. Сам по себе не перезапускается на другом узле. | Ничего: если удалить — пропал. |
| **Deployment** | «Держи N реплик **всегда**». Через ReplicaSet. | Создаёт новый: завершение = сбой. `restartPolicy` только `Always`. |
| **Job** | «Доведи до N **успешных** завершений». | Код 0 — задача выполнена, больше не запускает. Не 0 — повторяет, пока не кончится `backoffLimit`. `restartPolicy` только `Never` или `OnFailure`. |
| **namespace** | Область имён и граница для RBAC, квот, NetworkPolicy. | — |

**Главное отличие Job от Deployment:** у Deployment нормальное состояние — «работает», и выход процесса — это авария. У Job нормальное состояние — «закончился», и выход с кодом 0 — это цель. Для нас: проверка run — конечная работа с результатом, а control plane — сервис, который должен работать всегда. Первое — Job, второе — Deployment (неделя 4).

Namespace `agentic-ci-runs` — отдельно от будущего control plane: на день 3 в нём будут ServiceAccount без прав и квоты, и права control plane «создавать Jobs» дадим только в нём.

## Шаг 2: Job с `go test`

`deploy/examples/go-test-job.yaml`:

- **Репозиторий и коммит — фиксированные:** `google/uuid` на `v1.6.0` (`0f11ee69…`). Небольшой, без зависимостей, тесты за миллисекунды.
- **Клонирование по коммиту:** `git init` + `git fetch --depth 1 <repo> <sha>` + `checkout FETCH_HEAD`. `git clone --branch` принимает только ветку или тег, а нам нужен ровно тот коммит из webhook. GitHub разрешает fetch по SHA.
- **`generateName: go-test-`** и `kubectl create`, а не `apply`: у каждого запуска свой Job (`go-test-kvfz4`). `apply` с фиксированным `name` второй раз ничего бы не создал — `spec.template` у Job менять нельзя.
- **`backoffLimit: 0`**: упавший тест — результат, а не случайный сбой. Повтор даст то же самое и потратит ресурсы.
- **`activeDeadlineSeconds: 300`** — потолок на весь Job, включая скачивание образа и clone.
- **`ttlSecondsAfterFinished: 600`** — Job и его Pod удаляются через 10 минут после завершения. Без этого завершённые Job копятся вечно.
- **`automountServiceAccountToken: false`** — проверяемый код не получает токен к API кластера. Подробнее — день 3.
- **requests/limits:** 500m/512Mi и 1 CPU/1Gi.
- `golang:1.27` — в образе уже есть git, отдельный init-контейнер для клонирования пока не нужен.

```sh
kubectl apply  -f deploy/examples/namespace.yaml
kubectl create -f deploy/examples/go-test-job.yaml
kubectl -n agentic-ci-runs wait --for=condition=complete job/go-test-kvfz4
kubectl -n agentic-ci-runs logs job/go-test-kvfz4
# ok  	github.com/google/uuid	0.013s
```

34 с, из них ~15 с — скачивание `golang:1.27` (≈ 300 МБ) в первый раз. Сам `go test` — 16 с вместе с clone и сборкой.

## Шаг 3: как Job падает

Три варианта того же Job (через `sed` по манифесту, в репозиторий не клал):

| Вариант | Что сломал | Статус Pod | Код | Условие Job |
|---|---|---|---|---|
| fail | добавил `TestBoom` с `t.Fatal`, `backoffLimit: 2` | `Error` ×3 | 1 | `Failed`, `BackoffLimitExceeded` |
| oom | `limits.memory: 64Mi` | `OOMKilled` | 137 | `Failed`, `BackoffLimitExceeded` |
| slow | `sleep 600`, `activeDeadlineSeconds: 15` | Pod удалён | — | `Failed`, `DeadlineExceeded` |

### `backoffLimit` и экспоненциальная пауза

| Pod | создан | закончился |
|---|---|---|
| 1 | 11:59:27 | 11:59:43 |
| 2 | 11:59:53 (+10 с) | 12:00:08 |
| 3 | 12:00:28 (+20 с) | 12:00:43 |

- `backoffLimit: 2` = **три** попытки: первая и два повтора.
- Пауза между попытками удваивается: 10 с, 20 с, 40 с… до 6 минут. С `backoffLimit` по умолчанию (**6**) упавший тест крутился бы ~10 минут, прежде чем Job признал бы поражение. Поэтому явно `0`.
- Каждая попытка — **новый Pod** (при `restartPolicy: Never`). Старые остаются, их логи можно прочитать по имени Pod.

### `kubectl logs job/...` показывает один Pod

```
Found 3 pods, using pod/go-test-fail-zmjlt-9vtll
```

Берёт первый попавшийся, не последний. Для чтения результата из кода это не годится — нужно выбрать Pod самим (по `job-name` и времени). Вопрос дня 4.

### OOM: без логов

Убит за секунду, ещё на `git fetch`. Код 137 = 128 + 9 (SIGKILL), `reason: OOMKilled` в `status.containerStatuses[].state.terminated`. Логов нет совсем. Отличить OOM от упавшего теста можно только по статусу Pod, а не по выводу.

### Дедлайн: Pod удаляется, логи пропадают

- По `activeDeadlineSeconds` Job удаляет **все** свои Pod. `kubectl logs` после этого — ничего: вывод потерян.
- `Failed` выставлен в 12:00:13, а дедлайн был в 11:59:42 — **на 31 с позже.** Это `terminationGracePeriodSeconds` (30 с по умолчанию): Pod получил SIGTERM, а `sh` с PID 1 его игнорирует (у PID 1 нет обработчиков по умолчанию), и `sleep` дожил до SIGKILL. Наш worker на дне 2 должен ловить SIGTERM сам.
- `activeDeadlineSeconds` считается от старта Job и включает все повторы и паузы между ними. Сильнее `backoffLimit`.

### Выводы для дизайна

- **Код выхода Pod — плохой канал для результата.** «Тест упал», «OOM», «дедлайн», «нет сети при clone» на уровне Job все выглядят как `Failed`, разница только в деталях статуса Pod. Отсюда решение для дня 2: **worker выходит с 0, если смог выполнить проверки, независимо от того, прошли ли они**, а результат отдаёт отдельно, JSON. `Failed` у Job тогда значит «сломалась инфраструктура», а не «сломался код».
- **Логи Pod — не хранилище.** Удаляются вместе с Pod: по TTL, по дедлайну, при удалении Job. Результат нужно забрать до этого (день 4).
- Это тот же вопрос, что и на дне 3 недели 2: у Job два вида неудачи (результат и сбой), как у run `failed` и `timed_out`/`cancelled`. Отображение Job → статус run — день 4.

## Грабли

- **`kubectl logs` по удалённому Pod висит, а не падает сразу:** `error: timed out waiting for the condition` — не самое понятное сообщение для «Pod больше нет».
- Первый Job ждал образ `golang:1.27` ~15 с; дальше `already present on machine`. На дне 2 образ worker будем грузить в kind заранее.

## Шпаргалка

```sh
kubectl -n agentic-ci-runs get job,pod
kubectl -n agentic-ci-runs describe job <job>        # события: SuccessfulCreate, BackoffLimitExceeded…
kubectl -n agentic-ci-runs logs <pod>
kubectl -n agentic-ci-runs get events --sort-by=.lastTimestamp
kubectl -n agentic-ci-runs get job <job> -o jsonpath='{.status.conditions}'
kubectl -n agentic-ci-runs delete job -l app.kubernetes.io/name=agentic-ci-check
```
