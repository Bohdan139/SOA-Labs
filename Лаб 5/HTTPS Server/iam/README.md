# IAM verifier на Go

IAM не видає власні токени. Він перевіряє access-токени Keycloak через RS256/JWKS і повертає перевірені identity-заголовки Catalog і Storage.

## Ендпоінти

| Метод і шлях | Доступ | Опис |
|---|---|---|
| `GET /healthz` | відкритий | стан сервісу |
| `GET /verify` | Bearer token | `204` і `X-User-ID`, `X-User-Email`, `X-User-Name` |
| `GET /me` | Bearer token | claims користувача |

## Налаштування

```dotenv
OIDC_ISSUER=http://auth.localhost/realms/http-microserver
OIDC_JWKS_URL=http://keycloak:8080/realms/http-microserver/protocol/openid-connect/certs
OIDC_AUDIENCE=http-microserver-api
OIDC_TIMEOUT=5s
```

Власні HS256-токени, refresh-токени, реєстрація та парольна автентифікація більше не використовуються.
