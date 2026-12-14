# Лабораторна робота 5: OAuth 2.0, JWT і CORS

## Реалізований мінімум

- Keycloak як OAuth 2.0/OpenID Connect server;
- Authorization Code Flow із PKCE;
- JWT-перевірка RS256 через JWKS;
- перевірка `iss`, `aud`, `exp`, `nbf` і `sub`;
- окремі scopes для Catalog і Storage;
- API Gateway із перевіркою токена і scope;
- CORS тільки для `https://cad.kpi.ua`;
- внутрішній IAM verifier для Catalog і Storage.

MFA, TLS, rate limiting, CSRF-токени та повний Zero Trust не реалізовані, бо не входять у мінімальний набір завдання.

## Архітектура

```text
Browser / Postman
       |
       | Authorization Code + PKCE
       v
Keycloak
       |
       | RS256 JWT / JWKS
       v
API Gateway
       |
       +--> Catalog
       +--> Storage
       +--> IAM verifier
```

## Scopes

| Scope | Дозволена дія |
|---|---|
| `catalog:read` | GET Catalog |
| `catalog:write` | POST/PATCH/DELETE Catalog |
| `storage:read` | GET Storage |
| `storage:write` | POST/DELETE Storage |

## Запуск

1. Додайте до `C:\Windows\System32\drivers\etc\hosts` рядок:

```text
127.0.0.1 auth.localhost catalog.localhost storage.localhost
```

Для автоматичного тесту файл hosts змінювати не потрібно: скрипт використовує `curl --resolve`.

2. Скопіюйте файл змінних середовища:

```powershell
Copy-Item .env.example .env
```

3. Замініть значення `CHANGE_ME`.

4. Запустіть стек:

```powershell
docker compose up --build -d
```

5. Перевірте доступність:

```powershell
curl.exe http://auth.localhost/realms/http-microserver/.well-known/openid-configuration
curl.exe http://catalog.localhost/healthz
curl.exe http://storage.localhost/healthz
```

`GET /healthz` для Catalog і Storage є відкритими health checks; очікується `200` без access token.

## Отримання токена через Authorization Code + PKCE

1. Імпортуйте [`postman/lr5_collection.json`](../postman/lr5_collection.json) у Postman.
2. Відкрийте вкладку **Authorization** колекції.
3. Натисніть **Get New Access Token**.
4. Увійдіть як:

```text
login: lab5-user
password: Lab5Password123
```

5. Натисніть **Use Token**.
6. Перевірте JWT:
   - `iss` = `http://auth.localhost/realms/http-microserver`;
   - `aud` = `http-microserver-api`;
   - `sub` — UUID користувача;
   - `scope` містить запитані scopes;
   - `exp` — час завершення токена.
7. Перед Catalog-запитами надішліть запит **Get user ID (/me)**. Він викликає IAM endpoint із тим самим Bearer token і автоматично зберігає `response.id` у змінну колекції `user_id`.
8. **Create catalog folder** щоразу генерує унікальне ім'я, щоб повторний запуск колекції не повертав `409 Conflict`.

Для токена тільки з `catalog:read` змініть scope на `openid profile email catalog:read`, отримайте новий token і виконайте POST створення папки.

## Ручна перевірка

### Без токена

```powershell
curl.exe -i http://catalog.localhost/test-user
```

Очікується `401` і:

```text
WWW-Authenticate: Bearer error="invalid_token"
```

### Недостатній scope

```powershell
$token = "<read-only-token>"
curl.exe -i -X POST http://catalog.localhost/<sub> `
  -H "Authorization: Bearer $token" `
  -H "Content-Type: application/json" `
  -d '{"name":"Forbidden"}'
```

Очікується `403`.

### Дозволений запит

```powershell
$token = "<full-token>"
curl.exe -i -X POST http://catalog.localhost/<sub> `
  -H "Authorization: Bearer $token" `
  -H "Content-Type: application/json" `
  -d '{"name":"Lab5"}'
```

Очікується `201`.

### CORS

Дозволений origin:

```powershell
curl.exe -i -X OPTIONS http://catalog.localhost/<sub> `
  -H "Origin: https://cad.kpi.ua" `
  -H "Access-Control-Request-Method: POST" `
  -H "Access-Control-Request-Headers: authorization,content-type"
```

Очікується `204` і `Access-Control-Allow-Origin: https://cad.kpi.ua`.

Чужий origin:

```powershell
curl.exe -i -X OPTIONS http://catalog.localhost/<sub> `
  -H "Origin: https://evil.example" `
  -H "Access-Control-Request-Method: GET"
```

Очікується `403` без `Access-Control-Allow-Origin`.

## Автоматична перевірка

```powershell
.\scripts\test-lab5.ps1 -Token "<full-token>"
```

Для перевірки `403`:

```powershell
.\scripts\test-lab5.ps1 -Token "<full-token>" -ReadOnlyToken "<read-only-token>"
```

Скрипт перевіряє `401`, `403`, `201`, дозволений CORS preflight і заблокований чужий origin.

## Перевірка внутрішнього IAM

Catalog і Storage надсилають Bearer-токен у IAM verifier. IAM приймає тільки RS256-токен Keycloak і відхиляє HS256, `none`, підроблений signature, прострочений token і token із неправильним issuer/audience.
