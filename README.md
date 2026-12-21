# Workshop scheduler

A Go REST backend for Scenario A: booking vehicle service at a dealership. A confirmation reserves the vehicle, a qualified technician and a suitable bay for the **entire** job. Search results are suggestions, not holds.

[System design](SYSTEM_DESIGN.md) · [Live demo](#try-a-booking) · [Tests](#build-and-test) · [AI collaboration](#ai-collaboration-narrative)

## Run locally

From a clean checkout, use Docker with the Compose v2 plugin (supporting `--wait`). Leave loopback ports 8080 and 8025 free. The first build downloads images and Go modules. No host Go installation, cloud account, paid service or mail credentials are needed to run the demo.

```sh
docker compose up -d --build --wait
```

Open [Scalar](http://127.0.0.1:8080/docs) to send requests directly to the local API. The browser downloads a pinned JavaScript bundle from a CDN. Without CDN access, use the [local OpenAPI document](http://127.0.0.1:8080/openapi.yaml) or the script below.

**Local, synthetic data only.** The public demo identities are not secure authentication. Do not expose the stack or enter personal data. [Compose](compose.yaml) keeps PostgreSQL off the network and routes mail to [Mailpit](http://127.0.0.1:8025/), not real inboxes.

## Try a booking

With a Unix shell, curl and jq 1.6 or newer:

```sh
sh scripts/demo.sh
```

[The script](scripts/demo.sh) finds future times available to both drivers. In the [sample workshop](db/002_demo.sql), Riverside has only one EV-qualified technician and one equipped bay. Alex's retry should return the same ID, while Sam's request for the same time should return `409 slot_unavailable`. The script checks Alex's list and detail, moves the booking, cancels it and checks that Sam can see the revised slot again. Rerun without resetting data: cancelled records remain in the diary.

Look for the printed booking reference in Mailpit. A quick run may produce only the cancellation: the worker skips obsolete notices that have not yet been sent.

**To explore in Scalar:** use `demo-alex` or `demo-sam` as the bearer token. Start with the driver's vehicles and the dealership's services. For example, search for `alex-ev` at `riverside` with `ev-check` on an upcoming weekday in London. Copy a returned `starts_at` into the booking request rather than relying on an example date. Use a fresh `Idempotency-Key` for a new booking and reuse it only for retries. For a move or cancellation, copy the latest appointment's `ETag` into `If-Match`, including the quotes.

**Troubleshooting:** check [database readiness](http://127.0.0.1:8080/readyz) and `docker compose logs api`. Match the response's `X-Request-ID` to the request log. To stop, run `docker compose down`. The named PostgreSQL volume survives; startup SQL runs only on an empty database. Adding `-v` deletes the local diary.

## Build and test

For host builds, install [Go 1.26](go.mod) and Make. From the repository root:

```sh
make build    # bin/scheduler
make test     # fast tests without Docker
```

For the Go and PostgreSQL checks in [CI](.github/workflows/verify.yml), also use a local Docker daemon and a Unix environment with [Go race detector support](https://go.dev/doc/articles/race_detector#Requirements), cgo enabled and a C compiler:

```sh
make verify
```

This [target](Makefile) includes vet, build, unit tests and `make integration`. The [integration runner](scripts/integration.sh) creates a disposable PostgreSQL instance on a random loopback port, separate from the Compose diary. The demo need not be running.

**Optional mail recovery check.** CI runs this after `make verify`. To run it from the repository root, use Docker Compose v2, a Unix shell, jq 1.6+ and curl. Stop the demo first so ports 8080 and 8025 are free.

```sh
sh scripts/check-mail.sh
```

The [script](scripts/check-mail.sh) starts the API without Mailpit in a dedicated disposable Compose project. It books once, checks that the mail job was deferred, restarts the API and starts Mailpit. It verifies receipt without resubmitting the booking, then removes the project and its data.

## AI Collaboration Narrative

I chose Scenario A and a Go REST backend; the assessment did not prescribe that stack. I asked AI to research real dealership workflows, model booking through rescheduling and cancellation, and make the API usable in Scalar. I challenged whether we needed a separate message queue or shared cache. The [design notes](SYSTEM_DESIGN.md#genai-in-the-design-phase) explain why we kept a PostgreSQL outbox and catalog revalidation instead.

One review question was what happens if the client loses the creation response, then retries after a move. Comparing against the current start would reject a legitimate retry. The revised design keeps the original intent but returns the latest appointment. The [rule tests](internal/scheduler/rules_test.go) distinguish that retry from a different request, including two instants with the same wall-clock time.

AI also helped implement the API and design tests. The [HTTP tests](internal/httpapi/response_test.go) check what callers and logs can see. The [worker test](internal/notify/worker_integration_test.go) forces a lease to expire so a late acknowledgement cannot overwrite a newer attempt.

The [PostgreSQL integration tests](integration/) checked two properties Go's race detector cannot establish. When drivers raced for the last eligible EV slot, only one booking succeeded. Forcing the outbox insert to fail rolled back the booking, so no reservation survived without its mail job. By contrast, a [mail outage](scripts/check-mail.sh) delayed only delivery: the booking succeeded and Mailpit received the deferred notice after recovery without a second request.
