#!/usr/bin/env bash
# Demo C — a real container image build through Aheadloop (Docker
# BuildKit via the daemon; no registry push), observed in the live web UI.
# The workspace is examples/go-service plus a small command and a
# multi-stage Dockerfile written by this script.
. "$(dirname "$0")/demo-lib.sh"
demo_setup image
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir image-build) || exit 2

WS=$(workspace "$ROOT/examples/go-service" ws)
mkdir -p "$WS/cmd/quote"
cat >"$WS/cmd/quote/main.go" <<'GO'
// Command quote prints a total; --check verifies it (smoke test).
package main

import (
	"fmt"
	"os"

	"example.com/goservice/pricing"
)

func main() {
	total, err := pricing.Total([]pricing.Item{{SKU: "bk-1", Quantity: 2, Price: 1250}}, 1900)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("total", total)
	if len(os.Args) > 1 && os.Args[1] == "--check" && total != 2975 {
		fmt.Println("unexpected total")
		os.Exit(1)
	}
}
GO
cat >"$WS/Dockerfile" <<DOCKER
FROM $GOIMAGE AS build
WORKDIR /src
COPY go.mod ./
COPY pricing ./pricing
COPY api ./api
COPY cmd ./cmd
ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOTOOLCHAIN=local GOPROXY=off
RUN go build -trimpath -o /out/quote ./cmd/quote

FROM alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
COPY --from=build /out/quote /usr/local/bin/quote
USER 65534
ENTRYPOINT ["/usr/local/bin/quote"]
DOCKER
cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "demo-image"},
 "defaults": {"image": "$GOIMAGE", "timeout_seconds": 600, "cpus": 2, "memory_mb": 2048, "network": "none"},
 "checks": [
  {"name": "unit", "run": ["go", "test", "./..."], "env": {"GOCACHE": "/tmp/gocache", "GOFLAGS": "-buildvcs=false", "GOTOOLCHAIN": "local", "GOPROXY": "off", "CGO_ENABLED": "0"}, "reuse": "result"},
  {"name": "image", "kind": "image", "build": {"context": ".", "dockerfile": "Dockerfile"}},
  {"name": "smoke", "image_from": "image", "inputs": ["go.mod"], "run": ["/usr/local/bin/quote", "--check"], "reuse": "result"}
 ]}
JSON
(cd "$WS" && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm image && al init --approve >/dev/null && al session start --agent demo-c >/dev/null)
al ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
UIPID=$!
trap 'kill $UIPID 2>/dev/null || true; demo_cleanup' EXIT
for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
[ -n "$LINK" ] || { cat "$TMP/ui.out" "$TMP/ui.err" >&2; exit 1; }
cd "$ROOT/frontend"
AL_BIN="$BIN" AL_HOME="$H" AL_WS="$WS" AL_LINK="$LINK" AL_SHOTS="$SHOTS" AL_OUT="$TMP/build-results.json" pnpm exec playwright test e2e/build.spec.ts
cat "$TMP/build-results.json"
echo
IMG=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["first_artifact"])' "$TMP/build-results.json")
"$BIN" --home "$H" artifacts inspect "$IMG"
echo "demo-image-build: passed (home $H; screenshots in $SHOTS)"
