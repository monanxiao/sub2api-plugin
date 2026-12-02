#!/usr/bin/env sh
set -eu
if [ "$#" -eq 1 ] && [ "$1" = '--build-only' ]; then
  sign=false
elif [ "$#" -eq 0 ]; then
  : "${SIGNING_KEY:?Set SIGNING_KEY to the existing IQ Guard Ed25519 private key path}"
  case "$SIGNING_KEY" in
    /*) ;;
    *) SIGNING_KEY="$PWD/$SIGNING_KEY" ;;
  esac
  sign=true
else
  printf 'Usage: %s [--build-only]\n' "$0" >&2
  exit 2
fi
cd "$(dirname "$0")"

go test -mod=readonly ./...
go vet -mod=readonly ./...
(
  cd login-worker
  npm ci --omit=dev --ignore-scripts --no-audit --no-fund
)
tar -czf assets/worker.tar.gz --exclude=node_modules/.cache --exclude=node_modules/.bin -C login-worker managed.cjs lib node_modules
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w -buildid=' -o "runtimes/linux-$arch/iqguard" ./cmd/iqguard
done
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w -buildid=' -o runtimes/windows-amd64/iqguard.exe ./cmd/iqguard

if [ "$sign" = true ]; then
  go run -mod=readonly ./tools/pack -key "$SIGNING_KEY"
  node tools/release/prepare.cjs
fi
