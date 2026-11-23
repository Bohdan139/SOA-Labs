# IAM-мікросервіс на Go + PostgreSQL

Сервіс реєстрації й входу: паролі (bcrypt), access-токен (JWT, 15 хв), refresh-токен (30 днів, зберігається в БД у вигляді SHA-256 хешу, ротація при оновленні), ролі `user` / `admin`. Усі дані зберігаються в PostgreSQL, тому сервіс можна запускати в кількох репліках.

## Запуск (Docker)

З кореня репозиторію скопіюйте `.env.example` у `.env`, задайте секрети та запустіть увесь стек:

```powershell
Copy-Item .env.example .env
# Відредагуйте .env і задайте власні секрети.
docker compose up --build -d
```

Через API Gateway сервіс доступний на `http://auth.localhost`. Таблиці створюються автоматично при старті (`schema.sql`). Дані PostgreSQL зберігаються в томі `pgdata`. Команда `docker compose down -v` видаляє том разом з даними.

Пароль бази створюється при **першому** запуску порожнього тому. Якщо змінити `DB_PASSWORD` пізніше, база збереже старий пароль (див. розділ нижче).

## Запуск без Docker

Потрібен запущений PostgreSQL з базою `iam`.

```bash
go mod tidy
export DATABASE_URL="postgres://iam:пароль@localhost:5432/iam?sslmode=disable"   # PowerShell: $env:DATABASE_URL="..."
export JWT_SECRET="довгий-випадковий-рядок-мінімум-32-символи"
go run .
```

## Ендпоінти

| Метод і шлях | Доступ | Опис |
|---|---|---|
| `POST /register` | відкритий | `{"email","user_name","password"}`, пароль 8-72 байти |
| `POST /login` | відкритий | повертає `access_token` і `refresh_token` |
| `POST /refresh` | відкритий | `{"refresh_token"}`, старий токен відкликається, видається нова пара |
| `POST /logout` | відкритий | `{"refresh_token"}`, відкликає токен |
| `GET /verify` | токен | для gateway: `204` і заголовки `X-User-ID`, `X-User-Role` |
| `GET /me` | токен | `id`, `name` і `role` |
| `GET /admin/users` | лише `admin` | список користувачів |
| `GET /healthz` | відкритий | перевіряє також з'єднання з БД (`503`, якщо БД недоступна) |

## Приклади (через gateway)

```bash
curl -X POST http://auth.localhost/register -H "Content-Type: application/json" -d '{"email":"a@b.com","user_name":"Alice","password":"12345678"}'
curl -X POST http://auth.localhost/login    -H "Content-Type: application/json" -d '{"email":"a@b.com","password":"12345678"}'
curl http://auth.localhost/me -H "Authorization: Bearer <access_token>"
curl -X POST http://auth.localhost/refresh  -H "Content-Type: application/json" -d '{"refresh_token":"<refresh_token>"}'
```

## Приклади (через gateway, PowerShell)

```powershell
Invoke-RestMethod -Method Post -Uri http://auth.localhost/register -ContentType 'application/json' -Body '{"email":"a@b.com","user_name":"Alice","password":"12345678"}'
$t = Invoke-RestMethod -Method Post -Uri http://auth.localhost/login -ContentType 'application/json' -Body '{"email":"a@b.com","password":"12345678"}'
Invoke-RestMethod -Uri http://auth.localhost/me -Headers @{ Authorization = "Bearer $($t.access_token)" }
```

## Як зробити користувача адміністратором

Реєстрація завжди створює роль `user`. Для підвищення є вбудована команда:

```bash
docker compose exec iam /iam promote a@b.com      # у Docker
go run . promote a@b.com                           # без Docker (потрібен DATABASE_URL)
```

Роль зашита в access-токені, тому після зміни потрібно увійти заново.

## Робота з базою

```bash
docker compose exec postgres psql -U iam -d iam -c "SELECT id, email, role FROM users;"
```

Якщо після першого запуску змінили `DB_PASSWORD` у кореневому `.env`, сервіс не зможе підключитися (`password authentication failed`). Виправлення: або `docker compose down -v` (дані буде втрачено), або

```bash
docker compose exec postgres psql -U iam -d iam -c "ALTER USER iam PASSWORD 'новий_пароль';"
```

## Інтеграція з API Gateway

Traefik налаштований у кореневому [docker-compose.yml](../docker-compose.yml). Він маршрутизує API та перевіряє запити до Catalog і Storage через `GET /verify`, не маючи доступу до секрету JWT.

## Кілька реплік

Стан зберігається лише в PostgreSQL, тому IAM масштабується:

```bash
docker compose up -d --scale iam=3
```

Контейнерний порт IAM не публікується на хост, тому кілька реплік можуть працювати за gateway.

## Підключення до Azure PostgreSQL

У кореневому `docker-compose.yml` замініть `DATABASE_URL` на рядок виду
`postgres://ADMIN:PASSWORD@SERVER.postgres.database.azure.com:5432/iam?sslmode=require`,
приберіть сервіс `postgres` разом із `depends_on` і додайте свою IP-адресу у фаєрвол сервера Azure.

## Структура

| Файл | Призначення |
|---|---|
| `main.go` | конфігурація, запуск, команда `promote`, очищення токенів, graceful shutdown |
| `handlers.go` | HTTP-обробники, middleware автентифікації |
| `auth.go` | створення й перевірка JWT, refresh-токени |
| `store.go` | робота з PostgreSQL (`pgx`) |
| `schema.sql` | схема БД (вбудована в бінарник) |

## Чого тут немає (для продакшну)

Rate limiting на `/login` і `/register`, підтвердження email, відновлення пароля, MFA, RS256 з JWKS (щоб інші сервіси перевіряли токени без спільного секрету), міграції (`goose`, `golang-migrate`), тести.
