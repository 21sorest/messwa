package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"messwa/internal/accounts"
	"messwa/internal/config"
	"messwa/internal/mcpserver"
	"messwa/internal/notify"
	"messwa/internal/store"
)

type fakeReminderFinder struct {
	calls int
	due   map[string]bool
	list  []notify.Reminder
	err   error
}

func (f *fakeReminderFinder) Find(_ context.Context, _ *accounts.User, due map[string]bool) ([]notify.Reminder, error) {
	f.calls++
	f.due = due
	return f.list, f.err
}

func TestSellNoticesSold(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sold.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	loc := cfg.Location()
	// FinishDelivery stamps sent_at with time.Now(), so align the server clock with it.
	now := time.Now().In(loc)
	today := now.Format("2006-01-02")

	// 1) Bot-sold lunch (verified, blank BuyerName -> falls back to phone) — should notify.
	d1 := store.Delivery{Date: today, Meal: "lunch", Peer: "919876543210@s.whatsapp.net", Amount: "45.00", ImageHash: "h", ArmedAt: now.Add(-15 * time.Minute)}
	if _, err := st.ArmDelivery(ctx, d1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimDelivery(ctx, d1, store.Payment{ID: "p1", At: now.Add(-10 * time.Minute)}, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishDelivery(ctx, d1, "m1"); err != nil {
		t.Fatal(err)
	}

	// 2) Bot-sold dinner extra paid by image — should notify with "double check once".
	d2 := store.Delivery{Date: today, Meal: "dinner#e1", Extra: "Chicken Biryani", Peer: "919800001111@s.whatsapp.net", Amount: "70.00", ImageHash: "h", ArmedAt: now.Add(-12 * time.Minute)}
	if _, err := st.ArmDelivery(ctx, d2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimDelivery(ctx, d2, store.Payment{ID: "p2", At: now.Add(-5 * time.Minute), BuyerName: "Priya", Kind: store.PaidByImage}, "m2"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishDelivery(ctx, d2, "m2"); err != nil {
		t.Fatal(err)
	}

	// 3) Friend's meal — must NOT notify.
	dFriend := store.Delivery{Date: today, Meal: "lunch#f1", Peer: "919811112222@s.whatsapp.net", Amount: "40.00", ImageHash: "h", ArmedAt: now.Add(-12 * time.Minute)}
	if _, err := st.ArmDelivery(ctx, dFriend); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimDelivery(ctx, dFriend, store.Payment{ID: "p3", At: now.Add(-4 * time.Minute), BuyerName: "Asha"}, "m3"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishDelivery(ctx, dFriend, "m3"); err != nil {
		t.Fatal(err)
	}

	// 4) Manual sale via CLI mark-sold (default "" payment kind) — must NOT notify.
	if _, err := st.RecordManualSale(ctx, store.ManualSale{
		Date: today, Meal: "breakfast", Peer: "919822223333@s.whatsapp.net",
		Amount: "35.00", BuyerName: "Sam", At: now.Add(-2 * time.Minute),
	}, false); err != nil {
		t.Fatal(err)
	}

	// 5) Manual sale via CLI mark-sold with PaidOther — must NOT notify.
	if _, err := st.RecordManualSale(ctx, store.ManualSale{
		Date: today, Meal: "snacks", Peer: "919833334444@s.whatsapp.net",
		Amount: "20.00", BuyerName: "Dev", Kind: store.PaidOther, At: now.Add(-2 * time.Minute),
	}, false); err != nil {
		t.Fatal(err)
	}

	// 6) Armed row overwritten by CLI mark-sold (no payment_id) — must NOT notify.
	dArmedManual := store.Delivery{Date: today, Meal: "dinner", Peer: "919844445555@s.whatsapp.net", Amount: "50.00", ImageHash: "h", ArmedAt: now.Add(-10 * time.Minute)}
	if _, err := st.ArmDelivery(ctx, dArmedManual); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordManualSale(ctx, store.ManualSale{
		Date: today, Meal: "dinner", Peer: "919844445555@s.whatsapp.net",
		Amount: "50.00", BuyerName: "Neha", Kind: store.PaidByImage, At: now.Add(-1 * time.Minute),
	}, false); err != nil {
		t.Fatal(err)
	}

	cfg.Sell.Nudge = false // isolate sold notices
	srv := mcpserver.New(cfg, st, nil)
	srv.SetClock(func() time.Time { return time.Now().In(loc) })

	sn := &sellNotices{
		userID: 1,
		srv:    srv,
		st:     st,
		user: func(context.Context) (*accounts.User, error) {
			return &accounts.User{ID: 1, Role: accounts.Admin, Status: accounts.Active}, nil
		},
		finder: &fakeReminderFinder{},
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	got, err := sn.Notices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d notices, want 2 (only bot sales): %+v", len(got), got)
	}
	var sawLunchPhone, sawExtraUnverified bool
	for _, n := range got {
		if n.Kind != notify.KindSold {
			t.Fatalf("unexpected kind %q", n.Kind)
		}
		if strings.Contains(n.Body, "Sold to +919876543210") && !strings.Contains(n.Body, "double check") {
			sawLunchPhone = true
		}
		if strings.Contains(n.Body, "Sold to Priya") && strings.Contains(n.Body, "double check once") {
			sawExtraUnverified = true
		}
	}
	if !sawLunchPhone || !sawExtraUnverified {
		t.Fatalf("missing expected sold notices: lunchPhone=%v extra=%v (%+v)", sawLunchPhone, sawExtraUnverified, got)
	}

	// Disabling KindSold in alerts.kinds skips sold notices.
	cfg.Alerts.Kinds = []string{"refund"}
	got, err = sn.Notices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d notices with sold disabled, want 0", len(got))
	}
}

func TestSellNoticesReminders(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "rem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	loc := cfg.Location()
	now := time.Date(2026, 11, 30, 12, 5, 0, 0, loc)
	srv := mcpserver.New(cfg, st, nil)
	srv.SetClock(func() time.Time { return now })

	lunchStart := time.Date(2026, 11, 30, 12, 30, 0, 0, loc)
	lunchEnd := time.Date(2026, 11, 30, 14, 30, 0, 0, loc)
	finder := &fakeReminderFinder{
		list: []notify.Reminder{
			{Date: "2026-11-30", Meal: "lunch", Mess: "kadamba", Start: lunchStart, End: lunchEnd, Ask: 45},
		},
	}
	sn := &sellNotices{
		userID: 1,
		srv:    srv,
		st:     st,
		user: func(context.Context) (*accounts.User, error) {
			return &accounts.User{ID: 1, Role: accounts.Admin, Status: accounts.Active}, nil
		},
		finder: finder,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	got, err := sn.Notices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Kind != notify.KindSellReminder || got[0].Body != "Kadamba lunch, in 25m" {
		t.Fatalf("got %+v, want 1 lunch reminder in 25m", got)
	}
	if !finder.due["2026-11-30|lunch"] {
		t.Fatalf("finder did not receive due meal key: %+v", finder.due)
	}

	// Cached on immediate re-poll.
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 1 {
		t.Fatalf("finder.calls = %d, want 1 (cached)", finder.calls)
	}

	// Invalidate forces an immediate refresh (e.g. when a sale starts).
	sn.Invalidate()
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 2 {
		t.Fatalf("after Invalidate expected refresh, calls=%d", finder.calls)
	}

	// When a failed reminder reaches its RetryAfter (1m < 3m), reminders re-checks
	// immediately so a meal dealt with meanwhile isn't retried.
	if err := st.RecordAlertOutcome(ctx, 1, notify.ChannelWebPush, []string{got[0].ID}, store.AlertFailed, "503", now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second) // before RetryAfter: still cached
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 2 {
		t.Fatalf("before RetryAfter expected cached, calls=%d", finder.calls)
	}
	now = now.Add(35 * time.Second) // past RetryAfter: forces fresh check
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 3 {
		t.Fatalf("at RetryAfter expected refresh before retry, calls=%d", finder.calls)
	}

	// Once a failed reminder exhausts MaxFailedAttempts, it stops forcing refreshes
	// and falls back to the 10m cache.
	for i := 1; i < notify.MaxFailedAttempts; i++ {
		if err := st.RecordAlertOutcome(ctx, 1, notify.ChannelWebPush, []string{got[0].ID}, store.AlertFailed, "503", now.Add(time.Minute), now); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(reminderRecheckSoon + time.Second) // past RetryAfter and 3m, within 10m
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 3 {
		t.Fatalf("exhausted failed reminder still forced refresh, calls=%d", finder.calls)
	}

	// Once AlertSent, recheck cadence drops to reminderRecheck (10m).
	if err := st.RecordAlertOutcome(ctx, 1, notify.ChannelWebPush, []string{got[0].ID}, store.AlertSent, "", time.Time{}, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(reminderRecheckSoon + time.Second)
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 3 {
		t.Fatalf("after AlertSent expected 10m cache, calls=%d", finder.calls)
	}

	// Portal error returns no stale reminders and backs off for reminderRecheckSoon (3m).
	finder.err = errors.New("portal down")
	now = now.Add(reminderRecheck)
	got, err = sn.Notices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("portal error leaked stale reminders: %+v", got)
	}
	if finder.calls != 4 {
		t.Fatalf("finder.calls = %d, want 4", finder.calls)
	}
	now = now.Add(time.Minute) // still in 3m error backoff
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 4 {
		t.Fatalf("finder retried too soon after error: calls=%d", finder.calls)
	}
	now = now.Add(reminderRecheckSoon)
	finder.err = nil
	if _, err := sn.Notices(ctx); err != nil {
		t.Fatal(err)
	}
	if finder.calls != 5 {
		t.Fatalf("finder didn't retry after error backoff: calls=%d", finder.calls)
	}

	// Turning sell.nudge off suppresses reminders.
	cfg.Sell.Nudge = false
	got, err = sn.Notices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got reminder while sell.nudge=false: %+v", got)
	}
}
