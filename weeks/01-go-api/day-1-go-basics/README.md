# Неделя 1 · День 1 — Инструменты и основы Go

**Цель:** Настроить окружение и разобраться с базовым синтаксисом и модулями Go.

**Время:** ~2–2,5 часа

## Теория

- [A Tour of Go](https://go.dev/tour/) — пройти разделы Basics, Methods and interfaces
- [Go by Example](https://gobyexample.com/) — как справочник
- Модули: `go mod init`, `go get`, `go.sum`
- Стандартная раскладка проекта: `cmd/`, `internal/`

## Практика

1. Установить Go, настроить редактор (gopls).
2. `go mod init` в корне репозитория.
3. Создать `cmd/control-plane/main.go`, который печатает версию и завершается.
4. Добавить `Makefile` с целями `build`, `test`, `run`.

## Готово, если

- [x] `make build` собирает бинарь, `make run` его запускает
- [x] Мы можем объяснить разницу между `cmd/` и `internal/`

## Заметки

[тут](./notes.md)

---

[Неделя 1](../) · [День 2: HTTP API на net/http](../day-2-http-api/) →
