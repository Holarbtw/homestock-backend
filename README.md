# Homestock Backend

Бэкенд мобильного приложения для учёта домашних запасов. Пользователь ведёт список продуктов, лекарств и бытовых товаров, отслеживает остатки и сроки годности по партиям.

## Сервисы и API

| Сервис | Возможности | Документация |
| --- | --- | --- |
| `auth-service` | Регистрация, вход по паролю и в гостевом режиме, привязка гостевого аккаунта, профиль и обновление токенов | [Swagger UI](http://localhost/api/v1/auth/swagger/index.html) · [JSON](http://localhost/api/v1/auth/swagger/doc.json) |
| `inventory-service` | Карточки товаров, партии, минимальный остаток, пополнение, расход, списание и история операций | [Swagger UI](http://localhost/api/v1/inventory/swagger/index.html) · [JSON](http://localhost/api/v1/inventory/swagger/doc.json) |
| `catalog-service` | Поиск товара по штрихкоду (GTIN) для заполнения карточки | [Protobuf](proto/catalog/v1/catalog.proto) |

Для поиска по штрихкоду вызовите `GET /api/v1/inventory/catalog/product/{gtin}`. Inventory запросит товар у Catalog по gRPC.

## Локальный запуск

Нужен Docker с поддержкой `docker compose up --wait`. Если в корне проекта ещё нет `.env`, выполните `cp .env.example .env` (в PowerShell — `Copy-Item .env.example .env`). Значения из примера предназначены для локальной разработки.

```sh
docker compose up --build --wait
docker compose ps -a
```

PostgreSQL создаёт базы только при первом запуске с пустым томом. Миграции Goose выполняются автоматически. Для контейнеров `*-migrations` статус `Exited (0)` означает успех.

Для просмотра логов используйте `docker compose logs -f`, для остановки с сохранением данных — `docker compose down`.

## Проверка через Swagger

Ссылки в таблице рассчитаны на `GATEWAY_PORT=80`. Если порт занят, задайте другой в `.env` и укажите его после `localhost` в адресе.

1. В Swagger Auth вызовите `POST /guest-login` без тела и скопируйте `access_token` из ответа.
2. В Swagger Inventory нажмите **Authorize**, введите `Bearer <access_token>` и выполните `GET /items`.
3. Для создания товара и каждой операции с остатком задавайте уникальный `Idempotency-Key`. При повторе того же запроса используйте прежний ключ.

## Архитектура

- Три микросервиса на Go 1.26 используют архитектуру портов и адаптеров. Бизнес-логика отделена от HTTP (chi), gRPC и PostgreSQL (pgx). У каждого сервиса своя база.
- Swaggo генерирует документацию, cleanenv загружает конфигурацию, golang-jwt обрабатывает JWT, bcrypt хеширует пароли.
- Локально [nginx](gateway/auth.conf.template) направляет запросы к Auth и Inventory. На VPS [Caddy](deploy/vps/Caddyfile) также обеспечивает HTTPS, ограничивает частоту запросов и защищает Swagger через HTTP Basic Auth.
- Локальный Compose запускает RabbitMQ. Сервисы пока его не используют.
