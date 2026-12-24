
set -u
API=${API:-http://localhost:8080}
EMAIL=${EMAIL:-demo$(date +%s)@example.com}
PASS=${PASS:-supersecret}
MONTH_FROM=$(date +%Y-%m-01)
TODAY=$(date +%Y-%m-%d)

step() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
call() { curl -s -w '\n-> HTTP %{http_code}\n' "$@"; }

step "GET /ping"
call "$API/ping"

step "Без токена — 401"
call "$API/api/transactions"

step "Регистрация $EMAIL"
call -X POST "$API/api/auth/register" -H 'Content-Type: application/json' \
  -d "{\"email\":\"$EMAIL\",\"password\":\"$PASS\"}"

step "Логин"
TOKEN=$(curl -s -X POST "$API/api/auth/login" -H 'Content-Type: application/json' \
  -d "{\"email\":\"$EMAIL\",\"password\":\"$PASS\"}" | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')
echo "token: $(echo "$TOKEN" | cut -c1-25)..."
AUTH="Authorization: Bearer $TOKEN"

step "Бюджет «Продукты» = 3000 в месяц (upsert)"
call -X POST "$API/api/budgets" -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"category":"Продукты","limit":3000}'

step "GET /api/budgets дважды — в /metrics: budgets get miss, затем hit"
call "$API/api/budgets" -H "$AUTH"
call "$API/api/budgets" -H "$AUTH"

step "Трата 2500 — 201"
call -X POST "$API/api/transactions" -H "$AUTH" -H 'Content-Type: application/json' \
  -d "{\"amount\":2500,\"category\":\"Продукты\",\"description\":\"Закупка\",\"date\":\"$TODAY\"}"

step "Трата 800 — превышение лимита, 409, запись не создаётся"
call -X POST "$API/api/transactions" -H "$AUTH" -H 'Content-Type: application/json' \
  -d "{\"amount\":800,\"category\":\"Продукты\",\"date\":\"$TODAY\"}"

step "Невалидная трата — 400"
call -X POST "$API/api/transactions" -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"amount":-5,"date":"14.12.2026"}'

step "Отчёт — первый вызов (X-Cache: MISS)"
curl -s -D - -o /dev/null "$API/api/reports/summary?from=$MONTH_FROM&to=$TODAY" -H "$AUTH" | grep -i x-cache
step "Отчёт — повторный вызов (X-Cache: HIT)"
curl -s -D - "$API/api/reports/summary?from=$MONTH_FROM&to=$TODAY" -H "$AUTH" | grep -i -E 'x-cache|^\{'

step "Импорт CSV банка (с ошибочными строками)"
call -X POST "$API/api/transactions/import" -H "$AUTH" -F "file=@$(dirname "$0")/../testdata/bank_export_example.csv"

step "Bulk: 3 траты конкурентно"
call -X POST "$API/api/transactions/bulk" -H "$AUTH" -H 'Content-Type: application/json' \
  -d "[{\"amount\":100,\"category\":\"Кафе\",\"date\":\"$TODAY\"},{\"amount\":200,\"category\":\"Такси\",\"date\":\"$TODAY\"},{\"amount\":0,\"category\":\"Кафе\"}]"

step "Отчёт после записи — кеш инвалидирован (MISS)"
curl -s -D - -o /dev/null "$API/api/reports/summary?from=$MONTH_FROM&to=$TODAY" -H "$AUTH" | grep -i x-cache

step "Экспорт CSV"
curl -s "$API/api/transactions/export.csv" -H "$AUTH"

step "Ключи в Redis (если стек запущен через docker compose)"
if command -v docker >/dev/null 2>&1 && docker compose ps redis >/dev/null 2>&1; then
  for k in $(docker compose exec -T redis redis-cli --raw KEYS '*'); do
    printf '%-55s TTL=%s\n' "$k" "$(docker compose exec -T redis redis-cli TTL "$k")"
  done
  echo; docker compose logs ledger 2>/dev/null | grep -E "redis connected|breaker" | tail -5
else
  echo "docker compose недоступен — пропускаю"
fi

step "Метрики кеша (Prometheus, Ledger :9100)"
curl -s "${METRICS:-http://localhost:9100}/metrics" | grep '^ledger_cache' || echo "метрики недоступны"
