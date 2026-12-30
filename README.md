# dumbwaiter

Минимальный reverse proxy, который раздаёт статические сайты из S3-совместимого хранилища. Рассчитан на Kubernetes: статический бинарник на Go, образ на `scratch` с корневыми сертификатами для HTTPS к S3, конфиг в YAML. Прямые зависимости: aws-sdk-go-v2 для подписи SigV4, quic-go для HTTP/3, yaml, VictoriaMetrics/metrics для метрик и x/net для проверки HTTP-заголовков. Так же запускается на отдельном сервере в Docker Compose или как systemd-сервис.

## Что умеет

- Маршрутизация по `Host`: несколько доменов на один сайт, несколько сайтов на один инстанс, у каждого свой бакет и префикс.
- Только `GET` и `HEAD`. На остальные методы отвечает `405` с заголовком `Allow: GET, HEAD`.
- `/` и `/docs/` отдают `index.html`, `/docs` редиректит на `/docs/`, как nginx и S3 website hosting.
- Своя страница 404 (`not_found`) и SPA-режим: `/users/42` получает корневой `index.html`, а отсутствующий `/app.js` честно получает 404.
- `Range`, `If-None-Match`, `If-Modified-Since` уходят в S3 как есть, поэтому `206` и `304` работают без кэша в прокси.
- `Content-Encoding` объекта не трогается: заранее сжатые `*.gz` с правильными метаданными уходят клиенту сжатыми.
- Если объект залит как `binary/octet-stream`, тип угадывается по расширению.
- Заголовки ответа из конфига, например HSTS или `Cache-Control`. Они перекрывают метаданные объекта.
- Доступ к S3 с подписью SigV4 по статическим ключам или анонимно к публичному бакету, адресация path-style или virtual-hosted.
- Опционально: TLS с выбором сертификата по SNI, HTTP/2 и HTTP/3. Сертификаты перечитываются с диска, обновлённый cert-manager'ом Secret подхватывается без рестарта.
- `/healthz`, `/readyz` и метрики Prometheus на отдельном admin-порту, graceful shutdown под SIGTERM.
- Лимиты одновременно обслуживаемых запросов глобально и на сайт, общий бюджет поиска объекта в S3 и настраиваемая проверка directory index.

## Где терминировать TLS

Есть два режима, выбор зависит от того, что стоит перед прокси.

TLS на Ingress или Gateway. Прокси слушает plain HTTP на `:8080`, сертификаты и HTTP/3 живут на edge. Это самый простой вариант, и если в кластере уже есть Gateway API или Ingress-контроллер, лучше выбрать его. За edge прокси всё равно получит HTTP/1.1, так что HTTP/3 в нём самом здесь бесполезен.

TLS в прокси. Блок `server.https` в конфиге включает TLS на `:8443`, HTTP/2 и, по флагу `http3: true`, HTTP/3 на том же порту по UDP. Прокси публикуется через Service типа `LoadBalancer` с TCP и UDP на 443. Ответы по TCP получают `Alt-Svc`, по нему браузер переходит на HTTP/3.

## Конфиг

Полный справочник с комментариями лежит в [`config.example.yaml`](config.example.yaml). Минимальный конфиг:

```yaml
s3:
  endpoint: https://storage.yandexcloud.net
  region: ru-central1
  access_key_id: ${S3_ACCESS_KEY_ID}
  secret_access_key: ${S3_SECRET_ACCESS_KEY}

sites:
  - hosts: [example.com, www.example.com]
    bucket: example-com
    not_found: 404.html
```

`${VAR}` подставляется из окружения. В комментариях подстановки нет. Незаданная переменная или неизвестное поле останавливают запуск. Для `access_key_id` и `secret_access_key` в `s3` и `sites[].s3` также запрещён пустой результат подстановки.

Проверить конфиг без запуска:

```bash
dumbwaiter -check -config config.yaml
```

Ключевые моменты:

- `path_style: true` нужен для MinIO, Ceph и большинства self-hosted хранилищ. Для AWS оставь `false`.
- Для анонимного доступа к публичному бакету убери `access_key_id` и `secret_access_key`. Два пустых литерала `""` также допустимы. С полной парой ключей прокси подписывает запросы по SigV4.
- У сайта может быть свой блок `s3`. Он заменяет верхний целиком, ничего не наследуется.
- Если у ключа нет права `s3:ListBucket`, S3 отвечает на отсутствующий объект `403 AccessDenied` вместо `404`. Прокси считает это за 404, пишет в лог на уровне `warn` и считает `dumbwaiter_s3_access_denied_masked_total`. Это неоднозначный сигнал: возможны как обычные отсутствующие файлы, так и потеря прав. Если в теле `403` есть другой код, например `SignatureDoesNotMatch`, прокси вернёт `502` и запишет код ошибки в лог. У `HEAD` тела нет, поэтому `403` без кода обрабатывается как отсутствие объекта.
- `server.read_header_timeout` ограничивает только чтение заголовков запроса в HTTP/1, HTTP/2 и HTTP/3. На тело запроса и передачу ответа этот таймаут не распространяется.
- `read_timeout` ограничивает чтение запроса целиком в HTTP/1–2. Тело запроса в S3 не передаётся; HTTP/1 соединения с объявленным телом закрываются после ответа, чтобы не ждать его дочитывания внутри записи. `write_idle_timeout` действует во время записи заголовков, тела и финального flush. После каждой операции deadline снимается, чтобы ожидание следующего фрагмента S3 не расходовало downstream timeout; перед завершающей записью самого HTTP server deadline выставляется снова. Абсолютного write timeout на публичных listener нет: он обрывал бы большие скачивания. У S3 `timeout` ограничивает ожидание заголовков, `read_timeout` — длительность одного блокирующего Read тела; ожидание downstream между чтениями в этот бюджет не входит.
- При ошибке передачи после начала ответа прокси закрывает HTTP/1 соединение или сбрасывает HTTP/2–3 stream. Уже отправленный `200` изменить нельзя; обрыв учитывается отдельно в метрике outcomes и поле `outcome` access log.

### Заголовки ответов

После выбора сайта прокси сохраняет заданные в `sites[].headers` заголовки `Strict-Transport-Security`, `Content-Security-Policy`, `X-Frame-Options` и `Referrer-Policy`, в том числе при отказе по лимиту. Сам прокси эти четыре заголовка не добавляет, если их нет в конфиге.

| Ответ | Что получает клиент |
|---|---|
| Объект, `200`, `206`, `304`, `HEAD` | Настройки сайта имеют приоритет над разрешёнными метаданными S3. `HEAD` и `304` без тела. |
| Редирект каталога `301`, текстовые `404`, `412`, `416` | Политика кэширования сайта сохраняется. Прокси не подставляет тип, кодирование, длину, язык, `Content-Disposition`, валидаторы и диапазоны объекта в собственный ответ. |
| Собственная страница `404` из S3 | Сохраняет метаданные самой страницы, включая длину и кодирование. `ETag`, `Last-Modified`, `Accept-Ranges` и `Content-Range` не передаются ни из S3, ни из настроек сайта. |
| `502`, `503`, `504` | Из настроек сайта берутся только четыре защитных заголовка выше. Всегда `Cache-Control: no-store`, у `503` также `Retry-After: 1`. |
| Неизвестный Host, неподдерживаемый метод, редирект HTTP → HTTPS | Настройки сайта не применяются. Редирект на HTTPS выполняется отдельно от редиректа каталога. |

По умолчанию прокси отдаёт `X-Content-Type-Options: nosniff`. Для объектов, включая свою страницу `404`, и редиректа каталога настройка сайта может его переопределить. Для текстовых ошибок прокси всегда возвращает `nosniff`.

**При обновлении:** раньше `502` мог унаследовать длительный `max-age`. Проверь, что CDN не переопределяет `no-store` своими правилами кэширования ошибок. Если клиентам нужны дополнительные заголовки на `5xx` (например, CORS), настрой их на внешнем прокси.

### Миграция: проверка `sites[].headers`

`-check` и запуск проверяют имена и значения после подстановки переменных окружения. Удали `Content-Length`, `Transfer-Encoding` и `Connection`: сервер выбирает их для конкретного ответа и версии HTTP. Например, вместо `headers: {Content-Length: "1024", Cache-Control: no-cache}` оставь `headers: {Cache-Control: no-cache}`. Размер файла по-прежнему может прийти из S3.

В одном сайте оставь по одному имени без учёта регистра (`Cache-Control` и `cache-control` конфликтуют). Убери недопустимые символы из имён и управляющие символы, включая CR и LF, из значений. Проверь новый бинарник командой `dumbwaiter -check -config /etc/dumbwaiter/config.yaml` с окружением сервиса. При откате используй предыдущий образ или бинарник с проверенным конфигом без конфликтующих заголовков.

### Миграция: пустые переменные S3

**Несовместимое изменение:** раньше две пустые переменные с ключами включали анонимный доступ. Теперь `-check` и запуск завершаются с ошибкой, если хотя бы одно поле с `${VAR}` после подстановки пусто. До обновления выполни `dumbwaiter -check -config /etc/dumbwaiter/config.yaml` **новым бинарником в окружении сервиса**. Проверка не обращается к S3 и не подтверждает права ключей.

- Для подписанного доступа заполни обе переменные в Secret или env-файле.
- Для публичного бакета удали обе ссылки из конфигурации. В Helm задай `access_key_id: null` и `secret_access_key: null` внутри `config.s3` в своём values-файле, чтобы убрать значения чарта. В Compose удали также обе переменные из `environment` сервиса.

Для отката верни предыдущий бинарник или образ с проверенной совместимой конфигурацией. Для закрытого бакета не возвращай пустые ключи.

### Лимиты и поиск объектов

`server.max_in_flight` по умолчанию равен 256, `sites[].max_in_flight` — 64. Лимиты учитывают принятый запрос, включая передачу тела и flush буферов, и действуют совместно для HTTP, HTTPS и HTTP/3. Все доменные алиасы одного сайта используют один лимит. При насыщении прокси сразу отвечает `503`, `Retry-After: 1` и `Cache-Control: no-store`, без обращения в S3 и без очереди. Ноль выбирает default, отрицательные значения запрещены. Эти defaults ограничивают работу процесса, но не являются измеренной production capacity; подобрать их нужно нагрузочным тестом.

`sites[].lookup_timeout` (default `30s`) ограничивает время от первого S3 lookup до выбора ответа: объект, directory index, SPA index или custom 404. Последующие fallback не получают новый бюджет. По истечении возвращается `504` с `Cache-Control: no-store`, текущий запрос S3 отменяется. После выбора ответа таймер выключается: найденный большой файл может передаваться дольше этого времени. Отмена клиентского запроса продолжает отменять upstream и при streaming.

`sites[].directory_redirect: false` отключает дополнительный `HEAD <path>/index.html` после miss на URL без завершающего `/`. Запросы `/` и `/docs/` по-прежнему получают index, SPA и custom 404 сохраняются. По умолчанию проверка включена для совместимости. Например, для отсутствующего `/app.js` и настроенной custom 404 отключение уменьшает число S3-запросов с трёх до двух. При выключенных directory redirect, SPA и custom 404 miss требует одного обращения.

```yaml
server:
  max_in_flight: 256
sites:
  - hosts: [example.com, www.example.com]
    bucket: example-com
    max_in_flight: 64
    lookup_timeout: 30s
    directory_redirect: false
    not_found: 404.html
```

Ответы с отказом в admission не занимают slots. Gauge `dumbwaiter_http_requests_in_flight` учитывает также их обработку и может превышать `max_in_flight`. Количество соединений и отклонённых запросов ограничивать на edge.

Лимиты in-flight не заменяют rate limiting/CDN: быстро завершающиеся misses всё ещё могут создавать много операций S3. Встроенного cache пока нет; содержимое читается из S3 при каждом запросе. При планировании нагрузки учитывать и число S3-операций, и трафик.

### Завершение активных передач

После SIGTERM `/readyz` возвращает `503`, а `/healthz` остаётся доступен в течение `shutdown_delay`. Затем сервер прекращает приём новых соединений и ждёт завершения передач до `shutdown_timeout`. При выходе процесса незавершённая загрузка обрывается, даже если клиент уже получил `200`.

В Helm и Kustomize бюджет по умолчанию составляет 5 + 30 секунд при 40 секундах до принудительной остановки. В обоих примерах Compose и в systemd — 1 + 30 секунд при тех же 40 секундах. При изменении таймаутов оставь запас в `terminationGracePeriodSeconds`, `stop_grace_period` или `TimeoutStopSec` соответственно.

## Kubernetes

Есть Helm-чарт и kustomize-манифесты, режимы у них одинаковые.

### Helm

Чарт лежит в `deploy/helm/dumbwaiter`. Режим выбирается одним флагом: `httpRoute.enabled` для Gateway API, `ingress.enabled` для Ingress, `tls.enabled` для TLS и HTTP/3 в самом прокси. Конфиг прокси задаётся целиком в `config` в том же формате, что `config.example.yaml`. Адреса слушателей и блок `server.https` чарт собирает сам из `containerPorts` и `tls.*`, поэтому порты в конфиге, pod'е и Service не разъедутся. Хосты для `HTTPRoute`, `Ingress` и `Certificate` по умолчанию берутся из `config.sites`.

```bash
kubectl -n web create secret generic dumbwaiter-s3 \
  --from-literal=S3_ACCESS_KEY_ID=... \
  --from-literal=S3_SECRET_ACCESS_KEY=...

helm upgrade --install dumbwaiter deploy/helm/dumbwaiter -n web -f my-values.yaml
```

`my-values.yaml` для TLS на Gateway:

```yaml
config:
  s3:
    endpoint: https://storage.yandexcloud.net
    region: ru-central1
    access_key_id: ${S3_ACCESS_KEY_ID}
    secret_access_key: ${S3_SECRET_ACCESS_KEY}
  sites:
    - hosts: [example.com, www.example.com]
      bucket: example-com
      not_found: 404.html

s3:
  existingSecret: dumbwaiter-s3

httpRoute:
  enabled: true
  parentRefs:
    - name: public
      namespace: gateway-system
```

Для TLS в прокси хватит `tls.enabled: true` и списка `tls.certificates`. Чарт смонтирует Secret'ы в `/etc/tls/<name>`, создаст `Certificate` для cert-manager и публичный Service `dumbwaiter-public` с 80/TCP, 443/TCP и 443/UDP. Helm 4 применяет манифесты через server-side apply и сохраняет обе записи на 443. Helm 3 строит client-side patch, сливает порты по номеру и на апгрейде может потерять одну из них, поэтому с ним включай `tls.service.separateUDP: true`, и UDP уедет в отдельный Service. Тот же флаг выручает, если балансировщик не умеет смешивать TCP и UDP.

Чарт откажется рендериться, если `server.https` задан руками в `config`, или если `tls.redirectToHTTPS` включён вместе с Ingress или Gateway: edge шлёт в прокси plain HTTP, получает 301 на https, и так по кругу. Примеры values для всех режимов лежат в `deploy/helm/dumbwaiter/ci`, их проверяет `make helm-lint`.

NetworkPolicy включена по умолчанию. Пустой `networkPolicy.metricsFrom` закрывает admin-порт для других pod'ов; настрой allowlist перед включением scrape:

```yaml
networkPolicy:
  metricsFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
      podSelector:
        matchLabels:
          app.kubernetes.io/name: vmagent
```

Оба selector в одном элементе применяются одновременно: это pod'ы с указанным label в namespace `monitoring`. Подставь реальные labels scraper. Публичные порты разрешены для всех источников; UDP разрешён только при включённых TLS и HTTP/3. Нужен CNI с поддержкой NetworkPolicy. Другие разрешающие политики складываются с этой — проверь, нет ли отдельного allow-all. `make check-network-policies` сверяет labels Deployment, объединение ingress-правил всех применимых NetworkPolicy и `targetPort` публичных Service в одном рендере Helm или Kustomize. Это не проверка работы CNI. На разрешённом тестовом стенде проверь `/metrics` по Pod IP: scraper из allowlist должен получить `200`, обычный pod — не установить соединение. Убедись, что readiness и liveness probes проходят.

### kustomize

Манифесты лежат в `deploy/kubernetes` в виде kustomize base и трёх overlay:

- `overlays/gateway` добавляет `HTTPRoute` для Gateway API;
- `overlays/ingress` добавляет классический `Ingress` с cert-manager;
- `overlays/tls` включает TLS и HTTP/3 в прокси: `LoadBalancer` на 80/TCP, 443/TCP и 443/UDP, плюс `Certificate` для cert-manager.

Перед применением поправь домены, бакет и endpoint в `config.yaml` нужного overlay, а также имя Gateway, IngressClass или ClusterIssuer.

Ключи к S3 кладутся в Secret, Deployment подхватывает его через `envFrom`:

```bash
kubectl -n web create secret generic dumbwaiter-s3 \
  --from-literal=S3_ACCESS_KEY_ID=... \
  --from-literal=S3_SECRET_ACCESS_KEY=...
```

Режим с TLS на edge:

```bash
kubectl -n web apply -k deploy/kubernetes/overlays/gateway
```

Режим с TLS в прокси, обязательно через server-side apply:

```bash
kubectl -n web apply --server-side -k deploy/kubernetes/overlays/tls
```

Client-side apply сливает порты Service по номеру и теряет одну из двух записей на 443 (TCP или UDP). Server-side apply различает их по паре `port` и `protocol`.

Конфиг монтируется из ConfigMap с хэшем в имени, поэтому любая правка конфига выкатывает новые pod'ы. Горячей перезагрузки конфига нет, и она не нужна.

### Подводные камни режима с TLS

- Смешанные TCP и UDP на одном `LoadBalancer` поддерживаются в Kubernetes с 1.26, но облачный балансировщик тоже должен это уметь. Если не умеет, придётся завести два Service с закреплённым IP. В чарте это `tls.service.separateUDP`, IP закрепляется аннотациями провайдера в `tls.service.annotations`.
- cert-manager нужен с DNS-01. HTTP-01 не сработает: порт 80 балансировщика приходит в прокси, а не в solver cert-manager'а.
- quic-go при старте может предупредить, что не смог увеличить UDP receive buffer. Без привилегий это не лечится изнутри контейнера. Помогает `sysctl net.core.rmem_max=7500000` и `net.core.wmem_max=7500000` на нодах, но и без этого HTTP/3 работает.
- При смене IP клиента (Wi-Fi на LTE) QUIC-соединение может попасть на другой pod и оборваться. Браузер переподключится, но миграция соединений между pod'ами не работает.
- При `http3: true` dumbwaiter теперь применяет `server.read_header_timeout` к каждому потоку HTTP/3. Если ключ не задан, действует лимит 10 с, иначе — указанное в конфиге время. Если заголовки не пришли целиком, сервер сбрасывает только этот поток. Таймауты Caddy и Ingress не меняются.
- `h3_max_incoming_streams` ограничивает число одновременных потоков в одном соединении; расход ресурсов на множество соединений и незавершённые запросы нужно измерять отдельно. QUIC PING не следует считать активностью, продлевающей HTTP/3 application idle timeout.

## Docker Compose

Для одного сервера в `deploy/compose` есть два варианта.

`compose.yaml` ставит перед прокси Caddy. Caddy сам получает сертификаты Let's Encrypt, редиректит HTTP на HTTPS и отдаёт HTTP/2 и HTTP/3, а прокси получает plain HTTP по внутренней сети compose. Это самый простой путь, кроме A-записи на сервер ничего не нужно:

```bash
cd deploy/compose
cp .env.example .env    # S3-ключи, домены для Caddy, тег образа
$EDITOR config.yaml     # сайты и бакеты
docker compose up -d
docker compose logs -f dumbwaiter
```

Домены перечисляются дважды: в `config.yaml` для маршрутизации и в `SITE_DOMAINS` в `.env` для сертификатов. Caddy передаёт `Host` как есть, так что сайты различаются так же, как без него. В access-логе прокси в поле `remote` будет адрес Caddy, а не клиента.

`compose.tls.yaml` обходится без Caddy: прокси сам слушает 80/TCP, 443/TCP и 443/UDP. Для входящего TLS положи сертификат и ключ в `deploy/compose/certs/<имя>/tls.crt` и `tls.key`. Процесс с UID/GID `65532:65532` должен читать конфиг и оба файла. Для ключа достаточно группы `65532` и режима `0640`. Монтируй весь каталог `certs` только для чтения: тогда после замены файлов через `rename` прокси подхватит новую пару без рестарта (по умолчанию в течение минуты). Как получать их certbot'ом, описано в разделе про сертификаты ниже.

```bash
echo 'COMPOSE_FILE=compose.tls.yaml' >> .env
$EDITOR config.tls.yaml
docker compose up -d
```

Конфиг читается один раз при старте, после правки нужен `docker compose restart dumbwaiter`. Admin-порт 9090 опубликован только на `127.0.0.1`, в варианте с Caddy там же HTTP-порт 8080. Метрики с хоста забирает vmagent или Prometheus по `http://127.0.0.1:9090/metrics`. С хоста удобно проверять `curl http://127.0.0.1:9090/readyz` и `curl -sI -H 'Host: example.com' http://127.0.0.1:8080/`. Если на сервере уже стоит nginx, можно поднять только прокси (`docker compose up -d dumbwaiter`) и проксировать на `127.0.0.1:8080`. В образе нет ни shell, ни `curl`, поэтому пробы выполняй снаружи, а логи смотри через `docker compose logs dumbwaiter`. Успешный `/readyz` не проверяет доступ к S3: запроси через прокси известный объект.

Для **исходящего HTTPS к S3** с частным CA добавь в сервис `dumbwaiter` монтирование `./ca.pem:/etc/dumbwaiter/ca.pem:ro` в `volumes` и `SSL_CERT_FILE: /etc/dumbwaiter/ca.pem` в `environment`. В PEM нужны доверенные сертификаты, не закрытый ключ. Если нужны и публичные корни, объедини их с частными в одном файле. Пересоздай контейнер. Для публично доверенного сертификата S3 эти настройки не нужны.

## systemd

Для установки без контейнеров в `deploy/systemd` лежат unit, конфиг, env-файл для ключей и описание системного пользователя. Сервис работает от пользователя `dumbwaiter` в sandbox systemd: файловая система доступна только на чтение, из capabilities оставлен только `CAP_NET_BIND_SERVICE`, чтобы слушать 80 и 443 без root. Конфиг по умолчанию рассчитан на TLS в самом прокси. Если перед ним будет nginx или Caddy на том же хосте, убери `server.https` и `redirect_to_https`, а `server.http.addr` поставь `127.0.0.1:8080`.

Бинарник статический, его можно собрать где угодно:

```bash
GOOS=linux GOARCH=amd64 make build DIST_DIR=dist/linux-amd64
```

Дальше на сервере, из копии репозитория или каталога с этими файлами:

```bash
sudo install -m 0755 dist/linux-amd64/dumbwaiter /usr/local/bin/dumbwaiter
sudo install -m 0644 deploy/systemd/sysusers.conf /etc/sysusers.d/dumbwaiter.conf
sudo systemd-sysusers
sudo install -d -m 0750 -g dumbwaiter /etc/dumbwaiter
sudo install -m 0640 -g dumbwaiter deploy/systemd/config.yaml /etc/dumbwaiter/config.yaml
sudo install -m 0600 deploy/systemd/dumbwaiter.env.example /etc/dumbwaiter/dumbwaiter.env
sudo install -m 0644 deploy/systemd/dumbwaiter.service /etc/systemd/system/dumbwaiter.service
sudo install -m 0644 deploy/host/sysctl.conf /etc/sysctl.d/90-dumbwaiter.conf
sudo sysctl --system

sudoedit /etc/dumbwaiter/dumbwaiter.env   # раскомментировать и заполнить S3-ключи
sudoedit /etc/dumbwaiter/config.yaml      # сайты, бакеты, пути к сертификатам
```

Сертификаты должны появиться до первого запуска, иначе прокси не стартует. Как их получить, описано в следующем разделе. Когда они на месте:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now dumbwaiter
journalctl -u dumbwaiter -f
```

`EnvironmentFile` systemd читает от root до сброса привилегий, поэтому файл с ключами остаётся `0600 root`. Для поставляемого конфига раскомментируй и заполни оба ключа: незаданная или пустая переменная остановит запуск.

## Сертификаты вне Kubernetes

ACME прокси сам не умеет, сертификаты ему приносит certbot. Хук `deploy/host/certbot-deploy-hook.sh` после каждого выпуска копирует `fullchain.pem` и `privkey.pem` туда, откуда их читает прокси, и выставляет группу. Копировать приходится потому, что certbot держит ключи доступными только root. Прокси перечитывает файлы раз в `reload_interval`, так что продление обходится без рестарта.

```bash
sudo install -m 0755 deploy/host/certbot-deploy-hook.sh /etc/letsencrypt/renewal-hooks/deploy/dumbwaiter
sudo certbot certonly --standalone -d example.com -d www.example.com
```

По умолчанию хук пишет в `/etc/dumbwaiter/tls/<имя>/` с группой `dumbwaiter`, как ждёт конфиг для systemd. Для compose поправь в установленном хуке `TLS_DIR` на абсолютный путь к `deploy/compose/certs` и `TLS_GROUP` на `65532`. Имя каталога совпадает с именем сертификата в certbot, обычно это первый домен.

Первый выпуск через `--standalone` проходит, пока прокси не запущен и порт 80 свободен. При продлении порт 80 уже занят прокси, а раздавать файлы челленджа с диска он не умеет, так что HTTP-01 не пройдёт. Надёжный выход: DNS-01 через плагин certbot для своего DNS-провайдера, тогда прокси в выпуске вообще не участвует, как и с cert-manager в Kubernetes. Выход попроще: останавливать прокси на время продления. Это пара секунд простоя раз в два месяца, certbot вызывает pre- и post-хуки, только когда сертификат действительно продлевается:

```bash
printf '#!/bin/sh\nsystemctl stop dumbwaiter\n' | sudo tee /etc/letsencrypt/renewal-hooks/pre/dumbwaiter
printf '#!/bin/sh\nsystemctl start dumbwaiter\n' | sudo tee /etc/letsencrypt/renewal-hooks/post/dumbwaiter
sudo chmod 0755 /etc/letsencrypt/renewal-hooks/pre/dumbwaiter /etc/letsencrypt/renewal-hooks/post/dumbwaiter
sudo certbot renew --dry-run
```

Для compose в хуках вместо `systemctl` нужен `docker compose -f /путь/к/compose.tls.yaml stop dumbwaiter` и `start dumbwaiter`. Если всё это не хочется настраивать, бери вариант compose с Caddy.

quic-go и в прокси, и в Caddy хочет UDP-буферы около 7 МБ и без них предупреждает при старте. На сервере это лечится `deploy/host/sysctl.conf` в `/etc/sysctl.d/`, изнутри контейнера эти параметры не поднять.

## Локальный мониторинг

Готовый dev-стек **VictoriaMetrics + Grafana + VictoriaLogs** с vmagent, Vector,
vmalert и blackbox-проверкой известного объекта:

```sh
make obs-up     # собирает текущее приложение; внешний S3 и секреты не нужны
make obs-smoke  # проверяет метрики, логи, синтетику и запросы дашбордов
make obs-down   # останавливает, сохраняя историю в volumes
```

Grafana: **http://localhost:3333**, `admin` / `admin`. Шесть provisioned дашбордов:
Overview/RED, S3, Runtime/TLS, Logs, Monitoring health, **Load test / k6**. Все опубликованные порты
привязаны к loopback. Это отдельный стенд, production Compose не меняется.
Vector получает Docker socket: mount `:ro` **не** делает Docker API read-only,
поэтому конфигурация предназначена только для доверенной локальной машины.

[Запуск, проверки, порты и ограничения](deploy/monitoring/README.md) ·
[Аудит метрик и пробелы для SLO](deploy/monitoring/metrics-audit.md).
`make obs-check` валидирует конфиги, generated JSON и unit-тесты алертов;
`make obs-dashboards` обновляет JSON после изменения генератора.

Нагрузка в контейнерах k6, с результатами в VictoriaMetrics/Grafana:

```sh
make obs-load-up       # opt-in фон на 72h, часовые волны 10–200 RPS
make obs-load-down     # остановить только фон
make test-load-smoke   # 30s × 10 RPS (после obs-up)
make test-load-steady  # 5m × 100 RPS
make test-load-spike   # 3m, подъём до 200 RPS и восстановление
make obs-load-check    # короткие E2E проверки профилей и remote write
```

В смеси специально есть ожидаемые 404/502; фон и ручные прогоны складываются.
Дашборд сравнивает план/клиент/сервер, latency, фазы ожидания и saturation.
72h — около 24 млн запросов: учитывай место под access logs и не усыпляй хост.
[Профили, thresholds и ограничения сравнения](deploy/monitoring/README.md#нагрузка-k6-фоновая-и-ручная).

## Метрики

`GET /metrics` на admin-порту отдаёт метрики в текстовом формате Prometheus, его же читают VictoriaMetrics и vmagent. Гистограммы классические, с бакетами `le`, так что `histogram_quantile` работает и в PromQL, и в MetricsQL. Без явной настройки admin слушает `127.0.0.1:9090`; systemd использует тот же bind. Container-конфиги явно задают `:9090`: Compose публикует этот порт только на loopback хоста, Kubernetes защищает его NetworkPolicy. Короткие admin-ответы имеют абсолютный write timeout, равный `server.write_idle_timeout`.

Аутентификации на admin-порту нет: `/metrics` называет домены и бакеты из конфига. В Helm policy включена по умолчанию и разрешает admin только источникам из `metricsFrom`; пустой список не разрешает никого. В Kustomize base разрешён namespace `monitoring`. Пробы kubelet с ноды pod'а сохраняют доступ. При отключённой или не поддерживаемой CNI политике admin остаётся доступен по Pod IP.

При обновлении существующей установки: добавь `metricsFrom` с selectors scraper в Helm values. Если запускаешь собственный container-конфиг, явно задай `server.admin.addr: ":9090"` и сетевые ограничения — прежний неявный bind на все интерфейсы заменён loopback. Поставляемые Compose/Kubernetes конфиги уже учитывают это изменение.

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

В Helm сбор включается одним из флагов:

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

Несколько запросов для начала:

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

## Интеграция с S3

`make test-integration-s3` требует локальный Docker, Bash, curl и OpenSSL. Отдельный job `S3 compatibility (RustFS)` запускает ту же проверку. Обычным Go-тестам Docker не нужен. Скрипт запускает RustFS 1.1.0 по digest на случайном loopback-порту, создаёт два бакета и удаляет контейнер с данными при выходе. Подготовка идёт от отдельной учётной записи через встроенный `rc`. Каждому сайту выдаётся только `s3:GetObject` для `public/*` своего бакета. Профиль AWS не используется.

В режиме `path_style: true` тест проверяет SigV4, изоляцию сайтов, ключ с пробелом и Unicode, `Range`, `ETag` и `304`. Для обоих случаев — отсутствующего объекта и запрета чтения — без `s3:ListBucket` наблюдается такая разница:

| Метод | RustFS 1.1.0 | Публичный ответ |
| --- | --- | --- |
| GET | 403, с телом | 404, `not found` |
| HEAD | 403, без тела | 404, без тела |

Это результат конкретного стенда, не гарантия для AWS S3 или других политик IAM. Хранилище может вернуть `404` для отсутствующего ключа. Неверную подпись RustFS также отклоняет с `403`; прокси не маскирует явную ошибку подписи в XML под отсутствие объекта.

## Fuzz-тесты

Начальный набор примеров выполняется в `go test ./...`. Для расширенной проверки запускай каждую цель отдельно, вне быстрого PR job:

```bash
go test ./internal/config  -run '^$' -fuzz '^FuzzNormalizeHost$' -fuzztime=30s
go test ./internal/config  -run '^$' -fuzz '^FuzzParseConfig$'   -fuzztime=30s
go test ./internal/proxy   -run '^$' -fuzz '^FuzzSitePath$'      -fuzztime=30s
go test ./internal/s3      -run '^$' -fuzz '^FuzzObjectURL$'     -fuzztime=30s
go test ./internal/metrics -run '^$' -fuzz '^FuzzSeriesLabel$'   -fuzztime=30s
```

Цели не запускают сервис и не обращаются к S3. Для YAML разрешена только синтетическая переменная `DUMBWAITER_FUZZ_BUCKET`. Перед добавлением регрессии из `testdata/fuzz` в Git проверь, что пример не содержит чувствительных данных.

## Покрытие кода бинарника

```bash
make test-race GOTEST_FLAGS= && make check-coverage
go tool cover -func=cover.out
```

`go list -deps ./cmd/dumbwaiter` определяет пакеты основного модуля, включая `main`. `-coverpkg` учитывает обращения к ним из всех Go-тестов `./...`, в том числе к пакетам без собственных тестов. В знаменатель не входят сторонние модули и тестовые помощники. Код отдельных процессов, запущенных CLI-тестами, в профиль не попадает.

В CI обязательный порог **85%** действует в `Test (ubuntu-latest, Go stable)` после успешных тестов. `make check-coverage` требует Python 3 и читает готовый профиль. Повторяющиеся блоки разных тестовых пакетов учитываются один раз: достаточно, чтобы блок выполнился хотя бы в одном пакете. Сравнение идёт по числу инструкций без округления: 17 из 20 проходят, 8499 из 10000 — нет, хотя `go tool cover` покажет 85,0%. Пустой, отсутствующий или повреждённый профиль не проходит проверку.

При отказе смотри сводку job и артефакт `coverage`. Скачанный профиль можно проверить командой `make check-coverage COVERPROFILE=/путь/к/cover.out`. Проверка не заменяет `make check-security`.

На `3cd870d` прежняя методика дала 79,2%, новая — 86,8% (652 из 751). После слияния #27 на `96e5ba3` результат на Linux/arm64 с Go 1.27.5 составил 714 из 798 (89,47%). При пересмотре порога повтори замеры на актуальном `main` в Linux и обоснуй изменение `THRESHOLD` в `scripts/coverage_gate.py` отдельным PR с обновлёнными граничными тестами и документацией. Не исключай пакеты бинарника ради прохождения CI.

## Сборка

`make` без аргументов показывает все цели. Основные:

```bash
make build          # бинарник в ./dist
make ci             # golangci-lint + тесты с -race, перед push
make check-security # обязательные сценарии без проверки покрытия (Python 3, Helm, kubectl)
make ci-full        # плюс gofmt, go mod tidy, govulncheck, проверка всех конфигов, рендер overlay-ев, helm-lint и compose-config
make helm-lint      # helm lint чарта и dumbwaiter -check для конфига, который он рендерит
make compose-config # docker compose config для обоих вариантов
make docker-build   # образ ghcr.io/jtprogru/dumbwaiter:<git describe без v>
make set-version VERSION=1.2.0  # версия в чарте, kustomize base и compose перед релизом
make diff deploy OVERLAY=tls NAMESPACE=web
```

golangci-lint и govulncheck ставятся в `./bin` запиненных версий при первом вызове. Makefile совместим с GNU Make 3.81, который идёт в macOS.

Версия везде одна и без `v`: бинарник (`-version`, метрика `dumbwaiter_build_info`), образ, версия и `appVersion` чарта, архивы и заголовок релиза. Букву `v` несёт только git-тег `v1.2.0`, этого требуют Go-модули. Чарту `v` запрещает и сам Helm: такая версия не проходит SemVer2, и без явного `--version` Helm её не находит.

Сборочный образ `golang:1.27` закреплён по digest, его обновляет Dependabot. В финальный `scratch` из него попадают только `/dumbwaiter` и `/etc/ssl/certs/ca-certificates.crt`. Новый набор CA попадёт в контейнер после обновления digest и пересборки dumbwaiter. Процесс работает от `65532:65532` без `/etc/passwd` и `/etc/group`. В образе нет `/tmp` и базы часовых поясов, а `/etc/resolv.conf` и `/etc/hosts` предоставляет контейнерный рантайм. Порты: 8080 (HTTP), 8443/TCP и 8443/UDP (HTTPS и HTTP/3), 9090 (admin).

В CI на обеих архитектурах `bash scripts/test-image.sh` проверяет уже собранный образ (`IMAGE` и `VERSION`), включая отказ при недоверенном CA и чтение объекта из локального RustFS по HTTPS с `SSL_CERT_FILE`.

## Релизы

[История изменений и инструкции по обновлению](CHANGELOG.md) по версиям, начиная с `0.1.0`.

Релиз собирает `.github/workflows/release.yaml` по тегу `vX.Y.Z` на коммите из `main`. Перед тегом `make set-version VERSION=X.Y.Z` выставляет версию в файлах репозитория, иначе workflow выдаст предупреждение (артефакты всё равно получат версию из тега). Сначала прогоняется весь CI, затем публикуются архивы с бинарниками для linux и darwin, образ `ghcr.io/jtprogru/dumbwaiter:X.Y.Z` для amd64 и arm64 и чарт `oci://ghcr.io/jtprogru/charts/dumbwaiter` версии `X.Y.Z`. Release notes берутся из сообщения аннотированного тега, без него GoReleaser соберёт их из коммитов. Релиз вручную создавать не нужно, его делает workflow.

У каждого артефакта есть подписанная attestation, образ и чарт дополнительно подписаны cosign. Команды проверки есть в описании каждого релиза.

## Чего нет и не планируется

Кэша в прокси нет: S3 и браузерный кэш с `ETag` справляются, а для серьёзной нагрузки перед прокси лучше поставить CDN. Трейсинга нет, есть метрики и access-лог в JSON (`log.access: false` его выключает, метрики продолжают считаться). Wildcard-домены не поддерживаются.
