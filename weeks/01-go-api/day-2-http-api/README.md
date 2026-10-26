# Неделя 1 · День 2 — HTTP API на net/http

**Цель:** Поднять HTTP-сервер и описать первые эндпоинты для заданий.

**Время:** ~2–2,5 часа

## Теория

- [net/http](https://pkg.go.dev/net/http)
- [Routing enhancements в Go 1.22](https://go.dev/blog/routing-enhancements) — методы и параметры пути в `ServeMux`
- [encoding/json](https://pkg.go.dev/encoding/json)

## Практика

1. Описать тип `Run` (id, repo, commit, status, created_at).
2. Реализовать хранилище в памяти за интерфейсом `RunStore` — позже заменим его на PostgreSQL.
3. Эндпоинты: `POST /runs`, `GET /runs/{id}`, `GET /healthz`.
4. Ошибки возвращать в едином JSON-формате.

## Готово, если

- [ ] `curl` создаёт задание и получает его по id
- [ ] Хранилище спрятано за интерфейсом

## Заметки

<!-- Что было непонятно, какие решения приняли и почему, на что ушло больше времени. -->

---

← [День 1: Инструменты и основы Go](../day-1-go-basics/) · [Неделя 1](../) · [День 3: Тестирование в Go](../day-3-testing/) →
