#!/bin/sh
set -eu

work=$(mktemp -d)
body=$work/response
key=demo-${work##*/}
tag=

request() {
    expected=$1 user=$2 method=$3 path=$4
    shift 4
    code=$(curl -q -sS --noproxy '*' --max-time 10 -X "$method" \
        -H "Authorization: Bearer demo-$user" -D "$work/headers" -o "$body" \
        -w '%{http_code}' "http://127.0.0.1:8080/v1/$path" "$@") || return 1
    if [ "$code" != "$expected" ]; then
        echo "$user: $method $path returned $code, expected $expected" >&2
        cat "$body" >&2
        return 1
    fi
}

check() {
    jq -e "$@" "$body" >/dev/null || { echo "Unexpected $method $path response" >&2; exit 1; }
}

etag() {
    awk 'tolower($1) == "etag:" { sub(/\r$/, "", $2); print $2 }' "$work/headers"
}

cancel() {
    request 200 alex DELETE "appointments/$id" -H "If-Match: $tag"
}

cleanup() {
    # Only a new 201 arms cleanup. Never overwrite a concurrent edit with a fresh tag.
    if [ -n "$tag" ]; then
        cancel || echo "Could not release demo appointment $id" >&2
    fi
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

slots() {
    request 200 "$1" GET "availability?vehicle_id=$1-ev&dealership_id=riverside&service_id=ev-check&date=$2"
}

# Let the diary handle local shifts, closures and daylight saving. Keep two common starts.
start= move=
dates=$(jq -nr 'now as $t | range(1;91) | ($t + . * 86400) | strftime("%Y-%m-%d")')
for day in $dates; do
    slots alex "$day"
    alex=$(jq -c 'map(.starts_at)' "$body")
    [ "$alex" != '[]' ] || continue
    slots sam "$day"
    common=$(jq -r --argjson alex "$alex" '.[].starts_at as $s | select($alex | index($s)) | $s' "$body")
    for slot in $common; do
        if [ -z "$start" ]; then start=$slot; else move=$slot; break 2; fi
    done
done
[ -n "$move" ] || { echo 'No two common EV slots in the booking window' >&2; exit 1; }
echo "Riverside EV check: Alex and Sam can both book $start"

book() {
    payload=$(jq -nc --arg car "$2-ev" --arg time "$start" \
        '{vehicle_id:$car, dealership_id:"riverside", service_id:"ev-check", starts_at:$time}')
    request "$1" "$2" POST appointments -H "Idempotency-Key: $key" -H 'Content-Type: application/json' -d "$payload"
}

book 201 alex
id=$(jq -er '.id' "$body")
tag=$(etag)
check --arg start "$start" '.customer_id == "alex" and .vehicle_id == "alex-ev" and .status == "confirmed" and .starts_at == $start and .technician_id and .bay_id'
jq -r '"201  Alex booked \(.id) with \(.technician_id) in \(.bay_id) until \(.ends_at)"' "$body"
book 200 alex
check --arg id "$id" '.id == $id'
echo '200  Retry returned the same appointment'
book 409 sam
check '.code == "slot_unavailable"'
echo '409  Sam cannot take the occupied slot'

request 200 alex GET appointments
check --arg id "$id" 'any(.[]; .id == $id)'
request 200 alex GET "appointments/$id"
check --arg id "$id" '.id == $id and .status == "confirmed"'
echo "200  Found in Alex's list and read by ID (ETag $tag)"

payload=$(jq -nc --arg time "$move" '{starts_at:$time}')
request 200 alex PATCH "appointments/$id" -H "If-Match: $tag" -H 'Content-Type: application/json' -d "$payload"
tag=$(etag)
check --arg id "$id" --arg move "$move" '.id == $id and .starts_at == $move and .status == "confirmed"'
echo "200  Moved to $move (ETag $tag)"
cancel
tag=
check --arg id "$id" '.id == $id and .status == "cancelled"'
slots sam "$day"
check --arg move "$move" 'any(.[]; .starts_at == $move)'
echo '200  Cancelled; Sam can book the revised slot again'
echo 'Local inbox: http://127.0.0.1:8025/'
