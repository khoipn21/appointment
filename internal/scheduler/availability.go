package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Search supplies a local date ($5); allocation supplies an exact instant ($6).
// Step between local midnights in elapsed minutes, not 96 assumed wall-clock
// positions. Convert shift boundaries to instants before testing containment.
// Each lateral join picks one resource independently, without forming all pairs.
const availabilitySQL = `
WITH request AS (
    SELECT d.time_zone, s.duration_minutes * interval '1 minute' AS duration,
           COALESCE($5::date, ($6::timestamptz AT TIME ZONE d.time_zone)::date) AS work_date,
           ($7::timestamptz AT TIME ZONE d.time_zone)::date AS today,
           $6::timestamptz AS requested
    FROM dealership_services ds
    JOIN dealerships d ON d.id = ds.dealership_id
    JOIN services s ON s.id = ds.service_id
    JOIN vehicles v ON v.customer_id = $1 AND v.id = $2
    WHERE ds.dealership_id = $3 AND ds.service_id = $4
), calendar AS (
    SELECT r.*, work_date BETWEEN today AND today + 90
           AND (requested IS NULL OR extract(minute FROM requested AT TIME ZONE time_zone)::int % 15 = 0) AS valid
    FROM request r
), candidates AS (
    SELECT c.work_date, c.time_zone, tstzrange(g.start_at, g.start_at + c.duration, '[)') AS period
    FROM calendar c
    CROSS JOIN LATERAL generate_series(
        COALESCE(c.requested, c.work_date::timestamp AT TIME ZONE c.time_zone),
        COALESCE(c.requested, ((c.work_date + 1)::timestamp AT TIME ZONE c.time_zone) - interval '15 minutes'),
        interval '15 minutes') AS g(start_at)
    WHERE c.valid AND g.start_at > $7
      AND NOT EXISTS (SELECT 1 FROM closures WHERE dealership_id = $3 AND closed_on = c.work_date)
), eligible AS (
    SELECT c.period, tech.technician_id, bay.bay_id
    FROM candidates c
    CROSS JOIN LATERAL (
        SELECT q.technician_id
        FROM technician_qualifications q JOIN technician_shifts sh USING (technician_id)
        WHERE q.dealership_id = $3 AND q.service_id = $4
          AND sh.iso_weekday = extract(isodow FROM c.work_date)
          AND (c.work_date + sh.opens_at) AT TIME ZONE c.time_zone <= lower(c.period)
          AND (c.work_date + sh.closes_at) AT TIME ZONE c.time_zone >= upper(c.period)
          AND NOT EXISTS (
              SELECT 1 FROM appointments a
              WHERE a.status = 'confirmed' AND a.technician_id = q.technician_id
                AND a.reserved && c.period AND a.id IS DISTINCT FROM $8::uuid)
        ORDER BY q.technician_id LIMIT 1
    ) tech
    CROSS JOIN LATERAL (
        SELECT b.bay_id
        FROM bay_capabilities b JOIN bay_shifts sh USING (bay_id)
        WHERE b.dealership_id = $3 AND b.service_id = $4
          AND sh.iso_weekday = extract(isodow FROM c.work_date)
          AND (c.work_date + sh.opens_at) AT TIME ZONE c.time_zone <= lower(c.period)
          AND (c.work_date + sh.closes_at) AT TIME ZONE c.time_zone >= upper(c.period)
          AND NOT EXISTS (
              SELECT 1 FROM appointments a
              WHERE a.status = 'confirmed' AND a.bay_id = b.bay_id
                AND a.reserved && c.period AND a.id IS DISTINCT FROM $8::uuid)
        ORDER BY b.bay_id LIMIT 1
    ) bay
    WHERE NOT EXISTS (
        SELECT 1 FROM appointments a
        WHERE a.status = 'confirmed' AND a.vehicle_id = $2
          AND a.reserved && c.period AND a.id IS DISTINCT FROM $8::uuid)
)
SELECT c.valid, lower(e.period), upper(e.period), e.technician_id, e.bay_id
FROM calendar c LEFT JOIN eligible e ON true
ORDER BY lower(e.period)`

type assignment struct {
	Slot
	technicianID string
	bayID        string
}

// The left join distinguishes an unknown/foreign request (no calendar row)
// from an invalid date or grid, and from a legitimate day with no capacity.
func scanAssignment(row pgx.Row) (assignment, error) {
	var valid bool
	var start, end pgtype.Timestamptz
	var technician, bay pgtype.Text
	if err := row.Scan(&valid, &start, &end, &technician, &bay); err != nil {
		return assignment{}, lookupError(err)
	}
	if !valid {
		return assignment{}, ErrInvalid
	}
	if !start.Valid {
		return assignment{}, ErrUnavailable
	}
	return assignment{
		Slot:         Slot{StartsAt: start.Time.UTC(), EndsAt: end.Time.UTC()},
		technicianID: technician.String,
		bayID:        bay.String,
	}, nil
}

func (s *Store) Availability(ctx context.Context, customerID string, q Query) ([]Slot, error) {
	date, err := time.Parse(time.DateOnly, q.Date)
	if err != nil || q.VehicleID == "" || q.DealershipID == "" || q.ServiceID == "" {
		return nil, ErrInvalid
	}
	rows, err := s.pool.Query(ctx, availabilitySQL,
		customerID, q.VehicleID, q.DealershipID, q.ServiceID, date, nil, s.now(), nil)
	if err != nil {
		return nil, dbError(err)
	}
	slots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Slot, error) {
		choice, err := scanAssignment(row)
		return choice.Slot, err
	})
	if errors.Is(err, ErrUnavailable) {
		return []Slot{}, nil
	}
	if err != nil {
		return nil, dbError(err)
	}
	if len(slots) == 0 {
		return nil, ErrNotFound
	}
	return slots, nil
}

func allocate(ctx context.Context, tx pgx.Tx, customerID string, b Booking, now time.Time, moving pgtype.UUID) (assignment, error) {
	// Reject fractions before the driver can truncate them to microseconds.
	if !b.StartsAt.After(now) || b.StartsAt.Second() != 0 || b.StartsAt.Nanosecond() != 0 {
		return assignment{}, ErrInvalid
	}
	return scanAssignment(tx.QueryRow(ctx, availabilitySQL,
		customerID, b.VehicleID, b.DealershipID, b.ServiceID, nil, b.StartsAt, now, moving))
}
