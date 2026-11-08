# Неделя 2 · День 4 — Очередь задач на PostgreSQL

**Цель:** Сделать очередь на Postgres и интеграционные тесты.

**Время:** ~2–2,5 часа

## Теория

- [`SELECT ... FOR UPDATE SKIP LOCKED`](https://www.postgresql.org/docs/current/sql-select.html#SQL-FOR-UPDATE-SHARE)
- Lease / visibility timeout
- [testcontainers-go](https://golang.testcontainers.org/)

## Практика

1. Функция захвата следующего задания с lease.
2. Цикл-диспетчер в control plane (пока «выполняет» задание заглушкой).
3. Интеграционные тесты на настоящем Postgres через testcontainers.

## Готово, если

- [x] Несколько диспетчеров не берут одно задание дважды
- [x] Интеграционные тесты запускаются через `make test-integration`
- [x] Поставлен тег `week-02`

## Заметки

[тут](./notes.md)

---

← [День 3: Идемпотентность и переходы состояний](../day-3-idempotency/) · [Неделя 2](../)
