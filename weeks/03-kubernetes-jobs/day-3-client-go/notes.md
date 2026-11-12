# Заметки · День 3

## Что получилось

```
internal/jobs/spec.go          — Spec → *batchv1.Job: имя, labels, лимиты, дедлайн, TTL, securityContext
internal/jobs/executor.go      — dispatch.Executor: создать Job, дождаться, прочитать вердикт
internal/jobs/jobs_test.go     — тесты на fake clientset
internal/config                — EXECUTOR, JOB_NAMESPACE, WORKER_IMAGE, WORKER_SERVICE_ACCOUNT, RUN_TIMEOUT, JOB_TTL
cmd/control-plane/main.go      — выбор executor, клиент Kubernetes, lease под Job
cmd/worker/main.go             — флаг -status-file
deploy/k8s/runs.yaml           — namespaces, Pod Security, квота, ServiceAccount'ы, Role
deploy/k8s/policy.yaml         — ValidatingAdmissionPolicy: форма Job'ов control plane, запрет секретов
deploy/examples/secret-probe.yaml — ручная проверка «worker не читает секреты»
```

```sh
make worker-load          # образ worker с -status-file
make run-k8s              # kubectl apply deploy/k8s/{runs,policy}.yaml + control plane с EXECUTOR=kubernetes
curl -XPOST localhost:8080/runs -d '{"repo":"https://github.com/google/uuid","commit":"0f11ee6918f41a04c201eceeadf612a377bc7fbc"}'
kubectl -n agentic-ci-runs get jobs -l agentic-ci.dev/run-id=<id>
```

## Задание → Job

```
POST /runs → queued → Dispatcher.Claim → jobs.Executor.Execute
  → Jobs.Create(run-<id>)  → poll Get каждые 2 с → Complete / Failed
  → Pod.status.containerStatuses[0].state.terminated.message → "passed" → succeeded
```

Проверено в kind: run → Job `run-01a1cf65-…` → `succeeded` за 22 с. Несуществующий коммит → worker `error`, код 1 → Job `Failed` (`BackoffLimitExceeded`) → run `failed`.

### Решения

- **Имя Job = `run-<run id>`, а не `generateName`.** Create идемпотентен: если dispatcher упал после создания Job и задание взяли снова, второй Create получит `AlreadyExists`, и мы подхватим существующий Job, а не запустим проверку дважды. Метку `run-id` при этом сверяем: Job с нашим именем, но чужой меткой — ошибка, а не «наш». UUID — 36 символов, `run-` + 36 = 40 < 63 (лимит label `job-name`).
  - Минус: run, который reaper вернёт в `queued` после упавшего Job (неделя 5), подхватит тот же упавший Job. Когда появится `attempt`, имя станет `run-<id>-<attempt>`.
- **Labels**: `app.kubernetes.io/name=agentic-ci-check` и `agentic-ci.dev/run-id=<uuid>` — и на Job, и на шаблоне Pod. По ним день 4 будет фильтровать informer, а человек — `kubectl get -l`.
- **`activeDeadlineSeconds = RUN_TIMEOUT + 30 с`** (по умолчанию 330). Как на дне 2: worker встречает свой дедлайн раньше Kubernetes и успевает отдать `timed_out`.
- **Lease = activeDeadline + 1 мин** (6 мин 30 с). Раньше lease был 30 с под заглушку — Job за это время даже не успеет собраться. Правило: lease должен пережить Job, иначе run «потеряется» (dispatcher бросит его как чужой), пока Job ещё работает.
- **`ttlSecondsAfterFinished = JOB_TTL`** (10 мин): Job и Pod удаляет TTL-контроллер. Пока мы ждём опросом, Job удалённый до того, как мы увидели финал, — ошибка `get job: not found` → run `failed`. С 10 мин и опросом раз в 2 с это не случается; на дне 4 informer.
- **`imagePullPolicy: IfNotPresent`**, а не `Never` как в примере дня 2: работает и с `kind load`, и с registry (неделя 4).

### Откуда вердикт: termination message

Executor должен вернуть `succeeded` или `failed`, а Job `Complete` означает только «вердикт есть» (день 2: упавший тест → код 0). Сам вердикт — в JSON в логах, но разбирать логи — день 4.

Мост на сегодня: worker с `-status-file=/dev/termination-log` пишет туда итоговый статус (`passed`, `failed`, …). Kubernetes кладёт содержимое этого файла в `status.containerStatuses[].state.terminated.message` — читается одним `List` подов, без логов. Лимит 4 КиБ — статусу в 6 байт хватает, полному JSON нет.

Маппинг: `passed` → `succeeded`; любой другой статус или Job `Failed` → `failed`. `timed_out` диспетчер пока не принимает — только `succeeded`/`failed`.

### Ждём опросом

`Get` раз в 2 с, пока у Job нет условия `Complete` или `Failed` со `status: True`. Просто и достаточно на один dispatcher. Минусы, которые закроет informer на дне 4: запрос к API на каждое задание каждые 2 с; горутина dispatcher'а занята всё время работы Job — `DISPATCH_WORKERS=1` значит один Job одновременно.

Замечено: у завершившегося Job два условия — `SuccessCriteriaMet` и `Complete`. Проверяем именно `Complete`/`Failed`, а не «последнее условие».

## Изоляция

### Namespace и Pod Security

`agentic-ci-runs` — только Jobs проверок. Метка `pod-security.kubernetes.io/enforce: restricted`: Pod Security Admission отклоняет любой Pod, который может стать root, добавить capabilities или повысить привилегии, — **кто бы его ни создал**, хоть control plane с ошибкой в коде, хоть человек руками. Проверка:

```
$ kubectl -n agentic-ci-runs run psa-test --overrides='{… "privileged":true,"runAsUser":0 …}' --dry-run=server
Error from server (Forbidden): … violates PodSecurity "restricted:latest": privileged …, runAsUser=0 …, seccompProfile …
```

Поэтому в Pod проверки: `runAsNonRoot`, `seccompProfile: RuntimeDefault`, `capabilities.drop: [ALL]`, `allowPrivilegeEscalation: false`. Без этого PSA не пустит.

- **Пример дня 1 (`go-test-job.yaml`) пришлось поправить**: `golang:1.27` по умолчанию root. Теперь `runAsUser: 65534`, `HOME=/tmp`, `GOPATH=/tmp/go`. Проверено — `ok github.com/google/uuid`.
- `deploy/examples/namespace.yaml` удалён: namespace теперь в `deploy/k8s/runs.yaml` с метками. Два манифеста одного namespace через `kubectl apply` затирали бы метки друг друга.

### Квота

`ResourceQuota checks`: на все проверки вместе не больше 4 CPU / 4 GiB requests, 8 CPU / 8 GiB limits, 20 GiB ephemeral-storage, 50 Jobs. Поток webhook'ов не займёт весь узел.

**Квота с `limits.X` требует, чтобы у каждого Pod был limit на X** — иначе Pod отклоняется. Поэтому у Job появился `ephemeral-storage: 2Gi` (checkout + кэши Go пишутся на диск узла — день 2 уже ловил «No space left on device»), и его пришлось добавить во все примеры.

### Service accounts и RBAC

| | Где | Права |
|---|---|---|
| `agentic-ci-worker` | `agentic-ci-runs` | никаких; `automountServiceAccountToken: false` и у SA, и в Pod |
| `agentic-ci-control-plane` | `agentic-ci` (неделя 4 — туда Deployment) | Role в `agentic-ci-runs`: jobs create/get/list/watch/delete, pods get/list/watch, pods/log get |

- **Отдельный SA worker'а, а не `default`.** Права, выданные когда-нибудь `default` (кем-то, для чего-то), не достанутся проверяемому коду.
- **Токен не монтируется — два уровня.** На SA (`automountServiceAccountToken: false`) и в Pod. В Pod сильнее: настройка Pod перекрывает настройку SA — это проверка `token` ниже.
- **Role, а не ClusterRole**: control plane может создавать Jobs только в `agentic-ci-runs`. Секретов в Role нет ни в каком виде.
- **`enableServiceLinks: false`**: без этого в env Pod попадают `*_SERVICE_HOST/PORT` всех Service namespace'а.
- **Право создавать Job = право читать любой секрет namespace'а.** `kubectl auth can-i get secrets` для control plane — `no`, но Job с `volumes: [{secret: {secretName: probe}}]` и `cat /s/password` от его имени создался и напечатал `hunter2` (проверено). RBAC проверяет, кто создаёт Job, а не что в шаблоне Pod. Поэтому граница — namespace: **в `agentic-ci-runs` не должно быть секретов вообще** (и ServiceAccount'ов с правами — их тоже можно указать в шаблоне). Секреты control plane (БД, GitHub) живут в `agentic-ci`, куда у него нет права создавать Pod'ы.

### Проверено руками: worker не читает секреты

**1. RBAC глазами API-сервера** (`kubectl auth can-i --as=system:serviceaccount:…`):

```
== agentic-ci-worker                      == agentic-ci-control-plane
get secrets -n agentic-ci-runs   no       get secrets -n agentic-ci-runs   no
list secrets -n agentic-ci-runs  no       list secrets -n agentic-ci-runs  no
get secrets -n kube-system       no       get secrets -n kube-system       no
list pods -n agentic-ci-runs     no       list pods -n agentic-ci-runs     yes
create jobs -n agentic-ci-runs   no       create jobs -n agentic-ci-runs   yes
create pods -n agentic-ci-runs   no       create jobs -n default           no
```

**2. Изнутри Pod** (`deploy/examples/secret-probe.yaml`). Создали секрет `probe` в том же namespace и два Pod на образе worker с `curl` к `https://kubernetes.default.svc`:

```
[notoken] token: none
[notoken] GET …/agentic-ci-runs/secrets/probe -> 403 secrets "probe" is forbidden: User "system:anonymous" cannot get …
[notoken] GET …/kube-system/secrets           -> 403 … User "system:anonymous" cannot list …
[token]   token: mounted
[token]   GET …/agentic-ci-runs/secrets/probe -> 403 secrets "probe" is forbidden: User "system:serviceaccount:agentic-ci-runs:agentic-ci-worker" cannot get …
[token]   GET …/agentic-ci-runs/jobs          -> 403 … cannot list resource "jobs" …
```

- `notoken` — ровно то, что получает проверка: токена нет, для API это `system:anonymous`.
- `token` — токен примонтирован намеренно: даже если когда-нибудь его включат, RBAC не даст ничего.
- env: ни одной переменной с `secret`/`token`/`password`/`key` в имени.

**3. Control plane под своим SA.** Чтобы убедиться, что Role достаточно (а не что работает с правами админа kind), запускали control plane с kubeconfig на токене `agentic-ci-control-plane`:

```sh
kubectl config view --raw --minify --flatten > /tmp/cp.kubeconfig
kubectl --kubeconfig /tmp/cp.kubeconfig config set-credentials cp --token="$(kubectl -n agentic-ci create token agentic-ci-control-plane)"
kubectl --kubeconfig /tmp/cp.kubeconfig config set-context --current --user=cp
KUBECONFIG=/tmp/cp.kubeconfig EXECUTOR=kubernetes … ./bin/control-plane
```

Задание прошло до `succeeded` — `create jobs`, `get jobs`, `list pods` хватает.

### Дыра: право создавать Job = право читать секреты

Нашлась уже после «готово». `kubectl auth can-i get secrets -n agentic-ci-runs --as=…control-plane` — `no`. Но от имени control plane создали Job:

```yaml
volumes: [{name: s, secret: {secretName: probe}}]
containers: [{command: ["cat", "/s/password"], volumeMounts: [{name: s, mountPath: /s}], …}]
```

`kubectl logs job/steal` → `hunter2`. **RBAC проверяет, кто создаёт Job, а не что в шаблоне Pod**: секрет монтирует kubelet, а не создатель Job. Так же через шаблон доступны `env.valueFrom.secretKeyRef`, `envFrom.secretRef` и любой ServiceAccount namespace'а. Выразить «может создавать Job, но без секретов» в RBAC нельзя — это работа admission.

Кто может этим воспользоваться: **не проверяемый код** (токена нет, Jobs — 403), а control plane — ошибкой (поле из webhook попало в шаблон; «настраиваемые шаги» в будущем) или при взломе. Взлом добавляет мало — у control plane и так пароль БД; главный риск — собственные баги.

**Решение — два слоя, `deploy/k8s/policy.yaml`** (`ValidatingAdmissionPolicy`, CEL, встроено в Kubernetes, без вебхука):

1. **`agentic-ci-check-jobs`** — Job'ы от `agentic-ci-control-plane` в `agentic-ci-runs` должны выглядеть как то, что строит `jobs.Spec`: SA `agentic-ci-worker`, `automountServiceAccountToken: false`, тома только `emptyDir`, без `imagePullSecrets`, env только литералы (ни `envFrom`, ни `valueFrom`), образ `agentic-ci-worker:…` (и у init-контейнеров). Только для control plane (`matchConditions` по `request.userInfo.username`): у admin'а и так есть доступ к секретам, а примеры дня 1 используют `golang:1.27`.
2. **`agentic-ci-runs-no-secrets`** — `Secret` в `agentic-ci-runs` не создаётся никем, даже cluster-admin. «В namespace нечего красть» — теперь правило, а не договорённость. Секреты control plane (БД, GitHub) — в `agentic-ci`, где он Pod'ы создавать не может.

Проверено (`--dry-run=server --as=…control-plane`, каждый вариант — правка эталонного Job через `jq`):

```
secret as cluster-admin  … denied request: no secrets in agentic-ci-runs: any Job there could mount them
baseline (ok)            job.batch/policy-test-vc649 created (server dry run)
secret volume            checks may only use emptyDir volumes
secretKeyRef env         checks may only have literal env values: no envFrom, no valueFrom
envFrom secret           checks may only have literal env values: no envFrom, no valueFrom
projected token          checks may only use emptyDir volumes
default SA               checks run as the agentic-ci-worker service account
token mounted            checks must not mount a service account token
other image              checks run the agentic-ci-worker image
init container           checks run the agentic-ci-worker image
emptyDir (ok)            job.batch/policy-test-tsq8z created (server dry run)
```

Плюс сквозной прогон под токеном control plane с политикой — `succeeded`: настоящий `Spec.Job` её проходит. Примеры от admin'а — проходят.

- **Политика дублирует `jobs.Spec`**: поменяем Spec (например, `emptyDir` под `/tmp` для read-only root FS — подходит; том `configMap` — нет) — придётся менять и политику. Это цена: два места, но второе — за пределами процесса, который может ошибиться.
- **Неделя 4**: префикс образа из registry (`localhost:5001/agentic-ci-worker`) добавить в правило образа; `imagePullSecrets` для локального registry kind не нужен.
- `status.typeChecking` у политики пустой — CEL-выражения проверены на типы при создании. Ошибку в имени поля видно там, а не на первом запросе.
- `secret-probe.yaml` теперь требует снять binding `agentic-ci-runs-no-secrets` на время пробы — инструкция в заголовке файла.

### Чего изоляция пока не даёт

- **Сеть.** Проверяемый код ходит куда хочет: в интернет, к Postgres, к control plane. Ему нужен только git и Go proxy. NetworkPolicy с egress только на DNS и 443 наружу — но CNI kind (kindnet) NetworkPolicy не исполняет: нужен Calico/Cilium. Кандидат на неделю 5.
- **Read-only root FS.** worker пишет в `/tmp` и `$HOME` (кэш Go). Нужны `emptyDir` под них и `readOnlyRootFilesystem: true`.
- **Ядро общее.** Контейнер — не VM; для по-настоящему враждебного кода — gVisor / Kata (`runtimeClassName`).

## Тесты

`k8s.io/client-go/kubernetes/fake` — clientset в памяти: Create/Get/List/UpdateStatus работают, контроллеров нет. Поэтому тест сам «играет Kubernetes»: ждёт появления Job, создаёт Pod с termination message и ставит Job условие `Complete` через `UpdateStatus`.

Покрыто: спецификация Job (имя, labels, дедлайн, TTL, SA, токен, лимиты, args), `passed`/`failed`/пустое сообщение/Job `Failed`, подхват существующего Job (Job один, а не два), конец ctx (дедлайн lease), Job удалён во время ожидания.

## Грабли

- **`go get k8s.io/client-go@latest` тянет ~40 модулей** (openapi, cbor, json-iterator, …). Цена client-go.
- **gosec G115** на `int32(ttl / time.Second)`: переполнение int64 → int32. Ограничили TTL в `Spec.Validate`, `//nolint` с объяснением.
- **YAML-якоря (`&spec` / `<<: *spec`) не работают между документами** через `---`: каждый документ парсится отдельно, `unknown anchor`. Во втором Pod проба повторена целиком.
- **`kubectl auth can-i $a` в zsh** — `$a` не разбивается на слова, `can-i` получает один аргумент. В bash работает.
- **В `|` блоке YAML экранирование не нужно**: `\\(` дошёл до sed как `\\(`, и сообщение об ошибке не печаталось.

## Шпаргалка

```sh
make k8s-apply                                                             # namespaces, quota, SA, RBAC, policies
kubectl get validatingadmissionpolicy -o custom-columns=NAME:.metadata.name,TYPECHECK:.status.typeChecking
kubectl auth can-i list secrets -n agentic-ci-runs --as=system:serviceaccount:agentic-ci-runs:agentic-ci-worker
kubectl delete validatingadmissionpolicybinding agentic-ci-runs-no-secrets  # на время пробы
kubectl -n agentic-ci-runs create secret generic probe --from-literal=password=hunter2
kubectl create -f deploy/examples/secret-probe.yaml
kubectl -n agentic-ci-runs logs -l app.kubernetes.io/name=secret-probe --prefix
kubectl -n agentic-ci-runs get pod -l job-name=run-<id> -o jsonpath='{.items[0].status.containerStatuses[0].state.terminated.message}'
kubectl -n agentic-ci-runs describe quota checks
```
