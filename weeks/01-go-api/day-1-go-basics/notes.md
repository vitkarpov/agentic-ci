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
