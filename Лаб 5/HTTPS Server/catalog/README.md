# Catalog manager на Go + Neo4j: доступ до даних як у файловій системі

Мікросервіс керує логічною структурою файлів: папки, їхні вкладення та метадані зображень. Байти зображень зберігає сервіс Storage, а Catalog зберігає лише метадані й посилання `storageKey`.

Адреса запиту виглядає як шлях у файловій системі Windows: ім'я кореня це `user_id`, далі йдуть імена папок, а закінчується шлях або папкою, або словом `item`.

```
/{user_id}/{folder1}/{folder2}/.../{folderN}         папка FolderN
/{user_id}/{folder1}/{folder2}/.../{folderN}/item    елемент (зображення) у папці FolderN
```

Дію визначає HTTP-метод: `GET` читає, `POST` створює, `PATCH` змінює, `DELETE` видаляє.

## Маршрути

| Метод | Адреса | Тіло JSON | Результат |
|---|---|---|---|
| `GET` | `/{user_id}` | | вміст кореня |
| `GET` | `/{user_id}/A/B` | | вміст папки B (підпапки й елементи) |
| `GET` | `/{user_id}/A/B/item` | `{"itemId": "..."}` | запис про зображення в папці B |
| `POST` | `/{user_id}/A` | `{"name": "B"}` | створює підпапку B у папці A |
| `POST` | `/{user_id}/A/B/item` | `{"name","contentType","size","storageKey","itemId"?}` | додає запис про зображення в B |
| `PATCH` | `/{user_id}/A/B` | `{"name"?, "parentPath"?}` | перейменовує та/або переміщує B |
| `PATCH` | `/{user_id}/A/B/item` | `{"itemId","name"}` | перейменовує елемент |
| `DELETE` | `/{user_id}/A/B` | | видаляє B з усім вмістом |
| `DELETE` | `/{user_id}/A/B/item` | `{"itemId": "..."}` | видаляє елемент |
| `GET` | `/healthz` | | перевірка живості (разом із Neo4j) |

Правила:

- **Власник.** `user_id` у шляху має збігатися з користувачем із токена, інакше `403`. Власні дані видно лише власнику.
- **Імена без урахування регістру.** `/uid/Vacation` і `/uid/vacation` ведуть до однієї папки, а дві папки з іменами, що відрізняються лише регістром, в одній папці створити не можна (`409`).
- **Ім'я `item` зарезервоване.** Папку з таким іменем створити не можна (`400`), бо `item` в кінці шляху означає елемент. Це схоже на зарезервовані імена Windows (`CON`, `PRN`).
- **Елемент шукається в папці зі шляху.** Якщо `itemId` існує, але лежить в іншій папці, відповідь `404`, як і для файлу за неповним шляхом.
- **Переміщення.** `parentPath` задається від кореня користувача: `"A/B"` (порожній рядок означає корінь). Папку не можна перемістити в саму себе чи її нащадка (`400`), корінь змінювати й видаляти не можна (`400`).
- **Кирилиця й пробіли в адресі** потрібно кодувати відсотками (Postman і браузери роблять це самі, у curl треба вручну).
- Максимальна глибина шляху 32 папки.

## Приклади відповідей

Вміст папки: `GET /1b9d.../Vacation/Carpathians`

```json
{
  "folder":  { "id": "7c1e...", "name": "Carpathians", "createdAt": "2026-10-31T12:00:00Z" },
  "path":    "/1b9d.../Vacation/Carpathians",
  "folders": [ { "id": "a4d2...", "name": "Peaks", "createdAt": "..." } ],
  "items":   [ { "id": "3f2a...", "name": "peak.jpg", "contentType": "image/jpeg", "size": 204800,
                 "folderPath": "1b9d.../Vacation/Carpathians",
                 "storageKey": "1b9d.../3f2a...", "storageUrl": "http://storage.localhost/1b9d.../Vacation/Carpathians/images/3f2a...",
                 "uploadedBy": "1b9d...", "uploadedAt": "..." } ]
}
```

Елемент: `GET /1b9d.../Vacation/Carpathians/item` з тілом `{"itemId": "3f2a..."}` повертає той самий об'єкт елемента з його `folderId` і `folderPath`.

**Про «отримати зображення».** Catalog повертає запис про зображення, його повний `folderPath` і посилання `storageUrl`. Самі байти віддає Storage: `GET {storageUrl}`. Storage синхронно запитує Catalog через RabbitMQ і перевіряє, що шлях належить автентифікованому користувачу та містить саме цей item. `folderPath` змінюється разом із перейменуванням або переміщенням папки. Префікс `storageUrl` задається змінною `STORAGE_URL` (за замовчуванням — `http://storage.localhost`).

**GET із тілом.** Специфікація HTTP не забороняє тіло в GET, і Postman та curl його надсилають, але браузерний `fetch`, деякі проксі та PowerShell `Invoke-RestMethod` його відкидають чи перетворюють. Для таких клієнтів ідентифікатор можна передати параметром: `GET .../item?itemId=3f2a...`.

## Запуск

З кореня репозиторію скопіюйте `.env.example` у `.env`, задайте секрети та запустіть увесь стек:

```powershell
Copy-Item .env.example .env
# Відредагуйте .env і задайте NEO4J_PASSWORD та інші секрети.
docker compose up --build -d
```

Перший старт Neo4j триває 20-40 секунд, сервіс чекає на нього сам. Після запуску:

- Catalog API через gateway: `http://catalog.localhost`
- Neo4j Browser: `http://localhost:7474` (логін `neo4j`, пароль із кореневого `.env`, підключення `bolt://localhost:7687`). Запит `MATCH (n) RETURN n` показує граф каталогу.

Пам'ять: Neo4j обмежено до heap 512 МБ і pagecache 128 МБ, контейнер займає приблизно 0,8-1 ГБ.

## Перевірка в Postman

Отримайте access token у Postman через колекцію `postman/lr5_collection.json` (Authorization Code + PKCE), запитавши scopes `catalog:read` і `catalog:write`. Endpoint `POST /login` більше не існує: автентифікацію виконує Keycloak на `http://localhost:8180`. Виконайте запит **Get user ID (/me)** у колекції, щоб отримати `user_id`; нижче `{{uid}}` — це його значення. Запити надсилайте на `http://catalog.localhost` із Bearer-токеном.

1. `GET http://catalog.localhost/{{uid}}`: порожній корінь.
2. `POST http://catalog.localhost/{{uid}}` з `{"name": "Vacation"}`.
3. `POST http://catalog.localhost/{{uid}}/Vacation` з `{"name": "Carpathians"}`.
4. `GET http://catalog.localhost/{{uid}}/Vacation/Carpathians`: порожня папка, `path` показує повний шлях.
5. `POST http://catalog.localhost/{{uid}}/Vacation/Carpathians/item` з
   `{"name": "peak.jpg", "contentType": "image/jpeg", "size": 204800, "storageKey": "test/peak.jpg"}`.
   Збережіть `id` із відповіді.
6. `GET http://catalog.localhost/{{uid}}/Vacation/Carpathians/item`: на вкладці Body виберіть raw → JSON і вставте `{"itemId": "<id>"}`.
7. `PATCH http://catalog.localhost/{{uid}}/Vacation/Carpathians` з `{"parentPath": ""}`: папка переїжджає в корінь.
8. `DELETE http://catalog.localhost/{{uid}}/Carpathians`: папка зникає разом із вмістом, `removedItems` показує кількість елементів.

## Автентифікація

У кореневому Compose `IAM_VERIFY_URL` налаштовано на `http://iam:8080/verify`; Catalog сам перевіряє Bearer-токен у IAM.

## Модель графа

```
(:User {id}) -[:OWNS]-> (:Folder {id: "root-<user_id>", isRoot: true})
(:Folder) -[:CONTAINS]-> (:Folder {id, name, createdAt})
(:Folder) -[:CONTAINS]-> (:Item {id, name, contentType, size, storageKey, uploadedBy, uploadedAt})
```

Шлях `/{user_id}/A/B/C` перетворюється на один запит, який іде від кореня зв'язками `CONTAINS` і порівнює імена (регістронезалежно):

```cypher
MATCH (:Folder {id: $root})-[:CONTAINS]->(f0:Folder)-[:CONTAINS]->(f1:Folder)-[:CONTAINS]->(f2:Folder)
WHERE toLower(f0.name) = toLower($n0) AND toLower(f1.name) = toLower($n1) AND toLower(f2.name) = toLower($n2)
RETURN f2.id AS id
```

Це і є сенс графової бази: «відкрити папку за шляхом» це обхід графа. Крім того, каскадне видалення (`DETACH DELETE` піддерева), хлібні крихти й захист від циклів при переміщенні також виконуються обходом `CONTAINS*`.

## RabbitMQ (Storage → RabbitMQ → Catalog)

Кореневий Compose запускає спільний RabbitMQ та налаштовує `RABBITMQ_URL` для Catalog і Storage. Exchange `images` (topic, durable), черга `catalog.image-events`:

| Routing key | Напрямок | Тіло |
|---|---|---|
| `catalog.path.check` | Storage ↔ Catalog (request/reply) | Запит `{"user_id","folder_path","image_id"?}`; відповідь `{"allowed":true/false}` |
| `image.uploaded` | Storage → Catalog | `{"id"?,"user_id","folder_path","name","content_type","size","storage_key"}`; `folder_path` — повний шлях, наприклад `user_id/Vacation/Carpathians`, або лише `user_id` для кореня |
| `image.deleted` | Storage → Catalog | `{"id","user_id"}` |
| `catalog.items.removed` | Catalog → Storage | `{"user_id","storage_keys":[...]}` |

Перед збереженням Storage перевіряє шлях і доступ у Catalog через `catalog.path.check`. Catalog зберігає шлях у властивості item `folderPath` і перераховує його після перейменування чи переміщення папок.

## Кілька реплік

Стан зберігається лише в Neo4j, тому Catalog масштабується через `docker compose up -d --scale catalog=3`. Усі репліки змагаються за одну чергу RabbitMQ, повідомлення отримує лише одна з них.

## Структура

| Файл | Призначення |
|---|---|
| `main.go` | конфігурація, підключення до Neo4j і RabbitMQ, запуск |
| `handlers.go` | маршрути `/{user_id}/{folders...}`, розбір шляху, автентифікація |
| `store.go` | Cypher-запити, модель графа, `ResolvePath` |
| `mq.go` | публікація й споживання подій RabbitMQ |

## Обмеження

- Унікальність імені перевіряється запитом у транзакції, а не обмеженням бази, тому два одночасні запити з однаковим іменем теоретично можуть обидва пройти.
- Повідомлення `catalog.items.removed` публікується після коміту без outbox-таблиці: якщо брокер недоступний саме в цей момент, файли в Storage залишаться без видалення (помилку записано в лог).
- Не обробляється розрив з'єднання з RabbitMQ (потрібен перезапуск контейнера), немає dead-letter черги, пагінації списків і тестів.
- Права доступу для інших користувачів (надання доступу до каталогу, як у ЛР1) не реалізовано: чужий `user_id` у шляху завжди дає `403`.
- Старі адреси на кшталт `/folders/{id}` більше не працюють, увесь доступ іде за шляхом.
