# Локальный мониторинг

[English](monitoring.md) · Русский

[Документация](README.ru.md)

Локальный стенд: vmagent → VictoriaMetrics,
Vector → VictoriaLogs, Grafana и vmalert. Production-конфиги в `deploy/compose`
не меняются. Приложение собирается из текущего checkout.

**Только для доверенной машины:** Vector получает доступ к Docker API через сокет, даже если он смонтирован с `:ro`. См. [ограничения](#безопасность-хранение-ограничения).

## Запуск

Нужны Docker Engine/Desktop с Compose v2, Python 3 и `make`. Для скачивания
образов и первого запуска Grafana нужен Интернет: Logs datasource plugin
устанавливается синхронно, его версия закреплена. Отдельная установка Go для
`obs-*` не требуется — приложение собирается внутри Docker.

Из корня репозитория:

```sh
make obs-check  # валидация Compose, vmagent, Vector, vmalert, unit-тесты алертов
make obs-up     # сборка приложения и запуск
make obs-smoke  # дождаться готовности и проверить весь путь данных
```

| Сервис | URL | Назначение |
|---|---|---|
| Grafana | http://localhost:3333 | `admin` / `admin`, папка `dumbwaiter` |
| dumbwaiter | http://localhost:8080 | локальный сайт; Host должен быть `localhost` |
| Admin | http://localhost:9090/metrics | метрики, `/healthz`, `/readyz` |
| VictoriaMetrics | http://localhost:8428/vmui | MetricsQL / PromQL |
| vmagent | http://localhost:8429/targets | состояние scrape targets |
| VictoriaLogs | http://localhost:9428/select/vmui | LogsQL |
| vmalert | http://localhost:8880 | pending/firing алерты; уведомления **не отправляются** |

Если порты заняты соседним проектом, экспортируй overrides **перед обеими командами**:

```sh
export APP_PORT=18080 ADMIN_PORT=19090 GRAFANA_PORT=13333
export VM_PORT=18428 VMAGENT_PORT=18429 VL_PORT=19428 VMALERT_PORT=18880
export GRAFANA_ADMIN_USER=admin GRAFANA_ADMIN_PASSWORD='local-test-password'
make obs-up
make obs-smoke
```

Smoke script использует экспортированные переменные, а не читает `.env`.
Изменение Grafana admin password в environment не меняет пароль уже созданной
БД в volume: настрой его через Grafana либо используй прежние credentials.

## Что запущено

```text
client / blackbox ──> dumbwaiter ──> nginx fixture (anonymous GET/HEAD)
                         │
                         ├── /metrics ──> vmagent ──> VictoriaMetrics <── vmalert
                         └── stdout ──> Vector ──> VictoriaLogs
                                                       ↑
                               Grafana queries both storages
```

`fixture` — статический HTTP-сервер с path-style адресами `/demo/key`, **не S3**:
нет IAM, SigV4, XML AccessDenied и реалистичного поведения хранилища. Он нужен,
чтобы сразу получить воспроизводимые метрики и логи без секретов и внешних
бакетов. `/upstream-error.txt` отдаёт upstream 503, который dumbwaiter превращает
в 502. Production-настройки приложения не затрагиваются.

Blackbox каждые 15 секунд делает GET `/probe.txt` через публичный listener,
проверяет `200` и точное содержимое. Нет SPA/custom-404 fallback. Это проверка
локальной цепочки proxy → fixture, **не доступности из Интернета и не SLO**.
Её запросы учитываются в HTTP/S3 counters; в локальном конфиге host `dumbwaiter`
позволяет отделить их от ручных запросов с host `localhost`.

## Дашборды

| Дашборд | На какой вопрос отвечает |
|---|---|
| Overview / RED | Есть ли трафик, 5xx, обрывы, высокая полная latency, отказы admission? |
| S3 dependency | Где задержка до заголовков, таймауты, misses, masked AccessDenied? |
| Runtime / TLS | CPU в ядрах, RSS/heap, goroutines, FD utilization, GC, срок сертификатов |
| Logs | Что произошло с запросом: status, outcome, path, duration_ms; ошибки доставки логов |
| Monitoring health | Работают ли scraper/хранилища/rules, растут ли очереди и потери логов? |
| Load test / k6 | Доставлен ли целевой RPS, чем отличаются клиент/сервер, где задержка и saturation? |

Переходы между дашбордами сохраняют время и общие переменные. HTTP-панели
фильтруются по instance/host/listener, S3 — по instance/bucket. Панели без
соответствующих labels явно подписаны: например, admission не имеет listener,
а in-flight — host. Logs и Monitoring health показывают весь локальный стек.
В Logs детали строки раскрывают структурированные поля; для произвольного
фильтра используй Explore с datasource VictoriaLogs:

```text
{service="dumbwaiter",environment="local"} status:="502"
{service="dumbwaiter",environment="local"} outcome:in("aborted", "write_error", "panic")
{service="dumbwaiter",environment="local"} path:="/probe.txt"
```

**Не путай пустую панель с нулём:** lazy counters появляются после первого
события, TLS отсутствует при plain HTTP, квантиль без наблюдений не определён.
Доля ошибок равна нулю при существующем трафике без ошибок; отсутствие
телеметрии и отсутствие трафика не превращаются в «100% успешно».
HTTP latency включает передачу тела, а `200` не гарантирует её успех.
Подробности: [аудит метрик](reports/metrics-audit.ru.md).

JSON генерируется из `scripts/monitoring-dashboards.py`, но хранится в git:

```sh
make obs-dashboards  # после изменения генератора
make obs-check      # также проверяет, что JSON не устарел
```

Используется встроенный Grafana Prometheus datasource для VictoriaMetrics
(без дополнительного metrics plugin); LogsQL требует закреплённого плагина
VictoriaLogs. Grafana автоматически подхватывает изменения JSON примерно за
10 секунд. Изменение datasource provisioning требует перезапуска Grafana.

## Нагрузка k6: фоновая и ручная

`make obs-up` не создаёт нагрузку. Для коротких прогонов и 72-часового теста см. [профили k6 и разбор результатов](load-testing.ru.md).

## Проверки и эксперименты

`make obs-smoke` проверяет реальные ответы 200/404/405/502, ограничение cardinality
неизвестных Host, поступление свежего структурированного лога, 9 scrape targets,
синтетику, datasource health, наличие 6 дашбордов и выполнение всех их запросов.
Logs-запросы выполняются **через Grafana plugin**. Ошибочный запрос ломает тест;
пустые результаты TLS/lazy counters допустимы. Скрипт генерирует небольшой
объём тестового трафика, не нагрузку. CI запускает тот же стек и проверки.

Ручные запросы (подставь другой APP_PORT, если изменён):

```sh
curl -i http://localhost:8080/probe.txt
curl -i http://localhost:8080/missing.txt
curl -i http://localhost:8080/upstream-error.txt
```

Для проверки реакции на отказ **только локального fixture**:

```sh
docker compose -f deploy/monitoring/compose.yaml stop fixture
# Через scrape/evaluation delay + 1 минуту DumbwaiterKnownObjectFailed firing.
# При этом up{job="dumbwaiter"} остаётся 1: процесс жив, пользовательский путь сломан.
docker compose -f deploy/monitoring/compose.yaml start fixture
# Probe и alert восстановятся после следующих scrape/evaluation.
```

Алерты: scrape target down, исчезновение метрик приложения/синтетики, провал
known-object, сертификат менее 7 дней, ошибки перечитывания TLS. Pending окна
и восстановление проверяются unit-тестами `deploy/monitoring/alerts/tests.yaml`. Отсутствие TLS
в локальном HTTP-режиме не вызывает тревогу. Ожидаемые TLS targets в production
нужно контролировать отдельно: `absent()` для произвольного набора сертификатов
не заменяет inventory. Нет произвольных latency/5xx порогов, SLO burn-rate или
Alertmanager; они требуют согласования SLI/целей и маршрута уведомлений.

## Безопасность, хранение, ограничения

- Все опубликованные порты привязаны к `127.0.0.1`. Admin/VM/VL/vmagent/vmalert
  не имеют настроенной аутентификации. Не публикуй их в Интернет.
- **Docker socket даёт Vector высокопривилегированный доступ к Docker daemon.
  Mount `:ro` не запрещает изменяющие вызовы Docker API.** Этот вариант допустим
  только на доверенной локальной машине. Для production нужны отдельный
  log collector или ограниченный Docker API proxy. Фильтр labels ограничивает
  собираемые логи проектом `dumbwaiter-monitoring` и сервисом `dumbwaiter`, но
  не является границей доступа. Не переименовывай Compose project через `-p`
  без изменения фильтра.
- Access logs содержат path, Host, remote address, user-agent. Query string не
  записывается; путь тоже может содержать чувствительные данные. Нужны redaction
  и правила доступа до подключения настоящего пользовательского трафика.
- Метрики/логи хранятся 7 дней, volumes переживают `obs-down`. Retention по времени
  **не ограничивает объём диска**. Docker logs ротируются (3 × 10 MB на контейнер),
  очереди vmagent/Vector ограничены примерно 256 MiB каждая.
- Vector использует disk buffer после чтения, но Docker log source не даёт
  exactly-once/replay гарантии: при остановке collector часть логов можно потерять.
  Приложение стартует после готовности Vector, чтобы не терять startup logs.
- Нет cAdvisor/node exporter: RSS и CPU — процессные метрики, не процент лимита
  контейнера; disk/node pressure требуют отдельного мониторинга хоста.
- TLS/HTTP2/HTTP3, IAM, медленные клиенты и saturation не моделируются default
  fixture. Соответствующие метрики есть на дашбордах, но это не end-to-end тест
  этих сценариев; для них остаются Go integration tests и load tests.

Остановить без удаления данных:

```sh
make obs-down
```

Полностью удалить **локальные метрики, логи, Grafana DB и очереди этого стека**
(необратимо; запускай только когда история больше не нужна):

```sh
docker compose -f deploy/monitoring/compose.yaml --profile load --profile tools down --volumes
```

## Если данных нет

1. `docker compose -f deploy/monitoring/compose.yaml ps` и `logs --tail=100`.
2. Открой vmagent `/targets`: DNS/connection errors отличаются от пустой серии.
3. Для Grafana проверь загрузку Logs plugin и datasource health; первый запуск
   зависит от доступности каталога плагинов.
4. Для логов проверь Vector health и точные Compose labels. Не задавай `-p`.
5. Времена scrape 15s, latency offset 5s, batching логов 1s: один curl не обязан
   немедленно отобразиться в графике `rate()`. Для нескольких samples подожди минуту.
