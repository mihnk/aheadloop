#!/usr/bin/env bash
# Release container image of Aheadloop as an OCI image layout archive
# (docs/releasing.md). Pushes only with --push.
#
#   scripts/release-image.sh --version 0.1.0-alpha.1 [--out dist] [--release]
#                            [--platforms linux/amd64,linux/arm64] [--builder NAME] [--load]
#                            [--push REPOSITORY]
#
# Writes aheadloop_<version>_image.oci.tar (an OCI image index for every
# platform), aheadloop_<version>_image.json (index and per-platform manifest
# digests, labels), SBOMs of the image (with syft) and SHA256SUMS. --load
# also loads each platform into the local Docker image store as
# aheadloop:<version>-<arch> for smoke tests. --push (used only by the
# release workflow's approved publish job) pushes the same build by digest,
# without a tag, and fails unless the pushed index has exactly the digest
# recorded here; tagging is a separate, later step.
#
# Built from a staging copy of the committed file set with Docker BuildKit
# (a builder that exports OCI layouts: docker-container driver or the
# containerd image store), SOURCE_DATE_EPOCH and rewritten layer timestamps,
# without provenance or SBOM attestations (those belong to the publishing
# workflow, where they can be signed).
set -euo pipefail
# shellcheck source=release/lib.sh disable=SC2153
. "$(dirname "$0")/release/lib.sh"

version="" out="$ROOT/dist" release=0 platforms=linux/amd64,linux/arm64 builder="" load=0 push=""
while [ $# -gt 0 ]; do
  case $1 in
  --version) version=$2; shift ;;
  --out) out=$2; shift ;;
  --release) release=1 ;;
  --platforms) platforms=$2; shift ;;
  --builder) builder=$2; shift ;;
  --load) load=1 ;;
  --push) push=$2; shift ;;
  *) die "unknown argument $1" ;;
  esac
  shift
done
[ -n "$version" ] || die "--version is required"
check_version "$version"
if [ $release = 1 ]; then source_state --release "$version"; else source_state; fi
out=$(out_dir "$out")
command -v docker >/dev/null || die "docker is required"
[ $release = 0 ] || command -v syft >/dev/null || die "syft is required for a release build"
bx=(docker buildx build)
[ -z "$builder" ] || bx+=(--builder "$builder")

work=$(mktemp -d "${TMPDIR:-/tmp}/aheadloop-image.XXXXXX")
work=$(cd "$work" && pwd -P) # the real path: syft matches exclusions against it
trap 'rm -rf "$work"' EXIT
stage "$work/src"
created=$(date -u -r "$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d "@$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%SZ)
args=(--build-arg VERSION="$version" --build-arg RELEASE="$RELEASE" --build-arg REVISION="$COMMIT"
  --build-arg TREE_STATE="$TREE_STATE" --build-arg CREATED="$created" --build-arg SOURCE_DATE_EPOCH="$SOURCE_DATE_EPOCH"
  --provenance=false --sbom=false)
oci=$out/aheadloop_${version}_image.oci.tar
"${bx[@]}" "${args[@]}" --platform "$platforms" \
  --output "type=oci,dest=$oci,rewrite-timestamp=true" "$work/src"

# Digests from the archive itself (index.json -> image index -> manifests).
mkdir "$work/oci" && tar -xf "$oci" -C "$work/oci"
python3 -I - "$work/oci" "$version" "$COMMIT" "$TREE_STATE" >"$out/aheadloop_${version}_image.json" <<'PY'
import hashlib, json, os, sys
root, version, commit, tree = sys.argv[1:5]
def blob(d):
    algo, h = d.split(":")
    b = open(os.path.join(root, "blobs", algo, h), "rb").read()
    assert hashlib.sha256(b).hexdigest() == h, "blob digest mismatch: " + d
    return json.loads(b)
top = json.load(open(os.path.join(root, "index.json")))
assert len(top["manifests"]) == 1, "expected one image index"
index_digest = top["manifests"][0]["digest"]
idx = blob(index_digest)
plats = []
for m in idx["manifests"]:
    p = m.get("platform", {})
    if p.get("os") == "unknown":
        continue
    man = blob(m["digest"])
    cfg = blob(man["config"]["digest"])
    c = cfg.get("config", {})
    plats.append({"platform": p["os"] + "/" + p["architecture"], "manifest": m["digest"], "config": man["config"]["digest"],
                  "user": c.get("User"), "entrypoint": c.get("Entrypoint"), "env": c.get("Env"), "labels": c.get("Labels"),
                  "layers": len(man["layers"]), "compressed_bytes": sum(l["size"] for l in man["layers"])})
json.dump({"version": version, "commit": commit, "tree_state": tree, "index": index_digest, "platforms": plats}, sys.stdout, indent=2)
print()
PY
index=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["index"])' "$out/aheadloop_${version}_image.json")
echo "image index $index"

# SBOM per platform. syft reads single-image archives, so each platform is
# exported again (from the build cache) and must have exactly the manifest
# digest recorded in the index above.
if command -v syft >/dev/null; then
  for p in ${platforms//,/ }; do
    arch=${p#*/}
    one=$work/image-$arch.oci.tar
    "${bx[@]}" "${args[@]}" -q --platform "$p" --output "type=oci,dest=$one,rewrite-timestamp=true" "$work/src" >/dev/null
    python3 -I - "$one" "$out/aheadloop_${version}_image.json" "$p" <<'PY'
import json, sys, tarfile
idx = json.load(tarfile.open(sys.argv[1]).extractfile("index.json"))
want = [x["manifest"] for x in json.load(open(sys.argv[2]))["platforms"] if x["platform"] == sys.argv[3]]
got = [m["digest"] for m in idx["manifests"]]
assert want and got == want, f"{sys.argv[3]}: single-platform export {got} differs from the index manifest {want}"
PY
    syft scan "oci-archive:$one" --source-name aheadloop --source-version "$version" \
      -o "spdx-json=$out/aheadloop_${version}_image_${arch}_sbom.spdx.json" -q
  done
else
  echo "warning: syft not found; no image SBOM generated" >&2
fi

if [ $load = 1 ]; then
  for p in ${platforms//,/ }; do
    arch=${p#*/}
    "${bx[@]}" "${args[@]}" -q --platform "$p" --load -t "aheadloop:$version-$arch" "$work/src" >/dev/null
    echo "loaded aheadloop:$version-$arch ($(docker image inspect --format '{{.Id}}' "aheadloop:$version-$arch"))"
  done
fi
if [ -n "$push" ]; then
  "${bx[@]}" "${args[@]}" -q --platform "$platforms" --metadata-file "$work/push.json" \
    --output "type=image,name=$push,push-by-digest=true,name-canonical=true,push=true,oci-mediatypes=true,rewrite-timestamp=true" "$work/src" >/dev/null
  pushed=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["containerimage.digest"])' "$work/push.json")
  [ "$pushed" = "$index" ] || die "pushed index $pushed differs from the built index $index; nothing was tagged"
  echo "pushed $push@$pushed (untagged)"
fi
sums "$out"
(cd "$out" && cat SHA256SUMS)
