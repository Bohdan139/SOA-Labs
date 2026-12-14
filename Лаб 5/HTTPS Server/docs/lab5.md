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
curl.exe http://localhost:8180/realms/http-microserver/.well-known/openid-configuration
curl.exe http://catalog.localhost/healthz
curl.exe http://storage.localhost/healthz
```

`GET /healthz` для Catalog і Storage є відкритими health checks; очікується `200` без access token.
Keycloak опублікований напряму на `http://localhost:8180`. `auth.localhost` лишається адресою Gateway для проксійованих запитів до Keycloak і IAM `/me`; OIDC issuer та endpoints Keycloak використовують порт `8180`.

## Отримання токена через Authorization Code + PKCE

1. Імпортуйте [`postman/lr5_collection.json`](../postman/lr5_collection.json) у Postman.
2. Відкрийте вкладку **Authorization** колекції.
3. Натисніть **Get New Access Token**.
   Для входу через зовнішній Identity Provider увімкніть **Authorize using browser** і дозвольте спливаючі вікна/перехід до Postman у браузері. Postman використає callback `https://oauth.pstmn.io/v1/callback`, уже дозволений у клієнті `http-microserver-web`. Не відкривайте `/auth` вручну: Postman має сформувати OAuth-параметри.
4. Увійдіть як:

```text
login: lab5-user
password: Lab5Password123
```

5. Натисніть **Use Token**.
6. Перевірте JWT:
   - `iss` = `http://localhost:8180/realms/http-microserver`;
   - `aud` = `http-microserver-api`;
   - `sub` — UUID користувача;
   - `scope` містить запитані scopes;
   - `exp` — час завершення токена.
7. Перед scope-тестами виконайте **Get user ID (/me)** у групі **OIDC and identity**. Запит зберігає `response.id` у змінну колекції `user_id`.
8. Для кожного scope-запиту окремо в **Authorization → Scope** задайте потрібний scope, натисніть **Get New Access Token** і **Use Token**. Наприклад, лише читання Catalog: `openid profile email catalog:read`; лише запис Storage: `openid profile email storage:write`. Не додавайте інші scopes, якщо перевіряєте ізольоване право доступу.
9. Запити в групах **Catalog** і **Storage** містять позитивні та негативні сценарії. Для Storage upload виберіть JPG або PNG у полі form-data `file`; після успішного завантаження скопіюйте `id` відповіді у змінну `image_id`. Дочекайтеся появи зображення в Catalog перед перевіркою читання.
10. Група **CORS** не потребує токена для OPTIONS-запитів. Переглядайте статус і заголовки вручну; Postman не застосовує браузерні CORS-обмеження.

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

Наведені нижче перевірки — мінімум для підтвердження основних вимог ЛР5. Запишіть фактичний результат і додайте скриншот або вивід команди. Очікуваний результат не є доказом фактичного виконання тесту.

| № | Вимога і перевірка | Очікуваний результат | Доказ для протоколу |
|---|---|---|---|
| 1 | **Запуск і доступність.** Виконати `docker compose ps`; відкрити `http://localhost:8180/realms/http-microserver/.well-known/openid-configuration`. | Основні сервіси запущені; discovery endpoint повертає `200 OK`, issuer дорівнює `http://localhost:8180/realms/http-microserver` і містить адреси OIDC endpoints. | Вивід `docker compose ps` і фрагмент discovery document. |
| 2 | **OAuth 2.0 Authorization Code.** У Postman отримати токен через Authorization Code із PKCE `S256`. Перевірити вхід через зовнішній Identity Provider і повернення до callback. | Keycloak видає токен після успішного входу; у налаштуваннях видно Authorization Code і PKCE `S256`. Вхід через зовнішній IdP має бути фактично завершений. | Налаштування Postman і скриншоти входу/повернення. Токен та облікові дані приховати. |
| 3 | **Захист JWT.** Викликати захищений Catalog endpoint без токена, потім із валідним токеном і потрібним scope. Перевірити claims `iss`, `aud`, `sub`, `exp`, `scope` та алгоритм `RS256`. | Без токена — `401 Unauthorized`; з валідним токеном і потрібним scope — запит дозволяється. Claims відповідають realm та API цього проєкту. | HTTP-коди й декодовані claims без повного JWT, підпису та секретних даних. |
| 4 | **Scopes Catalog.** Отримати токен лише з `catalog:read`: виконати `GET /<user_id>`, потім `POST /<user_id>`. Окремо повторити POST із `catalog:write`. | GET із `catalog:read` дозволений; POST без `catalog:write` повертає `403 Forbidden`; POST із `catalog:write` успішний (`201 Created`). | Scopes використаних токенів і відповіді трьох запитів. |
| 5 | **Scopes Storage і відокремлення сервісів.** Із токеном `storage:read` прочитати наявне зображення та спробувати завантаження; завантажити зображення з `storage:write`. Спробувати використати scope одного сервісу для захищеного ресурсу іншого. | Читання з `storage:read` дозволене; завантаження без `storage:write` повертає `403 Forbidden`; завантаження з `storage:write` успішне (`201 Created`). Scope Catalog не надає доступу до Storage і навпаки. | Відповіді дозволених і заборонених запитів із видимими назвами scopes. |
| 6 | **CORS для сайту кафедри.** Надіслати OPTIONS preflight із `Origin: https://cad.kpi.ua`, запитаним методом `POST` і заголовками `authorization,content-type`. Потім перевірити звичайну відповідь через Gateway. | Preflight повертає `204`; `Access-Control-Allow-Origin` дорівнює `https://cad.kpi.ua`, потрібні метод і заголовки дозволені. У звичайній відповіді Gateway цей заголовок присутній рівно один раз. | Повні response headers для preflight і звичайної відповіді. |

### Обов’язкова примітка про зовнішнього Identity Provider

У початковій конфігурації проєкту зовнішній IdP (наприклад, Atlassian) не налаштований. Отже, перевірка №2 в частині входу через стороннього провайдера не може вважатися успішною, доки провайдера не налаштовано в Keycloak і тестовий вхід не пройдено. Якщо цього не зроблено, вкажіть у протоколі «не виконано» — не підміняйте цей пункт входом локального користувача Keycloak.

### Примітка про CORS у браузері

`curl` підтверджує response headers, але не застосовує браузерну CORS-політику. Реальний виклик із `https://cad.kpi.ua` потребує доступного через HTTPS API; браузер блокує запит із HTTPS-сторінки до локального HTTP endpoint як mixed content. Тому не описуйте перевірку через `curl` як успішний браузерний виклик із сайту кафедри.

### Додаткові, але не обов’язкові перевірки

Для повнішого протоколу можна додати відмову для стороннього CORS origin, виклик `/me`, відкриті health checks і запуск `.\scripts\test-lab5.ps1`. Вони корисні для діагностики, але не замінюють шість основних перевірок вище.

## Текст висновку для протоколу

> Перевірено роботу OAuth 2.0 Authorization Code Flow із PKCE, отримання та валідацію JWT, доступ до ресурсів через scopes і обробку CORS-запитів у API Gateway. Запити без токена відхиляються з `401`, запити без необхідного scope — з `403`, дозволені запити проходять відповідно до виданих scopes. Для `https://cad.kpi.ua` сервер повертає CORS-дозвіл, а для стороннього origin — не надає його. Результати фактичних запусків і скриншоти відповідей наведені в таблиці перевірок.
