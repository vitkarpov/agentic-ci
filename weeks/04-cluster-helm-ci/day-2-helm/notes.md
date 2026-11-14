# Заметки · День 2

## Что получилось

```
deploy/helm/agentic-ci/
  values.yaml                 — дефолты под kind из make cluster-up
  templates/control-plane.yaml — SA, Deployment (init-контейнер migrate), Service
  templates/runs.yaml         — namespace проверок (PSA restricted), квота, SA worker'а, Role/RoleBinding
  templates/policy.yaml       — admission policies; префикс образа = worker.image.repository
  templates/networkpolicy.yaml — egress проверок: DNS, control plane, 443 наружу
  templates/postgres.yaml     — StatefulSet + PVC, только для разработки
  templates/secret.yaml       — webhook secret, ключ токенов, DATABASE_URL, пароль Postgres; генерируются один раз
cmd/control-plane/migrate.go  — control-plane migrate: встроенные миграции, advisory lock, ждёт Postgres
Makefile                      — deploy, undeploy, helm-lint, port-forward; k8s-apply = тот же chart без control plane
deploy/k8s/                   — удалён: chart — единственный источник
```

```sh
make cluster-up deploy   # с нуля ~25 с (образы уже собраны)
make deploy              # повторно: те же манифесты, ни один Pod не перезапущен
make port-forward        # localhost:8080 → Service
make run-k8s             # control plane на хосте: chart с controlPlane.enabled=false
```

Проверено в kind:

| Сценарий | Итог |
|---|---|
| `make cluster-up deploy` с пустого namespace | Postgres → migrate применил 00001, 00002 → control plane Ready; ревизия 1 |
| run `google/uuid@0f11ee6` через port-forward | `succeeded`, отчёт worker'а пришёл на `http://agentic-ci-control-plane.agentic-ci.svc.cluster.local:80` |
| `make deploy` второй раз | манифесты ревизий 1 и 2 совпадают, Pod'ы те же, Secret тот же |
| `deploy` → `k8s-apply` → `deploy` | Deployment/StatefulSet/NetworkPolicy удалены и вернулись; Secret и PVC остались, старый run читается |
| `make run-k8s` (control plane на хосте) | `succeeded`: RBAC и политики из chart'а работают и для внешнего control plane |
| Job от SA control plane с образом не из `worker.image.repository` | отклонён (как на дне 1, теперь префикс из values) |

### Решения

- **Один chart на всё, включая namespace проверок и политики.** Раньше были `deploy/k8s/*.yaml` + `kubectl apply`; две копии одних и тех же RBAC и политик разъехались бы. `controlPlane.enabled=false` даёт ровно то, что делал `k8s-apply`, для control plane на ноутбуке.
- **`k8s-apply` и `deploy` — один и тот же release.** Переключение режима убирает control plane другого режима: два dispatcher'а с разными базами никогда не создают Jobs одновременно (их watcher'ы видели бы чужие Jobs).
- **Release namespace (`agentic-ci`) создаёт Helm (`--create-namespace`), namespace проверок — chart.** Release namespace должен существовать до установки (там хранится сам release), а namespace проверок — часть системы со своими метками PSA.
- **Миграции — init-контейнер с тем же образом**, `control-plane migrate`. Миграции встроены в бинарь (`migrations.FS`), так что схема всегда та, которую ждёт стартующий код. Не Helm hook: pre-install hook запустился бы до Postgres из того же chart'а, а post-install — после старта control plane, который без схемы не работает.
  - Несколько реплик запускают migrate одновременно: `goose.WithSessionLocker` (pg advisory lock) — одна мигрирует, остальные ждут и находят 0 миграций.
  - migrate сам ждёт Postgres до 2 мин: при установке Postgres и control plane стартуют вместе, без ожидания Pod ушёл бы в CrashLoopBackOff с растущей паузой.
  - Читает только `DATABASE_URL`: `config.Load` потребовал бы webhook secret и прочее, не нужное для миграций.
- **Секреты генерируются один раз (`lookup`).** Без этого каждый `helm upgrade` выдавал бы новый `randAlphaNum`: новый webhook secret, о котором GitHub не знает; новый ключ токенов — отчёты работающих Jobs получат 401; новый пароль, который уже инициализированная база не примет. `lookup` читает существующий Secret и берёт значения оттуда. В `helm template`/`helm lint` кластера нет — там всегда случайные, это нормально.
- **`helm.sh/resource-policy: keep` на Secret.** Нашёл, когда думал о `deploy → k8s-apply → deploy`: Secret удалялся бы вместе с control plane, PVC оставался, и новый пароль не подошёл бы к старой базе. Теперь Secret живёт столько же, сколько PVC. Проверено циклом выше.
- **checksum-аннотация — от values, а не от Secret.** Классический приём `checksum/secret: include secret.yaml | sha256sum` ломается с генерацией: шаблон при рендере аннотации выдал бы *другие* случайные значения, чем сам Secret, и на второй установке (когда `lookup` уже находит Secret) хэш поменялся бы — лишний рестарт, `deploy` не идемпотентен. Хэш от `.Values.secrets` меняется ровно тогда, когда значение задали руками.
- **Образы — по digest, из `bin/images/`** (день 1). Отсюда и идемпотентность: не менялся код → тот же digest → тот же Pod template → ничего не перезапускается. С тегом было бы наоборот: изменения в грязном дереве не доезжали бы вовсе.
- **`CONTROL_PLANE_URL` — полное имя Service** (`…agentic-ci.svc.cluster.local`): Jobs в другом namespace, короткое имя там не резолвится.
- **Postgres — свой StatefulSet, а не Bitnami-сабчарт.** Нужен только для разработки, 90 строк понятнее зависимости (и образы Bitnami с 2025 года уже не бесплатные). Запускается сразу под uid 999 с `fsGroup`, без root.
- **Control plane: `readOnlyRootFilesystem`, drop ALL, non-root, seccomp.** In-cluster client-go ничего не пишет на диск (кэш discovery только с kubeconfig).
- **NetworkPolicy для проверок.** Ingress — ничего. Egress — DNS (kube-dns), Pod'ы control plane на 8080 (порт Pod'а: политика видит трафик после DNAT Service), и `0.0.0.0/0` на 443 *кроме* приватных сетей и 169.254/16 (cloud metadata). API кластера, Postgres, узел, LAN — закрыты.
  - С `controlPlane.enabled=false` политика сломала бы отчёт (он идёт на хост — приватный адрес), поэтому chart в этой комбинации падает с понятной ошибкой, а `k8s-apply` выключает политику явно.

### NetworkPolicy в kind: открыто первую секунду

kind v0.33: kindnet содержит `kube-network-policies` (nftables → nfqueue → решение в userspace). Работает, но проба из Pod'а в `agentic-ci-runs`:

| Цель | сразу после старта | через 5 с |
|---|---|---|
| control plane svc :80 | open | open |
| github.com :443 | open | open |
| kube API 10.96.0.1:443 / узел :6443 | **open** | blocked |
| Postgres svc :5432 | **open** | blocked |
| example.com :80 | blocked | blocked |

В nftables в очередь на проверку уходит только трафик IP из set'а `podips-v4`, а IP нового Pod'а попадает туда, когда агент узнаёт его, — до этого трафик идёт мимо политики.

**Это не «штатная задержка», а нарушение спецификации.** [Документация](https://kubernetes.io/docs/concepts/services-networking/network-policies/#pod-lifecycle) допускает окно только для *новой политики*; если политика уже обработана, новые Pod'ы «will be isolated before they are started… even from the very first instant». Наша политика существовала минутами. Родственный баг — [kube-network-policies#414](https://github.com/kubernetes-sigs/kube-network-policies/issues/414) (IP старого Pod'а), наш случай там упомянут в комментарии, но отдельного issue нет.

Замеры (`deploy/examples/netpol-window.yaml`, TCP к Postgres каждые 100 мс от старта контейнера):

- 10 из 10 Pod'ов: открыто с 5–7 мс, закрыто с **1052–1269 мс**.
- **Соединение, открытое в окне, живёт дальше**: Postgres ответил на SSLRequest через 8 с (10/10) и через 45 с (1/1). Причина в правилах: трафик мимо очереди получает `ct label 28`, и `ct label 28 ct state established accept` пропускает его и после попадания IP в set. (60 с не проверить на Postgres: `authentication_timeout` закрывает соединение сам.)
- **Защита — init-контейнер `wait-for-isolation`**: пока соединение с API-сервером (`$KUBERNETES_SERVICE_HOST`, политикой запрещён) не начнёт *таймаутиться* (exit 124 у `timeout` — пакеты дропаются; refused/пустой адрес не считается), основной контейнер не стартует. 8/8: ждал ~1 с, после — Postgres закрыт с первой попытки, удержанного соединения нет. Без политики — падает через 30 с, Pod `Failed` (fail closed: заодно ловит кластер, где NetworkPolicy не работает вовсе).

Для нас сейчас: проверяемый код стартует только на `go test`, через секунды после старта — окно на практике закрыто, но это совпадение порядка, а не гарантия. Неделя 5: init-контейнер в `jobs.Spec` + разрешить его в admission policy.

## Грабли

- **Helm не усыновляет чужие ресурсы.** Namespace, SA, Role из `kubectl apply` дня 1 пришлось удалить руками: у них нет `meta.helm.sh/release-name`, и `helm install` отказался бы. При первом переходе на chart — `kubectl delete -f` старых манифестов (сделано).
- **Первая проба NetworkPolicy соврала** — см. выше. Ещё и `-k` для curl не дошёл до него (третий аргумент функции), и «exit 60» (ошибка сертификата) значил «соединился», а не «закрыто».
- **YAML-якоря в шаблоне** (`&securityContext`) работают, но их не видно в `helm template` как обычный YAML и путают при правке — заменил на `define`.
- Helm 4 (v4.3): `--wait` ждёт по kstatus, server-side apply для новых установок — на chart'е это не сказалось.

## Что осталось

- Окно NetworkPolicy на старте Pod'а: init-контейнер `wait-for-isolation` в Job (неделя 5), см. выше.
- Доступ снаружи — пока `port-forward`. Для webhook'ов GitHub (день 4) — туннель (smee/cloudflared) к Service или `extraPortMappings` в kind.
- Release namespace без меток PSA: control plane в нём и так restricted-совместим, можно закрепить.

## Шпаргалка

```sh
make helm-lint
helm template agentic-ci deploy/helm/agentic-ci -n agentic-ci | less
helm -n agentic-ci history agentic-ci
helm -n agentic-ci get values agentic-ci
kubectl -n agentic-ci logs deploy/agentic-ci-control-plane -c migrate
kubectl -n agentic-ci get secret agentic-ci -o jsonpath='{.data.GITHUB_WEBHOOK_SECRET}' | base64 -d
docker exec agentic-ci-control-plane nft list table inet kindnet-network-policies
make undeploy && kubectl -n agentic-ci delete pvc,secret --all   # совсем с нуля
```
