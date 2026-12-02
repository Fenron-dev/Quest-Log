package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ITFlowClient is the part of an ITFlow client the app uses.
type ITFlowClient struct {
	ID           int64
	Name         string
	Abbreviation string
	Lead         bool
	Archived     bool
}

// ITFlowTicket is the part of an ITFlow ticket the app uses.
type ITFlowTicket struct {
	ID         int64
	ClientID   int64 // 0: no client
	Number     string
	Subject    string
	Status     int64
	StatusName string
	Priority   string
	Billable   bool
	ProjectID  int64 // 0: no project
	CreatedAt  string
	UpdatedAt  string
	ResolvedAt string
	ClosedAt   string
	Archived   bool
}

// Open reports whether replies and time can still go on the ticket.
func (t ITFlowTicket) Open() bool {
	return t.ClosedAt == "" && !t.Archived && t.Status != TicketStatusClosed
}

// Standard ITFlow ticket statuses; installations may add their own.
const (
	TicketStatusNew      = 1
	TicketStatusOpen     = 2
	TicketStatusOnHold   = 3
	TicketStatusResolved = 4
	TicketStatusClosed   = 5
)

func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

// ReplaceITFlowClients makes the stored clients match rows exactly.
func (db *DB) ReplaceITFlowClients(ctx context.Context, rows []ITFlowClient, now time.Time) error {
	return db.replace(ctx, "itflow_clients", now, len(rows), func(b *pgx.Batch) {
		for _, c := range rows {
			b.Queue(`INSERT INTO itflow_clients (id, name, abbreviation, lead, archived, synced_at)
			         VALUES ($1, $2, $3, $4, $5, $6)
			         ON CONFLICT (id) DO UPDATE SET name = $2, abbreviation = $3, lead = $4,
			                                        archived = $5, synced_at = $6`,
				c.ID, c.Name, c.Abbreviation, c.Lead, c.Archived, now)
		}
	})
}

// ReplaceITFlowTickets makes the stored tickets match rows exactly.
func (db *DB) ReplaceITFlowTickets(ctx context.Context, rows []ITFlowTicket, now time.Time) error {
	return db.replace(ctx, "itflow_tickets", now, len(rows), func(b *pgx.Batch) {
		for _, t := range rows {
			b.Queue(`INSERT INTO itflow_tickets (id, client_id, number, subject, status, status_name,
			                                     priority, billable, project_id, created_at, updated_at,
			                                     resolved_at, closed_at, archived, synced_at)
			         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			         ON CONFLICT (id) DO UPDATE SET client_id = $2, number = $3, subject = $4,
			             status = $5, status_name = $6, priority = $7, billable = $8,
			             project_id = $9, created_at = $10, updated_at = $11,
			             resolved_at = $12, closed_at = $13, archived = $14, synced_at = $15`,
				t.ID, nullID(t.ClientID), t.Number, t.Subject, t.Status, t.StatusName, t.Priority,
				t.Billable, nullID(t.ProjectID), t.CreatedAt, t.UpdatedAt, t.ResolvedAt, t.ClosedAt,
				t.Archived, now)
		}
	})
}

// replace upserts the queued rows and deletes all others, in one
// transaction. table is one of the fixed table names above, never input.
func (db *DB) replace(ctx context.Context, table string, now time.Time, n int, queue func(*pgx.Batch)) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if n > 0 {
		b := &pgx.Batch{}
		queue(b)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM "+pgx.Identifier{table}.Sanitize()+" WHERE synced_at < $1", now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ITFlowCounts returns how many clients and tickets are stored.
func (db *DB) ITFlowCounts(ctx context.Context) (clients, tickets int, err error) {
	err = db.pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM itflow_clients), (SELECT count(*) FROM itflow_tickets)`).
		Scan(&clients, &tickets)
	return clients, tickets, err
}

// ITFlowClients returns all stored clients by name.
func (db *DB) ITFlowClients(ctx context.Context) ([]ITFlowClient, error) {
	rows, err := db.pool.Query(ctx,
		`SELECT id, name, abbreviation, lead, archived FROM itflow_clients ORDER BY lower(name), id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ITFlowClient, error) {
		var c ITFlowClient
		err := r.Scan(&c.ID, &c.Name, &c.Abbreviation, &c.Lead, &c.Archived)
		return c, err
	})
}

// TicketFilter narrows ITFlowTickets.
type TicketFilter struct {
	ClientID      int64 // 0: all clients
	IncludeClosed bool
}

const ticketColumns = `id, coalesce(client_id, 0), number, subject, status, status_name, priority,
	billable, coalesce(project_id, 0), created_at, updated_at, resolved_at, closed_at, archived`

func scanTicket(r pgx.Row) (ITFlowTicket, error) {
	var t ITFlowTicket
	err := r.Scan(&t.ID, &t.ClientID, &t.Number, &t.Subject, &t.Status, &t.StatusName, &t.Priority,
		&t.Billable, &t.ProjectID, &t.CreatedAt, &t.UpdatedAt, &t.ResolvedAt, &t.ClosedAt, &t.Archived)
	return t, err
}

// ITFlowTickets returns stored tickets, newest first.
func (db *DB) ITFlowTickets(ctx context.Context, f TicketFilter) ([]ITFlowTicket, error) {
	rows, err := db.pool.Query(ctx,
		`SELECT `+ticketColumns+` FROM itflow_tickets
		  WHERE ($1::bigint = 0 OR client_id = $1::bigint)
		    AND ($2::boolean OR (closed_at = '' AND NOT archived AND status <> $3::bigint))
		  ORDER BY id DESC`,
		f.ClientID, f.IncludeClosed, TicketStatusClosed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ITFlowTicket, error) { return scanTicket(r) })
}

// ITFlowTicket returns one stored ticket.
func (db *DB) ITFlowTicket(ctx context.Context, id int64) (ITFlowTicket, error) {
	t, err := scanTicket(db.pool.QueryRow(ctx, `SELECT `+ticketColumns+` FROM itflow_tickets WHERE id = $1`, id))
	return t, notFound(err)
}

// Booking states.
const (
	BookingPending = "pending"
	BookingDone    = "done"
	BookingFailed  = "failed"
)

// Booking is time booked (or being booked) on an ITFlow ticket.
type Booking struct {
	ID       string
	UserID   string
	TicketID int64
	Seconds  int64
	State    string
	ReplyID  int64
}

// ClaimBooking starts booking b. It reports claimed=true when the caller
// may send it to ITFlow now: the ID is new, or an earlier attempt with the
// same content failed. Otherwise it returns the stored booking unchanged.
func (db *DB) ClaimBooking(ctx context.Context, b Booking, now time.Time) (Booking, bool, error) {
	tag, err := db.pool.Exec(ctx,
		`INSERT INTO itflow_bookings (id, user_id, ticket_id, seconds, state, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, 'pending', $5, $5) ON CONFLICT (id) DO NOTHING`,
		b.ID, b.UserID, b.TicketID, b.Seconds, now)
	if err != nil {
		return Booking{}, false, err
	}
	if tag.RowsAffected() == 1 {
		b.State, b.ReplyID = BookingPending, 0
		return b, true, nil
	}

	tag, err = db.pool.Exec(ctx,
		`UPDATE itflow_bookings SET state = 'pending', updated_at = $5
		  WHERE id = $1 AND user_id = $2 AND ticket_id = $3 AND seconds = $4 AND state = 'failed'`,
		b.ID, b.UserID, b.TicketID, b.Seconds, now)
	if err != nil {
		return Booking{}, false, err
	}
	if tag.RowsAffected() == 1 {
		b.State, b.ReplyID = BookingPending, 0
		return b, true, nil
	}

	var got Booking
	err = db.pool.QueryRow(ctx,
		`SELECT id::text, user_id::text, ticket_id, seconds, state, coalesce(reply_id, 0)
		   FROM itflow_bookings WHERE id = $1`, b.ID).
		Scan(&got.ID, &got.UserID, &got.TicketID, &got.Seconds, &got.State, &got.ReplyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Booking{}, false, ErrNotFound
	}
	return got, false, err
}

// FinishBooking marks a booking as done with ITFlow's reply ID.
func (db *DB) FinishBooking(ctx context.Context, id string, replyID int64, now time.Time) error {
	_, err := db.pool.Exec(ctx,
		`UPDATE itflow_bookings SET state = 'done', reply_id = $2, updated_at = $3 WHERE id = $1`,
		id, replyID, now)
	return err
}

// FailBooking marks a booking as refused by ITFlow; it may be retried.
func (db *DB) FailBooking(ctx context.Context, id string, now time.Time) error {
	_, err := db.pool.Exec(ctx,
		`UPDATE itflow_bookings SET state = 'failed', updated_at = $2 WHERE id = $1`, id, now)
	return err
}
