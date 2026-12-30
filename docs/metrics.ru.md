# Метрики Prometheus

[English](metrics.md) · Русский

[Документация](README.ru.md)

`GET /metrics` на admin-порту отдаёт метрики в текстовом формате Prometheus, его же читают VictoriaMetrics и vmagent. Гистограммы классические, с бакетами `le`, так что `histogram_quantile` работает и в PromQL, и в MetricsQL. Без явной настройки admin слушает `127.0.0.1:9090`; systemd использует тот же bind. Container-конфиги явно задают `:9090`: Compose публикует этот порт только на loopback хоста, Kubernetes защищает его NetworkPolicy. Короткие admin-ответы имеют абсолютный write timeout, равный `server.write_idle_timeout`.

Аутентификации на admin-порту нет: `/metrics` называет домены и бакеты из конфига. В Helm policy включена по умолчанию и разрешает admin только источникам из `metricsFrom`; пустой список не разрешает никого. В Kustomize base разрешён namespace `monitoring`. Пробы kubelet с ноды pod'а сохраняют доступ. При отключённой или не поддерживаемой CNI политике admin остаётся доступен по Pod IP.

При обновлении существующей установки: добавь `metricsFrom` с selectors scraper в Helm values. Если запускаешь собственный container-конфиг, явно задай `server.admin.addr: ":9090"` и сетевые ограничения — прежний неявный bind на все интерфейсы заменён loopback. Поставляемые Compose/Kubernetes конфиги уже учитывают это изменение.

## Справочник метрик

| Метрика | Тип | Лейблы | Что показывает |
|---|---|---|---|
| `dumbwaiter_http_requests_total` | counter | `listener`, `proto`, `host`, `method`, `code` | запросы к публичным слушателям |
| `dumbwaiter_http_request_duration_seconds` | histogram | `listener`, `host` | время ответа вместе с передачей тела |
| `dumbwaiter_http_response_bytes_total` | counter | `listener`, `host` | отданные байты тела ответа |
| `dumbwaiter_http_requests_in_flight` | gauge | `listener` | запросы в обработке, включая идущие скачивания |
| `dumbwaiter_admission_rejected_total` | counter | `host`, `scope` | отказы до обращения к S3; `scope`: `global` или `site` |
| `dumbwaiter_lookup_timeouts_total` | counter | `host` | превышение общего бюджета поиска объекта |
| `dumbwaiter_s3_requests_total` | counter | `bucket`, `method`, `code` | запросы к S3 |
| `dumbwaiter_s3_access_denied_masked_total` | counter | `bucket` | ответы S3 `403 AccessDenied`, отданные клиенту как `404` |
| `dumbwaiter_http_response_outcomes_total` | counter | `listener`, `host`, `outcome` | локальное завершение передачи независимо от HTTP status |
| `dumbwaiter_s3_request_duration_seconds` | histogram | `bucket`, `method` | время до заголовков ответа S3 |
| `dumbwaiter_tls_certificate_expiration_timestamp_seconds` | gauge | `cert` | `NotAfter` загруженного сертификата в unix time |
| `dumbwaiter_tls_certificate_reloads_total` | counter | | перечитывания, после которых сертификаты сменились |
| `dumbwaiter_tls_certificate_reload_errors_total` | counter | | перечитывания с ошибкой, прокси остался на старых сертификатах |
| `dumbwaiter_build_info` | gauge | `version`, `goversion` | всегда 1 |

Рядом лежат `go_*` и `process_*` из VictoriaMetrics/metrics, включая отдельный
FD collector (`process_open_fds`, `process_max_fds`) на поддерживаемых ОС.

`outcome` принимает значения `complete`, `aborted`, `write_error`, `canceled`, `panic`. `aborted` означает явное прерывание ответа (в частности, при ошибке чтения S3 body), `write_error` — обнаруженную ошибку записи, deadline или flush; отмена request context имеет приоритет и считается `canceled`. `complete` означает завершение handler и flush без обнаруженной ошибки, но не подтверждение получения данных клиентом. Метрики и access log сохраняются также при abort/panic; HTTP `code=0` означает, что статус не был передан нижележащему writer. Отправленный `200` может сочетаться с ошибочным outcome, поэтому только по доле HTTP 5xx судить об успешности скачиваний нельзя.

`listener` принимает значения `http`, `https` и `http3`, `proto` — `HTTP/1`, `HTTP/2` и `HTTP/3`, `method` — `GET`, `HEAD` и `OTHER`. В `host` попадают только хосты из конфига, запросы с любым другим `Host` идут как `unknown`, иначе сканер с выдуманными доменами раздул бы число серий. `code` у S3 равен статусу ответа, а если ответа не было — `error`, `timeout` или `canceled`. `canceled` значит, что клиент ушёл раньше, чем ответил S3: такие запросы считаются, но в гистограмму не попадают. Истечение lookup budget считается `timeout`; оно может быть суммой нескольких последовательных lookup, а не медленным ответом одного S3-запроса.

`dumbwaiter_http_request_duration_seconds` меряет ответ целиком, поэтому большой файл, отданный медленному клиенту, растягивает хвост. Задержку самого хранилища честнее смотреть по `dumbwaiter_s3_request_duration_seconds`. `502` в `dumbwaiter_http_requests_total` почти всегда означает проблему с S3, подробности с кодом ошибки S3 лежат в логе.

`dumbwaiter_s3_access_denied_masked_total` не различает обычный miss и потерю прав: без `s3:ListBucket` отсутствующий ключ также даёт `403 AccessDenied`. Рост метрики может быть следствием обхода сайта сканером. Для обнаружения проблем доступа нужна внешняя синтетическая проверка заведомо существующего объекта: GET конкретного файла без SPA/custom-404 fallback, проверка статуса и ожидаемого содержимого. Проверяй каждый важный backend; не подключай эту проверку к liveness, чтобы отказ S3 не перезапускал все реплики. Для HEAD S3 не возвращает XML-код ошибки, поэтому классификация 403 ещё менее точна.

## Сбор в Kubernetes

Перед подключением сборщика [разреши доступ к admin-порту](kubernetes.ru.md#доступ-к-метрикам) и [проверь NetworkPolicy](cni.ru.md). Затем выбери один из флагов Helm:

- `metrics.podMonitor.enabled` создаёт `PodMonitor` для Prometheus Operator. VictoriaMetrics Operator по умолчанию сам превращает его в `VMPodScrape`, если в кластере стоят CRD `monitoring.coreos.com`;
- `metrics.vmPodScrape.enabled` создаёт `VMPodScrape` для VictoriaMetrics Operator без CRD Prometheus;
- `metrics.scrapeAnnotations` вешает на pod'ы аннотации `prometheus.io/scrape`, `port` и `path` для сбора по аннотациям.

В kustomize-манифестах готового объекта нет, `PodMonitor` выглядит так:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: dumbwaiter
spec:
  podMetricsEndpoints:
    - port: admin
      path: /metrics
  selector:
    matchLabels:
      app.kubernetes.io/name: dumbwaiter
```

## Примеры PromQL

```promql
# доля 5xx по хостам
sum by (host) (rate(dumbwaiter_http_requests_total{code=~"5.."}[5m]))
  / sum by (host) (rate(dumbwaiter_http_requests_total[5m]))

# p99 задержки S3 по бакетам
histogram_quantile(0.99, sum by (bucket, le) (rate(dumbwaiter_s3_request_duration_seconds_bucket[5m])))

# сертификат истекает меньше чем через 14 дней
dumbwaiter_tls_certificate_expiration_timestamp_seconds - time() < 14 * 86400

# Информационный сигнал: маскируемые 403, не самостоятельный IAM alert
sum by (bucket) (rate(dumbwaiter_s3_access_denied_masked_total[5m])) > 0
```

См. также: [локальный мониторинг](monitoring.ru.md) и [аудит метрик и ограничения SLO](reports/metrics-audit.ru.md).
