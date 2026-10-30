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

## Шаг 3: run и проверки в одной транзакции

### Модель

```go
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
}

type Run struct {
	...
	Checks []Check `json:"checks"`
}
```

- Только `Name` и `Status`. `exit_code`, `started_at`, `finished_at` будет заполнять worker (неделя 3), тогда и добавлю.
- Откуда имена: webhook их не присылает. Пока фиксированный список `defaultChecks = []string{"lint", "test"}` в `api`, `queueRun` заполняет `Checks`. Потом — из конфига или репозитория.

### Контракт

`Create` сохраняет run и проверки **атомарно**: при ошибке не сохраняется ничего. Проверки сохраняют порядок, `Checks` никогда не `nil`. Дубль имени проверки — `ErrDuplicateCheck`.

Новые случаи в `runtest`:

| Случай | Что ловит |
|---|---|
| Round-trip `[test, lint]` | Порядок. Не по алфавиту нарочно: store, который сортирует, упадёт. |
| `Checks: nil` → `[]` | JSON `null` вместо `[]`. |
| `[test, lint, lint]` → `ErrDuplicateCheck`, потом `GetByID` → `ErrNotFound` | **Атомарность.** Строка run вставляется первой, убрать её может только откат. |
| Поменять `Checks[0]` у аргумента и у результатов `Create`/`GetByID` | Алиасинг (ниже). |

Сначала тесты, потом код. Против старого `MemoryStore` упали ровно три: `Checks = nil`, дубль принят, изменение возвращённого слайса поменяло сохранённый run.

### `assertSameRun` и `!=`

Структуру со слайсом нельзя сравнить через `==`, **даже если слайс обнулён**: это ошибка компиляции, а не времени выполнения (`struct containing []run.Check cannot be compared`). Теперь так: `CreatedAt` через `Equal`, `Checks` через `slices.Equal` (`Check` сравним), оба обнуляются, остальное — `reflect.DeepEqual`. `DeepEqual` на `time.Time` сравнивал бы представление, поэтому время сравнивается до него.

`slices.Equal(nil, []Check{})` — `true`. Поэтому «не `nil`» проверяется отдельно.

### `MemoryStore`: алиасинг

Слайс — это указатель на общий массив, длина и ёмкость. `s.runs[id] = r` копирует структуру, но не массив под `r.Checks`. Без копии вызывающий код и store делят один массив: можно поменять сохранённые данные мимо мьютекса. Это гонка данных, и это не похоже на базу.

- Копия при сохранении **и** при возврате (`Create` и `GetByID`).
- `slices.Clone(nil)` возвращает `nil`. Поэтому `append([]Check{}, checks...)`: всегда не `nil`.
- Дубли имён проверяются в Go: `map[string]bool`.

### `PostgresStore`: `pgx.BeginFunc`

```go
err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
	// INSERT runs ... RETURNING id, created_at  (tx.QueryRow)
	// for each check: INSERT INTO checks ...     (tx.Exec)
	return nil
})
```

- Коммит, если функция вернула `nil`, откат при ошибке или панике. Вручную было бы `Begin` + `defer tx.Rollback(ctx)` + `Commit`: `Rollback` после `Commit` ничего не делает, поэтому `defer` безопасен.
- Ошибки разбираю **после** `BeginFunc`, на том, что он вернул: `PgError` приходит обёрнутым.
- По `23505` — `switch` по имени ограничения: `runs_pkey` → `ErrAlreadyExists`, `checks_run_id_name_key` → `ErrDuplicateCheck` с `pgErr.Detail` (`Key (run_id, name)=(..., lint) already exists.`). Ровно тот случай, ради которого на шаге 2 проверял имя, а не только код.
- **В Postgres дубли в Go не проверяю**, их отклоняет ограничение. Иначе тест на атомарность не дошёл бы до базы и ничего не доказал бы про откат. В `MemoryStore` проверка в Go нужна: ограничений там нет.
- Один `Exec` на проверку — один round trip. Для 2–5 проверок нормально. Иначе `pgx.Batch` (один round trip) или `INSERT ... SELECT unnest($2::text[])`.

### Сломал нарочно: `tx.Exec` → `s.pool.Exec`

Ждал красного теста. Тест **завис**. `pg_stat_activity` во время зависания:

```
 pid  |        state        | wait_event | blocked_by | query
------+---------------------+------------+------------+-------------------------
 5578 | idle in transaction | ClientRead | {}         | INSERT INTO runs (...)
 ...                                                    (11 строк)
```

- Размер пула по умолчанию — `max(4, runtime.NumCPU())`, у меня 11 ядер → 11 соединений.
- 11 параллельных `Create` заняли по соединению под транзакцию и ждут у `s.pool` второе. Свободных нет. Каждая транзакция держит соединение и ждёт, пока его отпустит другая.
- `blocked_by` пуст, все `idle in transaction` в `ClientRead`: база ждёт клиента. Это дедлок **в Go**, Postgres его не видит и не разорвёт. Спасает только таймаут в `ctx`.

Один запрос без конкуренции не виснет, но падает:

```
ERROR: insert or update on table "checks" violates foreign key constraint "checks_run_id_fkey" (SQLSTATE 23503)
```

Другое соединение не видит строку run: она не закоммичена.

Одна и та же ошибка: под малой нагрузкой — непонятная ошибка FK, под нагрузкой — сервис встал. Правило: внутри транзакции всё через `tx`. В коде — комментарий над `BeginFunc`.

### `GetByID`: два запроса

```sql
SELECT ... FROM runs WHERE id = $1;
SELECT name, status FROM checks WHERE run_id = $1 ORDER BY id;
```

- `ORDER BY id`: identity растёт в порядке вставки. Без `ORDER BY` Postgres порядок не обещает, даже если на маленькой таблице он выглядит стабильным.
- `pgx.CollectRows(rows, pgx.RowToStructByPos[Check])` закрывает `rows` сам и для нуля строк возвращает `[]Check{}`, не `nil` (`AppendRows([]T{}, ...)` в исходниках pgx).
- Без транзакции, хотя в `READ COMMITTED` между двумя запросами могут закоммитить что-то новое. Сейчас это безопасно: проверки пишутся в одной транзакции с run и потом не меняются. Когда worker начнёт обновлять статусы (неделя 3), два запроса могут увидеть run и проверки из разных моментов. Тогда — `REPEATABLE READ` или один запрос с `JOIN`/`json_agg`.

### Теория: атомарность и изоляция

- Здесь нужна **атомарность**: всё или ничего.
- **Изоляция** — что видят друг от друга параллельные транзакции.

| Уровень | Что видит |
|---|---|
| `READ COMMITTED` (по умолчанию) | Каждый **запрос** видит то, что закоммичено до его начала. Два `SELECT` в одной транзакции могут увидеть разное. |
| `REPEATABLE READ` | Один снимок на всю транзакцию. |
| `SERIALIZABLE` | Результат как при последовательном выполнении. Может откатить транзакцию с `40001`, вызывающий должен повторить. |

Для «вставить run с проверками» хватает `READ COMMITTED`: новые строки никто не видит до коммита. Изоляция станет важна на дне 3, с гонками переходов статусов.
