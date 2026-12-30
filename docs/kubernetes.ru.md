# Kubernetes: Helm и Kustomize

[English](kubernetes.md) · Русский

[Документация](README.ru.md) · [Helm](#helm) · [Kustomize](#kustomize) · [Сертификаты S3](#доверенные-ca-для-s3) · [Проверка изоляции admin-порта](cni.ru.md)

Оба варианта поддерживают Gateway API, Ingress и TLS в самом прокси. Команды ниже предполагают, что namespace `web` уже создан. До применения манифестов проверь `kubectl config current-context`.

## Где терминировать TLS

Есть два режима, выбор зависит от того, что стоит перед прокси.

TLS на Ingress или Gateway. Прокси слушает plain HTTP на `:8080`, сертификаты и HTTP/3 живут на edge. Это самый простой вариант, и если в кластере уже есть Gateway API или Ingress-контроллер, лучше выбрать его. За edge прокси всё равно получит HTTP/1.1, так что HTTP/3 в нём самом здесь бесполезен.

TLS в прокси. Блок `server.https` в конфиге включает TLS на `:8443`, HTTP/2 и, по флагу `http3: true`, HTTP/3 на том же порту по UDP. Прокси публикуется через Service типа `LoadBalancer` с TCP и UDP на 443. Ответы по TCP получают `Alt-Svc`, по нему браузер переходит на HTTP/3.

## Helm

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

### Доступ к метрикам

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

Селекторы в одном элементе работают как **И**: доступ получают только Pod с меткой `app.kubernetes.io/name=vmagent` в namespace `monitoring`. Подставь фактические метки сборщика. Публичные порты доступны всем; UDP разрешён только при включённых TLS и HTTP/3.

Правила разных NetworkPolicy складываются. Проверь, нет ли другой политики, разрешающей доступ всем. `make check-network-policies` сверяет метки Deployment, объединение правил ingress и `targetPort` публичных Service в рендере Helm или Kustomize. Чтобы подтвердить, что CNI применяет правила, [проверь соединения между Pod](cni.ru.md). Затем [настрой сбор метрик](metrics.ru.md#сбор-в-kubernetes).

## Kustomize

В отличие от Helm, базовая NetworkPolicy разрешает доступ к admin-порту **всем Pod в namespace `monitoring`**. Убедись, что это соответствует твоей модели доступа.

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

Вместо прямого вызова `kubectl` можно сначала посмотреть изменения через `make diff OVERLAY=tls NAMESPACE=web`, а затем применить их через `make deploy OVERLAY=tls NAMESPACE=web`.

Конфиг монтируется из ConfigMap с хешем в имени, поэтому при изменении конфига Kubernetes заменяет Pod. Прокси читает конфиг только при запуске.

## Доверенные CA для S3

Если сертификат хранилища выдал частный центр сертификации (CA), смонтируй сертификаты CA при запуске. Пересобирать образ не нужно. Настройка влияет на исходящие HTTPS-соединения со **всеми** хранилищами S3, а не на сертификаты, которые прокси отдаёт клиентам. В `ca.pem` положи только доверенные сертификаты CA в формате PEM, без закрытых ключей. Создай или обнови ConfigMap в том же namespace, где работает dumbwaiter:

```bash
kubectl -n web create configmap dumbwaiter-ca --from-file=ca.pem \
  --dry-run=client -o yaml | kubectl apply -f -
```

**Helm:** добавь эти записи в `my-values.yaml` и выполни команду `helm upgrade` из раздела выше:

```yaml
extraEnv:
  - name: SSL_CERT_FILE
    value: /etc/custom-ca/ca.pem
extraVolumes:
  - name: custom-ca
    configMap:
      name: dumbwaiter-ca
extraVolumeMounts:
  - name: custom-ca
    mountPath: /etc/custom-ca
    readOnly: true
```

**Kustomize:** добавь патч в список `patches` в `kustomization.yaml` выбранного overlay. Сохрани существующие патчи и повторно примени overlay:

```yaml
patches:
  - patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: dumbwaiter
      spec:
        template:
          spec:
            containers:
              - name: dumbwaiter
                env:
                  - name: SSL_CERT_FILE
                    value: /etc/custom-ca/ca.pem
                volumeMounts:
                  - name: custom-ca
                    mountPath: /etc/custom-ca
                    readOnly: true
            volumes:
              - name: custom-ca
                configMap:
                  name: dumbwaiter-ca
```

**Чтобы заменить встроенный набор CA**, а не дополнить его, включи в `ca.pem` все нужные корневые сертификаты, в том числе публичные. В любом из примеров убери `SSL_CERT_FILE` и для тома `custom-ca` укажи `mountPath: /etc/ssl/certs/ca-certificates.crt` и `subPath: ca.pem`. Одной переменной `SSL_CERT_FILE` недостаточно, чтобы доверять только указанному файлу: в этом образе Go также читает `/etc/ssl/certs`.

Обновление внешнего ConfigMap само по себе не перезапускает Pod. После ротации CA выполни `kubectl -n web rollout restart deployment/dumbwaiter` и дождись завершения `kubectl -n web rollout status deployment/dumbwaiter` (при необходимости подставь имя своего Deployment). Запроси через прокси по одному известному объекту из каждого хранилища. `/readyz` к S3 не обращается.

## Ограничения TLS и HTTP/3

- Смешанные TCP и UDP на одном `LoadBalancer` поддерживаются в Kubernetes с 1.26, но облачный балансировщик тоже должен это уметь. Если не умеет, придётся завести два Service с закреплённым IP. В чарте это `tls.service.separateUDP`, IP закрепляется аннотациями провайдера в `tls.service.annotations`.
- cert-manager нужен с DNS-01. HTTP-01 не сработает: порт 80 балансировщика приходит в прокси, а не в solver cert-manager'а.
- quic-go при старте может предупредить, что не смог увеличить UDP receive buffer. Без привилегий это не лечится изнутри контейнера. Помогает `sysctl net.core.rmem_max=7500000` и `net.core.wmem_max=7500000` на нодах, но и без этого HTTP/3 работает.
- При смене IP клиента (Wi-Fi на LTE) QUIC-соединение может попасть на другой pod и оборваться. Браузер переподключится, но миграция соединений между pod'ами не работает.
- При `http3: true` dumbwaiter теперь применяет `server.read_header_timeout` к каждому потоку HTTP/3. Если ключ не задан, действует лимит 10 с, иначе — указанное в конфиге время. Если заголовки не пришли целиком, сервер сбрасывает только этот поток. Таймауты Caddy и Ingress не меняются.
- `h3_max_incoming_streams` ограничивает число одновременных потоков в одном соединении; расход ресурсов на множество соединений и незавершённые запросы нужно измерять отдельно. QUIC PING не следует считать активностью, продлевающей HTTP/3 application idle timeout.
