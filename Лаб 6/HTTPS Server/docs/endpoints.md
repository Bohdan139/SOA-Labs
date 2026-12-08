# Endpoints проєкту (ЛР № 6)

Довідник HTTP-адрес і мережевих портів мікросервісної системи та observability-стеку з Docker Compose. Тут наведено маршрути IAM, Catalog і Storage, оскільки Prometheus збирає їхні метрики. Endpoints модулів інших лабораторних робіт не включені.

## 1. Адреси у браузері та порти хоста

| Компонент | Адреса з хоста | Примітка |
|---|---|---|
| Traefik / HTTP gateway | `http://localhost:80` | Маршрутизує API за Host: `auth.localhost`, `catalog.localhost`, `storage.localhost` |
| IAM API | `http://auth.localhost` | Через Traefik |
| Catalog API | `http://catalog.localhost` | Через Traefik |
| Storage API | `http://storage.localhost` | Через Traefik |
| Prometheus UI та HTTP API | `http://127.0.0.1:9090` | Host port `9090` |
| Grafana UI та HTTP API | `http://127.0.0.1:3000` | Host port `3000` |
| Loki HTTP API | `http://127.0.0.1:3100` | Host port `3100` |
| Alertmanager UI та HTTP API | `http://127.0.0.1:9093` | Host port `9093` |
| Jaeger UI та HTTP API | `http://127.0.0.1:16686` | Host port `16686` |
| n8n UI та webhook | `http://127.0.0.1:5678` | Host port `5678` |
| RabbitMQ Management UI | `http://127.0.0.1:15672` | Потрібні облікові дані з `.env` |
| Neo4j Browser | `http://127.0.0.1:7474` | Bolt endpoint: `bolt://127.0.0.1:7687` |
| MinIO Console | `http://127.0.0.1:9001` | Потрібні `S3_ACCESS_KEY` / `S3_SECRET_KEY` |

Traefik маршрутизує HTTP-запити за іменем хоста. Наприклад, endpoint `GET /metrics` сервісу Catalog відкривається як `http://catalog.localhost/metrics`.

## 2. IAM API

Base URL: `http://auth.localhost`

| Метод | Шлях | Авторизація | Призначення |
|---|---|---|---|
| `GET` | `/healthz` | Ні | Стан IAM і підключення до PostgreSQL |
| `GET` | `/metrics` | Ні | Метрики Prometheus |
| `POST` | `/register` | Ні | Реєстрація користувача |
| `POST` | `/login` | Ні | Вхід; повертає access і refresh токени |
| `POST` | `/refresh` | Ні | Оновлення пари токенів |
| `POST` | `/logout` | Ні | Відкликання refresh-токена |
| `GET` | `/verify` | Bearer access token | Перевірка токена; використовується іншими сервісами |
| `GET` | `/me` | Bearer access token | Дані автентифікованого користувача |
| `GET` | `/admin/users` | Bearer токен адміністратора | Список користувачів |

Приклад перевірки доступності:

```powershell
Invoke-RestMethod "http://auth.localhost/healthz"
```

## 3. Catalog API

Base URL: `http://catalog.localhost`

Захищені маршрути потребують заголовка `Authorization: Bearer <access_token>`. `user_id` у шляху має відповідати власнику токена.

| Метод | Шлях | Авторизація | Призначення |
|---|---|---|---|
| `GET` | `/healthz` | Ні | Перевірка Catalog і Neo4j |
| `GET` | `/metrics` | Ні | Метрики Prometheus |
| `GET` | `/{user_id}` | Так | Перегляд кореневого каталогу користувача |
| `GET` | `/{user_id}/{folders...}` | Так | Перегляд папки або елемента за шляхом |
| `POST` | `/{user_id}` | Так | Створення папки в корені |
| `POST` | `/{user_id}/{folders...}` | Так | Створення папки або запису елемента |
| `PATCH` | `/{user_id}` | Так | Оновлення об'єкта в корені, якщо це підтримує тип ресурсу |
| `PATCH` | `/{user_id}/{folders...}` | Так | Перейменування/переміщення папки або оновлення елемента |
| `DELETE` | `/{user_id}` | Так | Видалення об'єкта в корені, якщо це підтримує тип ресурсу |
| `DELETE` | `/{user_id}/{folders...}` | Так | Видалення папки або елемента |

Універсальні маршрути розрізняють дію за HTTP-методом і останнім сегментом шляху: `/item` позначає елемент, інші сегменти — шлях папок. Для конкретних форматів JSON див. [README Catalog](../catalog/README.md).

## 4. Storage API

Base URL: `http://storage.localhost`

Захищені маршрути потребують Bearer access token.

| Метод | Шлях | Авторизація | Призначення |
|---|---|---|---|
| `GET` | `/healthz` | Ні | Перевірка Storage і доступності blob-сховища |
| `GET` | `/metrics` | Ні | Метрики Prometheus |
| `GET` | `/sagas` | Так | Список SAGA поточного користувача |
| `GET` | `/sagas/{saga_id}` | Так | Стан SAGA користувача |
| `POST` | `/{user_id}/{folders...}/images` | Так | Завантаження файла через `multipart/form-data` |
| `GET` | `/{user_id}/{folders...}/images/{item_id}` | Так | Отримання розшифрованого зображення |
| `DELETE` | `/{user_id}/{folders...}/images/{item_id}` | Так | Видалення зображення |

Для upload обов'язкове multipart-поле `file`; `name` — необов'язкове. Дозволені типи та граничний розмір описані в [README Storage](../storage/README.md).

## 5. Prometheus

Base URL: `http://127.0.0.1:9090`

| Метод | Шлях | Призначення |
|---|---|---|
| `GET` | `/` | Prometheus UI |
| `GET` | `/-/ready` | Readiness endpoint |
| `GET` | `/alerts` | Сторінка правил і активних alert |
| `GET` | `/targets` | Сторінка scrape targets |
| `GET` | `/api/v1/targets` | Targets у форматі Prometheus HTTP API |
| `GET` | `/api/v1/query?query=<PromQL>` | Миттєвий PromQL-запит |
| `GET` | `/api/v1/query_range?query=<PromQL>&start=<time>&end=<time>&step=<duration>` | Запит за часовим діапазоном |
| `GET` | `/api/v1/alerts` | Поточні alert instances |
| `GET` | `/api/v1/rules` | Завантажені правила та їхній стан |

Основні scrape targets із `observability/prometheus/prometheus.yml`:

| Job | Target | Scrape path |
|---|---|---|
| `prometheus` | `prometheus:9090` | `/metrics` |
| `services` | `iam:8080` | `/metrics` |
| `services` | `catalog:8080` | `/metrics` |
| `services` | `storage:8080` | `/metrics` |
| `rabbitmq` | `rabbitmq:15692` | `/metrics` |

## 6. Grafana

Base URL: `http://127.0.0.1:3000`

| Метод | Шлях | Призначення |
|---|---|---|
| `GET` | `/` | Grafana UI |
| `GET` | `/api/health` | Health endpoint |
| `GET` | `/api/datasources` | API перелічення налаштованих джерел даних; потребує автентифікації |

Provisioned data sources: Prometheus (`http://prometheus:9090`), Loki (`http://loki:3100`) та Jaeger (`http://jaeger:16686`). Dashboard: `SOA MicroServer Observability`.

## 7. Loki та Promtail

### Loki — `http://127.0.0.1:3100`

| Метод | Шлях | Призначення |
|---|---|---|
| `GET` | `/ready` | Readiness endpoint |
| `GET` | `/loki/api/v1/labels` | Список наявних labels |
| `GET` | `/loki/api/v1/query_range?query=<LogQL>&start=<time>&end=<time>&limit=<n>` | Пошук журналів за LogQL |
| `POST` | `/loki/api/v1/push` | Приймання журналів від Promtail |

Приклад LogQL: `{service="catalog"} |= "error"`.

Promtail слухає HTTP-порт `9080` лише в Docker-мережі; порт хоста для нього не опублікований. Він передає логи до Loki за `http://loki:3100/loki/api/v1/push`.

## 8. Jaeger та OpenTelemetry Collector

### Jaeger — `http://127.0.0.1:16686`

| Метод | Шлях | Призначення |
|---|---|---|
| `GET` | `/` | Jaeger UI |
| `GET` | `/api/services` | Список сервісів із трасами |
| `GET` | `/api/traces?service=<service>&lookback=<duration>&limit=<n>` | Пошук трас |

### OTLP receiver

OpenTelemetry Collector приймає телеметрію всередині Docker-мережі:

| Порт | Протокол | Призначення |
|---|---|---|
| `otel-collector:4317` | OTLP gRPC | Приймання traces від IAM, Catalog і Storage |
| `otel-collector:4318` | OTLP HTTP | OTLP HTTP receiver |

Jaeger також має локально опубліковані порти `127.0.0.1:4317` і `127.0.0.1:4318`; для HTTP traces сервісів у поточному Compose налаштовано маршрут через Collector.

## 9. Alertmanager

Base URL: `http://127.0.0.1:9093`

| Метод | Шлях | Призначення |
|---|---|---|
| `GET` | `/` | Alertmanager UI |
| `GET` | `/-/ready` | Readiness endpoint |
| `GET` | `/api/v2/alerts` | Активні та нещодавні сповіщення |

У проєкті Alertmanager надсилає webhook POST на адресу всередині Docker-мережі: `http://n8n:5678/webhook/observability-alert`.

## 10. n8n

Base URL: `http://127.0.0.1:5678`

| Метод | Шлях | Умова | Призначення |
|---|---|---|---|
| `GET` | `/` | — | n8n editor |
| `POST` | `/webhook/observability-alert` | Workflow активований | Production webhook для Alertmanager |
| `POST` | `/webhook-test/observability-alert` | У редакторі натиснуто **Test workflow**, webhook очікує запит | Ручний тест webhook |

Webhook приймає JSON з масивом `alerts`. Workflow `SOA Observability Alert Incident` нормалізує сповіщення в incident-об'єкти та повертає JSON-відповідь через вузол Respond to Webhook. У поточній реалізації ці incident-об'єкти не записуються до окремої бази даних.

Приклад ручного запиту:

```powershell
$body = '{"alerts":[{"status":"firing","labels":{"alertname":"ManualCheck","severity":"critical","service":"catalog"},"annotations":{"summary":"Test alert","description":"Manual webhook test"},"fingerprint":"manual-check"}]}'

Invoke-RestMethod `
  -Method Post `
  -Uri "http://127.0.0.1:5678/webhook/observability-alert" `
  -ContentType "application/json" `
  -Body $body
```

Для тестового endpoint замініть шлях на `/webhook-test/observability-alert` і спершу запустіть очікування в редакторі n8n.

## 11. RabbitMQ та інші протокольні порти

| Адреса/порт | Протокол | Доступність | Призначення |
|---|---|---|---|
| `127.0.0.1:5672` | AMQP | Хост localhost і Docker network | Обмін повідомленнями сервісів |
| `rabbitmq:15692` | HTTP | Docker network | Prometheus metrics exporter |
| `127.0.0.1:15672` | HTTP | Хост localhost | RabbitMQ Management UI |
| `127.0.0.1:7687` | Bolt | Хост localhost | Neo4j client connection |
| `127.0.0.1:9001` | HTTP | Хост localhost | MinIO Console |

PostgreSQL порти `5432` у Compose не опубліковані на хості; бази доступні іншим контейнерам у Docker network.

## 12. Швидка перевірка readiness і targets

```powershell
Invoke-RestMethod "http://127.0.0.1:9090/-/ready"
Invoke-RestMethod "http://127.0.0.1:3000/api/health"
Invoke-RestMethod "http://127.0.0.1:3100/ready"
Invoke-RestMethod "http://127.0.0.1:9093/-/ready"
Invoke-RestMethod "http://127.0.0.1:16686/api/services"
Invoke-RestMethod "http://127.0.0.1:5678/"

(Invoke-RestMethod "http://127.0.0.1:9090/api/v1/targets").data.activeTargets |
  Select-Object @{Name="Job";Expression={$_.labels.job}},
                @{Name="Target";Expression={$_.labels.instance}},
                health,
                lastError
```
