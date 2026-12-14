# Аналіз лабораторної №3

## Dual-write і локальні транзакції

До змін Storage після PUT blob у MinIO викликав `Messaging.Publish` напряму. Це створювало dual-write: об'єкт у сховищі змінювався поза транзакцією з повідомленням у RabbitMQ. Тепер Storage:

1. у PostgreSQL створює `saga_state(UPLOADING)`;
2. зберігає blob у MinIO;
3. в одній PostgreSQL-транзакції переводить сагу у `PENDING` та записує `outbox(image.uploaded)`.

Локальна транзакція Storage — транзакція PostgreSQL, а blob не є СУБД-частиною транзакції. Якщо запис outbox не вдається, blob видаляється best-effort, а сирітський `UPLOADING` видаляється watcher-компенсацією.

У Catalog обробка `image.uploaded` змінює Neo4j у локальній транзакції разом із записом `InboxMessage` та `OutboxMessage(image.registered)`. Видалення папки чи елемента також має записувати події в catalog outbox у тій самій Neo4j-транзакції.

## Архітектура SAGA

Обрано хореографію: Storage є власником saga log, але узгодження відбувається подіями RabbitMQ. Це не потребує окремого координатора і додає менше єдиних точок відмови.

```mermaid
sequenceDiagram
  participant S as Storage
  participant B as RabbitMQ
  participant C as Catalog
  S->>S: tx1: UPLOADING
  S->>S: PUT MinIO
  S->>S: tx2: PENDING + outbox
  S->>B: relay image.uploaded
  B->>C: image.uploaded
  C->>C: tx: Inbox + Item + Outbox
  C->>B: relay image.registered
  B->>S: image.registered
  S->>S: inbox dedup + COMPLETED
```

## Відкат за таймаутом

```mermaid
sequenceDiagram
  participant S as Storage
  participant B as RabbitMQ
  participant C as Catalog
  S->>S: PENDING, deadline минув
  S->>S: COMPENSATING
  S->>S: видалити blob
  S->>S: tx: COMPENSATED + outbox
  S->>B: image.upload.compensated
  B->>C: image.upload.compensated
  C->>C: ідемпотентно DeleteItem
```

## Відкат через DLQ

```mermaid
sequenceDiagram
  participant S as Storage
  participant B as RabbitMQ
  participant C as Catalog
  C->>C: керована помилка або обмежені ретраї
  C->>B: nack -> images.dlx -> catalog.image-events.dlq
  B->>S: image.uploaded через DLX-підписку
  S->>S: COMPENSATING
  S->>S: видалити blob
  S->>S: COMPENSATED + outbox
  S->>B: image.upload.compensated
  B->>C: DeleteItem
```

Гонки захищені умовними оновленнями стану: пізній `image.registered` не переводить `COMPENSATING` або `COMPENSATED` назад у `COMPLETED`. Компенсація завжди повторювана.

## RabbitMQ і retry

Основна черга Catalog — `catalog.image-events.v2`, що має DLX `images.dlx`. DLQ — `catalog.image-events.dlq`. Некритична помилка повторюється обмеженою кількістю разів із експоненційною затримкою; після ліміту повідомлення надсилається в DLX/DLQ. Помилка `ErrInvalid` не повторюється і одразу nack.

У RabbitMQ ack видаляє доставлене повідомлення, а nack/requeue повертає його на чергу. Це відрізняється від visibility timeout SQS: SQS приховує отримане повідомлення на час visibility timeout, після чого воно стає видимим для повторної доставки. RabbitMQ не має такої моделі прихованості у самій доставки — повторна доставка керується ack/nack/redelivery/DLX.
