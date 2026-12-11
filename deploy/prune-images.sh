#!/usr/bin/env bash
# prune-images.sh — reclaim disk from build leftovers, on a schedule.
#
# Run on the PLATFORM node, from cron:
#     0 4 * * * /opt/it-iai/deploy/prune-images.sh >> /var/log/it-iai-prune.log 2>&1
#
# Why this exists: every deploy runs nixpacks, which leaves behind an image and
# a pile of build cache. Nothing ever removed them, so the node accumulated
# 1296 images (127 GB) and 24 GB of build cache until the disk crossed
# kubelet's image-GC threshold. The GC then deleted images as fast as it could,
# and the I/O storm took kine (k3s's SQLite datastore) down with it — the API
# server was unusable for 14 hours. Cheap periodic cleanup prevents the whole
# chain.
#
# Safe to run repeatedly. Never touches Postgres / Redis data. Registry and
# MinIO are pruned only through their own APIs (see "retention" below).

if [[ -z "${BASH_VERSION:-}" ]]; then
  exec /usr/bin/env bash "$0" "$@"
fi
set -uo pipefail

# Images and cache younger than this are kept so routine rebuilds still hit
# warm layers. A week covers the normal iterate-on-a-project rhythm.
KEEP_WINDOW="${KEEP_WINDOW:-72h}"

# Above this, the retention window is abandoned and everything unused goes.
# Set below kubelet's image-GC high-water mark (85%) so this script wins the
# race and the GC never has to run.
PANIC_PCT="${PANIC_PCT:-70}"

log() { printf '%s %s\n' "$(date -Is)" "$*"; }
disk_pct() { df --output=pcent / | tail -1 | tr -dc '0-9'; }

before_pct=$(disk_pct)
before_avail=$(df -h --output=avail / | tail -1 | tr -d ' ')
log "start — disk ${before_pct}% used, ${before_avail} free"

if (( before_pct >= PANIC_PCT )); then
  log "disk at ${before_pct}% (>= ${PANIC_PCT}%) — dropping the retention window"
  docker builder prune -af 2>&1 | tail -1
  docker image prune -af 2>&1 | tail -1
else
  docker builder prune -af --filter "until=${KEEP_WINDOW}" 2>&1 | tail -1
  docker image prune -af --filter "until=${KEEP_WINDOW}" 2>&1 | tail -1
fi

# Exited containers from failed builds. Running containers are never eligible.
docker container prune -f 2>&1 | tail -1

# ---------------------------------------------------------------------------
# Registry and source retention.
#
# Every deploy pushes a new image to the platform registry (tag = deployment
# id) and uploads a source tarball to MinIO. Neither was ever deleted: by
# 2026-12 the registry held 4016 tags / 54 GB and vibedeploy-source 32 GB.
# Nothing rolls back to an old image and the build reads the tarball once, so
# old ones are dead weight.
#
#   REGISTRY_KEEP      newest tags kept per project            (default 5)
#   SOURCE_KEEP_DAYS   tarballs younger than this are kept     (default 30)
#   DRY_RUN=1          log what would go, delete nothing
#
# Always kept, whatever their age: any image a pod / Deployment / ReplicaSet
# still references (nodes re-pull it when a pod moves), and each project's
# newest tarball.
# ---------------------------------------------------------------------------
REGISTRY_KEEP="${REGISTRY_KEEP:-5}"
SOURCE_KEEP_DAYS="${SOURCE_KEEP_DAYS:-30}"
DRY_RUN="${DRY_RUN:-0}"
COMPOSE_DIR="${COMPOSE_DIR:-/opt/it-iai}"
REGISTRY_URL="${REGISTRY_URL:-http://127.0.0.1:5001}"
REGISTRY_CTR="${REGISTRY_CTR:-it-iai-registry-1}"
PG_CTR="${PG_CTR:-it-iai-postgres-1}"
MINIO_CTR="${MINIO_CTR:-it-iai-minio-1}"
SOURCE_BUCKET="${SOURCE_BUCKET:-vibedeploy-source}"
KUBECTL="${KUBECTL:-/usr/local/bin/k3s kubectl}"

psql_cp() { docker exec -i "$PG_CTR" sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1'; }

prune_registry() {
  local repos inuse deleted
  repos="$(docker volume inspect -f '{{.Mountpoint}}' it-iai_registrydata 2>/dev/null)/docker/registry/v2/repositories"
  if [[ ! -d "$repos" ]]; then log "registry: $repos not found — skipped"; return; fi

  # If we can't see what the cluster runs, we can't tell what is safe to delete.
  inuse=$(mktemp)
  if ! $KUBECTL get pods,deployments,replicasets -A \
       -o jsonpath='{range .items[*]}{range .spec.containers[*]}{.image}{"\n"}{end}{range .spec.template.spec.containers[*]}{.image}{"\n"}{end}{end}' \
       >"$inuse" 2>/dev/null || [[ ! -s "$inuse" ]]; then
    log "registry: could not list cluster images — skipped"
    rm -f "$inuse"; return
  fi

  # An OCI index (buildx pushes one per tag: image + provenance) points at
  # child manifests. Deleting only the index would leave the children — and
  # every layer — behind, so children go with it unless a kept index shares
  # them (a no-change rebuild yields the same image manifest).
  deleted=$(python3 -I - "$repos" "$inuse" "$REGISTRY_KEEP" "$REGISTRY_URL" "$DRY_RUN" <<'PY'
import json, os, sys, urllib.request
repos, inuse_f, keep, url, dry = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5] == "1"
ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
])
inuse = set()
for line in open(inuse_f):
    ref = line.strip().split("/", 1)[-1]          # drop host:port
    if ":" in ref and "@" not in ref:
        inuse.add(tuple(ref.rsplit(":", 1)))

def children(repo, digest):
    req = urllib.request.Request(f"{url}/v2/{repo}/manifests/{digest}", headers={"Accept": ACCEPT})
    with urllib.request.urlopen(req, timeout=30) as r:
        body = json.load(r)
    return [m["digest"] for m in body.get("manifests", [])]

tags_total = tags_gone = manifests_gone = 0
for repo in sorted(os.listdir(repos)):
    tdir = os.path.join(repos, repo, "_manifests", "tags")
    if not os.path.isdir(tdir):
        continue
    tags = []
    for t in os.listdir(tdir):
        link = os.path.join(tdir, t, "current", "link")
        if os.path.exists(link):
            tags.append((os.path.getmtime(link), t, open(link).read().strip()))
    tags.sort(reverse=True)
    tags_total += len(tags)
    keep_tags = {t for i, (_, t, _) in enumerate(tags) if i < keep or (repo, t) in inuse}
    try:
        protected = set()
        for _, t, d in tags:
            if t in keep_tags:
                protected.add(d)
                protected.update(children(repo, d))
        doomed = []
        for _, t, d in tags:
            if t in keep_tags or d in protected:
                continue
            doomed.append((t, d, [c for c in children(repo, d) if c not in protected]))
    except Exception as e:                        # never delete on partial information
        print(f"registry: {repo}: {e} — repo skipped", file=sys.stderr)
        continue
    for t, d, kids in doomed:
        for digest in [d] + kids:
            if dry:
                manifests_gone += 1
                continue
            req = urllib.request.Request(f"{url}/v2/{repo}/manifests/{digest}", method="DELETE")
            try:
                urllib.request.urlopen(req, timeout=30)
                manifests_gone += 1
            except urllib.error.HTTPError as e:
                if e.code != 404:
                    print(f"registry: DELETE {repo}@{digest}: {e.code}", file=sys.stderr)
        tags_gone += 1
print(f"registry: {tags_total} tags, {'would delete' if dry else 'deleted'} {tags_gone} tags ({manifests_gone} manifests)", file=sys.stderr)
print(manifests_gone)
PY
)
  rm -f "$inuse"
  if [[ "$DRY_RUN" == 1 || "${deleted:-0}" -eq 0 ]]; then return; fi

  # Garbage-collect the now-unreferenced layers. GC racing a push corrupts
  # the pushed image, so it only runs when no deploy is in flight, with the
  # build service stopped. No --delete-untagged: on registry:2 it also eats
  # the child manifests of indexes that are still tagged.
  local active
  active=$(echo "select count(*) from deployments where status in ('queued','building','pushing','deploying');" | psql_cp 2>/dev/null)
  if [[ "$active" != 0 ]]; then
    log "registry: ${active:-?} deploy(s) in flight — GC postponed to the next run"
    return
  fi
  docker compose --project-directory "$COMPOSE_DIR" stop build-service >/dev/null 2>&1
  docker exec "$REGISTRY_CTR" registry garbage-collect /etc/docker/registry/config.yml 2>&1 \
    | grep -E 'blobs marked|blobs and.*eligible' | tail -2
  # The registry caches "blob exists" in memory; after GC that cache lies and
  # the next push skips uploading layers that are gone. Restart clears it.
  docker restart "$REGISTRY_CTR" >/dev/null
  # No set -e in this script, so this runs even if GC failed above.
  docker compose --project-directory "$COMPOSE_DIR" start build-service >/dev/null 2>&1
  log "registry: GC done"
}

prune_sources() {
  local keys n
  # Old tarballs, except each project's newest upload.
  keys=$(psql_cp <<SQL 2>/dev/null
select d.source_blob_key from deployments d
where d.source_blob_key is not null
  and d.created_at < now() - interval '${SOURCE_KEEP_DAYS} days'
  and d.id not in (select distinct on (project_id) id from deployments
                   where source_blob_key is not null order by project_id, created_at desc);
SQL
)
  n=$(grep -c . <<<"$keys")
  if (( n == 0 )); then log "sources: nothing older than ${SOURCE_KEEP_DAYS}d"; return; fi
  if [[ "$DRY_RUN" == 1 ]]; then log "sources: would delete $n tarballs"; return; fi

  local user pass
  user=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$MINIO_CTR" | sed -n 's/^MINIO_ROOT_USER=//p')
  pass=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$MINIO_CTR" | sed -n 's/^MINIO_ROOT_PASSWORD=//p')
  docker exec "$MINIO_CTR" mc alias set prune http://localhost:9000 "$user" "$pass" >/dev/null
  # Keys already gone (deleted by hand, earlier runs) are fine — --force.
  sed "s#^#prune/${SOURCE_BUCKET}/#" <<<"$keys" \
    | xargs -n 200 docker exec "$MINIO_CTR" mc rm --force --quiet >/dev/null 2>&1
  docker exec "$MINIO_CTR" mc alias remove prune >/dev/null 2>&1
  log "sources: deleted up to $n tarballs older than ${SOURCE_KEEP_DAYS}d"
}

prune_registry
prune_sources

after_pct=$(disk_pct)
after_avail=$(df -h --output=avail / | tail -1 | tr -d ' ')
log "done  — disk ${after_pct}% used, ${after_avail} free (was ${before_pct}%)"

# Loud if cleanup wasn't enough; whatever reads this log can alert on it.
if (( after_pct >= 80 )); then
  log "WARNING: still at ${after_pct}% after pruning — something other than images is growing"
  exit 1
fi
