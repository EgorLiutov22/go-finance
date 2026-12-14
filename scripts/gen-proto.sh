set -eu
cd "$(dirname "$0")/.."
rm -rf gen
mkdir -p gen
for f in proto/ledger/v1/ledger.proto proto/auth/v1/auth.proto; do
  protoc -I proto \
    --go_out=. --go_opt=module=expense-tracker \
    --go-grpc_out=. --go-grpc_opt=module=expense-tracker \
    "${f#proto/}"
done
echo "proto generated into ./gen"
