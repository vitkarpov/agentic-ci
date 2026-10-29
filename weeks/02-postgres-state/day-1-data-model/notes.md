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

## Шаг 4: первая миграция (`migrations/00001_init.sql`)

Три таблицы: `runs`, `checks`, `webhook_deliveries` и домен `run_status`. Правила из `docs/run-lifecycle.md` записаны ограничениями, чтобы база отклоняла неверные данные, даже если в Go-коде баг.

### ID: UUIDv7, а не 16 hex-символов

| | hex-16 в `text` | UUIDv4 в `uuid` | UUIDv7 в `uuid` |
|---|---|---|---|
| Случайных бит | 64 | 122 | 74 + 48 бит времени (мс) |
| Размер в Postgres | 17 байт | 16 байт | 16 байт |
| Сортируется по времени | нет | нет | **да** |
| Вставка в B-tree | в случайное место | в случайное место | в конец |
| Формат проверяет база | нет | да | да |
| Генерация в PG 17 | – | `gen_random_uuid()` | нет (`uuidv7()` только с PG 18) |

- Коллизии не аргумент: для 50% шанса одной коллизии в 64 битах нужно ~2³² ≈ 4 млрд ID. Да и коллизия просто уронит INSERT на PK.
- Размер почти одинаковый. Дорого хранить UUID как `text` (37 байт), а не сам UUID.
- `uuid` сравнивается побайтно, `text` — по правилам collation, медленнее.
- Случайные ключи вставляются по всему индексу: расщепления страниц, раздутый индекс, больше WAL. UUIDv7 растёт монотонно, как `bigserial`. На нашем масштабе незаметно, но поэтому v7 и стал стандартом.
- Порядок даёт keyset-пагинацию: `WHERE id < $cursor ORDER BY id DESC` (CLI на неделе 6).
- UUIDv7 раскрывает время создания. Для CI-run это не секрет, `created_at` и так в API.
- **Без `DEFAULT` у `runs.id`.** `gen_random_uuid()` в PG 17 — это v4, одна строка, вставленная руками, сломает порядок. Если Go-код забудет ID, пусть будет ошибка `null value in column "id"`, а не тихий v4.
- `webhook_deliveries.delivery_id` — `text`, хотя `X-GitHub-Delivery` похож на UUID. Формат чужой: поменяет GitHub — колонка `uuid` начнёт отклонять доставки. Правило: свои ID — свой тип, внешние — `text`.
- `checks.id` — `bigint generated always as identity`: внутренний, наружу не отдаём, последовательности достаточно.

### Статус: домен, а не enum и не повторённый CHECK

```sql
CREATE DOMAIN run_status AS text
    CONSTRAINT run_status_valid CHECK (
        VALUE IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'timed_out')
    );
```

- `ENUM`: значения можно добавить, но не удалить и не переименовать без пересоздания типа. `ALTER TYPE ... ADD VALUE` нельзя использовать в той же транзакции, где его добавили, а goose выполняет миграцию в транзакции.
- `text + CHECK` в каждой таблице: работает, но список статусов дублируется в `runs` и `checks`.
- Домен: список в одном месте, и его можно поменять: `ALTER DOMAIN ... DROP CONSTRAINT` / `ADD CONSTRAINT`.
- Домен удаляется в Down **после** таблиц, которые его используют.
- Список терминальных статусов всё равно повторяется в двух CHECK (`runs` и `checks`). При добавлении статуса менять домен и оба CHECK. Выносить в `IMMUTABLE`-функцию ради двух мест не стал.

### `runs`: колонки

- `commit_sha`, а не `commit`: `COMMIT` — зарезервированное слово SQL, пришлось бы везде писать `"commit"`.
- `timestamptz`, а не `timestamp`: `timestamptz` хранит момент времени в UTC, `timestamp` — дату и время без пояса, одно значение на разных серверах означает разные моменты.
- `attempt` и `lease_expires_at` заложены заранее под очередь (день 4) и reaper (неделя 5).
- `updated_at` обновляет приложение, триггер не делал.

### `runs`: инварианты

```sql
CONSTRAINT runs_finished_at_iff_terminal CHECK (
    (status IN ('succeeded', 'failed', 'cancelled', 'timed_out')) = (finished_at IS NOT NULL)
),
CONSTRAINT runs_running_has_started_at CHECK (status <> 'running' OR started_at IS NOT NULL),
CONSTRAINT runs_started_after_created  CHECK (started_at >= created_at),
CONSTRAINT runs_finished_after_started CHECK (finished_at >= started_at)
```

- «Тогда и только тогда» — сравнение двух `boolean` через `=`.
- «A влечёт B» — `NOT A OR B`.
- **CHECK падает только на `false`.** `NULL` считается прохождением. Поэтому `finished_at >= started_at` не мешает run без `started_at`: сравнение с `NULL` даёт `NULL`.
- Ограничения названы явно: в ошибке видно, **какое правило** нарушено (`runs_finished_at_iff_terminal`), а не `runs_check1`.

### Индексы

| Индекс | Зачем |
|---|---|
| `runs (created_at) WHERE status = 'queued'` | Очередь (день 4). Частичный: только строки в очереди, остаётся маленьким, сколько бы ни накопилось истории. |
| `runs (lease_expires_at) WHERE status = 'running'` | Reaper (неделя 5). |
| `runs (repo, commit_sha)` | Поиск по коммиту. **Не уникальный**: повтор — новый run того же коммита. Дубли webhook отсекает `webhook_deliveries`. |
| `checks UNIQUE (run_id, name)` | Нет двух `lint` в одном run. Заодно индекс по `run_id`. |
| `webhook_deliveries (run_id)` | Для `ON DELETE SET NULL` и поиска доставок по run. |

- **Postgres не создаёт индекс на FK сам** (в отличие от MySQL). Без него `WHERE run_id = $1` и `ON DELETE CASCADE` сканируют всю таблицу.
- `UNIQUE (run_id, name)` покрывает запросы по `run_id`: составной индекс работает для любого префикса столбцов. Для `name` в одиночку он не поможет.
- Частичный индекс используется, только если `WHERE` запроса совпадает с `WHERE` индекса. На пустой таблице планировщик всё равно выбирает `Seq Scan`: прочитать одну страницу дешевле. Проверить, что индекс подходит: `SET enable_seqscan = off; EXPLAIN ...`.

### FK: `CASCADE` или `SET NULL`

- `checks.run_id ... ON DELETE CASCADE`: проверка без run не имеет смысла, удаляется вместе с ним.
- `webhook_deliveries.run_id ... ON DELETE SET NULL`: запись о доставке — факт «GitHub прислал такое событие». Он остаётся, даже если run удалили. И `run_id` nullable: `ping` и `closed` run не создают.
- `payload jsonb` в `webhook_deliveries` не храним: полезно для отладки и повторов, но payload GitHub весит десятки KB и может содержать данные, которые хранить не хочется. Понадобится — добавим отдельной миграцией.

### Проверка

`make migrate` → `make migrate-down` → `make migrate` без ошибок.

| Случай | Результат |
|---|---|
| `status = 'foo'` / `'QUEUED'` | ✗ `run_status_valid` (регистр важен) |
| `status = NULL` явно | ✗ not-null на колонке: CHECK домена `NULL` пропускает |
| `attempt = -1` | ✗ `runs_attempt_non_negative` |
| `succeeded` без `finished_at` | ✗ `runs_finished_at_iff_terminal` |
| `running` без `started_at` | ✗ `runs_running_has_started_at` |
| `started_at` раньше `created_at` | ✗ `runs_started_after_created` |
| `finished_at` раньше `started_at` | ✗ `runs_finished_after_started` |
| `id = 'abc'` | ✗ `invalid input syntax for type uuid` (это код `22P02`) |
| без `id` | ✗ not-null (нет тихого v4) |
| check для несуществующего run | ✗ FK `checks_run_id_fkey` |
| второй `lint` в том же run | ✗ `checks_run_id_name_key` |
| повтор `delivery_id` | ✗ `webhook_deliveries_pkey` |
| повтор `delivery_id` с `ON CONFLICT DO NOTHING` | ✓ 0 строк, без ошибки: Go-код поймёт, что это дубль |
| минимальный INSERT | ✓ `status = queued` |
| `cancelled` + `finished_at` без `started_at` | ✓ `queued → cancelled` допустим |
| `DELETE FROM runs` | ✓ checks удалены каскадом, у доставок `run_id = NULL` |

### Дыры, которые нашёл тестами

- **Пустые строки.** `repo = ''`, `commit_sha = ''` проходят. Можно `CHECK (repo <> '')` или формат: `commit_sha ~ '^[0-9a-f]{40}$'`.
- **`timed_out` / `succeeded` без `started_at`** проходят, хотя по жизненному циклу в них попадают только из `running`. Исправляется `status NOT IN ('succeeded', 'timed_out') OR started_at IS NOT NULL`.
- **`running → queued` (reaper)** оставляет старый `started_at`. Ограничения это допускают. На дне 4 решить: сбрасывать или считать «впервые запущен в».

### Граница: схема или приложение

```sql
UPDATE runs SET status = 'queued', finished_at = NULL WHERE id = :r1;  -- succeeded → queued: проходит
UPDATE runs SET status = 'failed' WHERE id = :r1;                      -- succeeded → failed: проходит
```

**CHECK видит только текущее состояние строки, а не предыдущее.** Поэтому он охраняет *состояния*, а не *переходы*. Запрещённые переходы `succeeded → queued` и `succeeded → failed` база пропускает.

- Можно триггером с `OLD.status`, но стандартный способ — условный UPDATE:
  ```sql
  UPDATE runs SET status = 'running', started_at = now()
  WHERE id = $1 AND status = 'queued';
  ```
  0 обновлённых строк — переход недопустим или кто-то успел раньше. Это день 3.
- Разделение: схема гарантирует, что каждая строка корректна; код (условные UPDATE) гарантирует, что переходы допустимы.

### Грабли

- В zsh `P="psql ..."; $P -c ...` не работает: zsh не разбивает переменную на слова, ищет программу с именем `psql postgres://...`. Нужна функция или массив.
- В psql удобно задавать UUID переменными: `\set r1 '\'018f...\''`, дальше `:r1`.

### На день 2

- `newID()` → `uuid.NewV7()`. `github.com/google/uuid` уже в `go.sum` (через goose), станет прямой зависимостью.
- `getRun` сначала парсит ID: мусор → 404, а не 500 из-за `22P02`.
- Тесты с ID вроде `"abc"` перевести на валидные UUID.
