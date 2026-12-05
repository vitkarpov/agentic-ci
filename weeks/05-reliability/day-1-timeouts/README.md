# Неделя 5 · День 1 — Тайм-ауты и зависшие задания

**Цель:** Ни одно задание не висит вечно.

**Время:** ~2–2,5 часа

## Теория

- [Timeouts, retries and backoff with jitter](https://aws.amazon.com/builders-library/timeouts-retries-and-backoff-with-jitter/)
- Heartbeat и истечение lease

## Практика

1. Тайм-аут на уровне Job (`activeDeadlineSeconds`) и на уровне control plane.
2. Reaper: находит задания с истёкшим lease и переводит их в `timed_out` или на повтор.
3. Тест: worker «завис» → задание завершилось с понятной причиной.

## Готово, если

- [x] Зависшее задание обнаруживается и закрывается автоматически

## Заметки

[тут](./notes.md)

---

[Неделя 5](../) · [День 2: Повторные попытки](../day-2-retries/) →
