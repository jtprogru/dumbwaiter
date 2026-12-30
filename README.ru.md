# dumbwaiter

[English](README.md) · Русский

**dumbwaiter** раздаёт статические сайты из S3-совместимого хранилища. По заголовку `Host` прокси выбирает сайт, бакет и префикс. Один процесс может обслуживать несколько доменов, в том числе из разных хранилищ.

- Поддерживает `GET` и `HEAD`, диапазоны байтов, условные запросы и сжатые объекты.
- Отдаёт `index.html` для каталогов, поддерживает SPA и собственные страницы `404`.
- Читает публичные бакеты анонимно, а для закрытых подписывает запросы по SigV4.
- Работает за Ingress, Gateway или Caddy либо сам обслуживает TLS, HTTP/2 и HTTP/3.

## Быстрый старт

Скачай и распакуй [релиз](https://github.com/jtprogru/dumbwaiter/releases) или собери бинарник из исходников: `make build && cd dist` (Go 1.26+, GNU Make).

Рядом с бинарником создай `config.yaml`. В примере `localhost` обслуживается из публичного бакета. Укажи свой endpoint, регион и бакет с файлом `index.html` в корне. Для закрытого бакета см. [настройку ключей S3](docs/configuration.ru.md#минимальный-конфиг).

```yaml
server:
  http: {addr: "127.0.0.1:8080"}
s3:
  endpoint: https://storage.yandexcloud.net
  region: ru-central1
sites:
  - hosts: [localhost]
    bucket: example-com
```

```sh
./dumbwaiter -check -config config.yaml
./dumbwaiter -config config.yaml
```

В другом терминале проверь готовность процесса и чтение объекта:

```sh
curl -fsS http://127.0.0.1:9090/readyz
curl -fsS -H 'Host: localhost' http://127.0.0.1:8080/
```

`-check` и `/readyz` не проверяют доступ к S3. Второй запрос должен вернуть содержимое `index.html`. На admin-порту `9090` нет аутентификации. Не открывай его в Интернет.

## [Документация](docs/README.ru.md)

- [Настройка сайтов, S3 и лимитов](docs/configuration.ru.md) · [Все параметры YAML](config.example.yaml) (комментарии на английском)
- [Kubernetes: Helm и Kustomize](docs/kubernetes.ru.md) · [Проверка изоляции admin-порта](docs/cni.ru.md)
- [Docker Compose, systemd и сертификаты](docs/host.ru.md)
- [Метрики](docs/metrics.ru.md) · [Локальный стенд без S3](docs/monitoring.ru.md) · [Нагрузка k6](docs/load-testing.ru.md)
- [Сборка, тесты и релизы](docs/development.ru.md) · [История изменений](CHANGELOG.ru.md) · [Безопасность](SECURITY.ru.md) · [Лицензия](LICENSE)
