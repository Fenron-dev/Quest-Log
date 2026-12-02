package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReplaceITFlowClients(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Now().UTC()
	if err := db.ReplaceITFlowClients(ctx, []ITFlowClient{
		{ID: 1, Name: "Zeta GmbH"},
		{ID: 2, Name: "beispiel GmbH", Abbreviation: "BSP", Lead: true},
		{ID: 3, Name: "Alt AG", Archived: true},
	}, t0); err != nil {
		t.Fatal(err)
	}
	got, err := db.ITFlowClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "Alt AG" || got[1].Abbreviation != "BSP" || !got[1].Lead || !got[0].Archived {
		t.Fatalf("clients %+v", got)
	}

	// Next sync: one renamed, one gone.
	if err := db.ReplaceITFlowClients(ctx, []ITFlowClient{
		{ID: 1, Name: "Zeta Systeme GmbH"},
		{ID: 2, Name: "beispiel GmbH"},
	}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ = db.ITFlowClients(ctx)
	if len(got) != 2 || got[1].Name != "Zeta Systeme GmbH" || got[0].Lead {
		t.Fatalf("after second sync %+v", got)
	}
	c, tk, err := db.ITFlowCounts(ctx)
	if err != nil || c != 2 || tk != 0 {
		t.Fatalf("counts %d %d %v", c, tk, err)
	}
}

func TestReplaceITFlowTickets(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tickets := []ITFlowTicket{
		{ID: 10, ClientID: 1, Number: "TKT-10", Subject: "Drucker", Status: TicketStatusOpen, StatusName: "Open", CreatedAt: "2026-11-20 08:00:00"},
		{ID: 11, ClientID: 1, Number: "TKT-11", Subject: "Erledigt", Status: TicketStatusClosed, StatusName: "Closed", ClosedAt: "2026-11-21 09:00:00"},
		{ID: 12, ClientID: 2, Number: "TKT-12", Subject: "Server", Status: TicketStatusResolved, StatusName: "Resolved", ProjectID: 4, Billable: true},
		{ID: 13, Number: "TKT-13", Subject: "Ohne Kunde", Status: TicketStatusNew, StatusName: "New"},
	}
	if err := db.ReplaceITFlowTickets(ctx, tickets, now); err != nil {
		t.Fatal(err)
	}
	open, err := db.ITFlowTickets(ctx, TicketFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 3 || open[0].ID != 13 || open[0].ClientID != 0 {
		t.Fatalf("open tickets %+v", open)
	}
	forClient, _ := db.ITFlowTickets(ctx, TicketFilter{ClientID: 1, IncludeClosed: true})
	if len(forClient) != 2 || forClient[0].ID != 11 {
		t.Fatalf("client 1 %+v", forClient)
	}
	tk, err := db.ITFlowTicket(ctx, 12)
	if err != nil || tk.ProjectID != 4 || !tk.Billable || !tk.Open() {
		t.Fatalf("ticket 12 %+v %v", tk, err)
	}
	if _, err := db.ITFlowTicket(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing ticket: %v", err)
	}
	if err := db.ReplaceITFlowTickets(ctx, nil, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, tk, _ := db.ITFlowCounts(ctx); tk != 0 {
		t.Fatalf("tickets left: %d", tk)
	}
}

func TestBookings(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	uid := NewID()
	if err := db.CreateUser(ctx, uid, "techniker", "h"); err != nil {
		t.Fatal(err)
	}
	b := Booking{ID: NewID(), UserID: uid, TicketID: 10, Seconds: 1800}

	got, claimed, err := db.ClaimBooking(ctx, b, now)
	if err != nil || !claimed || got.State != BookingPending {
		t.Fatalf("first claim: %+v %v %v", got, claimed, err)
	}
	// Same ID again while pending: not claimed, stored state returned.
	got, claimed, err = db.ClaimBooking(ctx, b, now)
	if err != nil || claimed || got.State != BookingPending {
		t.Fatalf("second claim: %+v %v %v", got, claimed, err)
	}
	// A failed attempt may be retried with the same content only.
	if err := db.FailBooking(ctx, b.ID, now); err != nil {
		t.Fatal(err)
	}
	other := b
	other.Seconds = 60
	if _, claimed, _ := db.ClaimBooking(ctx, other, now); claimed {
		t.Fatal("changed booking claimed under the same id")
	}
	if _, claimed, _ := db.ClaimBooking(ctx, b, now); !claimed {
		t.Fatal("failed booking not retryable")
	}
	if err := db.FinishBooking(ctx, b.ID, 501, now); err != nil {
		t.Fatal(err)
	}
	got, claimed, err = db.ClaimBooking(ctx, b, now)
	if err != nil || claimed || got.State != BookingDone || got.ReplyID != 501 || got.UserID != uid {
		t.Fatalf("after done: %+v %v %v", got, claimed, err)
	}
}
