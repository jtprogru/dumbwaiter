# Нагрузочные тесты k6

[English](load-testing.md) · Русский

[Документация](README.ru.md)

Сначала запусти [локальный стенд мониторинга](monitoring.ru.md#запуск). Для первого прогона выполни `make test-load-smoke` из корня репозитория: 30 секунд при 10 запросах в секунду. Для остановки стенда используй `make obs-down`.

Контейнер `grafana/k6:2.4.0`, установка k6 на хост не нужна. Нагрузка направлена
**только в локальный fixture** через `http://dumbwaiter:8080` с Host
`loadtest.local`. Это отдельный alias того же сайта/бакета. Он отделяет нагрузку
от blackbox (`dumbwaiter`) и ручных curl (`localhost`) в метриках и логах.
Существующий `scripts/loadtest.js` для произвольных объектов не меняется.

## Фоновый источник на 72 часа

```sh
make obs-load-up    # запускает/обновляет стек и отдельный k6-background
make obs-load-logs  # ID прогона, сообщения k6; Ctrl-C отключает только просмотр
make obs-load-down # останавливает только фоновую нагрузку
```

Обычный `make obs-up` **не запускает** нагрузку: сервис включается явно через
Compose profile `load`. Один проход длится 72 часа активной работы плюс setup
и до 12 секунд graceful stop. Каждый час повторяются шесть стадий по 10 минут:

| Стадия | Целевой RPS |
|---|---|
| 1 | плавно 10 → 50 |
| 2 | плавно 50 → 200 |
| 3 | плато 200 |
| 4 | плавно 200 → 80 |
| 5 | плавно 80 → 10 |
| 6 | плато 10 |

Executor `ramping-arrival-rate`, timeUnit=1s; одна итерация — один запрос,
редиректы и повторы в measured traffic выключены. Есть 100 предварительно
подготовленных VUs, максимум 400. **Целевой RPS не гарантирует достигнутый**:
при нехватке VUs k6 пишет dropped iterations, при аварии сервера растут ошибки.
Не добавляй `sleep()` внутрь итерации arrival-rate теста.

По завершении/ошибке контейнер не перезапускается автоматически; exit code
сохраняется. Новый `obs-load-up` после остановки запускает новый 72h проход с
новым ID, **не продолжает** предыдущий. Сон ноутбука, остановка Docker и нехватка
ресурсов нарушают непрерывность; для настоящего soak-теста нужен хост без сна.
`make obs-down` останавливает также оба k6-сервиса.

## Ручные профили через Make

Сначала `make obs-up`, затем:

```sh
make test-load-smoke   # 30s, 10 RPS, около 300 запросов
make test-load-steady  # 5m, 100 RPS, около 30 000 запросов
make test-load-spike   # 3m: низкое плато → ramp → 1m при 200 → ramp → низкое плато

# Эквивалентный общий entrypoint:
make test-load LOAD_PROFILE=spike
```

Команда работает в foreground, печатает k6 summary и возвращает ненулевой
код при нарушении thresholds. Ctrl-C прерывает прогон. Контейнер удаляется
после выхода, результаты в VictoriaMetrics остаются. Ручная нагрузка и фон
**складываются**: для изолированного сравнения сначала `make obs-load-down`.

Для быстрых проверок можно сократить только время ручного профиля, не RPS:
`make test-load LOAD_PROFILE=spike LOAD_TIME_SCALE=0.1` (18 секунд).
Для background уменьшение времени запрещено. Короткие тесты имеют меньше
samples; rate/quantile на графике нужно интерпретировать с учётом окна.

## Смесь и критерии результата

На каждые 100 итераций: 85 GET известного файла, 10 HEAD, 4 ожидаемых 404,
1 ожидаемый 502 через `/upstream-error.txt`. Это детерминированная смесь для
диагностических графиков, **не модель production-пользователей**. Тела GET
проверяются целиком; правильный статус с оборванным/неверным body — ошибка.

k6 принимает ожидаемые 404/502 через per-request response callback, поэтому
`http_req_failed` означает неожиданную ошибку/transport failure, а не любую 5xx.
На серверном графике штатно будет около 1% 502. Сравнение двух кривых это
показывает, не скрывает. Любой admission 503, timeout или неверное тело нарушает
проверку. Readiness/setup запросы исключены из measured RPS и HTTP thresholds.

Thresholds: completed iterations >0, unfinished balance=0, dropped=0,
unexpected responses <0.1%, unexpected HTTP failures <0.1%. У ручных профилей
дополнительно p95<500ms, p99<1s. Это тестовые budgets локального fixture,
**не утверждённые SLO**. Нет `abortOnFail`: фон продолжает давать трафик во время
экспериментов, итоговый код показывает нарушение correctness/delivery thresholds.

## Что смотреть в Grafana

[Load test / k6](http://localhost:3333/d/dumbwaiter-load) использует подход из
`cubic-root · Load test`: план/клиент/сервер, ошибки, фазы запросов и saturation.

- `profile` и `testid` выбирают профиль и отдельный прогон; ID создаётся один раз
  в entrypoint и одинаков для всех VUs. Разные процессы не пишут в одну серию.
- Planned vs achieved RPS: сумма целевого rate и клиентского completion rate
  выбранных прогонов рядом с общим серверным RPS для Host `loadtest.local`.
  Отдельная панель показывает вклад каждого profile/testid.
- p99 клиент/сервер и p95 фаз blocked/connecting/sending/waiting/receiving.
  Клиентский `http_req_duration` = send+wait+receive; connect/blocked туда не входят.
  **Разность двух p99 не равна сетевой latency**, поэтому такого вычитания нет.
- Ошибки: rolling доля неожиданных HTTP результатов k6 рядом с серверными 5xx;
  отдельно cumulative доля неверного status/body с начала прогона.
- Dropped iterations, VUs, свежесть последнего sample, throughput и серверные
  CPU/RSS/in-flight/admission rejections. Есть переход в Runtime / TLS.

У серверных метрик нет testid/profile — они **не фильтруются** выбором отдельного
k6 прогона. Серверный RPS/latency объединяет все нагрузочные прогоны на этом Host,
а runtime — вообще весь процесс. Не добавляем уникальный testid в labels
приложения ради корреляции: это бесконтрольный рост cardinality. Для чистого
сравнения запускай один прогон или выбирай все параллельные прогоны и учитывай
их суммарный RPS.

## Память, доставка и дисковое пространство

k6 отправляет результаты напрямую в VictoriaMetrics `/api/v1/write` каждые
5 секунд; отдельный scrape target для k6 не нужен. Используются **native
histograms** (`K6_FEATURES=native-histograms`), которые VictoriaMetrics хранит
в `vmrange` buckets. Дашборд считает rolling quantiles по buckets, а не усредняет
готовые p99. Для 72h режима выключены Trend thresholds и end-of-test summary:
они потребовали бы хранения миллионов сырых latency samples. Rate/counter
thresholds остаются включёнными. У коротких профилей подробный summary сохранён.

Версия k6 закреплена: её `experimental-prometheus-rw` deprecated в пользу OTLP,
но проверена с этим стеком. Stale markers выключены: k6 2.4 с native histograms
в финальном batch смешивает samples/histograms, а VM 1.156 отвергает такой batch.
Поэтому после завершения серии исчезают по обычной staleness, не мгновенно;
смотри age последнего sample и статус контейнера. Remote write не заменяет
надёжную очередь: при недоступной VM данные могут теряться. Ошибки output
проверяются отдельно от exit code k6 в `obs-load-check`.

72h волна — около **23.76 млн запросов** плюс upstream error logs. Это много
гигабайт сырых access-логов; фактический сжатый объём зависит от данных. Следи
за диском Docker: 7-дневный retention не ограничивает объём. Небольшие fixture
объекты не моделируют большие скачивания/медленных клиентов.

Проверки:

```sh
make obs-check       # JS contract tests, inspect всех профилей; без нагрузки
make obs-load-check  # реальный smoke 30s + укороченные steady/spike, ~80s
make obs-smoke       # все provisioned dashboard queries, включая k6
```

`obs-load-check` проверяет thresholds, смесь статусов, target RPS, доставку
метрик и реальный quantile из native histogram. CI запускает эти же проверки,
но **не** фоновый 72h прогон. Полные 72 часа не подменяются коротким тестом.
