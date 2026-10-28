# Неделя 1 · День 4 — Каркас сервиса и приём webhook

**Цель:** Довести сервис до production-вида и принять первое событие от GitHub.

**Время:** ~2–2,5 часа

## Теория

- [log/slog](https://pkg.go.dev/log/slog) — структурированное логирование
- Graceful shutdown: `signal.NotifyContext`, `http.Server.Shutdown`
- [Проверка подписи webhook](https://docs.github.com/en/webhooks/using-webhooks/validating-webhook-deliveries)

## Практика

1. Конфигурация через переменные окружения.
2. Логирование через `slog`, graceful shutdown.
3. Эндпоинт `POST /webhooks/github`: проверка HMAC-подписи, разбор события `pull_request`, создание задания.
4. Подключить `golangci-lint`, добавить `make lint`.

## Готово, если

- [x] Webhook с неверной подписью отклоняется (есть тест)
- [x] Сервис корректно завершается по Ctrl+C
- [x] Поставлен тег `week-01`

## Заметки

![тут](./notes.md)

---

← [День 3: Тестирование в Go](../day-3-testing/) · [Неделя 1](../)
