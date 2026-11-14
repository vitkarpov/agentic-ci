# Заметки · День 1

## Что получилось

```
deploy/kind/cluster.yaml          — containerdConfigPatches: config_path = /etc/containerd/certs.d
deploy/kind/cluster-up.sh         — registry + кластер + hosts.toml на узлах + сеть kind + ConfigMap; идемпотентный
deploy/control-plane/Dockerfile   — второй образ: static бинарь на distroless/static:nonroot (34 МБ)
Makefile                          — cluster-up, cluster-down, images, worker-push, control-plane-push;
                                    worker-image/worker-load (kind load) удалены
deploy/k8s/policy.yaml            — образ проверки только localhost:5001/agentic-ci-worker[:@]
internal/config                   — WORKER_IMAGE по умолчанию localhost:5001/agentic-ci-worker:dev
deploy/examples/*                 — тот же образ из registry
```

```sh
make cluster-up      # ~30 с с нуля, ~0,4 с повторно
make images          # оба образа → localhost:5001, ссылки по digest в bin/images/
make run-k8s         # worker-push сам, Job с образом по digest
make cluster-down    # кластер + registry + bin/images
```

## Как образ попадает на узел

```
хост:   docker push localhost:5001/agentic-ci-worker:<tag>  → 127.0.0.1:5001 → контейнер agentic-ci-registry:5000
узел:   containerd pull localhost:5001/agentic-ci-worker@sha256:…
          → /etc/containerd/certs.d/localhost:5001/hosts.toml
          → http://agentic-ci-registry:5000 (по имени в docker-сети kind)
```

Одно и то же имя образа работает и на хосте, и в кластере — поэтому его можно писать в манифесты и Helm values как есть.

Проверено: run `google/uuid@0f11ee6` → `succeeded`, событие Pod'а `Successfully pulled image "localhost:5001/agentic-ci-worker@sha256:f76c…" in 4.4s`. Job от имени SA control plane с `agentic-ci-worker:dev` → отклонён политикой.

### Решения

- **Registry, а не `kind load`.** `kind load` копирует весь образ в containerd каждого узла при каждой загрузке (907 МБ worker'а), и это специфично для kind: в CI и в «настоящем» кластере образы всё равно тянутся из registry. С registry путь один и тот же, а повторный push отправляет только изменившиеся слои.
- **`localhost:5001` с обеих сторон.** На узле `localhost` — сам узел, registry там нет; `hosts.toml` перенаправляет на контейнер registry. Альтернатива — имя `agentic-ci-registry:5000` в образах, но тогда с хоста push по этому имени не работает без правки `/etc/hosts`. Порт 5001, а не 5000: на macOS 5000 занимает AirPlay Receiver.
- **Registry слушает только `127.0.0.1`.** Без аутентификации: в LAN его открывать нельзя.
- **`config_path` нельзя добавить в живой кластер** — containerd читает его при старте узла. Скрипт проверяет конфиг узла и, если пути нет, просит `make cluster-down cluster-up`, а не пересоздаёт сам: удаление кластера — не то, что должно происходить молча. Старый кластер с недели 3 пришлось пересоздать.
- **Запускаем по digest, а не по тегу.** Тег — `git describe --dirty` (`week-03-dirty`), при правках в грязном дереве он не меняется: повторный push перезаписывает тег, а узел с `IfNotPresent` продолжает запускать старый образ из кэша. Digest называет ровно один образ, и `IfNotPresent` с ним всегда прав. `push-image` вынимает digest из вывода `docker push` и пишет `repo@sha256:…` в `bin/images/<имя>`; `run-k8s` берёт оттуда (или `WORKER_IMAGE=…` руками).
- **Digest из вывода `docker push`, а не из `docker images`.** IMAGE ID в `docker images` (`1b320e5f…`) — это id конфига, а не digest манифеста в registry (`f76c021a…`); на узле нужен второй.
- **Политика: только образы из нашего registry.** Голое `agentic-ci-worker:dev` для containerd — это `docker.io/library/agentic-ci-worker`, имя, которое может занять кто угодно. Префикс пока захардкожен; на дне 2 он придёт из Helm values.
- **Образ control plane — distroless/static:nonroot.** Бинарь статический (`CGO_ENABLED=0`), ему не нужны shell и пакеты; CA-сертификаты и пользователь 65532 в базе уже есть. Worker'у так нельзя — проверяемому коду нужны go и git.
- **`cluster-down` удаляет и registry.** «Чистое» состояние = ничего нет. Кэш слоёв Docker на хосте остаётся, пересборка быстрая.
- **ConfigMap `local-registry-hosting` в `kube-public`** (KEP-1755) — стандартный способ сказать инструментам (Tilt, Skaffold), куда пушить для этого кластера. Нам не нужен, но стоит одну команду.
- **Namespaces/RBAC/политики не в `cluster-up`.** Это часть системы, а не кластера: завтра их заберёт Helm chart. Пока их применяет `k8s-apply` (зависимость `run-k8s`).

## Грабли

- `kind` v0.33 / containerd 2.3: `config_path` по умолчанию **не** выставлен, патч из документации всё ещё нужен (секция v2-конфига `plugins."io.containerd.grpc.v1.cri".registry` работает).
- `docker exec node cp /dev/stdin …` вместо `cat > file` — без `sh -c` и экранирования кавычек.
- В Makefile `WORKER_IMAGE ?= $(shell cat …)` вычислился бы при разборе, до push в том же вызове make. Поэтому `$$(cat bin/images/worker)` — в рецепте, в момент запуска.

## Что осталось

- День 2: control plane в кластере через Helm (образ уже в registry), `CONTROL_PLANE_URL` → Service, Postgres в кластере или снаружи.
- NetworkPolicy для Pod'ов проверки — проверить, что kindnet их применяет.
- CI (день 3–4): тот же `cluster-up.sh` в GitHub Actions для e2e.

## Шпаргалка

```sh
make cluster-up images
curl -s localhost:5001/v2/_catalog
curl -s localhost:5001/v2/agentic-ci-worker/tags/list
cat bin/images/worker
docker exec agentic-ci-control-plane cat /etc/containerd/certs.d/localhost:5001/hosts.toml
docker exec agentic-ci-control-plane crictl images | grep agentic
kubectl -n agentic-ci-runs get events --field-selector reason=Pulled
```
