# Установка на отдельный сервер

[English](host.md) · Русский

[Документация](README.ru.md)

Выбери [Docker Compose](#docker-compose) для запуска в контейнерах или [systemd](#systemd) для установки бинарника. Если TLS завершает сам dumbwaiter, до первого запуска [подготовь сертификаты](#сертификаты-вне-kubernetes).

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

### Доверенные CA для S3

Для исходящих HTTPS-соединений с S3 можно изменить набор доверенных CA без пересборки образа. Положи `ca.pem` рядом с файлом Compose и дай `65532:65532` доступ на чтение. В файле должны быть только доверенные сертификаты CA, без закрытых ключей. Выбери один вариант для сервиса `dumbwaiter`:

- **Добавить частный CA:** добавь `./ca.pem:/etc/dumbwaiter/ca.pem:ro` в `volumes` и `SSL_CERT_FILE: /etc/dumbwaiter/ca.pem` в `environment`. Go также читает `/etc/ssl/certs`, поэтому в этом образе встроенные корневые сертификаты остаются доверенными.
- **Заменить встроенный набор CA:** вместо этого добавь `./ca.pem:/etc/ssl/certs/ca-certificates.crt:ro` в `volumes` без `SSL_CERT_FILE`. Включи в `ca.pem` все нужные корневые сертификаты, в том числе публичные.

После изменения монтирования или ротации CA выполни `docker compose up -d --force-recreate dumbwaiter` и запроси через прокси по одному известному объекту из каждого хранилища. Для Kubernetes см. [Helm и Kustomize](kubernetes.ru.md#доверенные-ca-для-s3).

## systemd

Для установки без контейнеров в `deploy/systemd` лежат unit, конфиг, env-файл для ключей и описание системного пользователя. Сервис работает от пользователя `dumbwaiter` в sandbox systemd: файловая система доступна только на чтение, из capabilities оставлен только `CAP_NET_BIND_SERVICE`, чтобы слушать 80 и 443 без root. Конфиг по умолчанию рассчитан на TLS в самом прокси. Если перед ним будет nginx или Caddy на том же хосте, убери `server.https` и `redirect_to_https`, а `server.http.addr` поставь `127.0.0.1:8080`.

Бинарник статический, его можно собрать где угодно:

```bash
GOOS=linux GOARCH=amd64 make build DIST_DIR=dist/linux-amd64
```

На сервере выполни команды из корня репозитория. Если используешь распакованный [релиз](https://github.com/jtprogru/dumbwaiter/releases), в первой команде замени `dist/linux-amd64/dumbwaiter` на `./dumbwaiter`.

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
