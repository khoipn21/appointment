# Workshop scheduling design

[Run the service and demo](README.md) · [Booking decisions](#from-search-to-confirmation) · [Failure handling](#booking-changes-and-mail-jobs-commit-together) · [Observability](#observability)

**The promise is a planned workshop start.** A driver chooses a vehicle, a service, a dealership and an exact time. The end is an estimate based on elapsed service minutes, not a promised collection time. Reception appointments, parts, courtesy cars and work already under way are outside this diary.

## Architecture

```mermaid
flowchart LR
    client["Scalar or curl"] -->|HTTP| api
    subgraph app["One Go process"]
        api["REST API"] --> scheduler["Scheduler"]
        worker["Mail worker"]
    end
    scheduler -->|Search or commit| db[("PostgreSQL: diary and outbox")]
    worker -.->|Claim and acknowledge| db
    worker -.->|SMTP| inbox["Local Mailpit"]
```

- **Client and HTTP boundary.** [Scalar and OpenAPI](internal/httpapi/reference/) let reviewers use the same endpoints as the [scripted client](scripts/demo.sh) without a separate frontend. The [HTTP API](internal/httpapi/) resolves the demo identity instead of trusting a customer ID in the payload. Foreign and unknown appointments look alike to the caller.
- **Scheduler and storage.** [Go's standard HTTP server and pgx pool](cmd/scheduler/main.go) keep request deadlines, connection limits and shutdown in one process. The [scheduler](internal/scheduler/) owns booking policy. PostgreSQL is the only authority for availability: its transactions, foreign keys and [range constraints](https://www.postgresql.org/docs/17/rangetypes.html#RANGETYPES-CONSTRAINT) protect commitments across processes.
- **Delivery.** The [worker](internal/notify/) handles committed changes independently of the HTTP response. [Mailpit](https://mailpit.axllent.org/docs/) makes the result inspectable without contacting customers. The dotted paths are background work, not a prerequisite for confirming a slot.

## From search to confirmation

1. **Find a candidate.** Availability is for an owned vehicle and an offered service on a dealer-local date. A future start must fall on a 15-minute grid through the 90th local day, inclusive. Dates follow the dealer's IANA time zone; explicit offsets identify instants and responses use UTC. Stepping between local midnights avoids assuming every day lasts 24 hours.
2. **Cover the whole job.** [One selection rule](internal/scheduler/availability.go) serves both daily search and exact-time allocation. The service sets the duration. Each resource needs an uninterrupted shift containing the full interval, with no dealership closure or overlapping reservation. At [Riverside](db/002_demo.sql), a 90-minute EV check can start at 10:30 and finish at noon; 10:45 crosses lunch. The model assumes daytime shifts and that any qualified technician can use any capable bay for that service. It does not infer vehicle compatibility from make or model.
3. **Recheck after waiting.** A search does not reserve anything. The [write transaction](internal/scheduler/write.go) locks the customer first to coordinate retries and one vehicle visiting different dealers, then the dealership for allocation. A separate [Read Committed](https://www.postgresql.org/docs/17/transaction-iso.html#XACT-READ-COMMITTED) statement sees the previous holder's commit. Checking the clock after acquiring locks avoids accepting a start that passed while waiting. If the first technician or bay is busy, another eligible one can still satisfy the request. If none can, the driver must choose again; the service never silently shifts the time.
4. **Commit once.** The [schema](db/001_schema.sql) binds customer, vehicle, service, dealership and both assigned resources to a single appointment. Three separate exclusions prevent a confirmed overlap on **any** technician, bay or vehicle. One combined exclusion would miss a technician booked in two different bays. Half-open intervals `[start, end)` allow the next job to start at the previous end. The appointment, retry key and notification job commit together, or all roll back.

## Retries and changes

A customer-scoped key identifies the **original request**, not the current slot. Retrying it after a move or cancellation returns the same ID and current state, even if the original time is now in the past. Reusing the key for different intent is a conflict. This trades retained key history for reliable recovery after a lost response.

For an existing appointment, the version answers a different question: *am I editing what I last saw?* A move or cancellation requires the current quoted ETag and a future confirmed start. A stale writer must reread. The move excludes only itself from occupancy checks, so shifting a job by 15 minutes can work even when it overlaps its old interval. A failed move preserves the original reservation. The same start changes nothing. Cancellation retains the record but releases capacity. Neither a replay nor a no-op produces new mail.

## Booking changes and mail jobs commit together

Sending mail before commit risks announcing a rolled-back booking. Sending it immediately after commit risks losing it on a crash. A [transactional outbox](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html) closes that gap without a separate broker or a second system to keep consistent. One local consumer needs durability and retry, not fan-out. The cost is polling and additional database writes.

The [worker](internal/notify/worker.go) leases due jobs briefly, releases database locks before SMTP and checks the appointment version to retire outdated notices. An expired lease can be reclaimed; the attempt number prevents an old worker from acknowledging a newer claim. Temporary failures retry with capped backoff; permanent failures are recorded. A mail outage delays notices, not bookings. An outbox **insert** failure, by contrast, must abort the booking.

Delivery attempts are at least once, not exactly once. [Lost SMTP acknowledgement](https://www.rfc-editor.org/rfc/rfc1047.html) can cause duplicates, and a newer change cannot recall a message already in flight. The latest appointment, not the inbox, is authoritative.

## Capacity and limits

- **Cache selectively.** [Catalog revalidation](internal/httpapi/response.go) saves response bytes on a match, not the database read. Private records and availability use `no-store`. Caching slots would require invalidation across appointments, shifts, closures and dealers for the same vehicle, without removing the need for a transactional recheck.
- **Return the full history.** The local demo keeps appointment history unpaginated so drivers can see past and cancelled bookings in one request. Response size grows with each driver's history.
- **Keep contention local.** Independent resource lookups avoid enumerating every pair. Different customers at different branches can write concurrently. A busy dealership serializes even unrelated writes; additional API processes would not remove that bottleneck. Measure lock waits before considering finer-grained coordination. The single database remains a point of failure; no throughput or high-availability guarantee is assumed.
- **Keep one inventory owner.** Another branch with the same rules needs catalog, resource and calendar data. If an external dealer management system also accepted reservations, asynchronous copying could double-book. That would require an authoritative reservation operation and reconciliation for ambiguous outcomes. This demo has no such integration or production identity provider.

## Observability

**Running now.** [Request logs](internal/httpapi/middleware.go) correlate `X-Request-ID` with method, route pattern, status, duration and write failures, without recording raw paths, queries, bodies or tokens. [Liveness and readiness](internal/httpapi/api.go) distinguish a responsive process from a reachable database. Neither checks mail delivery. Worker logs distinguish deferrals, superseded jobs and permanent failures; Mailpit shows captured messages. See the [local diagnostic commands](README.md#try-a-booking).

**Proposed, not installed.** Track request latency and error rate by route, separating expected capacity conflicts from server errors. Compare booking latency with pool waits and database lock waits. Alert on sustained readiness loss, overdue outbox work or permanent rejections. Trace slow requests across allocation and commit, linking background delivery separately without using customer data as labels.

## GenAI in the design phase

AI-assisted research compared dealership workflows with database, HTTP and delivery failure modes. [Keyloop's booking overview](https://developer.keyloop.io/products/service-appointment-booking) motivated real-time diary checks and reuse of cancelled capacity. [EV servicing guidance](https://www.arnoldclark.com/servicing/electric-car) motivated a qualification constraint. These sources describe customer needs, not the vendors' internal architecture.

Independent review asked for counterexamples: could a single exclusion let a technician work in two bays? Could rejecting the first busy pair hide another free pair? Checking those cases against PostgreSQL's range and snapshot semantics led to separate exclusions and fresh selection under coordination. Challenging the need for a broker and shared cache narrowed each to the actual requirement: durable notification intent and revalidation of public data. The [verification narrative](README.md#ai-collaboration-narrative) connects those design reviews to executable evidence.
