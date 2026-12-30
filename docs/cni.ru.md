# Проверка изоляции admin-порта

[English](cni.md) · Русский

[Документация](README.ru.md)

Для проверки открой корень репозитория. [Настройка доступа в Helm](kubernetes.ru.md#доступ-к-метрикам) и [сбор метрик](metrics.ru.md#сбор-в-kubernetes) — отдельные шаги.

## Рендер и одноразовый кластер

```sh
make check-network-policies  # рендер Helm и Kustomize без кластера
make test-integration-cni    # реальные соединения между Pod в kind
```

`make test-integration-cni` требует Git, Python 3, Docker с Linux-контейнерами и доступ к реестрам. Версии CI: kind `v0.31.0`, kubectl `v1.35.0`, Helm `v4.3.1`. Скрипт создаёт одноузловой kind с Kubernetes `v1.35.0` и Cilium `1.19.12` в отдельном `KUBECONFIG`, собирает приложение из **HEAD** (не из незакоммиченных исходников) и применяет локальные шаблоны в разных namespace. При выходе удаляет свой кластер, временные файлы и тег приложения. Отдельный job `Pod isolation (kind + Cilium)` не входит в быстрые проверки и релиз по тегу.

## Матрица доступа

В kind тест проверяет HTTP и `/metrics` по Pod IP для каждой из двух реплик. На целевом стенде проверь все реплики. `200` означает ответ с `dumbwaiter_build_info`, «нет» — не установлено TCP-соединение.

| Источник | Helm по умолчанию | Helm с [двумя селекторами](kubernetes.ru.md#доступ-к-метрикам) | Kustomize base |
|---|---|---|---|
| `monitoring`, `app.kubernetes.io/name=vmagent` | нет | 200 | 200 |
| `monitoring`, другая метка | нет | нет | 200 |
| Другой namespace, метка vmagent | нет | нет | нет |
| Обычный Pod рядом с приложением | нет | нет | нет |
| Обычный Pod в стороннем namespace | нет | нет | нет |

Три таймаута подключения — только предварительный результат. **Только в одноразовом kind** тест добавляет разрешающую ingress-политику и требует, чтобы на каждом ранее закрытом пути та же проверка запрета провалилась с `200` и метрикой. Это проверяет и listener закрытого по умолчанию Helm, и чувствительность теста к лишнему разрешению. Результат kind не подтверждает работу другого CNI.

## Целевой CNI: ручная проверка

1. Получи разрешение на конкретный тестовый кластер, namespace и источники. Не используй production. Сверь текущий context с разрешённым, дальше указывай его явно. Выбери релиз и Deployment, проверь версию Kubernetes и образы агентов CNI (при необходимости уточни версию у оператора):

   ```bash
   kubectl config current-context
   ctx=approved-test; ns=web; release=dumbwaiter  # замени по согласованию
   k() { kubectl --context "$ctx" "$@"; }
   k version
   k get ds -A -o custom-columns='NS:.metadata.namespace,AGENT:.metadata.name,IMAGES:.spec.template.spec.containers[*].image'
   helm --kube-context "$ctx" list -n "$ns" --filter "^${release}$"  # для Helm
   k -n "$ns" get deploy,pod --show-labels
   k get ns --show-labels
   k -n monitoring get pod --show-labels
   k get networkpolicy -A -o yaml
   # Для Cilium; для другого CNI проверь его аналоги, включая глобальные правила.
   k get ciliumnetworkpolicies,ciliumclusterwidenetworkpolicies -A -o yaml
   ```

2. Сопоставь реальные labels релиза, scraper и namespace с selectors всех действующих правил. Проверь дополнительные разрешения ingress, egress источников, mesh и применение политик агентами. Выбери применимые строки таблицы по фактической конфигурации. Не меняй политики и labels действующих Pod. Используй разрешённые обычные Pod без `hostNetwork`, включая scraper. Если нужны временные клиенты, согласуй их namespace, образ и метки (они не должны попасть в рабочий Service), создай с уникальными именами и запиши их для удаления. Если нет разрешённого источника для положительного контроля, оставь проверку открытой.

3. На каждой реплике проверь именованные порты, пути и интервалы проб, Ready и счётчики рестартов. Для каждой пары источник–реплика повтори команды ниже; на нескольких узлах покрой и локальный, и межузловой путь. Вывод с адресами оставь только в локальном терминале.

   ```bash
   pod=имя-реплики; src=monitoring; client=имя-клиента
   k -n "$ns" get pod "$pod" -o wide
   k -n "$src" get pod "$client" -o wide --show-labels
   k -n "$ns" describe pod "$pod"  # смотри Ports, Readiness, Liveness, Events
   ip=$(k -n "$ns" get pod "$pod" -o jsonpath='{.status.podIP}')
   port() { k -n "$ns" get pod "$pod" -o "jsonpath={.spec.containers[?(@.name=='dumbwaiter')].ports[?(@.name=='$1')].containerPort}"; }
   # Для клиента с Python 3; иначе выполни эквивалентные прямые запросы без proxy.
   k -n "$src" exec -i "$client" -- python3 - "$ip" "$(port http)" "$(port admin)" < scripts/cni_probe.py
   ```

4. Первый код — ответ публичного HTTP с неизвестным Host (`404` допустим). Для scraper ожидай `200+metric`. Для запрета любой установленный TCP-сеанс, даже `401/403/404`, означает доступ. `3x-connect-timeout` подтверди verdict CNI об отбрасывании именно на ingress адресата. Ошибки клиента, маршрутизации, proxy, egress, неверный порт, неготовый listener или отсутствие однозначного verdict — не успех. Не добавляй контрольное разрешение на общем стенде.
5. Через минимум три интервала более редкой пробы повтори проверку Ready, `/readyz`, `/healthz`, событий и рестартов. Удали только созданных тобой клиентов по записанным именам (`k -n "$src" delete pod "$client"` **только для временного Pod**).
6. Запиши дату, ответственного, версии Kubernetes и CNI, вариант поставки, число реплик, результаты по ролям и репликам (HTTP, admin, verdict), состояние проб и очистку. Не публикуй kubeconfig, адреса, секреты, тело `/metrics` или сырые логи. При подозрении на уязвимость следуй [политике безопасности](../SECURITY.ru.md).

## Результаты проверок

- [2026-12-30 — Kubernetes 1.36.5 и Cilium 1.20.2, три узла](reports/cni-2026-12-30.ru.md)
