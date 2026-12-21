BEGIN;

CREATE EXTENSION IF NOT EXISTS btree_gist WITH SCHEMA public;

CREATE TABLE customers (
    id text PRIMARY KEY,
    demo_token text NOT NULL UNIQUE,
    email text NOT NULL CHECK (email LIKE '%@%.test')
);

CREATE TABLE vehicles (
    id text PRIMARY KEY,
    customer_id text NOT NULL REFERENCES customers,
    make text NOT NULL,
    model text NOT NULL,
    registration text NOT NULL UNIQUE,
    UNIQUE (customer_id, id)
);

CREATE TABLE dealerships (
    id text PRIMARY KEY,
    name text NOT NULL,
    time_zone text NOT NULL
);

CREATE TABLE services (
    id text PRIMARY KEY,
    name text NOT NULL,
    duration_minutes integer NOT NULL CHECK (duration_minutes > 0)
);

CREATE TABLE dealership_services (
    dealership_id text REFERENCES dealerships,
    service_id text REFERENCES services,
    PRIMARY KEY (dealership_id, service_id)
);

CREATE TABLE technicians (
    id text PRIMARY KEY,
    dealership_id text NOT NULL REFERENCES dealerships,
    name text NOT NULL,
    UNIQUE (dealership_id, id)
);

CREATE TABLE service_bays (
    id text PRIMARY KEY,
    dealership_id text NOT NULL REFERENCES dealerships,
    name text NOT NULL,
    UNIQUE (dealership_id, id)
);

CREATE TABLE technician_qualifications (
    dealership_id text,
    service_id text,
    technician_id text,
    PRIMARY KEY (dealership_id, service_id, technician_id),
    FOREIGN KEY (dealership_id, service_id) REFERENCES dealership_services,
    FOREIGN KEY (dealership_id, technician_id) REFERENCES technicians (dealership_id, id)
);

CREATE TABLE bay_capabilities (
    dealership_id text,
    service_id text,
    bay_id text,
    PRIMARY KEY (dealership_id, service_id, bay_id),
    FOREIGN KEY (dealership_id, service_id) REFERENCES dealership_services,
    FOREIGN KEY (dealership_id, bay_id) REFERENCES service_bays (dealership_id, id)
);

-- One row per uninterrupted window, in the dealership's local civil time.
CREATE TABLE technician_shifts (
    technician_id text REFERENCES technicians,
    iso_weekday smallint CHECK (iso_weekday BETWEEN 1 AND 7),
    opens_at time,
    closes_at time NOT NULL CHECK (closes_at > opens_at),
    PRIMARY KEY (technician_id, iso_weekday, opens_at)
);

CREATE TABLE bay_shifts (
    bay_id text REFERENCES service_bays,
    iso_weekday smallint CHECK (iso_weekday BETWEEN 1 AND 7),
    opens_at time,
    closes_at time NOT NULL CHECK (closes_at > opens_at),
    PRIMARY KEY (bay_id, iso_weekday, opens_at)
);

CREATE TABLE closures (
    dealership_id text REFERENCES dealerships,
    closed_on date,
    PRIMARY KEY (dealership_id, closed_on)
);

CREATE TABLE appointments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id text NOT NULL,
    vehicle_id text NOT NULL,
    dealership_id text NOT NULL,
    service_id text NOT NULL,
    technician_id text NOT NULL,
    bay_id text NOT NULL,
    starts_at timestamptz NOT NULL,
    ends_at timestamptz NOT NULL CHECK (ends_at > starts_at),
    reserved tstzrange GENERATED ALWAYS AS (tstzrange(starts_at, ends_at, '[)')) STORED,
    status text NOT NULL DEFAULT 'confirmed' CHECK (status IN ('confirmed', 'cancelled')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),

    -- Only the start can change out of the four original request fields.
    original_starts_at timestamptz NOT NULL,
    idempotency_key text NOT NULL CHECK (idempotency_key COLLATE "C" ~ '^[!-~]{1,128}$'),
    UNIQUE (customer_id, idempotency_key),
    FOREIGN KEY (customer_id, vehicle_id) REFERENCES vehicles (customer_id, id),
    FOREIGN KEY (dealership_id, service_id, technician_id) REFERENCES technician_qualifications,
    FOREIGN KEY (dealership_id, service_id, bay_id) REFERENCES bay_capabilities,

    -- These partial GiST indexes also serve the three availability probes.
    CONSTRAINT technician_overlap EXCLUDE USING gist (technician_id WITH =, reserved WITH &&)
        WHERE (status = 'confirmed'),
    CONSTRAINT bay_overlap EXCLUDE USING gist (bay_id WITH =, reserved WITH &&)
        WHERE (status = 'confirmed'),
    CONSTRAINT vehicle_overlap EXCLUDE USING gist (vehicle_id WITH =, reserved WITH &&)
        WHERE (status = 'confirmed')
);

CREATE INDEX appointments_by_customer ON appointments (customer_id, starts_at, id);

CREATE TABLE notification_jobs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    appointment_id uuid NOT NULL REFERENCES appointments,
    version integer NOT NULL CHECK (version > 0),
    kind text NOT NULL CHECK (kind IN ('confirmed', 'rescheduled', 'cancelled')),
    recipient text NOT NULL CHECK (recipient LIKE '%@%.test'),
    starts_at timestamptz NOT NULL,
    dealership_name text NOT NULL,
    time_zone text NOT NULL,
    service_name text NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamptz NOT NULL DEFAULT now(),
    delivered_at timestamptz,
    failed_at timestamptz,
    superseded_at timestamptz,
    CHECK (num_nonnulls(delivered_at, failed_at, superseded_at) <= 1),
    UNIQUE (appointment_id, version)
);

CREATE INDEX pending_notifications ON notification_jobs (available_at, id)
    WHERE delivered_at IS NULL AND failed_at IS NULL AND superseded_at IS NULL;

COMMIT;
