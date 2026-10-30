# Заметки · День 2

## Шаг 1: контракт `run.Store` под Postgres

До `PostgresStore` поменял сам контракт: `MemoryStore` вёл себя так, как Postgres не может.

| Было | Проблема с Postgres |
|---|---|
| `Save` перезаписывает run с тем же ID | Это upsert. Статус будет меняться условным `UPDATE ... WHERE status = $from` (день 3), слепой перезаписи быть не должно. |
| ID — любая строка | Колонка `uuid` отклоняет `"abc"` с `22P02`. |
| `CreatedAt` возвращается как сохранили | `timestamptz` хранит микросекунды, pgx отдаёт время в `time.Local`. |
| `GetByID("019A…")` | Postgres найдёт, map — нет. |
| Только `ErrNotFound` | Дубль ID дошёл бы до обработчика безымянной 500. |

### Новый контракт

```go
type Store interface {
	// Create stores a new run and returns it as stored: CreatedAt is
	// truncated to microseconds and in UTC. It returns ErrInvalidID if r.ID
	// isn't a UUID and ErrAlreadyExists if a run with that ID exists.
	Create(ctx context.Context, r Run) (Run, error)

	// GetByID returns the run with the given ID, or ErrNotFound. A malformed
	// ID names a run that can't exist, so it's ErrNotFound too.
	GetByID(ctx context.Context, id string) (Run, error)
}
```

- **`Create`, а не `Save`:** имя говорит «только вставка». Смена статуса будет отдельными методами.
- **Возвращает сохранённый `Run`:** ложится на `INSERT ... RETURNING`, API отвечает тем, что реально лежит в базе. `POST` и `GET` отдают одинаковый `created_at`.
- **`ErrInvalidID` в `Create`, но `ErrNotFound` в `GetByID`.** Плохой ID при создании — наш баг. Плохой ID при чтении — просто URL, за которым ничего нет: 404, а не 500.
- **`MemoryStore` такой же строгий, как Postgres:** парсит ID, хранит в нижнем регистре, обрезает до микросекунд, отклоняет дубли. Фейк, который мягче продакшена, прячет баги.
- `newID()` теперь `uuid.NewV7()`. `uuid.Must` допустим: `NewV7` падает только если падает `crypto/rand`, а он с Go 1.24 сам роняет программу вместо ошибки.
- `fmt.Errorf("%w %q: %w", ErrInvalidID, r.ID, err)` — два `%w` в одном `Errorf` (Go 1.20+): `errors.Is` работает и для нашего sentinel, и для причины. С `%v` ругается errorlint.

### Контрактные тесты: `internal/run/runtest`

```go
func TestStore(t *testing.T, newStore func(t *testing.T) run.Store)
```

Один набор тестов для обеих реализаций, как `fstest.TestFS` в стандартной библиотеке. `memory_test.go` и `postgres_test.go` — по одному вызову.

- Каждый run получает свежий UUIDv7, поэтому подтесты идут с `t.Parallel()` в одной базе без очистки между ними.
- `time.Time` нельзя сравнивать через `==`: сравнивается представление (локация, монотонные часы), а не момент. `assertSameRun` проверяет `Equal` и отдельно `Location() == time.UTC`.
- `"abc"` в старых тестах был не проблемой, пока тесты гонялись только на `MemoryStore`. Менять ID на UUID имело смысл ровно тогда, когда те же тесты пошли на Postgres.
- `runtest` в `make test` даёт 0% покрытия: это пакет без своих тестов, он тянет общий процент вниз.

### `go.mod`: indirect → direct

`go get pkg@v` не снимает `// indirect`, если эта версия уже в `go.mod` (uuid и pgx пришли через goose). `go mod tidy` снял бы, но заодно добавил ~40 строк в `go.sum` для тестовых зависимостей goose. Точечно:

```sh
go mod edit -droprequire github.com/jackc/pgx/v5 && go mod edit -require github.com/jackc/pgx/v5@v5.11.0
```

## Шаг 2: `PostgresStore`

```go
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore
```

- Принимает пул, а не URL. Жизненным циклом пула (`Ping` при старте, `Close` при остановке) владеет `main`, store только пользуется. Тесты делят один пул на все подтесты.
- Пул, а не `pgx.Conn`: одно соединение нельзя использовать конкурентно, а обработчики HTTP конкурентны.
- ID парсится в Go до запроса: мусор → `ErrNotFound`/`ErrInvalidID` без похода в базу и без `22P02`. В запрос идёт `uuid.UUID`, поэтому регистр не важен.
- `INSERT ... RETURNING id, created_at`: обрезку до микросекунд делает база, в Go не обрезаем. Тест доказывает, что Postgres делает это сам.
- После `Scan` — `.UTC()`: pgx отдаёт `timestamptz` в `time.Local`.
- Домен `run_status` pgx кодирует из `run.Status` без каста `$4::text`.

### `Query` vs `QueryRow` vs `Exec`

Первая версия была на `pool.Query`, и она была сломана в трёх местах. Проверил на пуле из 2 соединений:

```
dup Query err: <nil>                       ← дубль INSERT: Query говорит «всё ок»
dup rows.Err after Close: ... runs_pkey (SQLSTATE 23505)   ← ошибка видна только тут
missing Query err: <nil>                   ← Query никогда не возвращает ErrNoRows
Scan without Next: number of field descriptions must equal number of values, got 1 and 0
unclosed query 0 err: <nil>
unclosed query 1 err: <nil>
unclosed query 2 err: context deadline exceeded           ← пул кончился
fatal error: all goroutines are asleep - deadlock!        ← pool.Close ждёт вечно
```

- `Query` возвращает `rows`, ошибки сервера приходят при чтении. Без `rows.Close()` соединение не возвращается в пул: по умолчанию в пуле 4 соединения, и пятый запрос висит.
- `QueryRow(...).Scan(...)` — всё сам: `pgx.ErrNoRows` и ошибки сервера (`23505`) приходят **из `Scan`**, соединение возвращается в пул.

| Метод | Когда |
|---|---|
| `Exec` | Строки не нужны (`UPDATE` без `RETURNING`). Возвращает `CommandTag` с `RowsAffected()`. |
| `QueryRow` | Ровно одна строка. |
| `Query` | Много строк: `defer rows.Close()`, цикл `rows.Next()`, в конце `rows.Err()`. Или `pgx.CollectRows`, он закрывает сам. |

### Дубль: код **и** имя ограничения

```go
var pgErr *pgconn.PgError
if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "runs_pkey" {
	return Run{}, fmt.Errorf("%w: %s", ErrAlreadyExists, id)
}
```

`23505` — любое нарушение уникальности. Когда `Create` начнёт вставлять проверки в той же транзакции (шаг 3), `checks_run_id_name_key` тоже даст `23505`, и без проверки имени два `lint` в одном run превратились бы в «run уже существует». Имена ограничений задал явно в миграции как раз для этого.

### Тест: skip или fail

```go
pool, err := pgxpool.New(t.Context(), url)
...
t.Cleanup(pool.Close)
if err := pool.Ping(t.Context()); err != nil {
	t.Fatalf("ping %s: %v", url, err)
}
```

- `DATABASE_URL` не задан → `t.Skip`: `go test ./...` работает без Docker.
- Задан, но база недоступна → `Fatal`. Skip здесь спрятал бы сломанное окружение.
- **`pgxpool.New` ленивый:** парсит URL и создаёт пул, но не подключается. Без `Ping` недоступная база давала 318 строк `failed to connect` — каждый подтест падал сам. `Ping` даёт одну понятную ошибку. В `main` то же самое: успешный `New` не значит, что база есть.
- `t.Cleanup` сразу после создания ресурса, как `defer`: если `Ping` упадёт с `Fatal`, пул всё равно закроется.

### Makefile

```make
test: db-up
	DATABASE_URL='$(DATABASE_URL)' go test -race -count=1 -coverprofile=coverage.out ./...
```

- Решил: `make test` всегда включает Postgres, `db-up` поднимает его сам. Цена: `make test` зависит от Docker. Голый `go test ./...` по-прежнему пропускает PG-тесты.
- URL в кавычках: в нём `?`, а со вторым параметром появится `&`, и shell отправит половину команды в фон.
- `-count=1` отключает кеш тестов. Для тестов с базой это правильно: состояние базы — внешнее, Go про него не знает и вернул бы закешированный PASS.

### Грабли

- psql: приглашение `agentic_ci-#` (с `-`) значит, что предыдущий запрос не закончен — ждёт `;`. Следующий запрос приклеится к нему. `\r` чистит буфер, `\p` показывает его.
- Закоммитил с красным `make lint`: перепутанные doc-комментарии у `Create`/`GetByID` и нет комментария у `PostgresStore`. `make lint` перед коммитом.
