# Заметки · День 1

## Шаг 2: PostgreSQL в Docker Compose

### `docker-compose.yml`

```yaml
services:
  postgres:
    image: postgres:17
    environment:
      POSTGRES_USER: agentic
      POSTGRES_PASSWORD: agentic
      POSTGRES_DB: agentic_ci
    ports:
      - "5432:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U agentic -d agentic_ci"]
      interval: 2s
      timeout: 5s
      retries: 15

volumes:
  pgdata:
```

- `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` применяются **только при первом запуске**, когда volume пустой. Если поменять их позже, ничего не произойдёт: база уже инициализирована. Нужен `make db-reset`.
- Тег `postgres:17`, а не `latest`: мажорная версия Postgres меняет формат файлов данных. Если `latest` переедет на 18, контейнер не сможет открыть старый volume.
- Именованный volume `pgdata` живёт отдельно от контейнера: `docker compose down` удаляет контейнер, а данные остаются.

### Healthcheck и `pg_isready -h 127.0.0.1`

При первом запуске образ поднимает **временный** сервер для init-скриптов, который слушает только unix-сокет, потом останавливает его и запускает настоящий.

- `pg_isready` без `-h` ходит через сокет и может ответить «готов» ещё во время инициализации. Через секунду сервер перезапустится, и `make migrate` упадёт с `connection refused`.
- `-h 127.0.0.1` проверяет по TCP, а временный сервер TCP не слушает. Healthy значит, что поднят именно настоящий сервер.
- `pg_isready` проверяет, что сервер принимает соединения, а не что логин и пароль верные.

### Makefile

| Цель | Команда | Что делает |
|---|---|---|
| `db-up` | `docker compose up -d --wait postgres` | Поднимает Postgres и ждёт healthy. |
| `db-down` | `docker compose down` | Останавливает и удаляет контейнер, данные остаются. |
| `db-reset` | `docker compose down -v` | То же, плюс удаляет volume: база с нуля. |
| `psql` | `docker compose exec postgres psql ...` | psql внутри контейнера. |

- `--wait` блокирует команду, пока сервис не станет healthy (или не упадёт). Без него `make db-up migrate` гонялся бы с запуском базы. `--wait` опирается на healthcheck: без healthcheck он ждёт только старта контейнера.
- `psql` через `docker compose exec`, а не локальный клиент: версия клиента совпадает с сервером, ничего не нужно ставить. С хоста тоже работает: `psql "$DATABASE_URL"`.
- `DATABASE_URL ?= ...`: `?=` задаёт значение, только если переменная ещё не определена, так что её можно переопределить из окружения или `make migrate DATABASE_URL=...`. Понадобится goose (шаг 3) и Go-коду (день 2).
- `sslmode=disable`: локальный контейнер без TLS. Драйвер по умолчанию пытается TLS (`prefer`/`require` в зависимости от драйвера), без этого параметра возможна ошибка подключения.

### Решения

- Пароль в открытом виде в `docker-compose.yml` и `Makefile` допустим только для локальной разработки. В кластере (неделя 4) он будет в Kubernetes Secret.
- Порт `5432` открыт на хосте. Если там уже работает локальный Postgres, будет конфликт: проверить через `lsof -iTCP:5432 -sTCP:LISTEN` или сменить на `"5433:5432"`.
- Проверено с чистого volume: `make db-reset db-up` → healthy, `psql "$DATABASE_URL" -c 'select 1'` отвечает.

## Шаг 3: goose как Go tool

### `tool` в `go.mod` (Go 1.24+)

```sh
go get -tool github.com/pressly/goose/v3/cmd/goose@latest
go tool goose -version
```

- В `go.mod` появляется `tool github.com/pressly/goose/v3/cmd/goose`, версия в `require` (`// indirect`), хеши в `go.sum`. Версия зафиксирована для всех: локально, у коллеги, в CI. Нужен только Go, без `brew install goose`.
- `go tool goose` при первом запуске собирает бинарник и кладёт его в build cache, дальше запускается сразу.
- Раньше то же самое делали через `tools.go` с `//go:build tools` и `import _ "..."`: фиктивный файл, чтобы `go mod tidy` не удалил зависимость. `tool` это заменяет.
- `go tool` без аргументов показывает все инструменты: встроенные (`cover`, `pprof`, `vet`) и из `go.mod`. `go tool cover` в нашем Makefile работает так же, только `cover` идёт с тулчейном.

| Команда | Что делает |
|---|---|
| `go get tool` | Обновить все инструменты. |
| `go get -tool pkg@vX` | Обновить один. |
| `go get -tool pkg@none` | Удалить. |
| `go install tool` | Поставить все в `$GOBIN`. |

**Цена:**

- goose тянет драйверы всех поддерживаемых баз (MySQL, ClickHouse, MSSQL, YDB, SQLite…): ~75 строк `// indirect`. В бинарник `control-plane` они не попадают: линкер включает только пакеты, которые импортирует наш код.
- Граф модулей общий для приложения и инструментов (MVS). goose требует `pgx/v5 v5.11.0`, значит, когда на дне 2 подключим pgx, получим не ниже v5.11. Инструмент может поднять версию зависимости приложения.
- Если это мешает, инструменты выносят в отдельный модуль: `go get -tool -modfile=tools/go.mod ...`, `go tool -modfile=tools/go.mod goose`. Для goose пока не нужно.
- golangci-lint так не ставим: у него огромное дерево зависимостей, и сборка внутри нашего графа может дать другой результат. Они сами рекомендуют бинарник.

### Конфигурация goose через окружение

```make
export GOOSE_DRIVER=postgres
export GOOSE_DBSTRING=$(DATABASE_URL)
export GOOSE_MIGRATION_DIR=migrations
```

- goose читает эти переменные сам, флаги в каждой цели не нужны.
- `export` в Makefile отдаёт переменную **всем** рецептам. Для `GOOSE_*` это нормально, их читает только goose. А `GITHUB_WEBHOOK_SECRET` сначала тоже вынес в `export`, и он утёк в `make test`. Тесты не сломались только потому, что `config_test.go` перед каждым кейсом сбрасывает переменные. Вернул его в цель `run:`: переменная нужна одной цели, там ей и место.
- `export VAR=value` — рекурсивное присваивание, `$(DATABASE_URL)` раскрывается в момент использования. Поэтому `make migrate DATABASE_URL=...` тоже работает.

### Цели

| Цель | Команда |
|---|---|
| `migrate` | `go tool goose up`: применить все новые миграции. |
| `migrate-down` | `go tool goose down`: откатить **одну** последнюю. |
| `migrate-status` | `go tool goose status`: какие применены, какие ждут. |
| `migrate-new name=...` | `go tool goose -s create $(name) sql`: новый файл миграции. |

- `-s` (sequential) даёт имена `00001_init.sql`. Без него goose ставит timestamp: `20261029094500_init.sql`. Timestamp не конфликтует, когда две ветки одновременно добавляют миграцию; последовательные номера читаются проще. Проект у нас один, выбрал `-s`.
- Защита от пустого имени: без неё `make migrate-new` создаёт файл без имени или падает с непонятной ошибкой.

  ```make
  migrate-new:
  	$(if $(name),,$(error usage: make migrate-new name=<name>))
  	go tool goose -s create $(name) sql
  ```

  `$(if cond,then,else)`: если `name` пустой, срабатывает `$(error ...)`, и make останавливается до запуска goose.

### Грабли: `status` на пустой папке

```
goose run: failed to collect migrations: no migration files found
```

Свежий goose (v3.29) считает пустую папку миграций ошибкой, даже для `status`. Это не проблема с подключением. Проверили по-другому: `make migrate-new name=init`, затем `make migrate-status` → `Pending -- 00001_init.sql`.

Шаблон `00001_init.sql` с `SELECT 'up SQL query'` не применяем: в `goose_db_version` запишется фиктивная версия 1, и её придётся откатывать.

### Как goose хранит состояние

- Таблица `goose_db_version` (`id`, `version_id`, `is_applied`, `tstamp`) — журнал применённых миграций, а не одно число «текущая версия». Текущая версия — максимальная применённая.
- Журнал нужен, чтобы видеть **пропущенные** миграции: если ветка с `00003` смержена после того, как у нас уже применена `00004`, goose заметит, что `00003` не применена (и откажется применять без `-allow-missing`). По одному числу это не понять.
- Каждая миграция по умолчанию выполняется в своей транзакции вместе с записью в `goose_db_version`. Упала на середине — откатилась целиком, версия не записалась.
- `-- +goose NO TRANSACTION` — для команд, которые нельзя выполнять в транзакции, например `CREATE INDEX CONCURRENTLY`. Тогда при ошибке на середине база может остаться в промежуточном состоянии, такие миграции лучше делать из одной команды.
- `-- +goose StatementBegin` / `StatementEnd` — для функций и `DO $$ ... $$`: goose делит файл на запросы по `;`, а внутри тела функции `;` тоже есть.
