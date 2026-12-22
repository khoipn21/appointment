# Workshop scheduling design

[Run the demo](README.md#try-a-booking) · [Resource model](#what-an-appointment-reserves) · [Availability](#from-search-to-confirmation) · [Booking race](#two-drivers-one-ev-slot) · [Changes](#retries-and-changes) · [Mail delivery](#booking-changes-and-mail-jobs-commit-together) · [Observability](#observability)

**The promise is a planned workshop start.** A driver chooses a vehicle, a service, a dealership and an exact time. The end is an estimate based on elapsed service minutes, not a promised collection time. Reception appointments, parts, courtesy cars and work already under way are outside this diary.

## Architecture

**Search suggests a time. Only a committed appointment reserves it.** The solid arrows show the request path. The dashed arrows show work that can finish after the driver receives a response.

```mermaid
flowchart TB
    accTitle: Workshop scheduler and its two execution paths
    accDescr: Scalar and curl call the Go API. Reads and booking transactions share PostgreSQL. A worker in the same process delivers committed notices to Mailpit.
    client["Scalar or curl"] -->|HTTP| api
    subgraph app["One Go process"]
        api["REST API"]
        subgraph scheduler["Scheduler"]
            reads["Catalog and diary queries"]
            writes["Booking transaction"]
        end
        api -->|GET| reads
        api -->|POST, PATCH, DELETE| writes
        worker["Mail worker"]
    end
    reads -->|Read calendar and diary| db[("PostgreSQL")]
    writes -->|Save change and job| db
    worker -.->|Lease and finish jobs| db
    worker -.->|SMTP| inbox["Mailpit inbox"]
```

- **HTTP boundary.** [Scalar and OpenAPI](internal/httpapi/reference/) let reviewers exercise the same REST endpoints as the [scripted client](scripts/demo.sh) without building a separate frontend. The [API](internal/httpapi/api.go) exposes the catalog publicly. For private requests it resolves the demo identity rather than trusting a customer ID in a booking payload. Foreign and unknown appointments look alike to the caller.
- **Scheduler and storage.** [Go’s HTTP server and the pgx pool](cmd/scheduler/main.go) give the API and worker one connection budget and shutdown path. The [scheduler](internal/scheduler/) owns booking policy. PostgreSQL provides transactions, foreign keys and [range constraints](https://www.postgresql.org/docs/17/rangetypes.html#RANGETYPES-CONSTRAINT) that protect reservations even across processes.
- **Delivery.** The [worker](internal/notify/) polls the same database rather than accepting an in-memory handoff. [Local Compose](compose.yaml) exposes the API and Mailpit inbox on loopback, keeps PostgreSQL on a shared socket and routes notices to Mailpit instead of real customers.

## What an appointment reserves

An **offering** is a service at a particular dealership. In the [Riverside example](db/002_demo.sql), both Amy and Jay can do routine work, but only Jay can perform an EV check, and only bay 2 has the equipment.

```mermaid
erDiagram
    accTitle: How an appointment binds the vehicle and both workshop resources
    accDescr: A customer owns a vehicle. A dealer offers a service. The appointment refers to the vehicle, one technician qualification and one bay capability for that same offering.
    Dealership ||--o{ Offering : lists
    Service ||--o{ Offering : "sets duration"
    Technician ||--o{ Qualification : holds
    Offering ||--o{ Qualification : "eligible staff"
    Offering ||--o{ Capability : "eligible bays"
    Bay ||--o{ Capability : provides
    Customer ||--o{ Vehicle : owns
    Vehicle ||--o{ Appointment : "booked for"
    Qualification ||--o{ Appointment : "assigns technician"
    Capability ||--o{ Appointment : "assigns bay"
    Appointment ||--|{ MailJob : "one per version"
```

The [schema](db/001_schema.sql) checks ownership with the customer and vehicle together. Both resource references include the **same dealership and service**, so a technician from another branch or a bay equipped only for routine work cannot satisfy the booking. Shifts and closures determine *when* an otherwise valid assignment can be used.

## From search to confirmation

The driver selects an owned vehicle, an offering and a **dealer-local date**. The scheduler considers future starts on a 15-minute grid through the 90th local day, inclusive. It steps between local midnights in the dealer’s IANA time zone rather than assuming every day lasts 24 hours. Responses use UTC; explicit offsets distinguish repeated local times.

[One selection rule](internal/scheduler/availability.go) serves both daily search and exact-time allocation. For each candidate, the service duration sets the end. The dealer must be open, the vehicle free, and each resource on one uninterrupted shift for the whole interval. The scheduler can choose the technician and bay independently because any qualified technician can use any capable bay for that service. The model assumes daytime shifts and does not infer vehicle compatibility from make or model.

### Why checking the start is not enough

Suppose a routine job occupies bay 2 from 09:15 to 10:15. Jay and the EV are free. Each EV row below is an **alternative** 90-minute request, not another reservation. Times are local to Riverside.

```mermaid
gantt
    accTitle: Riverside EV availability in local time
    accDescr: A routine job blocks the only EV bay from 09:15 to 10:15. EV checks can start at 10:15 or 10:30. A 10:45 start crosses the noon break.
    dateFormat HH:mm
    axisFormat %H:%M
    tickInterval 15minute
    todayMarker off
    section Workshop
    Bay 2 occupied       :active, busy, 09:15, 60m
    Lunch                :active, lunch, 12:00, 30m
    section EV options
    Bay busy mid-job     :crit, inside, 09:00, 90m
    Blocked for 15 min   :crit, partial, 10:00, 90m
    Fits after job       :done, adjacent, 10:15, 90m
    Fits before lunch    :done, exact, 10:30, 90m
    Crosses lunch        :crit, late, 10:45, 90m
```

At 09:00 **both endpoints look free**, yet the routine job sits entirely inside the requested window. Half-open intervals `[start, end)` reject that overlap but allow back-to-back jobs. Three separate exclusions protect the technician, bay and vehicle. A single exclusion on the combination would let Jay work in two bays at once. The [capacity tests](integration/capacity_test.go) isolate each conflict.

### Two drivers, one EV slot

Alex and Sam both saw 10:30 in their search results. Each submits a new key for a different EV. The two handlers below run in the **same Go service**. Either driver can win; this is one possible order.

```mermaid
sequenceDiagram
    accTitle: Two requests compete for the last EV slot
    accDescr: Alex takes the dealership lock first. Sam waits until Alex commits, then checks the diary again and receives a conflict.
    actor A as Alex
    participant X as Handler A
    participant DB as PostgreSQL
    participant Y as Handler B
    actor B as Sam
    A->>X: POST 10:30
    X->>DB: Lock Alex, check key
    X->>DB: Lock Riverside
    B->>Y: POST 10:30
    Y->>DB: Lock Sam, check key
    Y->>DB: Lock Riverside (wait)
    X->>DB: Check 10:30 to noon
    DB-->>X: Jay and bay 2 free
    X->>DB: Insert appointment and job
    X->>DB: Commit
    DB-->>X: Committed
    DB-->>Y: Lock granted
    X-->>A: 201 Created
    Y->>DB: Recheck 10:30 to noon
    DB-->>Y: No eligible pair
    Y->>DB: Roll back
    Y-->>B: 409 Conflict
```

The [write transaction](internal/scheduler/write.go) locks the customer first to coordinate retries and prevent overlapping bookings for one vehicle across dealers. The dealership lock then serializes allocation at that branch. After waiting, the scheduler checks the clock again in case the start has passed. A **separate query** gets a fresh [Read Committed snapshot](https://www.postgresql.org/docs/17/transaction-iso.html#XACT-READ-COMMITTED) that includes the previous lock holder’s commit.

If another pair is free, Sam can still get the requested time. Otherwise the API returns `409 slot_unavailable` rather than silently moving the booking. The [last-slot race](integration/concurrency_test.go) checks the persisted result: one appointment, one notification job and no appointment for the losing driver.

## Retries and changes

`Idempotency-Key` answers **“Did my original booking succeed?”** The key is scoped to the customer. Replaying the original request returns the current record, even if the original start is in the past. Using the key for different intent returns `409 idempotency_key_reused`. Keeping the original start and key costs storage but makes a lost response recoverable.

`If-Match` answers **“Am I editing the version I saw?”** A change requires the current quoted ETag and a future confirmed appointment. Here is what happens if Alex moves the booking while another tab still has version 1:

| Request for the same appointment | Response | Effect on the diary |
|---|---|---|
| `POST` for 10:30 with key `K` | `201` · version 1 | Reserve 10:30–12:00 |
| `PATCH` to 10:15 with `If-Match: "1"` | `200` · version 2 | Replace the reservation with 10:15–11:45 |
| Retry the original 10:30 `POST` with `K` | `200` · version 2 | Return the same ID at 10:15; no new job |
| Old tab sends `DELETE` with `If-Match: "1"` | `412 stale_version` | Keep the new time; the tab must reread |
| After rereading, `DELETE` with `If-Match: "2"` | `200` · version 3 | Keep the cancelled record and release capacity |

The move can overlap its **own** old interval because allocation excludes only that appointment. A failed move preserves the old reservation. Requesting the same start changes neither the version nor the outbox. See the [change and replay tests](integration/appointments_test.go).

## Booking changes and mail jobs commit together

Sending mail before commit risks announcing a rolled-back booking. Sending it immediately after commit risks losing it on a crash. A [transactional outbox](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html) closes that gap without a separate broker or a second system to keep consistent. One local consumer needs durability and retry, not fan-out. The cost is polling and additional database writes.

**Before commit**, a failed job insert rolls back the appointment change and any new retry key. **After commit**, a mail outage delays delivery without undoing the reservation. The [rollback test](integration/appointments_test.go) and [mail recovery check](scripts/check-mail.sh) exercise opposite sides of this boundary.

```mermaid
stateDiagram-v2
    accTitle: Notification job lifecycle
    accDescr: The worker leases a due job. An outdated notice is skipped. Temporary errors or expired leases allow another attempt. Delivery, permanent failure and supersession are terminal.
    [*] --> Pending : Booking change commits
    Pending --> Leased : Claim when due
    Leased --> Pending : Retry delay or lease expiry
    Leased --> Superseded : Newer appointment version
    Leased --> Delivered : SMTP accepted and recorded
    Leased --> Failed : Permanent rejection
```

Pending and leased are phases of the same row, not extra appointment statuses. The [worker](internal/notify/worker.go) releases database locks before SMTP and compares the job’s version with the current appointment. If Alex cancels before the worker checks the earlier notices, only the cancellation needs sending. A temporary error schedules a retry with capped backoff. If a worker dies, another can reclaim the job when its lease expires. The [attempt number](internal/notify/worker_integration_test.go) prevents a late acknowledgement from overwriting a newer claim.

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
