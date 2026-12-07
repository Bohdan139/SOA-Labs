# HTTP MicroServer

## Запуск усього стека

1. Скопіюйте шаблон змінних середовища та відредагуйте секрети:

   ```powershell
   Copy-Item .env.example .env
   ```

   Задайте власні значення для всіх секретів у кореневому `.env`. Для `ENCRYPTION_KEY` згенеруйте 32 випадкові байти:

   ```powershell
   docker run --rm alpine sh -c "head -c 32 /dev/urandom | base64"
   ```

   Не змінюйте `ENCRYPTION_KEY` після завантаження файлів — старі файли більше не розшифруються. Паролі, що використовуються у connection URL, мають складатися з URL-безпечних символів (наприклад, літер і цифр).

2. Запустіть стек з кореня репозиторію:

   ```powershell
   docker compose up --build -d
   ```

3. Перевірте доступність API:

   | Сервіс | Адреса | Облікові дані |
   |---|---|---|
   | IAM | `http://auth.localhost` | створіть обліковий запис через `/register` |
   | Catalog | `http://catalog.localhost` | access token IAM |
   | Storage | `http://storage.localhost` | access token IAM |
   | Neo4j Browser | `http://localhost:7474` | `neo4j` / `NEO4J_PASSWORD` |
   | MinIO Console | `http://localhost:9001` | `S3_ACCESS_KEY` / `S3_SECRET_KEY` |
   | RabbitMQ Management | `http://localhost:15672` | `microserver` / `RABBITMQ_PASSWORD` |

Catalog і Storage потребують Bearer access token. Кожен сервіс перевіряє токен через IAM самостійно; Traefik лише маршрутизує запит, тому кожен захищений запит викликає IAM `/verify` один раз. `/healthz` лишається доступним без токена. Секрети для локальних сервісів і дані баз не публікуються у Git.

Зупинити сервіси, зберігши дані:

```powershell
docker compose down
```

`docker compose down -v` також видаляє томи з PostgreSQL, Neo4j і MinIO.

Документація API: [IAM](./iam/README.md), [Catalog](./catalog/README.md), [Storage](./storage/README.md).

## Лабораторна №3: Outbox та SAGA

Архітектурний аналіз і Mermaid-діаграми: [docs/lab3-analysis.md](./docs/lab3-analysis.md).

Storage має окрему PostgreSQL-БД `storage-db`. Стан SAGA зберігається у `saga_state`, relay-повідомлення — в `outbox`, а дедуплікація подій — в `inbox`.

- `GET /sagas/{saga_id}` — стан власної саги.
- `GET /sagas?status=PENDING` — останні саги поточного користувача.
- Upload повертає `X-Saga-Id` та поле `saga_id`.
- Основна Catalog-черга: `catalog.image-events.v2`.
- DLX: `images.dlx`; DLQ: `catalog.image-events.dlq`.

Для демонстрації навмисного збою Catalog задайте в `.env`:

```dotenv
CONSUMER_FAIL_MODE=always
CONSUMER_MAX_RETRIES=5
```

Після перезапуску `catalog` події `image.uploaded` повторюються обмеженою кількістю разів і потім потрапляють у DLQ. Storage компенсує сагу, видаляє blob та публікує `image.upload.compensated`; Catalog ідемпотентно видаляє запізнілий Item.

Для перевірки компенсації саме за таймаутом задайте `CONSUMER_FAIL_MODE=ignore`. Catalog затримує обробку події довше за `SAGA_TIMEOUT`, а Storage watcher компенсує сагу після дедлайну. Однакове значення `SAGA_TIMEOUT` передається обом сервісам. Після зміни режиму або таймауту перебудуйте та перезапустіть Catalog:

```powershell
docker compose up -d --build --force-recreate catalog
```

Перевірте результат через `GET /sagas/{saga_id}`: очікуваний статус — `COMPENSATED`, причина — `saga timeout`.

Для таймауту зупиніть Catalog (`docker compose stop catalog`). Після `SAGA_TIMEOUT` Storage позначить сагу `COMPENSATED` та видалить blob. Після запуску Catalog запізніле завантаження може створити Item, але compensation-повідомлення видалить його ідемпотентно.

Ack видаляє успішно оброблене повідомлення. Nack з `requeue=true` повертає його для повторної доставки; nack з `requeue=false` через DLX направляє у DLQ. Це відрізняється від Amazon SQS visibility timeout: SQS тимчасово приховує отримане повідомлення, після timeout воно знову стає доступним, а RabbitMQ керує повторною доставкою через ack/nack та черги повторів/DLX.

## Лабораторна №4: AI-агенти

Компоненти ЛР 4 знаходяться у [`ai-protocols/`](ai-protocols/):

- `agent-fc` — Function Calling поверх Catalog/Storage. HTTP: `POST /run`, health: `GET /healthz`.
- `mcp-server` — MCP JSON-RPC через Streamable HTTP (`8090`) або stdio.
- `a2a-producer` — Producer Agent Card і A2A tasks.
- `a2a-consumer` — Consumer Agent Card і task lifecycle.

Запуск:

```powershell
docker compose up -d --build agent-fc mcp-server a2a-producer a2a-consumer
cd ai-protocols
go test ./...
docker compose --env-file .env.example config --quiet
```

Agent Cards:

- `http://127.0.0.1:8081/.well-known/agent.json`
- `http://127.0.0.1:8081/.well-known/agent-card.json`

Consumer Card у Docker мережі: `http://a2a-consumer:8080/.well-known/agent.json`.


docker compose exec -it storage-db psql -U storage -d storage

Minio
http://127.0.0.1:9001

Neo4j
http://127.0.0.1:7474

## Лабораторна №6: Observability та n8n

Запуск observability-компонентів разом із основними сервісами:

```powershell
docker compose up -d --build iam catalog storage prometheus grafana loki promtail jaeger otel-collector alertmanager n8n
```

Веб-інтерфейси:

| Компонент | Адреса |
|---|---|
| Grafana | `http://127.0.0.1:3000` |
| Prometheus | `http://127.0.0.1:9090` |
| Alertmanager | `http://127.0.0.1:9093` |
| Loki | `http://127.0.0.1:3100` |
| Jaeger | `http://127.0.0.1:16686` |
| n8n | `http://127.0.0.1:5678` |

IAM, Catalog і Storage експортують Prometheus метрики через `/metrics`. Логи контейнерів збирає Promtail у Loki. HTTP-запити та сервісні spans експортуються через OpenTelemetry Collector у Jaeger.

Основні метрики:

- `http_requests_total`
- `http_request_duration_seconds`
- `http_inflight_requests`
- `catalog_outbox_pending`
- `storage_outbox_pending`
- `saga_events_total`
- RabbitMQ queue та DLQ метрики

Імпорт n8n workflow:

```powershell
docker compose exec n8n n8n import:workflow --input=/opt/n8n-workflows/observability-alert-workflow.json
```

Після імпорту активуйте workflow `SOA Observability Alert Incident` у n8n.

Демонстраційний webhook:

```powershell
Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:5678/webhook/observability-alert' -ContentType 'application/json' -Body '{"alerts":[{"status":"firing","labels":{"alertname":"ServiceDown","severity":"critical","service":"catalog"},"annotations":{"summary":"Catalog is unreachable","description":"Prometheus target is down"},"startsAt":"2026-01-01T00:00:00Z","fingerprint":"demo"}]}'
```

Автоматична перевірка:

```powershell
.\scripts\test-lab6-observability.ps1
```