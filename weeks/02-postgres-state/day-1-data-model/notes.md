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
