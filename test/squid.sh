#!/bin/sh
# Tests squidgate and the intercept example with the Squid image that the example
# uses. Needs Go, Docker and openssl.
set -eu
cd "$(dirname "$0")/.."

image=$(sed -n 's/^ *image: *\(.*squid-docker:.*\)$/\1/p' examples/intercept/compose.yaml)
[ -n "$image" ] || { echo "no Squid image found in compose.yaml" >&2; exit 1; }
echo "Using $image"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
chmod 755 "$tmp"

CGO_ENABLED=0 GOOS=linux go test -c -tags squid -o "$tmp/squidgate.test" ./cmd/squidgate
docker run --rm --user proxy -v "$tmp:/t:ro" --entrypoint /t/squidgate.test "$image" \
    -test.v -test.run '^TestSquid' -test.timeout 5m

echo "Checking the example squid.conf"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=test" \
    -keyout "$tmp/key.pem" -out "$tmp/cert.pem" 2>/dev/null
mkdir "$tmp/ssl"
cat "$tmp/cert.pem" "$tmp/key.pem" > "$tmp/ssl/ca.pem"
docker run --rm \
    -v "$PWD/examples/intercept/squid/conf:/conf:ro" \
    -v "$PWD/examples/intercept/squid/policies:/etc/squid/policies:ro" \
    -v "$tmp/ssl:/etc/squid/ssl:ro" \
    --entrypoint squid "$image" -k parse -f /conf/squid.conf > "$tmp/parse.log" 2>&1 ||
    { cat "$tmp/parse.log"; exit 1; }
if grep -E 'ERROR|FATAL|WARNING' "$tmp/parse.log"; then
    exit 1
fi
echo "OK"
