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

## Перевірки та результати для протоколу

Нижче — перелік перевірок, які слід виконати й зафіксувати у протоколі. У колонці «Результат» запишіть фактичний HTTP-код або висновок і додайте скриншот відповіді/заголовків. Не позначайте перевірку виконаною, якщо вона не запускалася.

| № | Що перевірити і як | Очікуваний результат | Що додати до протоколу |
|---|---|---|---|
| 1 | Запустити `docker compose up --build -d`, переглянути `docker compose ps`. | Keycloak, API Gateway, IAM, Catalog і Storage працюють; залежності мають стан healthy/running. | Стан контейнерів. |
| 2 | Відкрити `http://auth.localhost/realms/http-microserver/.well-known/openid-configuration`. | `200 OK`; discovery document містить issuer, authorization endpoint і token endpoint. | URL і фрагмент discovery document. |
| 3 | Відкрити `http://catalog.localhost/healthz` і `http://storage.localhost/healthz` без токена. | Обидва повертають `200 OK`; це відкриті health checks. | Коди відповідей. |
| 4 | У Postman запустити Authorization Code із PKCE, увійти в Keycloak і натиснути **Use Token**. Перевірити запит/налаштування авторизації. | Після входу отримано access token; використано Authorization Code, PKCE `S256`, а не password grant. | Налаштування Postman без публікації самого токена. |
| 5 | Перевірити вхід через зовнішнього Identity Provider: на сторінці Keycloak має бути кнопка/посилання провайдера; пройти перенаправлення й повернення в застосунок. | Вхід через провайдера успішний, Keycloak повертає користувача в callback і видає токен. | Скріншоти кнопки провайдера та успішного повернення. |
| 6 | Декодувати access token локально та оглянути `iss`, `aud`, `sub`, `exp`, `scope`; у заголовку — `alg` і `kid`. | `iss` відповідає realm `http-microserver`, `aud` містить `http-microserver-api`, `sub` не порожній, задано строк дії та потрібні scopes, алгоритм — `RS256`. | Claims без повного токена/підпису. |
| 7 | Надіслати Postman-запит **Get user ID (/me)** із токеном. | `200 OK`; відповідь містить `id`, а тест колекції записує його у `user_id`. Значення `id` відповідає `sub` токена. | Відповідь `/me` та заповнену змінну `user_id`. |
| 8 | Викликати `GET http://auth.localhost/me` без токена або з `Bearer invalid`. | `401 Unauthorized`; IAM не повертає профіль без валідного JWT. | HTTP-код і `WWW-Authenticate`. |
| 9 | Викликати Catalog без токена: `GET http://catalog.localhost/<user_id>`. | `401 Unauthorized`; захищений endpoint не доступний анонімно. | HTTP-код і `WWW-Authenticate`. |
| 10 | Отримати токен лише з `catalog:read`; виконати `GET /<user_id>`, потім `POST /<user_id>` із JSON `{"name":"Protocol-test"}`. | GET проходить авторизацію; POST повертає `403 Forbidden` через відсутність `catalog:write`. | Обидва коди та scopes токена. |
| 11 | Отримати токен із `catalog:write`; створити папку через `POST /<user_id>`. | `201 Created`. Повторне створення тієї самої назви може дати `409`; у Postman-колекції ім’я генерується унікальним. | Запит і відповідь зі створеною папкою. |
| 12 | Викликати захищений Storage endpoint без токена, наприклад `GET http://storage.localhost/<user_id>/images/<id>`. | `401 Unauthorized`. Не використовуйте для цього тесту `/healthz`, бо він навмисно відкритий. | HTTP-код і `WWW-Authenticate`. |
| 13 | Отримати токен лише з `storage:read`; спробувати `POST http://storage.localhost/<user_id>/images` із multipart-файлом. | `403 Forbidden` до обробки завантаження: для POST потрібен `storage:write`. | HTTP-код і scope токена. |
| 14 | Завантажити зображення через Storage з токеном `storage:write`: `curl.exe -X POST "http://storage.localhost/$userId/images" -H "Authorization: Bearer $writeToken" -F "file=@test-image.jpg"`. | `201 Created`; відповідь містить `id` завантаженого зображення. | Запит і відповідь з `id` (не секрети). |
| 15 | Після завершення обробки завантаження отримати зображення: `GET http://storage.localhost/<user_id>/images/<image_id>` із токеном `storage:read`. | `200 OK`; з токеном без `storage:read` очікується `403 Forbidden`. | Успішний GET і відмова без потрібного scope. |
| 16 | Надіслати CORS preflight з `Origin: https://cad.kpi.ua`, `Access-Control-Request-Method: POST` і `Access-Control-Request-Headers: authorization,content-type`. | `204 No Content`; `Access-Control-Allow-Origin` дорівнює `https://cad.kpi.ua`; Allow-Methods містить потрібний метод; Allow-Headers дозволяє `Authorization` і `Content-Type`. Токен для preflight не потрібен. | Повні response headers. |
| 17 | Повторити preflight з `Origin: https://evil.example`. | `403 Forbidden`; `Access-Control-Allow-Origin` відсутній. | Код і підтвердження відсутності CORS-дозволу. |
| 18 | Виконати звичайний GET через Gateway із валідним токеном і `Origin: https://cad.kpi.ua`; порахувати `Access-Control-Allow-Origin` у відповіді. | Запит авторизується; заголовок `Access-Control-Allow-Origin` присутній рівно один раз. Це також перевіряє, що Gateway не дублює/не перезаписує його. | Статус, заголовок і його кількість (`1`). |
| 19 | Запустити `.\scripts\test-lab5.ps1 -Token "<full-token>" -ReadOnlyToken "<catalog-read-token>"`. | Автоматичний тест проходить перевірки `401`, `403`, `201` і CORS preflight для дозволеного та стороннього origin. | Вивід `PASS` усіх кроків. |

### Примітка про зовнішнього Identity Provider

У початковому `realm-http-microserver.json` створені локальний тестовий користувач і OAuth-клієнт; зовнішній IdP (наприклад, Atlassian) автоматично не налаштований. Тому перевірка №5 потребує окремого налаштування провайдера в Keycloak та його client credentials. Якщо провайдер не налаштований або вхід через нього не перевірений, у протоколі зазначте це як невиконаний пункт, а не як успішний тест.

### Примітка про реальну перевірку в браузері

`curl` перевіряє CORS response headers, але не застосовує браузерну CORS-політику. Щоб перевірити запит саме зі сторінки `https://cad.kpi.ua`, API має бути доступне браузеру за HTTPS; браузер заблокує запит із HTTPS-сторінки на локальний HTTP endpoint як mixed content. Для лабораторного тесту заголовків використовуйте preflight-перевірки №16–18, а браузерну перевірку виконуйте лише з HTTPS-доступним API.

## Текст висновку для протоколу

> Перевірено роботу OAuth 2.0 Authorization Code Flow із PKCE, отримання та валідацію JWT, доступ до ресурсів через scopes і обробку CORS-запитів у API Gateway. Запити без токена відхиляються з `401`, запити без необхідного scope — з `403`, дозволені запити проходять відповідно до виданих scopes. Для `https://cad.kpi.ua` сервер повертає CORS-дозвіл, а для стороннього origin — не надає його. Результати фактичних запусків і скриншоти відповідей наведені в таблиці перевірок.
