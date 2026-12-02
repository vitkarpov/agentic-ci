# Заметки · День 3

## Что получилось

```
.github/workflows/ci.yml      — на каждый PR и push в main: lint, тесты, chart, сборка образов
.github/workflows/release.yml — по тегу week-* / v*: образы в GHCR, amd64 + arm64
deploy/*/Dockerfile           — build-стадия кросс-компилирует (BUILDPLATFORM → TARGETOS/TARGETARCH)
README.md                     — бейдж CI
```

Джобы `ci.yml` (параллельно):

| Джоба | Что делает |
|---|---|
| `lint` | `go mod tidy` без диффа + golangci-lint v2.15.0 (с тегом `integration`, из `.golangci.yml`) |
| `test` | `make test-integration`: unit + интеграционные, Postgres из testcontainers; покрытие в summary |
| `helm` | `make helm-lint` + `helm template` в обоих режимах (с control plane и без) |
| `images` | `docker build` обоих образов, linux/amd64, без push; кэш слоёв в GHA cache |

Образы релиза: `ghcr.io/vitkarpov/agentic-ci-{control-plane,worker}`, теги `week-04` / `1.2.3`, `1.2` / `sha-<commit>`; digest — в summary джобы.

Проверено локально: lint 0 issues, `make test-integration` зелёный (77,1 %), helm lint/template, оба Dockerfile собираются под amd64 и arm64 на arm64-маке (amd64-бинарь запускается).

### Решения

- **Unit и интеграционные тесты — одна джоба.** `-tags integration` собирает и те и другие; отдельный `make test` прогнал бы unit-тесты второй раз. Docker на ubuntu-раннерах есть, testcontainers работает без настройки.
- **В CI без Ryuk (`TESTCONTAINERS_RYUK_DISABLED`).** Первый прогон упал: все тестовые бинарники одного `go test` делят reaper-контейнер, он завершается через ~10 с после отключения последнего клиента. `dispatch` закончился, `run` стартовал через ~9 с, нашёл умирающий reaper и получил `reaper: ... invalid port`. Локально проходит по удачному таймингу (та же гонка возможна и там). Раннер одноразовый — убирать контейнеры незачем.
- **Версии зафиксированы.** Actions — по SHA коммита (тег можно передвинуть, SHA нет), golangci-lint и Helm — те же версии, что локально: новый линтер не должен ронять PR, который ничего не менял.
- **Кросс-компиляция вместо QEMU для Go.** `FROM --platform=$BUILDPLATFORM` + `GOOS/GOARCH`: компилятор работает нативно, под QEMU выполняется только `useradd` в финальной стадии worker'а. arm64 нужен для kind на Apple Silicon.
- **Без `latest`.** Как и в `make deploy`, запускается образ по digest; `latest` не говорит, что внутри.
- **Права минимальные.** По умолчанию `contents: read`; `packages: write` только у джобы релиза, логин в GHCR через `GITHUB_TOKEN`.
- **`concurrency`.** Новый push в PR отменяет старый прогон; на main каждый коммит доезжает до результата (группа по SHA).
- **В CI образы только собираются.** Публикация — только по тегу; e2e в kind — день 4.

### Осталось

- Сделать `lint`, `test`, `helm`, `images` обязательными в ruleset для main — иначе PR «проверяется», но мерджится и красным.
- Пакеты в GHCR после первого релиза создаются приватными — открыть видимость в настройках пакета, чтобы kind тянул без imagePullSecret.
