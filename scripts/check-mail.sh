#!/bin/sh
# Run from the repo root with Docker Compose, curl, jq and free ports 8080/8025.
# Only this disposable project and its local Mailpit inbox are used.
set -eu

work=$(mktemp -d "${TMPDIR:-/tmp}/check-mail-XXXXXXXXXXXX")
project=$(printf '%s' "${work##*/}" | tr '[:upper:]' '[:lower:]')
compose() { docker compose -f compose.yaml -p "$project" "$@"; }
trap 'rm -rf "$work"; compose down -v --rmi local' 0
trap 'exit 1' HUP INT TERM

sql() {
    compose exec -T db psql -XAt -v ON_ERROR_STOP=1 -U scheduler -d scheduler -c "$1"
}

mailpit() {
    curl -q -fsS --noproxy '*' --max-time 5 -o "$work/mail" "http://127.0.0.1:8025/api/v1/$1"
}

wait_for() {
    tries=0
    until "$1"; do
        tries=$((tries + 1))
        [ "$tries" -lt 45 ] || { echo "Timed out waiting for $1" >&2; exit 1; }
        sleep 1
    done
}

pending_retry() {
    # The first claim increments attempts before SMTP. A second proves a retry.
    booking=$(sql "SELECT j.appointment_id FROM notification_jobs j
        JOIN appointments a ON a.id = j.appointment_id AND a.version = j.version
        WHERE a.status = 'cancelled' AND j.kind = 'cancelled' AND j.attempts >= 2
          AND j.delivered_at IS NULL AND j.failed_at IS NULL AND j.superseded_at IS NULL") || exit 1
    [ -n "$booking" ]
}

cancellation_delivered() {
    delivered=$(sql "SELECT appointment_id FROM notification_jobs
        WHERE kind = 'cancelled' AND delivered_at IS NOT NULL
          AND (SELECT count(*) FROM notification_jobs
               WHERE superseded_at IS NOT NULL AND delivered_at IS NULL) = 2") || exit 1
    [ "$delivered" = "$booking" ]
}

single_receipt() {
    mailpit messages || return 1
    message=$(jq -er '.messages | select(length == 1) | .[0].ID' "$work/mail")
}

compose up --build -d --wait --wait-timeout 90 db api
sh scripts/demo.sh
jobs=$(sql "SELECT string_agg(kind, ',' ORDER BY version) FROM notification_jobs")
[ "$jobs" = 'confirmed,rescheduled,cancelled' ] || { echo "Unexpected jobs: $jobs" >&2; exit 1; }
wait_for pending_retry

# Restart from the persisted outbox, still offline, before restoring SMTP.
compose up -d --no-deps --force-recreate --wait --wait-timeout 60 api
compose up -d --wait --wait-timeout 60 mailpit
wait_for cancellation_delivered
wait_for single_receipt
mailpit "message/$message"
jq -e --arg id "$booking" '(.Subject | contains("cancelled")) and (.Text | contains($id))' \
    "$work/mail" >/dev/null || { echo "Expected cancellation for $booking" >&2; exit 1; }
echo "Mailpit received only the cancellation for $booking after SMTP recovery"
