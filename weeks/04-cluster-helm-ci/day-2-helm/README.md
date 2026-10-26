# Неделя 4 · День 2 — Helm chart

**Цель:** Упаковать систему в Helm chart.

**Время:** ~2–2,5 часа

## Теория

- [Helm docs](https://helm.sh/docs/)
- Templates, values, `helm template`, `helm lint`

## Практика

1. Chart для control plane: Deployment, Service, RBAC для создания Jobs, ServiceAccount для worker.
2. Postgres для локальной разработки.
3. `make deploy` ставит chart в kind.

## Готово, если

- [ ] `helm lint` чистый, `make deploy` идемпотентен

## Заметки

<!-- Что было непонятно, какие решения приняли и почему, на что ушло больше времени. -->

---

← [День 1: Воспроизводимый локальный кластер](../day-1-local-cluster/) · [Неделя 4](../) · [День 3: CI на GitHub Actions](../day-3-github-actions/) →
