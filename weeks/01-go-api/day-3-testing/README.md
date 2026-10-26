# Неделя 1 · День 3 — Тестирование в Go

**Цель:** Научиться писать table-driven тесты и тестировать HTTP-обработчики.

**Время:** ~2–2,5 часа

## Теория

- [Table-driven tests](https://go.dev/wiki/TableDrivenTests)
- [net/http/httptest](https://pkg.go.dev/net/http/httptest)
- `go test -race`, `go test -cover`

## Практика

1. Покрыть хранилище table-driven тестами.
2. Покрыть обработчики тестами через `httptest`.
3. Добавить `make test` с `-race` и отчётом о покрытии.

## Готово, если

- [ ] `make test` проходит, гонок нет
- [ ] Ошибочные сценарии (несуществующий id, кривой JSON) тоже покрыты

## Заметки

<!-- Что было непонятно, какие решения приняли и почему, на что ушло больше времени. -->

---

← [День 2: HTTP API на net/http](../day-2-http-api/) · [Неделя 1](../) · [День 4: Каркас сервиса и приём webhook](../day-4-service-skeleton/) →
