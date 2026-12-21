BEGIN;

-- Public demo identities only. All mail stays in the local test sink.
INSERT INTO customers (id, demo_token, email) VALUES
    ('alex', 'demo-alex', 'alex@example.test'),
    ('sam',  'demo-sam',  'sam@example.test');

INSERT INTO vehicles (id, customer_id, make, model, registration) VALUES
    ('alex-ev',  'alex', 'Nissan', 'Leaf',  'DEMO EV1'),
    ('alex-car', 'alex', 'Ford',   'Focus', 'DEMO CAR'),
    ('sam-ev',   'sam',  'Kia',    'EV6',   'DEMO EV2');

INSERT INTO dealerships (id, name, time_zone) VALUES
    ('riverside', 'Riverside Motors', 'Europe/London'),
    ('harbour',   'Harbour Auto',     'Europe/Paris');

INSERT INTO services (id, name, duration_minutes) VALUES
    ('routine',  'Routine service', 60),
    ('ev-check', 'EV battery and safety check', 90);

INSERT INTO dealership_services (dealership_id, service_id) VALUES
    ('riverside', 'routine'),
    ('riverside', 'ev-check'),
    ('harbour',   'routine');

INSERT INTO technicians (id, dealership_id, name) VALUES
    ('riverside-amy', 'riverside', 'Amy'),
    ('riverside-jay', 'riverside', 'Jay'),
    ('harbour-noa',   'harbour',   'Noa');

INSERT INTO service_bays (id, dealership_id, name) VALUES
    ('riverside-1', 'riverside', 'General service'),
    ('riverside-2', 'riverside', 'High voltage equipped'),
    ('harbour-1',   'harbour',   'General service');

INSERT INTO technician_qualifications (dealership_id, service_id, technician_id) VALUES
    ('riverside', 'routine',  'riverside-amy'),
    ('riverside', 'routine',  'riverside-jay'),
    ('riverside', 'ev-check', 'riverside-jay'),
    ('harbour',   'routine',  'harbour-noa');

INSERT INTO bay_capabilities (dealership_id, service_id, bay_id) VALUES
    ('riverside', 'routine',  'riverside-1'),
    ('riverside', 'routine',  'riverside-2'),
    ('riverside', 'ev-check', 'riverside-2'),
    ('harbour',   'routine',  'harbour-1');

-- Monday to Friday, with a real break and no overnight shifts.
INSERT INTO technician_shifts (technician_id, iso_weekday, opens_at, closes_at)
SELECT t.id, weekday, opens_at, closes_at
FROM technicians t
CROSS JOIN generate_series(1, 5) AS days(weekday)
CROSS JOIN (VALUES (time '08:00', time '12:00'),
                   (time '12:30', time '17:00')) AS windows(opens_at, closes_at);

INSERT INTO bay_shifts (bay_id, iso_weekday, opens_at, closes_at)
SELECT b.id, weekday, opens_at, closes_at
FROM service_bays b
CROSS JOIN generate_series(1, 5) AS days(weekday)
CROSS JOIN (VALUES (time '08:00', time '12:00'),
                   (time '12:30', time '17:00')) AS windows(opens_at, closes_at);

INSERT INTO closures (dealership_id, closed_on) VALUES
    ('riverside', date '2026-12-25'),
    ('harbour',   date '2026-12-25');

COMMIT;
