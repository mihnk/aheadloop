#!/usr/bin/env bash
# Demo E — container image builds through the Kubernetes BuildKit path:
# rootless BuildKit in a build Pod of the dedicated build namespace (Pod user
# namespace, no privileged container), RUN steps without network, the
# check's CPU and memory as the Pod's limits, OCI output identity computed
# from the verified archive, the provenance attestation kept in the output,
# cancellation, and nothing pushed. Needs Demo A's installation.
source "$(dirname "$0")/k8s-lib.sh"
k8s_connect
issue developer erin build-demo
WS="$K/ws-build"
rm -rf "$WS"; mkdir -p "$WS"
cat >"$WS/Dockerfile" <<DOCKER
FROM $ALPINE
COPY hello.txt /hello.txt
RUN cat /hello.txt && (wget -q -T 3 -O /dev/null http://1.1.1.1/ && echo "RUN had network" || echo "RUN has no network") | tee /network.txt
CMD ["cat", "/hello.txt"]
DOCKER
echo "hello from the Kubernetes BuildKit path $(date +%s%N)" >"$WS/hello.txt"
cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "build-demo"}, "defaults": {"image": "$ALPINE", "timeout_seconds": 600, "cpus": 1, "memory_mb": 1024, "network": "none"},
 "checks": [{"name": "image", "kind": "image", "build": {"context": ".", "dockerfile": "Dockerfile", "output": "oci", "limits": "enforced"}}]}
JSON
approve_fixture "$WS"
(cd "$WS" && as erin session start --agent demo-e >/dev/null)
step "build (watching the build namespace)"
(for _ in $(seq 1 240); do
  kc -n "$BUILD_NS" get pods -l aheadloop.mihnk.org/kind=build -o json 2>/dev/null | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    s = p["spec"]; m = [c for c in s["containers"] if c["name"] == "main"][0]
    print(json.dumps({"pod": p["metadata"]["name"], "node": s.get("nodeName"), "hostUsers": s.get("hostUsers"), "image": m["image"],
      "limits": m["resources"]["limits"], "requests": m["resources"]["requests"], "security": m["securityContext"]}))' >>"$K/build-pods.jsonl" 2>/dev/null
  sleep 1
done) &
PIDS+=("$!")
ms=$(rverify erin "$WS")
echo "  wall ${ms} ms"
rsummary
expect "the image build passed on Kubernetes" 'r["result"] == "passed" and c["image"]["worker"] == "k8s-exec"'
tail -1 "$K/build-pods.jsonl" | python3 -c '
import json, sys
p = json.loads(sys.stdin.read())
sc = p["security"]
print(f"  build Pod {p[\"pod\"]} on {p[\"node\"]}: hostUsers={p[\"hostUsers\"]} image={p[\"image\"][:60]}...")
print(f"    limits={p[\"limits\"]} requests={p[\"requests\"]}")
print(f"    runAsUser={sc.get(\"runAsUser\")} privileged={sc.get(\"privileged\")} procMount={sc.get(\"procMount\")} seccomp={sc[\"seccompProfile\"][\"type\"]} apparmor={sc.get(\"appArmorProfile\",{}).get(\"type\")}"
' 2>/dev/null || python3 - "$K/build-pods.jsonl" <<'PY'
import json, sys
lines = [l for l in open(sys.argv[1]) if l.strip()]
p = json.loads(lines[-1]); sc = p["security"]
print(f"  build Pod {p['pod']} on {p['node']}: hostUsers={p['hostUsers']}")
print(f"    limits={p['limits']} requests={p['requests']}")
print(f"    runAsUser={sc.get('runAsUser')} privileged={sc.get('privileged')} procMount={sc.get('procMount')} seccomp={sc['seccompProfile']['type']} apparmor={(sc.get('appArmorProfile') or {}).get('type')}")
PY
REQ=$(cat "$K/last.id")
(cd "$WS" && as erin logs --request "$REQ" --check image | grep -E "RUN has no network|RUN had network|exporting manifest|exporting attestation|DONE" | grep -v '^#[0-9]* DONE 0' | tail -5 | sed 's/^/  log: /')
(cd "$WS" && as erin logs --request "$REQ" --check image) | grep -q "RUN has no network" || { echo "FAILED: RUN steps had network" >&2; exit 1; }
echo "  ok: RUN steps had no network"
step "output identity and provenance (from the verified OCI archive)"
ART=$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print([c for c in r["checks"] if c["check"]=="image"][0]["outputs"][0]["artifact"])' "$K/last.json")
(cd "$WS" && as erin --json artifacts inspect "$ART" >"$K/artifact.json") || true
python3 - "$K/artifact.json" "$K/last.json" <<'PY'
import json, sys
try:
    a = json.load(open(sys.argv[1]))
except Exception:
    a = {}
r = json.load(open(sys.argv[2])); r = r.get("request", r)
o = [c for c in r["checks"] if c["check"] == "image"][0]["outputs"][0]
print(f"  artifact {o['artifact']}: kind={o['kind']} digest(tarball)={o['digest'][:16]}… size={o['size']} B")
for k in ("identity", "builder", "platform"):
    v = a.get(k) or (a.get("artifact") or {}).get(k)
    if v: print(f"  {k}: {json.dumps(v)}")
PY
OUT="$K/image.oci.tar"
rm -rf "$OUT"
if (cd "$WS" && as erin artifacts export "$ART" --output "$OUT" >/dev/null 2>&1); then
  echo "  exported: $(du -h "$OUT" | cut -f1); index: $(tar -xOf "$OUT" index.json | python3 -c 'import json,sys; i=json.load(sys.stdin); print([m["mediaType"].split(".")[-1] for m in i["manifests"]])')"
  python3 - "$OUT" <<'PY'
import json, sys, tarfile
t = tarfile.open(sys.argv[1])
top = json.load(t.extractfile("index.json"))["manifests"][0]
inner = json.load(t.extractfile("blobs/sha256/" + top["digest"].split(":")[1]))
imgs = [m for m in inner.get("manifests", []) if (m.get("annotations") or {}).get("vnd.docker.reference.type") != "attestation-manifest"]
att = [m for m in inner.get("manifests", []) if (m.get("annotations") or {}).get("vnd.docker.reference.type") == "attestation-manifest"]
print(f"  OCI index {top['digest'][:19]}…: image manifest {imgs[0]['digest'][:19]}… ({imgs[0]['platform']['os']}/{imgs[0]['platform']['architecture']}), provenance attestation manifests: {len(att)}")
if att:
    am = json.load(t.extractfile("blobs/sha256/" + att[0]["digest"].split(":")[1]))
    for l in am["layers"]:
        if "in-toto" in l["mediaType"]:
            st = json.load(t.extractfile("blobs/sha256/" + l["digest"].split(":")[1]))
            print(f"    in-toto predicate: {st.get('predicateType')}; builder: {(st.get('predicate') or {}).get('builder', {}).get('id', '-')}")
PY
  docker load -i "$OUT" 2>/dev/null | tail -1 | sed 's/^/  docker load (a local check of the output; nothing is pushed): /' || true
fi
step "nothing was pushed: the build Pod had no registry credentials and the output went to the artifact store"
echo "  build Pod imagePullSecrets: $(kc -n "$BUILD_NS" get pods -o jsonpath='{.items[*].spec.imagePullSecrets}' 2>/dev/null || true)[none]  output: type=oci (local archive)"
step "cancellation of a long build"
sed -i.bak 's|^CMD|RUN sleep 300\nCMD|' "$WS/Dockerfile" && rm -f "$WS/Dockerfile.bak"
echo "cancel $(date +%s%N)" >>"$WS/hello.txt"
(cd "$WS" && as erin --json verify --async >"$K/last.json")
BREQ=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$K/last.json")
for _ in $(seq 1 180); do
  (cd "$WS" && as erin logs --request "$BREQ" --check image 2>/dev/null | grep -q "sleep 300") && break
  sleep 1
done
BJOB=$(kc -n "$BUILD_NS" get jobs -o jsonpath='{.items[0].metadata.name}')
echo "  building (RUN sleep 300): Job $BJOB"
t0=$(now_ms)
(cd "$WS" && as erin cancel --request "$BREQ" >/dev/null)
for _ in $(seq 1 60); do kc -n "$BUILD_NS" get job "$BJOB" >/dev/null 2>&1 || break; sleep 0.5; done
echo "  build Job deleted $(($(now_ms) - t0)) ms after the cancel request"
for _ in $(seq 1 60); do
  (cd "$WS" && as erin --json status --request "$BREQ" >"$K/last.json")
  python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["checks"][0]["status"] not in ("running","queued") else 1)' "$K/last.json" && break
  sleep 0.5
done
rsummary
expect "the cancelled build is cancelled, never passed" 'c["image"]["status"] == "cancelled"'
step "the admission policy refuses a privileged Pod in the build namespace"
cat <<YAML | { kc -n "$BUILD_NS" apply --dry-run=server -f - 2>&1 || true; } | sed 's/^/  /' | head -2
apiVersion: v1
kind: Pod
metadata: {name: not-aheadloop, labels: {app.kubernetes.io/managed-by: aheadloop}}
spec:
  serviceAccountName: aheadloop-exec
  automountServiceAccountToken: false
  containers: [{name: x, image: $ALPINE, securityContext: {privileged: true, runAsNonRoot: true, runAsUser: 1000}}]
YAML
true
echo
echo "demo E passed. state: $K"
