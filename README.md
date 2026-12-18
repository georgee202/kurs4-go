# Курсовая работа. Вариант № 4

Учебный API-шлюз на Go для демонстрации маршрутизации, JWT-аутентификации, балансировки нагрузки, ограничения частоты запросов и мониторинга микросервисов.

## 1. Архитектура

```mermaid
flowchart LR
    C[HTTP / gRPC-клиент] --> G[Go API Gateway]
    G --> A[Backend A]
    G --> B[Backend B]
    G --> H[gRPC Health Service]
    G --> M[Prometheus metrics]
```

Шлюз проверяет подпись JWT, время действия, издателя и получателя токена. Запросы к REST-сервисам распределяются между репликами по алгоритму round robin. Ограничение запросов реализовано потокобезопасным алгоритмом token bucket для каждого пользователя. Маршрут gRPC использует HTTP/2 и поддерживает передачу потоковых ответов. Метрики выдаются на отдельном порту.

## 2. Запуск на Windows без Docker

В PowerShell откройте папку проекта. Если в папке есть собранный `gateway.exe`, выполните:

```powershell
.\gateway.exe demo
```

Программа поднимет два HTTP-бэкенда и gRPC-бэкенд на локальных портах. Шлюз будет доступен по адресу `http://127.0.0.1:8085`, метрики — `http://127.0.0.1:9090/metrics`. В первом терминале появится JWT для учебного пользователя `student` (30 минут). Оставьте этот терминал открытым.

Для запуска из исходного кода необходим Go 1.26 или новее. Команды для сборки:

```powershell
go mod download
go test -v ./...
go vet ./...
go build -o gateway.exe ./cmd/gateway
.\gateway.exe demo
```

На этом ноутбуке для проверки проекта распакована переносная копия Go SDK в папку `work/kurs4-toolchain` на диске D. Если команда `go` ещё не добавлена в PATH, можно использовать эту копию из папки проекта:

```powershell
$sdk = (Resolve-Path '..\..\work\kurs4-toolchain').Path
$env:GOCACHE = Join-Path $sdk 'cache'
$env:GOMODCACHE = Join-Path $sdk 'modules'
$env:GOPATH = Join-Path $sdk 'gopath'
& (Join-Path $sdk 'go\bin\go.exe') test -v ./...
```

## 3. Проверка функциональности

Откройте второй PowerShell в папке проекта. Введите токен из первого терминала.

```powershell
$token = Read-Host 'Вставьте JWT из первого терминала'
$url = 'http://127.0.0.1:8085'
```

### Проверка доступности и аутентификации

```powershell
curl.exe -i "$url/healthz"
curl.exe -i "$url/api/orders/"
curl.exe -i -H "Authorization: Bearer $token" "$url/api/orders/"
```

Ожидаемые коды HTTP — 200, 401 и 200 соответственно. На скриншоте можно скрыть значение токена.

### Балансировка и маршрутизация

```powershell
1..4 | ForEach-Object {
    curl.exe -s -H "Authorization: Bearer $token" "$url/api/orders/"
}
curl.exe -s -H "Authorization: Bearer $token" "$url/api/products/"
```

В JSON чередуются `instance: backend-a` и `instance: backend-b`. Поле `service` показывает целевой сервис, `subject` — аутентифицированного пользователя.

### gRPC через HTTP/2

```powershell
$env:GATEWAY_TOKEN = $token
.\gateway.exe grpc-check
```

Ожидается `gRPC health: SERVING`. В локальном стенде используется HTTP/2 без TLS (h2c). В режиме `serve` можно задать сертификат и ключ через переменные `TLS_CERT` и `TLS_KEY` для TLS.

### Ограничение частоты запросов

```powershell
Start-Sleep -Seconds 3
curl.exe --parallel --parallel-max 30 -s -o NUL -w "HTTP %{http_code}\n" -H "Authorization: Bearer $token" "$url/api/orders/?n=[1-30]"
```

При превышении лимита 5 запросов в секунду с начальным запасом в 10 запросов появятся ответы `429 Too Many Requests`.

### Метрики

```powershell
curl.exe -s 'http://127.0.0.1:9090/metrics' |
    Select-String 'gateway_requests_total|gateway_request_duration_seconds_count|gateway_in_flight_requests'
```

Метрики содержат количество запросов по маршрутам и HTTP-кодам, распределение задержек, число выполняющихся запросов. В gRPC HTTP-код описывает транспорт, а результат RPC проверяется gRPC-клиентом.

Для остановки стенда нажмите Ctrl+C в первом терминале.

## 4. Docker Compose

Запустите Docker Desktop, затем в этой папке откройте PowerShell:

```powershell
$env:GATEWAY_JWT_SECRET = [Guid]::NewGuid().ToString('N') + [Guid]::NewGuid().ToString('N')
docker compose build gateway
docker compose up -d
docker compose ps
$token = (docker compose exec -T gateway /gateway token student).Trim()
curl.exe -s -H "Authorization: Bearer $token" 'http://127.0.0.1:8085/api/orders/'
```

Контейнеры работают с непривилегированным пользователем, файловой системой только для чтения и отключенными Linux capabilities. Порты бэкендов доступны только внутри сети Compose. Для остановки используйте `docker compose down`.

## 5. Интеграции DevSecOps

| Параметр варианта | Состояние |
|---|---|
| M1. API-шлюз на Go | Исходный код, REST, gRPC, JWT, балансировка, rate limiting, метрики, тесты. |
| M2. Serverless | Следующий этап — адаптация HTTP-маршрутов к AWS Lambda + API Gateway, роли IAM, секреты и журналирование. Для полноценной потоковой gRPC-связи используется отдельный HTTP/2 стенд. |
| M3. GitHub CodeQL | Конфигурация `.github/workflows/codeql.yml` подготовлена. |
| M4. Dependabot и OWASP Dependency-Check | Подготовлены конфигурация Dependabot и ручной GitHub Actions workflow `.github/workflows/dependency-check.yml`, формирующий HTML, JSON, SARIF и GitLab-отчёты. |
| M5. Docker Scout | Dockerfile подготовлен. После сборки образа выполнить `docker scout cves kurs4-gateway:local`. |
| M6. Trivy IaC | Проверка конфигурации инфраструктуры после подготовки IaC-манифестов. |
| M7. Falco + Falcosidekick | Следующий этап — развёртывание в учебном Kubernetes и проверка событий безопасности. |
| M8. GitLab Vulnerability Management | Импорт отчётов сканеров в учебный проект GitLab (доступность функций зависит от лицензии). |
| M9. Azure DevOps | Шаблон `azure-pipelines.yml` проверяет зависимости, компилирует код, запускает тесты и собирает образ. |
| M10. Адаптивный DAF | Определить критерии зрелости и измерить показатели по результатам экспериментов. |
| M11. Falco + Kubernetes API | Реализовать и проверить обработчик событий, который изолирует тестовый pod и отправляет уведомление. |

Для курсовой потребуется фактическое выполнение этапов и сбор скриншотов CI/CD, сканирования, runtime-мониторинга и реагирования. Производительность около 10 000 запросов в секунду — целевой показатель задания, который необходимо проверить отдельным нагрузочным экспериментом.

## 6. Ограничения учебного стенда

JWT выпускается локальной CLI-командой для демонстрации. В реальной инфраструктуре ключи управляются сервисом секретов, токены выпускаются отдельным сервисом аутентификации, а подключения защищаются TLS. Состояние rate limiter хранится в памяти одного экземпляра шлюза. Для нескольких реплик нужен общий механизм ограничения нагрузки. Балансировка круговая; при ошибке бэкенда шлюз возвращает 502, автоматический повтор запросов не настроен.
