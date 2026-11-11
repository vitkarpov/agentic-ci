# Неделя 3 · День 1 — Основы Kubernetes

**Цель:** Понять Pod, Job и namespace и запустить Job вручную.

**Время:** ~2–2,5 часа

## Теория

- [Jobs](https://kubernetes.io/docs/concepts/workloads/controllers/job/)
- [kind](https://kind.sigs.k8s.io/)
- `kubectl get / describe / logs`

## Практика

1. Поднять кластер kind.
2. Написать YAML для Job, который клонирует публичный репозиторий и запускает `go test`.
3. Посмотреть, что происходит при падении: `backoffLimit`, статусы Pod.

## Готово, если

- [x] Мы можем объяснить, чем Job отличается от Deployment
- [x] Job запущен руками, результат прочитан через `kubectl logs`

## Заметки

[тут](./notes.md)

---

[Неделя 3](../) · [День 2: Worker](../day-2-worker/) →
