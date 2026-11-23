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
