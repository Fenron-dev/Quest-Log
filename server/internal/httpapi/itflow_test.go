package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/itflow"
	"github.com/Fenron-dev/Quest-Log/server/internal/itflowsync"
	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

type fakeITFlow struct {
	filter   store.TicketFilter
	booked   []itflowsync.BookingRequest
	bookErr  error
	replayed bool
	synced   int
}

func (f *fakeITFlow) Status(context.Context) (itflowsync.Status, error) {
	return itflowsync.Status{LastSuccess: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), Problem: "unauthorized", Clients: 2, Tickets: 5}, nil
}

func (f *fakeITFlow) Clients(context.Context) ([]store.ITFlowClient, error) {
	return []store.ITFlowClient{{ID: 1, Name: "Beispiel GmbH", Abbreviation: "BSP"}}, nil
}

func (f *fakeITFlow) Tickets(_ context.Context, filter store.TicketFilter) ([]store.ITFlowTicket, error) {
	f.filter = filter
	return []store.ITFlowTicket{
		{ID: 10, ClientID: 1, Number: "TKT-10", Subject: "Drucker", Status: 2, StatusName: "Open"},
		{ID: 11, Number: "TKT-11", Subject: "Intern", Status: 5, StatusName: "Closed", ClosedAt: "2026-11-30 10:00:00"},
	}, nil
}

func (f *fakeITFlow) RequestSync() bool {
	f.synced++
	return f.synced == 1
}

func (f *fakeITFlow) BookTime(_ context.Context, req itflowsync.BookingRequest) (itflowsync.BookingResult, error) {
	f.booked = append(f.booked, req)
	if f.bookErr != nil {
		return itflowsync.BookingResult{}, f.bookErr
	}
	return itflowsync.BookingResult{ReplyID: 501, Replayed: f.replayed}, nil
}

func itflowHarness(t *testing.T, it ITFlow) (http.Handler, string) {
	t.Helper()
	fa := newFakeAuth()
	h := New(Options{Auth: fa, ITFlow: it, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	tok, _ := fa.Login(context.Background(), "techniker", "richtig", "")
	return h, tok.AccessToken
}

func call(h http.Handler, tok, method, path, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "192.0.2.10:40000"
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestITFlowNotConfigured(t *testing.T) {
	h, tok := itflowHarness(t, nil)
	rec := call(h, tok, "GET", "/api/v1/itflow/status", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"configured":false,"syncing":false,"clients":0,"tickets":0}` {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"GET /api/v1/itflow/clients", "GET /api/v1/itflow/tickets", "POST /api/v1/itflow/sync"} {
		method, path, _ := strings.Cut(p, " ")
		if rec := call(h, tok, method, path, ""); rec.Code != 503 || !strings.Contains(rec.Body.String(), "itflow_not_configured") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestITFlowNeedsAuth(t *testing.T) {
	h, _ := itflowHarness(t, &fakeITFlow{})
	for _, p := range []string{"GET /api/v1/itflow/status", "GET /api/v1/itflow/clients", "GET /api/v1/itflow/tickets", "POST /api/v1/itflow/sync", "POST /api/v1/itflow/tickets/1/time"} {
		method, path, _ := strings.Cut(p, " ")
		if rec := call(h, "", method, path, ""); rec.Code != 401 {
			t.Errorf("%s without token: %d", p, rec.Code)
		}
	}
}

func TestITFlowReads(t *testing.T) {
	it := &fakeITFlow{}
	h, tok := itflowHarness(t, it)

	rec := call(h, tok, "GET", "/api/v1/itflow/status", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"last_success":"2026-12-01T08:00:00Z"`) || !strings.Contains(rec.Body.String(), `"problem":"unauthorized"`) {
		t.Fatalf("status: %s", rec.Body)
	}

	rec = call(h, tok, "GET", "/api/v1/itflow/clients", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `{"id":1,"name":"Beispiel GmbH","abbreviation":"BSP","lead":false,"archived":false}`) {
		t.Fatalf("clients: %s", rec.Body)
	}

	rec = call(h, tok, "GET", "/api/v1/itflow/tickets?client_id=1&include_closed=true", "")
	if rec.Code != 200 || it.filter.ClientID != 1 || !it.filter.IncludeClosed {
		t.Fatalf("tickets: %d %+v", rec.Code, it.filter)
	}
	var body struct {
		Tickets []map[string]any `json:"tickets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Tickets) != 2 || body.Tickets[0]["open"] != true || body.Tickets[1]["open"] != false || body.Tickets[1]["client_id"] != nil {
		t.Fatalf("tickets body %v", body.Tickets)
	}
	for _, q := range []string{"?client_id=abc", "?client_id=-1", "?include_closed=maybe"} {
		if rec := call(h, tok, "GET", "/api/v1/itflow/tickets"+q, ""); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}

	rec = call(h, tok, "POST", "/api/v1/itflow/sync", "")
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"started":true`) {
		t.Fatalf("sync: %d %s", rec.Code, rec.Body)
	}
	rec = call(h, tok, "POST", "/api/v1/itflow/sync", "")
	if !strings.Contains(rec.Body.String(), `"started":false`) {
		t.Fatalf("second sync: %s", rec.Body)
	}
}

const bookingID = "6F1C2B9E-3D4A-4C5B-8E7F-0A1B2C3D4E5F"

func TestITFlowBookTime(t *testing.T) {
	it := &fakeITFlow{}
	h, tok := itflowHarness(t, it)

	rec := call(h, tok, "POST", "/api/v1/itflow/tickets/10/time", `{"booking_id":"`+bookingID+`","minutes":30,"note":"  Toner getauscht  "}`)
	if rec.Code != 201 || strings.TrimSpace(rec.Body.String()) != `{"reply_id":501,"replayed":false}` {
		t.Fatalf("book: %d %s", rec.Code, rec.Body)
	}
	got := it.booked[0]
	if got.ID != strings.ToLower(bookingID) || got.UserID != "u1" || got.TicketID != 10 || got.Minutes != 30 || got.Note != "Toner getauscht" {
		t.Fatalf("request %+v", got)
	}
	it.replayed = true
	if rec := call(h, tok, "POST", "/api/v1/itflow/tickets/10/time", `{"booking_id":"`+bookingID+`","minutes":30,"note":"x"}`); rec.Code != 200 {
		t.Fatalf("replay: %d", rec.Code)
	}

	bad := []string{
		`{"booking_id":"nope","minutes":30,"note":"x"}`,
		`{"booking_id":"` + bookingID + `","minutes":0,"note":"x"}`,
		`{"booking_id":"` + bookingID + `","minutes":1441,"note":"x"}`,
		`{"booking_id":"` + bookingID + `","minutes":5,"note":"   "}`,
		`{"booking_id":"` + bookingID + `","minutes":5,"note":"` + strings.Repeat("ä", 4001) + `"}`,
		`{"booking_id":"` + bookingID + `","minutes":5,"note":"x","ticket_id":3}`,
	}
	for _, b := range bad {
		if rec := call(h, tok, "POST", "/api/v1/itflow/tickets/10/time", b); rec.Code != 400 {
			t.Errorf("%.80s: %d", b, rec.Code)
		}
	}
	if rec := call(h, tok, "POST", "/api/v1/itflow/tickets/abc/time", `{}`); rec.Code != 400 {
		t.Errorf("bad ticket id: %d", rec.Code)
	}
	if len(it.booked) != 2 {
		t.Fatalf("invalid requests reached the service: %d", len(it.booked))
	}
}

func TestITFlowBookingErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{itflowsync.ErrTicketUnknown, 404, "ticket_unknown"},
		{itflowsync.ErrTicketClosed, 409, "ticket_closed"},
		{itflowsync.ErrBookingConflict, 409, "booking_conflict"},
		{itflowsync.ErrBookingPending, 409, "booking_pending"},
		{&itflow.RejectedError{Reason: "That ticket is closed"}, 422, "itflow_rejected"},
		{itflow.ErrUnauthorized, 502, "itflow_unauthorized"},
		{itflow.ErrForbidden, 502, "itflow_forbidden"},
		{itflow.ErrNotFound, 502, "itflow_outdated"},
		{errors.Join(itflowsync.ErrOutcomeUnknown, errors.New("reset")), 504, "booking_unknown"},
		{errors.New("db exploded at host x"), 500, "internal"},
	}
	for _, tc := range cases {
		it := &fakeITFlow{bookErr: tc.err}
		h, tok := itflowHarness(t, it)
		rec := call(h, tok, "POST", "/api/v1/itflow/tickets/10/time", `{"booking_id":"`+bookingID+`","minutes":5,"note":"x"}`)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"error":"`+tc.code+`"`) || strings.Contains(rec.Body.String(), "host x") {
			t.Errorf("%v: %d %s", tc.err, rec.Code, rec.Body)
		}
	}
	it := &fakeITFlow{bookErr: &itflow.RejectedError{Reason: "That ticket is closed"}}
	h, tok := itflowHarness(t, it)
	rec := call(h, tok, "POST", "/api/v1/itflow/tickets/10/time", `{"booking_id":"`+bookingID+`","minutes":5,"note":"x"}`)
	if !strings.Contains(rec.Body.String(), `"message":"That ticket is closed"`) {
		t.Fatalf("reason missing: %s", rec.Body)
	}
}
