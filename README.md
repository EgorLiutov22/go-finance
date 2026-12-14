# Expense Tracker — система аналитики личных трат

**Автор:** Лютов Егор· дисциплина «Язык Go» · итоговый проект + задание по нереляционным БД (Redis)

Микросервисное приложение на Go: учёт трат и бюджетов, отчёты, CSV-импорт/экспорт,
Google Таблицы в качестве UI.

```
 Google Sheets (Apps Script)
          │  HTTPS + JWT
          ▼
 ┌──────────────────┐   gRPC    ┌──────────────────┐   ┌────────────┐
 │ Gateway  :8080   │──────────▶│ Ledger   :9091   │──▶│ PostgreSQL │
 │ HTTP, валидация, │           │ транзакции,      │   └────────────┘
 │ JWT middleware,  │           │ бюджеты, отчёты, │   ┌────────────┐
 │ gRPC → HTTP коды │           │ CSV, worker pool │──▶│ Redis      │
 └──────────────────┘           └──────────────────┘   │ кеш отчётов│
          │ gRPC                                        └────────────┘
          ▼
 ┌──────────────────┐
 │ Auth     :9092   │──▶ PostgreSQL (users)
 │ регистрация, JWT │
 └──────────────────┘
```

## Структура (clean architecture)

```
cmd/{gateway,ledger,auth}/main.go     # точки входа, сборка зависимостей
proto/{ledger,auth}/v1/*.proto        # gRPC-контракты (код генерируется в gen/)
api/openapi.yaml                      # Swagger/OpenAPI, отдаётся на /docs
internal/
  ledger/
    domain/        # сущности и бизнес-правила: валидация, проверка бюджета, отчёт, CSV (без зависимостей)
    usecase/       # сценарии + порты (Repository, ReportCache); worker pool для bulk/импорта
    repository/postgres/  # адаптер pgx
    cache/redis/   # адаптер кеша отчётов
    transport/grpcserver/ # gRPC-адаптер, маппинг доменных ошибок в gRPC-коды
    migrations/    # Goose SQL (встраиваются в бинарник)
  auth/            # те же слои: domain (PBKDF2), usecase, repository, transport, migrations
  gateway/
    httpapi/       # роутинг, DTO, валидация, JWT middleware, единый формат ошибок
    grpcclient/    # адаптеры gRPC-клиентов + маппинг gRPC → HTTP
pkg/               # jwt (HS256), money (копейки), env, migrate, grpcx
googlesheets/      # Code.gs + appsscript.json для Google Таблицы
scripts/           # gen-proto.sh, demo.sh (сценарий на curl)
testdata/          # пример банковской выгрузки CSV
```

Зависимости направлены внутрь: `domain` не знает ни о БД, ни о gRPC; `usecase`
работает через интерфейсы; адаптеры реализуют эти интерфейсы.

## Быстрый старт

Нужны Docker и Docker Compose.

```bash
cp .env.example .env          # поменяйте JWT_SECRET: openssl rand -hex 32
docker compose up -d --build  # postgres, redis, auth, ledger, gateway
curl http://localhost:8080/ping
# {"status":"ok"}
```

- Swagger UI: http://localhost:8080/docs (спецификация — `/swagger/openapi.yaml`, файл `api/openapi.yaml`)
- Полный сценарий на curl: `make demo` (или `sh scripts/demo.sh`)
- Логи: `make logs`; метрики кеша: `make metrics` (Ledger отдаёт Prometheus `/metrics` на порту 9100)

Миграции Goose применяются автоматически при старте Ledger и Auth (у каждого своя
таблица версий: `goose_ledger_version`, `goose_auth_version`). Данные PostgreSQL
лежат в томе `pgdata` и переживают `docker compose down` / `up`
(удалить всё: `docker compose down -v`).

### Публичный адрес (для Google Apps Script)

Apps Script выполняется на серверах Google и не видит `localhost`. Самый простой
вариант без регистрации — Cloudflare Quick Tunnel, он уже описан в compose:

```bash
make public
# или: docker compose --profile public up -d && docker compose logs tunnel | grep trycloudflare
# → https://random-words.trycloudflare.com
```

Подойдёт и `ngrok http 8080`, или VPS с открытым портом 8080.

## Переменные окружения

Все секреты и настройки берутся из окружения (`.env`, см. `.env.example`):

| Переменная | Сервис | Назначение |
|---|---|---|
| `DATABASE_URL` | ledger, auth | строка подключения PostgreSQL |
| `REDIS_ADDR` | ledger | адрес Redis, по умолчанию `localhost:6379` |
| `REDIS_DB` | ledger | номер БД Redis, по умолчанию `0` |
| `REDIS_PASSWORD` | ledger | пароль Redis (необязательно) |
| `REDIS_DIAL_TIMEOUT`, `REDIS_OP_TIMEOUT` | ledger | таймауты подключения и операции (300ms / 150ms), ретраев нет |
| `REDIS_BREAKER_FAILURES`, `REDIS_BREAKER_COOLDOWN` | ledger | ошибок подряд до размыкания (5) и пауза до пробного запроса (5s) |
| `REDIS_MAXMEMORY` | redis | лимит памяти Redis (64mb, политика `allkeys-lru`) |
| `LEDGER_METRICS_ADDR` | ledger | адрес Prometheus `/metrics` (`:9100`) |
| `REPORT_CACHE_TTL` | ledger | TTL кеша отчёта, по умолчанию `30s` |
| `BUDGETS_CACHE_TTL` | ledger | TTL кеша списка бюджетов, по умолчанию `20s` |
| `BULK_WORKERS` | ledger | размер worker pool для bulk/импорта |
| `JWT_SECRET` | auth, gateway | общий секрет HS256, ≥ 32 символов |
| `JWT_TTL`, `JWT_ISSUER` | auth, gateway | срок жизни и издатель токена |
| `PASSWORD_HASH_ITERATIONS` | auth | итерации PBKDF2-SHA256 |
| `LEDGER_GRPC_ADDR`, `AUTH_GRPC_ADDR` | gateway | адреса gRPC-сервисов |
| `GATEWAY_HTTP_ADDR`, `GATEWAY_BACKEND_TIMEOUT` | gateway | порт и таймаут вызовов |
| `LOG_LEVEL` | все | `debug`/`info`/`warn`/`error` |

## API

Публичные: `GET /ping`, `POST /api/auth/register`, `POST /api/auth/login`, `/docs`.
Все остальные требуют `Authorization: Bearer <JWT>`.

| Метод | Путь | Описание | Коды |
|---|---|---|---|
| POST | `/api/transactions` | добавить трату (проверка бюджета) | 201, 400, 401, 409, 500 |
| GET | `/api/transactions?from&to&category&limit&offset` | список | 200, 400, 401 |
| GET | `/api/transactions/export.csv?from&to&category` | экспорт CSV | 200, 401 |
| POST | `/api/transactions/import` | импорт CSV (multipart `file` или `text/csv`) | 200, 400, 401 |
| POST | `/api/transactions/bulk` | массовое добавление (worker pool) | 200, 400, 401 |
| POST | `/api/budgets` | upsert месячного бюджета категории | 201, 400, 401 |
| GET | `/api/budgets` | список бюджетов | 200, 401 |
| GET | `/api/reports/summary?from=YYYY-MM-DD&to=YYYY-MM-DD` | сводный отчёт, заголовок `X-Cache` | 200, 400, 401 |

Суммы принимаются числом (`1500.5`) или строкой (`"1 500,50"`), внутри хранятся в
копейках (`BIGINT`) — без ошибок округления float. Категории нормализуются
(`" Продукты "` → `"продукты"`). Если `date` не передана — берётся сегодняшняя.

### Единый формат ошибок

```json
{"error": {"code": "validation_error", "message": "request validation failed",
           "fields": {"amount": "must be greater than 0"}}}
```

Коды: `validation_error`/`invalid_json` (400), `unauthorized` (401),
`budget_exceeded`/`already_exists` (409), `payload_too_large` (413),
`service_unavailable` (503), `timeout` (504), `internal_error` (500 — детали не раскрываются).

Маппинг gRPC → HTTP (`internal/gateway/grpcclient/errors.go`):
`InvalidArgument→400`, `Unauthenticated→401`, `PermissionDenied→403`, `NotFound→404`,
`FailedPrecondition→409 budget_exceeded`, `AlreadyExists→409`, `ResourceExhausted→429`,
`Unavailable→503`, `DeadlineExceeded→504`, прочее → `500`.

### Примеры cURL

```bash
API=http://localhost:8080

# регистрация и логин
curl -X POST $API/api/auth/register -H 'Content-Type: application/json' \
  -d '{"email":"me@example.com","password":"supersecret"}'
TOKEN=$(curl -s -X POST $API/api/auth/login -H 'Content-Type: application/json' \
  -d '{"email":"me@example.com","password":"supersecret"}' | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')

# вызов защищённого API
curl -X POST $API/api/budgets -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"category":"Продукты","limit":3000}'
# 201 {"category":"продукты","limit":3000,"updated_at":"..."}

curl -X POST $API/api/transactions -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"amount":2500,"category":"Продукты","description":"Закупка","date":"2026-12-14"}'
# 201 {"id":1,"amount":2500,"category":"продукты",...}

curl -X POST $API/api/transactions -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"amount":800,"category":"Продукты","date":"2026-12-14"}'
# 409 {"error":{"code":"budget_exceeded","message":"budget exceeded for category \"продукты\": limit 3000.00, already spent 2500.00, attempted 800.00, available 500.00"}}

curl -i "$API/api/reports/summary?from=2026-12-01&to=2026-12-31" -H "Authorization: Bearer $TOKEN"
# X-Cache: MISS — первый раз, X-Cache: HIT — повторно

curl "$API/api/transactions/export.csv?from=2026-12-01" -H "Authorization: Bearer $TOKEN" -o transactions.csv
curl -X POST $API/api/transactions/import -H "Authorization: Bearer $TOKEN" -F file=@testdata/bank_export_example.csv
curl -X POST $API/api/transactions/bulk -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '[{"amount":100,"category":"Кафе"},{"amount":200,"category":"Такси"}]'
```

Пример ответа импорта (`testdata/bank_export_example.csv` содержит 3 ошибочные строки):

```json
{"total":9,"created":6,"failed":3,"errors":[
  {"row":7,"message":"date: cannot parse \"31.13.2026\""},
  {"row":8,"message":"amount: cannot parse \"abc\""},
  {"row":9,"message":"validation failed: category: is required"}]}
```

## Бизнес-логика

**Бюджет** — месячный лимит на категорию (upsert по `(user_id, category)`).
При добавлении траты Ledger в одной транзакции БД:
берёт advisory-lock на `(user, category)` → читает бюджет → суммирует траты за
календарный месяц даты операции → если `потрачено + сумма > лимит`, возвращает
`FailedPrecondition` (HTTP 409) и ничего не пишет. Блокировка исключает гонку, когда
два параллельных запроса вместе превышают лимит.

**Отчёт** `/api/reports/summary` — траты по категориям, общий итог, количество,
процент выполнения бюджета. Для периода из нескольких месяцев бюджет категории
умножается на число затронутых календарных месяцев. Категории с бюджетом, но без
трат, тоже попадают в отчёт.

**Кеш (Redis)** — см. раздел «Redis: key-value кеш» ниже.

**CSV-импорт** — заголовок по-английски или по-русски (`Дата операции;Сумма операции;Категория;Описание`),
разделитель `,`/`;`/таб, BOM от Excel, даты `YYYY-MM-DD`/`DD.MM.YYYY[ HH:MM[:SS]]`,
отрицательные суммы банка → расход. Ошибочные строки не прерывают импорт и
возвращаются с номерами строк. Лимит — 10 000 строк.

**Bulk / worker pool** (`usecase.createMany`) — `BULK_WORKERS` горутин читают индексы
из канала; каждая пишет результат только в свою ячейку слайса (без мьютексов и
гонок). Отмена через `context`: продюсер перестаёт выдавать задания, воркеры
пропускают оставшиеся, необработанные строки помечаются `cancelled`. Каждая строка
проходит ту же проверку бюджета, поэтому параллельная запись не превышает лимит
(это проверяет тест `TestBulkCreateRespectsBudgetUnderConcurrency` под `-race`).
Строки обрабатываются параллельно, поэтому если две строки одной категории вместе
превышают лимит, какая из них будет отклонена, заранее не определено.

**Auth** — пароли: PBKDF2-HMAC-SHA256 (stdlib Go 1.24, соль 16 байт).
JWT HS256 (`pkg/jwt`, без внешних зависимостей): проверяются подпись (constant-time),
алгоритм (`alg: none` отвергается), `iss` и `exp`. Неверный email и неверный пароль
дают одинаковую ошибку.

## Redis: key-value кеш (задание по нереляционным БД)

Redis подключён в Ledger как необязательный кеш «ключ → значение» с TTL для отчётов и
списков бюджетов. Gateway не менялся — кеш прозрачен. Главное правило: **Redis ускоряет,
но не может сломать запрос** — данные всегда есть в PostgreSQL.

**Где код**

| Что | Файл |
|---|---|
| конфиг из env, клиент go-redis (таймауты, без ретраев), `PING` и лог при старте | `internal/ledger/cache/redis/config.go` |
| ключи, JSON, breaker, метрики, `GET` / `SET … EX` / `DEL` | `internal/ledger/cache/redis/cache.go`, `metrics.go` |
| circuit breaker (N ошибок подряд → open → один пробный запрос) | `pkg/breaker` |
| версия отчёта в PostgreSQL, снимок REPEATABLE READ | `internal/ledger/repository/postgres`, миграция `00002_report_versions.sql` |
| cache-aside в `Summary` и `ListBudgets` | `internal/ledger/usecase/service.go` |
| тесты: miniredis (быстрые) и Testcontainers (настоящие Redis и PostgreSQL) | `cache_test.go`, `integration_test.go` |

**Запуск Redis:** `docker compose up -d` или отдельно
`docker run -p 6379:6379 --name cashcraft-redis -d redis:7-alpine`.
В compose Redis работает как чистый кеш: без сохранения на диск, `maxmemory 64mb`,
`maxmemory-policy allkeys-lru`.

**Конфигурация:** `REDIS_ADDR` (`localhost:6379`), `REDIS_DB` (`0`), `REDIS_PASSWORD`
(необязательно), TTL, таймауты и параметры breaker — см. таблицу переменных выше.
При старте Ledger делает `PING`:

```
{"level":"INFO","msg":"redis connected","addr":"redis:6379","db":0,"report_ttl":"30s","budgets_ttl":"20s","op_timeout":"150ms","breaker_failures":5}
```

Если Redis не ответил, Ledger всё равно стартует (`redis unavailable at start, working
without cache until it recovers`) и начнёт пользоваться кешем, как только Redis появится.

### Ключи

| Ключ | Значение | TTL | Сброс |
|---|---|---|---|
| `report:summary:<user>:v<N>:<from>:<to>` | JSON отчёта | 30 с | версия `N` меняется в БД при записи |
| `budgets:all:<user>` | JSON списка бюджетов | 20 с | `DEL` после `SetBudget` |

`user_id` есть в каждом ключе: API многопользовательское (JWT).

### Отчёт: версия в БД и снимок

Версия отчёта хранится в PostgreSQL (`report_versions`) и увеличивается **в той же
транзакции**, что и запись траты или бюджета. Отдельного шага «сбросить кеш», который
мог бы не выполниться, нет: коммит записи и смена ключа происходят атомарно. Это
работает и при нескольких экземплярах Ledger.

`GetSummary(from, to)`:
1. `SELECT version FROM report_versions` (поиск по первичному ключу) → `N`.
2. `GET report:summary:<user>:vN:<from>:<to>` → нашли: **hit**, отдаём.
3. Не нашли: в одной транзакции **REPEATABLE READ, READ ONLY** читаем версию,
   `SUM(amount) GROUP BY category` за интервал и бюджеты. Строим отчёт и делаем
   `SET … EX 30` **под версией из этого снимка** (**miss → set**).



### Бюджеты

`ListBudgets`: `GET budgets:all:<user>` → hit, или чтение из PostgreSQL и `SET … EX 20`.
Пустой список тоже кешируется. После `SetBudget` выполняется `DEL budgets:all:<user>`.
Если `DEL` не прошёл (Redis недоступен), устаревший список живёт не дольше 20 с. Это
видно по метрике `invalidate{result="error|bypass"}` и предупреждению в логе с причиной.
Отчёт кешированный список **не** использует: бюджеты для отчёта читаются в том же
снимке, что и траты. Версию для списка бюджетов не храним: её проверка стоила бы
столько же, сколько сам запрос к БД, поэтому достаточно `DEL` и короткого TTL.

### Отказоустойчивость

- **Таймауты без ретраев.** Дефолты go-redis — 5 с на подключение, 3 с на чтение и 3
  повтора. При зависшем Redis запрос ждал бы десятки секунд, и клиент получил бы 504
  от Gateway. У нас 300 мс на подключение, 150 мс на операцию, `MaxRetries: -1`
  (в go-redis v9 значение `0` означает «по умолчанию 3»), плюс собственный
  `context.WithTimeout` на каждый вызов.
- **Circuit breaker** (`pkg/breaker`). После 5 ошибок подряд Redis обходится
  (`bypass`) без единого сетевого вызова. Через 5 с пропускается **ровно один**
  пробный запрос: успех закрывает breaker, ошибка открывает его снова. Отмена
  запроса клиентом не считается ошибкой Redis.
- **Битое значение** в кеше считается промахом (`corrupt`), не открывает breaker и
  перезаписывается следующим `SET`.
- Любая ошибка Redis — это промах: ответ считается из PostgreSQL, причина пишется в
  лог на уровне Warn.

### Метрики

`GET :9100/metrics` (Prometheus):

```
ledger_cache_operations_total{cache="report",op="get",result="hit"}        12
ledger_cache_operations_total{cache="report",op="get",result="miss"}        4
ledger_cache_operations_total{cache="report",op="get",result="error"}       3
ledger_cache_operations_total{cache="report",op="get",result="bypass"}      7
ledger_cache_operations_total{cache="report",op="set",result="ok"}          4
ledger_cache_operations_total{cache="budgets",op="invalidate",result="error"} 0
ledger_cache_breaker_state 0          # 0 closed, 1 open, 2 half-open
ledger_cache_operation_duration_seconds_bucket{op="get",le="0.001"} ...
```

`result` для `get`: `hit | miss | error | bypass | corrupt`; для `set` и `invalidate`:
`ok | error | bypass`. Поэтому сообщения hit/miss выведены на уровень Debug
(`LOG_LEVEL=debug`), а переходы breaker и ошибки пишутся на уровне Warn.


## Тесты

```bash
make test     # в Docker: генерирует proto, go test -race ./..., пишет cover.out
# или локально, если установлены protoc, protoc-gen-go, protoc-gen-go-grpc:
make test-local
go tool cover -func=cover.out
```

- table-driven тесты домена: валидация, `CheckBudget`, границы месяца, период,
  построение отчёта, разбор CSV (рус./англ. выгрузки, ошибки по строкам), round-trip экспорта;
- use case с in-memory фейками: правило бюджета (409 и отсутствие записи),
  cache hit/miss/инвалидация, worker pool под нагрузкой и отмена по `context`;
- HTTP-хендлеры через `httptest`: 201/400/401/409/500, JWT middleware, multipart-импорт, bulk;
- Redis-кеш на miniredis: hit/miss, TTL, `DEL`, формат ключей, версии; ошибки
  Redis открывают breaker, пробный запрос его закрывает; битое значение — `corrupt`
  без размыкания; отмена клиентом не считается ошибкой; метрики;
- breaker: переходы состояний, ровно один пробный запрос при 50 конкурентных вызовах;
- use case: отчёт сохраняется под версией снимка (гонка из вопроса ревьюера),
  отказ кеша не ломает запросы, отчёт не использует кешированный список бюджетов;
- маппинг gRPC → HTTP; JWT (подделка подписи, `alg:none`, истечение); PBKDF2.

Интеграционные тесты на Testcontainers (нужен Docker):

```bash
make test-integration   # go test -tags integration ./internal/ledger/...
```

- `TestRealRedisHitMissTTLInvalidation`: настоящий Redis, hit, miss, истечение TTL, `DEL`.
- `TestRedisOutage`: `CLIENT PAUSE` (зависший Redis) — 10 запросов укладываются меньше
  чем в 1 с (3 таймаута, затем bypass), после паузы один пробный запрос закрывает breaker.
  Затем контейнер останавливается — запросы всё равно быстро отвечают.
- `TestConcurrentSpendingAcrossTwoInstances`: два экземпляра Ledger (два пула к одной
  БД) делают 40 параллельных трат по 1000 при лимите 10 000 — проходит ровно 10, а
  версия отчёта равна 11 (откаченные транзакции её не меняют).
- `TestSummaryCacheEndToEnd`: PostgreSQL и Redis: miss → hit → запись в **другом**
  экземпляре → miss со свежими данными → Redis остановлен → ответ из БД.

**CI** (GitHub Actions, `.github/workflows/ci.yml`) запускается на push в `main` и на
каждый pull request: генерация proto, `go vet`, юнит-тесты с `-race` и `cover.out`
(артефакт), интеграционные тесты на Testcontainers, сборка Docker-образов.

`gen/`, `cover.out`, видео и xlsx не хранятся в репозитории (`.gitignore`): код gRPC
генерируется командой `make proto` локально и в CI. `go.sum` коммитится.

## Google Таблицы

1. Поднимите стек с публичным адресом: `make public`, скопируйте URL `https://…trycloudflare.com`.
2. Создайте новую Google Таблицу → **Расширения → Apps Script**.
3. Вставьте содержимое `googlesheets/Code.gs` в `Code.gs`. (Необязательно: в
   настройках проекта включите показ `appsscript.json` и замените его файлом из репозитория.)
4. Сохраните, обновите таблицу — появится меню **💰 Финансы**.
5. **1. Создать листы** → на листе «Настройки» укажите `API URL` и `Email`.
6. **2. Регистрация** (или **3. Войти**) — пароль спрашивается диалогом, токен
   сохраняется в UserProperties скрипта, не в ячейках. При первом запуске Google
   попросит разрешения (внешние запросы, триггеры).
7. Лист «Бюджеты»: `Продукты | 3000` → **Отправить бюджеты**.
8. Лист «Транзакции»: `2026-12-14 | Продукты | 2500 | Закупка` → **Отправить новые транзакции**.
   В колонке «Статус» появится `✅ сохранено` и ID, а при превышении — `⛔ превышен бюджет: …`.
9. **Сформировать отчёт** — лист «Отчёт» заполнится итогами, таблицей по категориям
   (превышенные подсвечены) и круговой диаграммой; видно, пришёл ли ответ из кеша.
10. **Включить автоотправку при вводе** — installable onEdit-триггер отправляет строку,
    как только заполнены дата/категория/сумма (простой `onEdit` не может делать UrlFetch).

Строки с заполненным ID повторно не отправляются, так что синхронизацию можно запускать сколько угодно раз.


