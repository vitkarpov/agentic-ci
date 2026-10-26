# Неделя 3 · День 3 — Создание Job из Go и изоляция

**Цель:** Научить control plane создавать Jobs с ограничениями.

**Время:** ~2–2,5 часа

## Теория

- [client-go](https://github.com/kubernetes/client-go)
- [Resource requests и limits](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/)
- [RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/), `activeDeadlineSeconds`, `ttlSecondsAfterFinished`

## Практика

1. Диспетчер создаёт Job для задания: labels с run id, requests и limits, `activeDeadlineSeconds`.
2. Отдельный service account для worker без прав на API кластера и без доступа к чужим секретам.
3. Очистка завершённых Jobs через `ttlSecondsAfterFinished`.

## Готово, если

- [ ] Задание из API превращается в Job в кластере
- [ ] Worker не может читать секреты (проверено руками)

## Заметки

<!-- Что было непонятно, какие решения приняли и почему, на что ушло больше времени. -->

---

← [День 2: Worker](../day-2-worker/) · [Неделя 3](../) · [День 4: Отслеживание статуса и сбор результатов](../day-4-job-status/) →
