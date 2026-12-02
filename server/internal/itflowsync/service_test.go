package itflowsync

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/itflow"
	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

type fakeAPI struct {
	mu       sync.Mutex
	clients  []itflow.Row
	tickets  []itflow.Row
	readErr  error
	replyErr error
	replies  []itflow.TicketReply
}

func (f *fakeAPI) ReadAll(_ context.Context, module string) ([]itflow.Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	if module == "clients" {
		return f.clients, nil
	}
	return f.tickets, nil
}

func (f *fakeAPI) CreateTicketReply(_ context.Context, r itflow.TicketReply) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replyErr != nil {
		return 0, f.replyErr
	}
	f.replies = append(f.replies, r)
	return int64(500 + len(f.replies)), nil
}

// memMirror keeps the copy in memory with the store's booking rules.
type memMirror struct {
	mu       sync.Mutex
	clients  map[int64]store.ITFlowClient
	tickets  map[int64]store.ITFlowTicket
	bookings map[string]store.Booking
	fail     error
}

func newMirror() *memMirror {
	return &memMirror{clients: map[int64]store.ITFlowClient{}, tickets: map[int64]store.ITFlowTicket{}, bookings: map[string]store.Booking{}}
}

func (m *memMirror) ReplaceITFlowClients(_ context.Context, rows []store.ITFlowClient, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.clients = map[int64]store.ITFlowClient{}
	for _, c := range rows {
		m.clients[c.ID] = c
	}
	return nil
}

func (m *memMirror) ReplaceITFlowTickets(_ context.Context, rows []store.ITFlowTicket, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tickets = map[int64]store.ITFlowTicket{}
	for _, t := range rows {
		m.tickets[t.ID] = t
	}
	return nil
}

func (m *memMirror) ITFlowCounts(context.Context) (int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.clients), len(m.tickets), nil
}

func (m *memMirror) ITFlowClients(context.Context) ([]store.ITFlowClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.ITFlowClient
	for _, c := range m.clients {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *memMirror) ITFlowTickets(_ context.Context, f store.TicketFilter) ([]store.ITFlowTicket, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.ITFlowTicket
	for _, t := range m.tickets {
		if (f.ClientID == 0 || t.ClientID == f.ClientID) && (f.IncludeClosed || t.Open()) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (m *memMirror) ITFlowTicket(_ context.Context, id int64) (store.ITFlowTicket, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tickets[id]
	if !ok {
		return t, store.ErrNotFound
	}
	return t, nil
}

func (m *memMirror) ClaimBooking(_ context.Context, b store.Booking, _ time.Time) (store.Booking, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	got, ok := m.bookings[b.ID]
	if !ok || (got.State == store.BookingFailed && got.UserID == b.UserID && got.TicketID == b.TicketID && got.Seconds == b.Seconds) {
		b.State = store.BookingPending
		m.bookings[b.ID] = b
		return b, true, nil
	}
	return got, false, nil
}

func (m *memMirror) FinishBooking(_ context.Context, id string, replyID int64, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bookings[id]
	b.State, b.ReplyID = store.BookingDone, replyID
	m.bookings[id] = b
	return nil
}

func (m *memMirror) FailBooking(_ context.Context, id string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bookings[id]
	b.State = store.BookingFailed
	m.bookings[id] = b
	return nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func sampleAPI() *fakeAPI {
	return &fakeAPI{
		clients: []itflow.Row{
			{"client_id": "1", "client_name": " Beispiel GmbH ", "client_abbreviation": "BSP", "client_lead": "0", "client_archived_at": nil},
			{"client_id": "2", "client_name": "Muster AG", "client_lead": "1", "client_archived_at": "2026-01-02 10:00:00"},
			{"client_id": "1", "client_name": "Beispiel GmbH"}, // repeated by paging
			{"client_name": "ohne ID"},
		},
		tickets: []itflow.Row{
			{"ticket_id": "10", "ticket_client_id": "1", "ticket_prefix": "TKT-", "ticket_number": "10", "ticket_subject": "Drucker", "ticket_status": "2", "ticket_billable": "1", "ticket_project_id": "0", "ticket_created_at": "2026-11-20 08:00:00", "ticket_closed_at": nil},
			{"ticket_id": 11.0, "ticket_client_id": 1.0, "ticket_prefix": "TKT-", "ticket_number": 11.0, "ticket_subject": "Alt", "ticket_status": "Closed", "ticket_closed_at": "2026-11-21 09:00:00"},
			{"ticket_id": "12", "ticket_client_id": "2", "ticket_prefix": "TKT-", "ticket_number": "12", "ticket_subject": "Eigener Status", "ticket_status": "7"},
		},
	}
}

func TestSyncMapsRecords(t *testing.T) {
	api, mirror := sampleAPI(), newMirror()
	svc := New(api, mirror, quiet(), time.Hour, nil)
	if err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(mirror.clients) != 2 {
		t.Fatalf("clients %+v", mirror.clients)
	}
	c1, c2 := mirror.clients[1], mirror.clients[2]
	if c1.Name != "Beispiel GmbH" || c1.Abbreviation != "BSP" || c1.Lead || c1.Archived || !c2.Lead || !c2.Archived {
		t.Fatalf("client mapping %+v %+v", c1, c2)
	}
	t10, t11, t12 := mirror.tickets[10], mirror.tickets[11], mirror.tickets[12]
	if t10.Number != "TKT-10" || t10.Status != 2 || t10.StatusName != "Open" || !t10.Billable || t10.ProjectID != 0 || t10.CreatedAt != "2026-11-20 08:00:00" || t10.ClosedAt != "" || !t10.Open() {
		t.Fatalf("ticket 10 %+v", t10)
	}
	if t11.Number != "TKT-11" || t11.Status != store.TicketStatusClosed || t11.Open() {
		t.Fatalf("ticket 11 %+v", t11)
	}
	if t12.Status != 7 || t12.StatusName != "Status 7" {
		t.Fatalf("ticket 12 %+v", t12)
	}
	st, _ := svc.Status(context.Background())
	if st.Problem != "" || st.LastSuccess.IsZero() || st.Clients != 2 || st.Tickets != 3 || st.Running {
		t.Fatalf("status %+v", st)
	}
}

func TestSyncProblems(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{itflow.ErrUnauthorized, ProblemUnauthorized},
		{itflow.ErrForbidden, ProblemForbidden},
		{itflow.ErrNotFound, ProblemOutdated},
		{errors.New("dial tcp: timeout"), ProblemUnreachable},
	}
	for _, tc := range cases {
		api, mirror := sampleAPI(), newMirror()
		api.readErr = tc.err
		svc := New(api, mirror, quiet(), time.Hour, nil)
		if err := svc.SyncOnce(context.Background()); err == nil {
			t.Fatalf("%v: no error", tc.err)
		}
		if st, _ := svc.Status(context.Background()); st.Problem != tc.want {
			t.Errorf("%v: problem %q, want %q", tc.err, st.Problem, tc.want)
		}
	}

	api, mirror := sampleAPI(), newMirror()
	svc := New(api, mirror, quiet(), time.Hour, nil)
	_ = svc.SyncOnce(context.Background())
	// ITFlow suddenly answers "nothing": the stored copy stays.
	api.clients = nil
	if err := svc.SyncOnce(context.Background()); err == nil {
		t.Fatal("empty answer accepted")
	}
	if st, _ := svc.Status(context.Background()); st.Problem != ProblemEmpty || st.Clients != 2 {
		t.Fatalf("status after empty answer %+v", st)
	}
	mirror.fail = errors.New("disk full")
	api.clients = sampleAPI().clients
	_ = svc.SyncOnce(context.Background())
	if st, _ := svc.Status(context.Background()); st.Problem != ProblemDatabase {
		t.Fatalf("db problem: %+v", st)
	}
}

func TestRequestSync(t *testing.T) {
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	svc := New(sampleAPI(), newMirror(), quiet(), time.Hour, func() time.Time { return clock })
	if !svc.RequestSync() {
		t.Fatal("first request refused")
	}
	_ = svc.SyncOnce(context.Background())
	if svc.RequestSync() {
		t.Fatal("request right after a sync accepted")
	}
	clock = clock.Add(2 * time.Minute)
	if !svc.RequestSync() {
		t.Fatal("request after cooldown refused")
	}
}

func TestRunStopsWithContext(t *testing.T) {
	api := sampleAPI()
	svc := New(api, newMirror(), quiet(), time.Hour, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := svc.Status(context.Background()); !st.LastSuccess.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first sync did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func bookingSetup(t *testing.T) (*Service, *fakeAPI, *memMirror) {
	t.Helper()
	api, mirror := sampleAPI(), newMirror()
	svc := New(api, mirror, quiet(), time.Hour, nil)
	if err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	return svc, api, mirror
}

func TestBookTime(t *testing.T) {
	svc, api, _ := bookingSetup(t)
	ctx := context.Background()
	req := BookingRequest{ID: "b-1", UserID: "u1", TicketID: 10, Minutes: 30, Note: "Toner getauscht <b>\nTest"}

	res, err := svc.BookTime(ctx, req)
	if err != nil || res.ReplyID != 501 || res.Replayed {
		t.Fatalf("book: %+v %v", res, err)
	}
	r := api.replies[0]
	if r.TicketID != 10 || r.ClientID != 1 || r.TimeWorked != 30*time.Minute || r.HTML != "Toner getauscht &lt;b&gt;<br>\nTest" {
		t.Fatalf("reply %+v", r)
	}
	// The app repeats the request (e.g. after a lost answer): no second booking.
	res, err = svc.BookTime(ctx, req)
	if err != nil || !res.Replayed || res.ReplyID != 501 || len(api.replies) != 1 {
		t.Fatalf("replay: %+v %v, %d replies", res, err, len(api.replies))
	}
	changed := req
	changed.Minutes = 40
	if _, err := svc.BookTime(ctx, changed); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("changed booking: %v", err)
	}
	other := req
	other.UserID = "u2"
	if _, err := svc.BookTime(ctx, other); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("other user: %v", err)
	}
}

func TestBookTimeRefusals(t *testing.T) {
	svc, api, mirror := bookingSetup(t)
	ctx := context.Background()

	if _, err := svc.BookTime(ctx, BookingRequest{ID: "x", UserID: "u1", TicketID: 999, Minutes: 5, Note: "n"}); !errors.Is(err, ErrTicketUnknown) {
		t.Fatalf("unknown ticket: %v", err)
	}
	if _, err := svc.BookTime(ctx, BookingRequest{ID: "c", UserID: "u1", TicketID: 11, Minutes: 5, Note: "n"}); !errors.Is(err, ErrTicketClosed) {
		t.Fatalf("closed ticket: %v", err)
	}

	// ITFlow refuses: the booking may be retried later with the same ID.
	api.replyErr = &itflow.RejectedError{Reason: "That ticket is closed"}
	req := BookingRequest{ID: "r", UserID: "u1", TicketID: 10, Minutes: 5, Note: "n"}
	if _, err := svc.BookTime(ctx, req); !errors.Is(err, itflow.ErrRejected) {
		t.Fatalf("rejected: %v", err)
	}
	if mirror.bookings["r"].State != store.BookingFailed {
		t.Fatalf("state %q", mirror.bookings["r"].State)
	}
	api.replyErr = nil
	if res, err := svc.BookTime(ctx, req); err != nil || res.Replayed {
		t.Fatalf("retry after refusal: %+v %v", res, err)
	}

	// Network trouble: ITFlow may have stored it, so no automatic retry.
	api.replyErr = errors.New("connection reset")
	req2 := BookingRequest{ID: "u", UserID: "u1", TicketID: 10, Minutes: 5, Note: "n"}
	if _, err := svc.BookTime(ctx, req2); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("unknown outcome: %v", err)
	}
	api.replyErr = nil
	if _, err := svc.BookTime(ctx, req2); !errors.Is(err, ErrBookingPending) {
		t.Fatalf("retry of unknown outcome: %v", err)
	}
}

func TestBookingSurvivesCancelledRequest(t *testing.T) {
	svc, api, mirror := bookingSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the app hung up
	res, err := svc.BookTime(ctx, BookingRequest{ID: "k", UserID: "u1", TicketID: 10, Minutes: 15, Note: "n"})
	if err != nil || len(api.replies) != 1 || mirror.bookings["k"].State != store.BookingDone || res.ReplyID == 0 {
		t.Fatalf("cancelled request: %+v %v", res, err)
	}
}
