# Сборка, тесты и релизы

[Документация](README.md)

Запускай команды из корня репозитория. Для сборки нужны Go 1.26 или новее и GNU Make. Для обычных Go-тестов Docker не нужен.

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
```

При первом вызове Make устанавливает закреплённые версии golangci-lint и govulncheck в `./bin`. Makefile совместим с GNU Make 3.81 из macOS.

В приложении используются AWS SDK for Go v2 для подписи SigV4, quic-go для HTTP/3, YAML для конфигурации, VictoriaMetrics/metrics для метрик и x/net для проверки HTTP-заголовков.

Версия везде одна и без `v`: бинарник (`-version`, метрика `dumbwaiter_build_info`), образ, версия и `appVersion` чарта, архивы и заголовок релиза. Букву `v` несёт только git-тег `v1.2.0`, этого требуют Go-модули. Чарту `v` запрещает и сам Helm: такая версия не проходит SemVer2, и без явного `--version` Helm её не находит.

Сборочный образ `golang:1.27` закреплён по digest, его обновляет Dependabot. В финальный `scratch` из него попадают только `/dumbwaiter` и `/etc/ssl/certs/ca-certificates.crt`. Новый набор CA попадёт в контейнер после обновления digest и пересборки dumbwaiter. Процесс работает от `65532:65532` без `/etc/passwd` и `/etc/group`. В образе нет `/tmp` и базы часовых поясов, а `/etc/resolv.conf` и `/etc/hosts` предоставляет контейнерный рантайм. Порты: 8080 (HTTP), 8443/TCP и 8443/UDP (HTTPS и HTTP/3), 9090 (admin).

В CI на обеих архитектурах `bash scripts/test-image.sh` проверяет уже собранный образ (`IMAGE` и `VERSION`), включая отказ при недоверенном CA и чтение объекта из локального RustFS по HTTPS с `SSL_CERT_FILE`.

## Интеграционные проверки

- [NetworkPolicy](cni.md): `make check-network-policies` проверяет рендер, `make test-integration-cni` создаёт одноразовый kind с Cilium.
- [Мониторинг](monitoring.md): `make obs-check`, `make obs-up`, `make obs-smoke`, `make obs-down`.
- [Нагрузка](load-testing.md): `make obs-load-check` на запущенном стенде.
- [Обязательные сценарии безопасности](../SECURITY.md#security-contracts): `make check-security`.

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

## Релизы

[История изменений и инструкции по обновлению](../CHANGELOG.md) по версиям, начиная с `0.1.0`.

Релиз собирает `.github/workflows/release.yaml` по тегу `vX.Y.Z` на коммите из `main`. Перед тегом `make set-version VERSION=X.Y.Z` выставляет версию в файлах репозитория, иначе workflow выдаст предупреждение (артефакты всё равно получат версию из тега). Сначала проходят проверки CI для тега (без отдельного теста kind), затем публикуются архивы с бинарниками для linux и darwin, образ `ghcr.io/jtprogru/dumbwaiter:X.Y.Z` для amd64 и arm64 и чарт `oci://ghcr.io/jtprogru/charts/dumbwaiter` версии `X.Y.Z`. Release notes берутся из сообщения аннотированного тега, без него GoReleaser соберёт их из коммитов. Релиз вручную создавать не нужно, его делает workflow.

У каждого артефакта есть подписанная attestation, образ и чарт дополнительно подписаны cosign. Команды проверки есть в описании каждого релиза.
