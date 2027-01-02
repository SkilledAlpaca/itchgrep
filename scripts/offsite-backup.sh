#!/bin/bash
# Off-site backup of the itchgrep data that cannot be rebuilt, to a Cloudflare
# R2 bucket. Run ON THE UNRAID HOST as root, as an Unraid User Scripts entry
# scheduled weekly, after the weekly publish. Setup and restore steps are in
# docs/disaster-recovery.md ("Off-site backup to Cloudflare R2").
#
# It uploads:
#   data/        gzip copies of the JSON files that cannot be rebuilt (or cost
#                days to rebuild): assets.json, firstseen.json, tags.json,
#                rates.json, stats.json, history.json, traffic.json, daily.json,
#                gametags.json, scanned-games-removed
#   tagcounts/   the weekly tag counts, as they are
#   catalog/     a consistent gzip copy of catalog.db, one dated key a week; the
#                last KEEP_CATALOGS are kept, fewer if they would not fit under
#                MAX_TOTAL_BYTES
#
# It only ever adds or overwrites objects, except for pruning old catalog
# copies after the new one is uploaded and its size checked. A lost or empty
# local directory therefore never deletes what is already off site. It never
# stops or changes the stack: catalog.db is copied under a shared flock (bbolt
# holds the file with flock, so the scan cannot save during the copy, which
# takes seconds) and the slow steps run on the copy.
#
# The R2 credentials are read from the stack's .env (R2_ACCOUNT_ID,
# R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY, R2_BUCKET), handed to the rclone
# container by variable name, and never printed or put on a command line.
#
# Usage: offsite-backup.sh [--dry-run]
#   --dry-run  checks the credentials and the bucket, and lists what would be
#              uploaded and deleted, without copying catalog.db and without
#              writing or deleting anything in the bucket.
#
# Settings (environment variables, all optional):
#   DATA_DIR          the data directory (default /mnt/cache/appdata/itchgrep/data)
#   ENV_FILE          the stack's .env (default /mnt/user/appdata/itchgrep/src/.env)
#   STAGE_DIR         scratch space for the copies (default
#                     /mnt/cache/appdata/itchgrep/offsite-tmp); needs about twice
#                     the size of catalog.db free; emptied when the script ends
#   KEEP_CATALOGS     weekly catalog copies to keep (default 4)
#   MAX_TOTAL_BYTES   ceiling for the whole bucket (default 9500000000, under
#                     the 10 GB R2 free tier)
#   R2_ENDPOINT       override the endpoint (default
#                     https://<R2_ACCOUNT_ID>.r2.cloudflarestorage.com); for tests
#   CATALOG_LOCK_WAIT seconds to wait for the shared lock on catalog.db (default 60)
#   DOCKER_BIN        docker or podman (default docker)
#   RCLONE_NETWORK    network for the rclone container (default bridge); for tests
#   RCLONE_RUN_ARGS   extra arguments for docker run of the rclone container; for tests
set -Eeuo pipefail

# Every way out of the script that is not a success says FAILED on stderr. die
# does it for the failures the script expects; this covers the rest (a command
# that fails under set -e, an unset variable), so a weekly run that stops never
# stops silently. The ERR trap only remembers what failed last; the EXIT trap
# reports it.
reported=false
locked=false
last_failure=""
trap 'last_failure="line ${LINENO}: ${BASH_COMMAND}"' ERR
on_exit() {
	local rc=$?
	if ${locked}; then cleanup; fi
	if [ "${rc}" -ne 0 ] && ! ${reported}; then
		echo "offsite-backup: FAILED - exited with status ${rc}${last_failure:+ (${last_failure})}" >&2
	fi
}
trap on_exit EXIT

# Pinned by tag and digest, like every other image this stack pulls (see
# scripts/update.sh). Refresh deliberately, never as a drive-by:
#   docker buildx imagetools inspect rclone/rclone:latest
RCLONE_IMAGE="docker.io/rclone/rclone:1.76.1@sha256:4210019c0fae52884a114ea46cff9430ebe50adab4a093a10ee95941e7203417"

DATA_DIR="${DATA_DIR:-/mnt/cache/appdata/itchgrep/data}"
ENV_FILE="${ENV_FILE:-/mnt/user/appdata/itchgrep/src/.env}"
STAGE_DIR="${STAGE_DIR:-/mnt/cache/appdata/itchgrep/offsite-tmp}"
KEEP_CATALOGS="${KEEP_CATALOGS:-4}"
MAX_TOTAL_BYTES="${MAX_TOTAL_BYTES:-9500000000}"
DOCKER_BIN="${DOCKER_BIN:-docker}"
RCLONE_NETWORK="${RCLONE_NETWORK:-bridge}"
CATALOG_LOCK_WAIT="${CATALOG_LOCK_WAIT:-60}"

# The files that cannot be rebuilt, or cost days to rebuild. The names match
# the table in docs/disaster-recovery.md. A file that does not exist yet is
# skipped.
JSON_FILES=(assets.json firstseen.json tags.json rates.json stats.json history.json traffic.json daily.json gametags.json scanned-games-removed)

dry_run=false
case "${1:-}" in
	--dry-run) dry_run=true ;;
	"") ;;
	-h | --help)
		sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*)
		reported=true
		echo "usage: $0 [--dry-run]" >&2
		exit 2
		;;
esac

say() { echo "offsite-backup: $*"; }
die() {
	reported=true
	echo "offsite-backup: FAILED - $*" >&2
	exit 1
}

case "${KEEP_CATALOGS}" in '' | *[!0-9]* | 0) die "KEEP_CATALOGS must be a whole number, 1 or more" ;; esac
case "${MAX_TOTAL_BYTES}" in '' | *[!0-9]*) die "MAX_TOTAL_BYTES must be a whole number" ;; esac
[ -d "${DATA_DIR}" ] || die "DATA_DIR ${DATA_DIR} is not a directory"

# --- credentials ----------------------------------------------------------
# Read the four keys from .env by name. The file is never sourced (it is
# data, not a script) and the values are never printed. A value already in the
# environment wins, so a test can pass its own.
read_env() {
	local name=$1 line=""
	if [ -n "${!name:-}" ]; then
		printf '%s' "${!name}"
		return 0
	fi
	if [ -r "${ENV_FILE}" ]; then
		line=$(grep -E "^${name}=" "${ENV_FILE}" | tail -n 1 || true)
	fi
	line=${line#*=}
	line=${line%$'\r'}
	case ${line} in
		\"*\") line=${line#\"}; line=${line%\"} ;;
		\'*\') line=${line#\'}; line=${line%\'} ;;
	esac
	printf '%s' "${line}"
}

R2_ACCOUNT_ID=$(read_env R2_ACCOUNT_ID)
R2_ACCESS_KEY_ID=$(read_env R2_ACCESS_KEY_ID)
R2_SECRET_ACCESS_KEY=$(read_env R2_SECRET_ACCESS_KEY)
R2_BUCKET=$(read_env R2_BUCKET)
for name in R2_ACCOUNT_ID R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY R2_BUCKET; do
	[ -n "${!name}" ] || die "${name} is not set in ${ENV_FILE} or the environment"
done
endpoint="${R2_ENDPOINT:-https://${R2_ACCOUNT_ID}.r2.cloudflarestorage.com}"

# rclone reads its remote "r2" from these variables, so no config file holds the
# keys. docker run -e NAME passes the value without putting it in the command.
# NO_CHECK_BUCKET: a token limited to one bucket cannot create buckets.
export RCLONE_CONFIG_R2_TYPE=s3
export RCLONE_CONFIG_R2_PROVIDER=Cloudflare
export RCLONE_CONFIG_R2_ACCESS_KEY_ID="${R2_ACCESS_KEY_ID}"
export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="${R2_SECRET_ACCESS_KEY}"
export RCLONE_CONFIG_R2_ENDPOINT="${endpoint}"
export RCLONE_CONFIG_R2_NO_CHECK_BUCKET=true
unset R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY

# --- scratch space and lock -------------------------------------------------
mkdir -p "${STAGE_DIR}"
chmod 700 "${STAGE_DIR}"
exec 9>"${STAGE_DIR}/lock"
flock -n 9 || die "another offsite-backup is running"
cleanup() { rm -rf "${STAGE_DIR}/data" "${STAGE_DIR}/catalog.db" "${STAGE_DIR}/catalog.db.gz"; }
# Only the holder of the lock may empty the scratch folder; on_exit cleans up
# from here on.
locked=true
cleanup
mkdir -p "${STAGE_DIR}/data"

# rc runs rclone in a throwaway container: read-only root, no capabilities
# except reading files owned by the service's user (uid 65532, mode 0600), the
# data directory and the scratch directory mounted read-only.
rc() {
	"${DOCKER_BIN}" run --rm --log-driver=none --network "${RCLONE_NETWORK}" "${extra_run_args[@]}" \
		--read-only --tmpfs /tmp --cap-drop ALL --cap-add DAC_READ_SEARCH --security-opt no-new-privileges \
		-e RCLONE_CONFIG_R2_TYPE -e RCLONE_CONFIG_R2_PROVIDER \
		-e RCLONE_CONFIG_R2_ACCESS_KEY_ID -e RCLONE_CONFIG_R2_SECRET_ACCESS_KEY \
		-e RCLONE_CONFIG_R2_ENDPOINT -e RCLONE_CONFIG_R2_NO_CHECK_BUCKET \
		-e RCLONE_CONFIG=/dev/null \
		-v "${DATA_DIR}:/data:ro" -v "${STAGE_DIR}:/stage:ro" \
		"${RCLONE_IMAGE}" "$@"
}

read -r -a extra_run_args <<<"${RCLONE_RUN_ARGS:-}"
json_bytes() { grep -o '"bytes":[0-9]*' | head -n 1 | cut -d: -f2; }
remote="r2:${R2_BUCKET}"
dry=()
if ${dry_run}; then
	dry=(--dry-run)
	say "DRY RUN: nothing is written or deleted off site, and catalog.db is not copied"
fi

say "checking the bucket"
rc lsf "${remote}" --max-depth 1 >/dev/null || die "cannot list the bucket; check R2_ACCOUNT_ID, the keys, and R2_BUCKET"

# --- the JSON files ---------------------------------------------------------
for f in "${JSON_FILES[@]}"; do
	if [ ! -f "${DATA_DIR}/${f}" ]; then
		say "skipping ${f}: not there yet"
		continue
	fi
	if ${dry_run}; then
		say "would upload ${f} ($(stat -c %s "${DATA_DIR}/${f}") bytes before gzip) as data/${f}.gz"
		continue
	fi
	# Written by rename, so the file is whole whenever it is read.
	gzip -c "${DATA_DIR}/${f}" >"${STAGE_DIR}/data/${f}.gz"
	gzip -t "${STAGE_DIR}/data/${f}.gz"
done
if ! ${dry_run}; then
	say "uploading the JSON files"
	rc copy /stage/data "${remote}/data" --log-level INFO
fi
if [ -d "${DATA_DIR}/tagcounts" ]; then
	say "uploading tagcounts/"
	rc copy /data/tagcounts "${remote}/tagcounts" --log-level INFO "${dry[@]}"
else
	say "skipping tagcounts/: not there yet"
fi

# --- catalog.db ---------------------------------------------------------------
if [ -f "${DATA_DIR}/catalog.db" ]; then
	size=$(stat -c %s "${DATA_DIR}/catalog.db")
	key="catalog/catalog-$(date -u +%Y%m%d).db.gz"
	if ${dry_run}; then
		say "would copy catalog.db (${size} bytes) under a shared lock, gzip it, and upload it as ${key}"
		gzsize=${size}
	else
		avail=$(df --output=avail -B1 "${STAGE_DIR}" | tail -n 1 | tr -d ' ')
		[ "${avail}" -ge $((size * 2)) ] || die "STAGE_DIR has ${avail} bytes free; the catalog copy needs about $((size * 2))"
		say "copying catalog.db (${size} bytes) under a shared lock"
		# bbolt locks the file with flock, so a shared lock keeps the scan from
		# saving during the copy. The slow steps below run on the copy.
		# -E 200: a lock that could not be had in CATALOG_LOCK_WAIT seconds (the scan is saving)
		# is told apart from a cp that failed.
		copy_rc=0
		flock -s -w "${CATALOG_LOCK_WAIT}" -E 200 "${DATA_DIR}/catalog.db" cp --reflink=auto "${DATA_DIR}/catalog.db" "${STAGE_DIR}/catalog.db" || copy_rc=$?
		[ "${copy_rc}" -ne 200 ] || die "catalog.db busy: no shared lock within ${CATALOG_LOCK_WAIT} seconds, so no copy was taken; nothing else was changed, run it again later"
		[ "${copy_rc}" -eq 0 ] || die "copying catalog.db failed (status ${copy_rc})"
		say "compressing the copy"
		nice -n 19 gzip -3 -c "${STAGE_DIR}/catalog.db" >"${STAGE_DIR}/catalog.db.gz"
		rm -f "${STAGE_DIR}/catalog.db"
		gzip -t "${STAGE_DIR}/catalog.db.gz"
		gzsize=$(stat -c %s "${STAGE_DIR}/catalog.db.gz")
	fi

	# Keep KEEP_CATALOGS copies, or fewer when they would not fit: the space the
	# rest of the bucket uses (everything but catalog/) plus the copies kept
	# must stay under MAX_TOTAL_BYTES.
	other=$(rc size --json "${remote}" --exclude "catalog/**" | json_bytes)
	keep=${KEEP_CATALOGS}
	while [ "${keep}" -gt 1 ] && [ $((other + keep * gzsize)) -gt "${MAX_TOTAL_BYTES}" ]; do
		keep=$((keep - 1))
	done
	[ $((other + gzsize)) -le "${MAX_TOTAL_BYTES}" ] || die "one catalog copy (${gzsize} bytes) plus the other data (${other} bytes) would go over ${MAX_TOTAL_BYTES} bytes; nothing was uploaded"
	[ "${keep}" = "${KEEP_CATALOGS}" ] || say "keeping ${keep} catalog copies, not ${KEEP_CATALOGS}, to stay under ${MAX_TOTAL_BYTES} bytes"

	if ! ${dry_run}; then
		say "uploading ${key} (${gzsize} bytes)"
		rc copyto /stage/catalog.db.gz "${remote}/${key}" --log-level INFO
		remote_bytes=$(rc size --json "${remote}/${key}" | json_bytes)
		[ "${remote_bytes}" = "${gzsize}" ] || die "${key} is ${remote_bytes} bytes off site, expected ${gzsize}; old copies were not pruned"
	fi

	# Prune only after the new copy is there and its size matches. The dated name
	# sorts as a date.
	listing=$(rc lsf "${remote}/catalog" --files-only | grep -E '^catalog-[0-9]{8}\.db\.gz$' | sort || true)
	if ${dry_run}; then
		# The new copy is not there in a dry run, so count it in.
		listing=$(printf '%s\n%s\n' "${listing}" "${key#catalog/}" | grep -E '^catalog-[0-9]{8}\.db\.gz$' | sort -u)
	fi
	count=$(printf '%s\n' "${listing}" | grep -c . || true)
	if [ "${count}" -gt "${keep}" ]; then
		printf '%s\n' "${listing}" | head -n $((count - keep)) | while read -r old; do
			if ${dry_run}; then
				say "would delete catalog/${old}"
			else
				say "deleting catalog/${old}"
				rc deletefile "${remote}/catalog/${old}"
			fi
		done
	fi
else
	say "skipping catalog.db: not there yet"
fi

# --- total ------------------------------------------------------------------
total=$(rc size --json "${remote}" | json_bytes)
say "the bucket holds ${total} bytes (limit ${MAX_TOTAL_BYTES})"
[ "${total}" -le "${MAX_TOTAL_BYTES}" ] || say "WARNING: over the limit; lower KEEP_CATALOGS or check what else is in the bucket"
if ${dry_run}; then
	say "dry run done"
else
	say "done"
fi
