# Заметки · День 1

## `go mod init` без аргумента падает

Запускаем в корне репозитория:

```
$ go mod init
go: cannot determine module path for source directory /Users/viktorkarpov/Projects/agentic-ci (outside GOPATH, module path must be specified)
```

**Почему.** `go mod init` должен знать *путь модуля* — имя, с которого начинаются все импорты внутри проекта (например, `github.com/<user>/agentic-ci/internal/...`). Угадать его Go может только в двух случаях:

- проект лежит внутри `$GOPATH/src/...` — путь берётся из расположения папки;
- в папке есть конфиг старых менеджеров зависимостей (`Gopkg.lock`, `glide.yaml` и т. п.).

Наш репозиторий лежит в `~/Projects`, вне GOPATH, и у него нет git remote — поэтому подсказок нет, и путь нужно указать явно.

**Решение.** Передаём путь модуля аргументом:

```
go mod init github.com/<user>/agentic-ci
```

Это создаёт `go.mod`:

```
module github.com/<user>/agentic-ci

go 1.27.3
```

**Как выбирать путь.**

- Если репозиторий будет на GitHub — берём `github.com/<user>/<repo>`. Тогда `go get` и `go install` работают без дополнительной настройки.
- Если публиковать не планируем — подойдёт любое имя, например `agentic-ci` или `example.com/agentic-ci`. Сменить его потом можно, но придётся переписать все импорты.
- Суффикс `/v2`, `/v3` нужен только при мажорных версиях ≥ 2; для нового проекта он не нужен.

**Проверка.** `cat go.mod` показывает нашу строку `module ...`, а импорты внутренних пакетов дальше пишем от этого пути: `import "github.com/<user>/agentic-ci/internal/..."`.

## `cmd/` и `internal/`

**`cmd/` — точки входа (это соглашение, компилятор его не проверяет).** Каждая подпапка `cmd/<name>/` — один исполняемый файл. Имя бинаря берётся из имени папки: `go build ./cmd/control-plane` → `control-plane`. Поэтому `cmd/control-plane/main.go`, а не `cmd/main.go`: потом появятся другие бинари (например, worker).

Программой код делает не папка, а `package main` + `func main()`. `main.go` держим тонким: прочитать конфиг, собрать зависимости, запустить сервер, корректно завершиться. Логику из `package main` нельзя импортировать и неудобно тестировать.

**`internal/` — приватные пакеты (это проверяет компилятор).** Пакет внутри `.../internal/...` может импортировать только код, лежащий в родителе `internal/`:

- `cmd/control-plane` → `github.com/vitkarpov/agentic-ci/internal/jobs` — можно;
- чужой репозиторий → тот же путь — ошибка `use of internal package ... not allowed`.

Поэтому основной код (обработчики, хранилище заданий, разбор webhook) кладём в `internal/`: сами пользуемся свободно, а рефакторить можем, не боясь кого-то сломать. `pkg/` или пакеты в корне означают «публичный API» — для сервиса это почти никогда не нужно.

**Коротко:** в `cmd/` то, что запускаем, в `internal/` то, из чего это собрано. Компилятор проверяет только `internal/`.

## `package controlplane` в `cmd/control-plane/main.go`

Сначала в `main.go` было `package controlplane`. `go build ./cmd/control-plane` завершился с кодом 0, но **бинарь не появился**: для пакета не-`main` `go build` только проверяет, что код компилируется, и результат выбрасывает.

**Решение.** `package main`. Наглядно видно, что имя папки ни на что не влияет — важен только `package main`.

## Версия через `-ldflags`

В `main.go` объявляем `var version = "dev"` и подменяем значение при сборке:

```
go build -ldflags "-X main.version=0.1.0" ./cmd/control-plane
```

`-X` работает только с переменными типа `string` на уровне пакета (не с константами). `go run` эти флаги из Makefile не получает, поэтому печатает `dev`.

## Makefile

```make
BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: build test run clean
```

- `build` — собирает `bin/control-plane` и вшивает версию.
- `test` — `go test ./...`. Пока тестов нет, поэтому выводит `[no test files]` — это нормально до дня 3.
- `run` — зависит от `build`, поэтому всегда запускается свежий бинарь.
- `clean` — удаляет `bin/`.
- `VERSION` по умолчанию берётся из `git describe`: пока тегов нет — хеш коммита, после тега `week-01` — `week-01` или `week-01-3-gabc123`. Переопределяется так: `make build VERSION=x`. Если git недоступен — `dev`.
- `.PHONY` говорит make, что это названия команд, а не файлы. Без него файл с именем `test` в корне сломал бы `make test`.
- `bin/` добавлен в `.gitignore`.

## Как запустить бинарь

`chmod +x` не нужен: `go build` сразу создаёт файл с правом на исполнение. `chmod +x` нужен только для файлов, которые не создаёт компилятор, например для своих shell-скриптов.

```
./bin/control-plane            # напрямую
make run                       # пересобрать и запустить
go run ./cmd/control-plane     # без бинаря, во временный файл; версия будет "dev"
```

`./` обязателен: без пути shell ищет команду только в каталогах из `$PATH`, а папки проекта там нет.

## Tour of Go: Exercise: Errors

[Задание](https://go.dev/tour/methods/20): `Sqrt` должна возвращать ненулевую ошибку типа `ErrNegativeSqrt` для отрицательного числа.

Первая версия не собиралась:

```
./prog.go:9:9: undefined: ErrNegaviteSqrt
./prog.go:15:10: cannot use nil as float64 value in return statement
./prog.go:15:15: cannot use x (variable of type float64) as ErrNegativeSqrt value in return statement
./prog.go:17:12: cannot use nil as ErrNegativeSqrt value in return statement
```

**Что было не так.**

- Опечатка в имени типа у метода: `ErrNegaviteSqrt`.
- Второе возвращаемое значение было объявлено как `ErrNegativeSqrt`. Это `float64`, а не интерфейс, поэтому `nil` ему присвоить нельзя. Объявлять нужно интерфейс `error`, у него нулевое значение `nil`.
- Значения в `return` перепутаны местами. Порядок `(значение, ошибка)`, то есть `return 0, ErrNegativeSqrt(x)`.
- `%d` предназначен для целых чисел. Для `float64` он печатает `%!d(float64=-2)`, поэтому используем `fmt.Sprint` или `%v`.
- Вместо вычисления корня стоял `return 0, nil`. Нужен цикл методом Ньютона из прошлого упражнения.

**Решение.**

```go
type ErrNegativeSqrt float64

func (e ErrNegativeSqrt) Error() string {
	return fmt.Sprint("cannot Sqrt negative number: ", float64(e))
}

func Sqrt(x float64) (float64, error) {
	if x < 0 {
		return 0, ErrNegativeSqrt(x)
	}
	z := 1.0
	for i := 0; i < 10; i++ {
		z -= (z*z - x) / (2 * z)
	}
	return z, nil
}
```

```
1.4142135623730951 <nil>
0 cannot Sqrt negative number: -2
```

**Почему `fmt.Sprint(e)` внутри `Error()` зацикливается.** `fmt` проверяет, реализует ли значение интерфейс `error`, и если да, берёт текст из `e.Error()`. Получается цепочка `Error()` → `fmt.Sprint(e)` → `e.Error()` → … до переполнения стека. После `float64(e)` в `fmt` попадает обычное число без метода `Error()`, и рекурсии нет.
