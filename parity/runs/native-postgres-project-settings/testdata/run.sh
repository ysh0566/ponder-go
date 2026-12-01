#!/usr/bin/env bash
# Run as an unprivileged user from the Go repository root.
set -euo pipefail
umask 077
here=$(cd "$(dirname "$0")" && pwd)
bin=${PONDER_TEST_POSTGRES_BINDIR:-$(pg_config --bindir)}
work=$(mktemp -d)
cleanup() {
  if [[ -f "$work/data/postmaster.pid" ]]; then
    "$bin/pg_ctl" -D "$work/data" -m fast -w stop >/dev/null || return 1
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=fixture-ca -keyout "$work/ca.key" -out "$work/ca.crt" >/dev/null 2>&1
for identity in server project_user; do
  openssl req -newkey rsa:2048 -nodes -subj "/CN=$identity" -keyout "$work/$identity.key" -out "$work/$identity.csr" >/dev/null 2>&1
  purpose=clientAuth
  if [[ $identity == server ]]; then purpose=serverAuth; fi
  echo "extendedKeyUsage=$purpose" > "$work/$identity.ext"
  if [[ $identity == server ]]; then echo 'subjectAltName=IP:127.0.0.1,DNS:localhost' >> "$work/$identity.ext"; fi
  openssl x509 -req -in "$work/$identity.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial -days 1 -extfile "$work/$identity.ext" -out "$work/$identity.crt" >/dev/null 2>&1
done
"$bin/initdb" -D "$work/data" --no-locale -U project_user --auth=trust >/dev/null
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
cat > "$work/data/postgresql.auto.conf" <<CONFIG
listen_addresses='127.0.0.1'
unix_socket_directories=''
port=$port
shared_buffers='16MB'
ssl=on
ssl_cert_file='../server.crt'
ssl_key_file='../server.key'
ssl_ca_file='../ca.crt'
CONFIG
echo 'hostssl all project_user 127.0.0.1/32 cert' > "$work/data/pg_hba.conf"
if ! "$bin/pg_ctl" -D "$work/data" -l "$work/server.log" -w start >/dev/null; then
  tail -12 "$work/server.log" >&2
  exit 1
fi
python3 - "$work" "$port" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1])
url = f'postgres://project_user@127.0.0.1:{sys.argv[2]}/postgres?application_name=go_project_probe'
ssl = {k: (root / name).read_text() for k, name in [('ca','ca.crt'),('cert','project_user.crt'),('key','project_user.key')]}
ssl['servername'] = 'localhost'
(root/'ponder.json').write_text(json.dumps({'database':{'kind':'postgres','connectionString':url,'poolConfig':{'ssl':ssl,'connectionTimeoutMillis':1200}}}))
PY
export PONDER_TLS_PROJECT="$work/ponder.json"
pkg=./parity/runs/native-postgres-project-settings/testdata
go run "$pkg" "$PONDER_TLS_PROJECT"
go run -race "$pkg" "$PONDER_TLS_PROJECT"
if ! ../ponder-upstream/packages/core/node_modules/.bin/vitest run --config "$here/vitest.config.mjs"; then
  tail -15 "$work/server.log" >&2
  exit 1
fi
