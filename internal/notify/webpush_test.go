package notify

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"messwa/internal/config"
	"messwa/internal/store"
	"messwa/internal/webpush"
)

type fakePushSender struct {
	mu       sync.Mutex
	subs     map[int64]int
	countErr error
	sendErrs []error // popped per Send call when non-empty
	sendErr  error   // fallback error for all Send calls
	sent     []sentPush
}

type sentPush struct {
	userID int64
	msg    webpush.Message
}

func (f *fakePushSender) CountSubscriptions(_ context.Context, userID int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.subs[userID], nil
}

func (f *fakePushSender) Send(_ context.Context, userID int64, msg webpush.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sendErrs) > 0 {
		err := f.sendErrs[0]
		f.sendErrs = f.sendErrs[1:]
		if err != nil {
			return err
		}
	} else if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, sentPush{userID: userID, msg: msg})
	return nil
}

func (f *fakePushSender) messages() []sentPush {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentPush(nil), f.sent...)
}

func TestWebPushChannelMeta(t *testing.T) {
	ch := NewWebPushChannel(&fakePushSender{}, nil)
	if ch.Name() != ChannelWebPush || ch.Name() != "web_push" {
		t.Fatalf("Name() = %q, want web_push", ch.Name())
	}
	if !ch.Enabled(nil) || !ch.Enabled(config.Default()) {
		t.Fatal("Enabled() must return true")
	}
	for _, kind := range []string{"refund", "blocked", "schedule", "delivery", "post", "rule", "whatsapp"} {
		if !ch.SupportsKind(kind) {
			t.Errorf("SupportsKind(%q) = false, want true", kind)
		}
	}
}

func TestWebPushChannelSingleItemAndBadge(t *testing.T) {
	sender := &fakePushSender{subs: map[int64]int{7: 2}}
	ch := NewWebPushChannel(sender, func(context.Context) int { return 4 })

	err := ch.Send(context.Background(), Batch{
		UserID:  7,
		BaseURL: "https://mess.example.com",
		Items: []Item{{
			ID:     "ref-1",
			Kind:   "refund",
			Title:  "Refund due",
			Detail: "Send ₹40 back to Asha.",
			Meal:   "dinner#f1",
			Date:   "2026-11-20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 1 {
		t.Fatalf("sent %d messages, want 1", len(got))
	}
	want := webpush.Message{
		Title: "Refund due",
		Body:  "Dinner · Send ₹40 back to Asha.",
		Tag:   "ref-1",
		URL:   "#attn-ref-1",
		Badge: 4,
		ID:    "ref-1",
		Kind:  "refund",
	}
	if got[0].userID != 7 || got[0].msg != want {
		t.Fatalf("got %+v, want user=7 msg=%+v", got[0], want)
	}
	if strings.Contains(got[0].msg.Title, "⚠") || strings.Contains(got[0].msg.URL, "example.com") {
		t.Fatalf("title must have no emoji and URL must be relative: %+v", got[0].msg)
	}
}

func TestWebPushChannelPostCollapse(t *testing.T) {
	sender := &fakePushSender{subs: map[int64]int{1: 1}}
	ch := NewWebPushChannel(sender, func(context.Context) int { return 3 })

	err := ch.Send(context.Background(), Batch{
		UserID: 1,
		Items: []Item{
			{ID: "p1", Kind: "post", Title: "Offer didn't post", Detail: "479", Date: "2026-11-20", Meal: "lunch", Task: 10},
			{ID: "p2", Kind: "post", Title: "Offer didn't post", Detail: "479", Date: "2026-11-20", Meal: "lunch", Task: 10},
			{ID: "p3", Kind: "post", Title: "Offer didn't post", Detail: "timeout", Date: "2026-11-20", Meal: "dinner", Task: 11},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 2 {
		t.Fatalf("sent %d messages, want 2 (2 collapsed + 1 separate): %+v", len(got), got)
	}
	if got[0].msg.Title != "Offer didn't post" || got[0].msg.Body != "Lunch · Failed in 2 groups" || got[0].msg.Tag != "p1" || got[0].msg.ID != "p1" {
		t.Fatalf("collapsed post msg = %+v", got[0].msg)
	}
	if got[1].msg.Body != "Dinner · timeout" || got[1].msg.Tag != "p3" {
		t.Fatalf("second post msg = %+v", got[1].msg)
	}
}

func TestWebPushChannelSummaryOverThree(t *testing.T) {
	// Exactly 3 entries -> 3 individual notifications, no summary.
	sender3 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch3 := NewWebPushChannel(sender3, func(context.Context) int { return 3 })
	three := []Item{
		{ID: "a", Kind: "refund", Title: "Refund due", Detail: "d1", Meal: "lunch"},
		{ID: "b", Kind: "blocked", Title: "Sale blocked", Detail: "d2", Meal: "lunch"},
		{ID: "c", Kind: "delivery", Title: "Check QR delivery", Detail: "d3", Meal: "dinner"},
	}
	if err := ch3.Send(context.Background(), Batch{UserID: 1, Items: three}); err != nil {
		t.Fatal(err)
	}
	if got := sender3.messages(); len(got) != 3 || got[2].msg.Tag != "c" {
		t.Fatalf("3 items sent %+v, want 3 individual notifications", got)
	}

	// 4 entries -> first 2 + 1 summary ("2 more things need you").
	sender4 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch4 := NewWebPushChannel(sender4, func(context.Context) int { return 5 })
	four := append(append([]Item(nil), three...), Item{
		ID: "d", Kind: "schedule", Title: "Schedule failed", Detail: "d4", Meal: "breakfast",
	})
	if err := ch4.Send(context.Background(), Batch{UserID: 1, Items: four}); err != nil {
		t.Fatal(err)
	}
	got := sender4.messages()
	if len(got) != 3 {
		t.Fatalf("4 items sent %d notifications, want 3: %+v", len(got), got)
	}
	if got[0].msg.ID != "a" || got[1].msg.ID != "b" {
		t.Fatalf("first two IDs = %q, %q, want a, b", got[0].msg.ID, got[1].msg.ID)
	}
	sum := got[2].msg
	if sum.Title != "2 more things need you" || sum.URL != "./" || sum.Tag != "messwa-more" || sum.Badge != 5 {
		t.Fatalf("summary = %+v", sum)
	}
	if !webpush.IsRedKind(sum.Kind) {
		t.Fatalf("summary Kind = %q, want red kind because remaining items include schedule", sum.Kind)
	}
}

func TestWebPushChannelZeroSubscriptionsReturnsUnavailable(t *testing.T) {
	sender := &fakePushSender{subs: map[int64]int{}}
	badgeCalled := false
	ch := NewWebPushChannel(sender, func(context.Context) int {
		badgeCalled = true
		return 2
	})

	err := ch.Send(context.Background(), Batch{
		UserID: 9,
		Items:  []Item{{ID: "x", Kind: "refund", Title: "Refund due", Detail: "Send ₹30"}},
	})
	if !errors.Is(err, ErrChannelUnavailable) {
		t.Fatalf("zero subs error = %v, want ErrChannelUnavailable", err)
	}
	if len(sender.messages()) != 0 || badgeCalled {
		t.Fatalf("zero subs should not send or count badge: sent=%d badgeCalled=%v", len(sender.messages()), badgeCalled)
	}
}

func TestWebPushDispatcherZeroSubsThenSubscribe(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	sender := &fakePushSender{subs: map[int64]int{}}
	now := istTime(t, 13, 0, 0)
	items := []Item{{ID: "ref-0", Kind: "refund", Title: "Refund due", Detail: "Send ₹30 back.", Meal: "lunch"}}

	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWebPushChannel(sender, func(context.Context) int { return 1 }))

	// With 0 subscriptions: no alert_sends rows and no AlertSent rows.
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 0 {
		t.Fatalf("sent %d messages with 0 subs, want 0", len(sender.messages()))
	}
	sends, err := st.CountAlertSendsSince(ctx, 1, ChannelWebPush, now.Add(-time.Hour))
	if err != nil || sends != 0 {
		t.Fatalf("alert_sends with 0 subs = %d, err=%v; want 0", sends, err)
	}
	deliv, err := st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if err != nil {
		t.Fatal(err)
	}
	if deliv["ref-0"].Status != store.AlertOffline {
		t.Fatalf("status with 0 subs = %+v, want offline", deliv["ref-0"])
	}

	// User subscribes and POST /api/push notifies ChannelOnline(ChannelWebPush).
	sender.mu.Lock()
	sender.subs[1] = 1
	sender.mu.Unlock()
	d.ChannelOnline(ChannelWebPush)
	now = now.Add(5 * time.Second)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.messages(); len(got) != 1 || got[0].msg.ID != "ref-0" {
		t.Fatalf("after subscribe + ChannelOnline sent = %+v, want ref-0", got)
	}
	sends, err = st.CountAlertSendsSince(ctx, 1, ChannelWebPush, now.Add(-time.Hour))
	if err != nil || sends != 1 {
		t.Fatalf("alert_sends after delivery = %d, err=%v; want 1", sends, err)
	}
	deliv, _ = st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if deliv["ref-0"].Status != store.AlertSent {
		t.Fatalf("status after delivery = %+v, want sent", deliv["ref-0"])
	}
}

func TestWebPushChannelAllFailAndPartialSuccess(t *testing.T) {
	items := []Item{
		{ID: "i1", Kind: "refund", Title: "Refund due", Detail: "one"},
		{ID: "i2", Kind: "blocked", Title: "Sale blocked", Detail: "two"},
	}

	// All fail -> returns plain error (not PartialError) so Dispatcher retries all.
	allFail := &fakePushSender{
		subs:    map[int64]int{1: 1},
		sendErr: errors.New("push service HTTP 500"),
	}
	chFail := NewWebPushChannel(allFail, nil)
	err := chFail.Send(context.Background(), Batch{UserID: 1, Items: items})
	if err == nil {
		t.Fatal("expected error when every send fails")
	}
	var pe *PartialError
	if errors.As(err, &pe) {
		t.Fatalf("all-fail returned PartialError %+v, want plain error", pe)
	}

	// Partial success -> returns PartialError tracking exact sent & failed IDs.
	partial := &fakePushSender{
		subs:     map[int64]int{1: 1},
		sendErrs: []error{errors.New("push service HTTP 502"), nil},
	}
	chPartial := NewWebPushChannel(partial, nil)
	err = chPartial.Send(context.Background(), Batch{UserID: 1, Items: items})
	if !errors.As(err, &pe) {
		t.Fatalf("partial success err = %v, want *PartialError", err)
	}
	if !slices.Equal(pe.Sent, []string{"i2"}) || !slices.Equal(pe.Failed, []string{"i1"}) {
		t.Fatalf("PartialError = Sent:%v Failed:%v, want Sent:[i2] Failed:[i1]", pe.Sent, pe.Failed)
	}
	if got := partial.messages(); len(got) != 1 || got[0].msg.ID != "i2" {
		t.Fatalf("partial success sent = %+v, want only i2", got)
	}

	// Summary message failing covers all remaining item IDs.
	four := []Item{
		{ID: "a", Kind: "refund", Title: "Refund due", Detail: "d1"},
		{ID: "b", Kind: "blocked", Title: "Sale blocked", Detail: "d2"},
		{ID: "c", Kind: "delivery", Title: "Check QR", Detail: "d3"},
		{ID: "d", Kind: "schedule", Title: "Schedule failed", Detail: "d4"},
	}
	sumFail := &fakePushSender{
		subs:     map[int64]int{1: 1},
		sendErrs: []error{nil, nil, errors.New("push service HTTP 503")},
	}
	err = NewWebPushChannel(sumFail, nil).Send(context.Background(), Batch{UserID: 1, Items: four})
	pe = nil
	if !errors.As(err, &pe) {
		t.Fatalf("summary partial err = %v, want *PartialError", err)
	}
	if !slices.Equal(pe.Sent, []string{"a", "b"}) || !slices.Equal(pe.Failed, []string{"c", "d"}) {
		t.Fatalf("summary PartialError = Sent:%v Failed:%v, want Sent:[a b] Failed:[c d]", pe.Sent, pe.Failed)
	}
}

func TestWebPushDispatcherPartialFailureRetriesOnlyFailed(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	sender := &fakePushSender{
		subs:     map[int64]int{1: 1},
		sendErrs: []error{errors.New("push service HTTP 502"), nil},
	}
	now := istTime(t, 13, 0, 0)
	// Sorted order puts refund (i1) before blocked (i2).
	items := []Item{
		{ID: "i1", Kind: "refund", Title: "Refund due", Detail: "Send ₹40 back."},
		{ID: "i2", Kind: "blocked", Title: "Sale blocked", Detail: "Portal down"},
	}

	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWebPushChannel(sender, func(context.Context) int { return 2 }))

	// Step 1: i1 fails, i2 succeeds.
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	deliv, err := st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if err != nil {
		t.Fatal(err)
	}
	if deliv["i2"].Status != store.AlertSent {
		t.Fatalf("i2 status = %+v, want sent", deliv["i2"])
	}
	if deliv["i1"].Status != store.AlertFailed || deliv["i1"].Attempts != 1 {
		t.Fatalf("i1 status = %+v, want failed attempts=1", deliv["i1"])
	}
	if sends, _ := st.CountAlertSendsSince(ctx, 1, ChannelWebPush, now.Add(-time.Hour)); sends != 1 {
		t.Fatalf("alert_sends = %d, want 1", sends)
	}

	// Within backoff (10s later): neither i1 nor i2 is sent.
	now = now.Add(10 * time.Second)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 1 {
		t.Fatalf("retried during backoff: %+v", sender.messages())
	}

	// After backoff (2m later): ONLY i1 is retried and sent; i2 is not duplicated.
	now = now.Add(2 * time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 2 || got[0].msg.ID != "i2" || got[1].msg.ID != "i1" {
		t.Fatalf("messages = %+v, want [i2, i1]", got)
	}
	deliv, _ = st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if deliv["i1"].Status != store.AlertSent || deliv["i2"].Status != store.AlertSent {
		t.Fatalf("final deliveries = %+v, want both sent", deliv)
	}
}

func TestWhatsAppOfflineReAlertsAfterReconnect(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	pushSender := &fakePushSender{subs: map[int64]int{1: 1}}
	now := istTime(t, 13, 0, 0)

	waItem := Item{ID: "wa-offline", Kind: "whatsapp", Title: "WhatsApp disconnected", Account: true}
	otherItem := Item{ID: "blk-1", Kind: "blocked", Title: "Sale blocked", Detail: "Portal down"}
	items := []Item{waItem, otherItem}

	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWebPushChannel(pushSender, func(context.Context) int { return len(items) }))

	// Outage 1: both items sent once.
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pushSender.messages()) != 2 {
		t.Fatalf("outage 1 sent %d messages, want 2", len(pushSender.messages()))
	}

	// Still offline: deduped.
	now = now.Add(time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pushSender.messages()) != 2 {
		t.Fatalf("still offline sent %d messages, want 2", len(pushSender.messages()))
	}

	// Reconnect (items clear).
	items = nil
	now = now.Add(time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}

	// Outage 2 (and otherItem reappears): whatsapp alerts again, otherItem does NOT.
	items = []Item{waItem, otherItem}
	now = now.Add(time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	got := pushSender.messages()
	if len(got) != 3 {
		t.Fatalf("after second outage sent %d messages (%+v), want 3 (only whatsapp re-alerted)", len(got), got)
	}
	if got[2].msg.ID != "wa-offline" || got[2].msg.Kind != "whatsapp" {
		t.Fatalf("third message = %+v, want wa-offline", got[2].msg)
	}
}

func TestWebPushChannelWhatsAppKindViaDispatcher(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	cfg.Alerts.WhatsApp = true
	cfg.Alerts.Kinds = append(cfg.Alerts.Kinds, "whatsapp")

	wa := &fakeWhatsApp{connected: false}
	pushSender := &fakePushSender{subs: map[int64]int{1: 1}}
	now := istTime(t, 13, 0, 0)
	items := []Item{
		{ID: "wa-offline", Kind: "whatsapp", Title: "WhatsApp disconnected", Account: true},
	}

	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWhatsAppChannel(wa))
	d.Register(NewWebPushChannel(pushSender, func(context.Context) int { return 1 }))

	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(wa.messages()) != 0 {
		t.Fatalf("whatsapp channel should not handle whatsapp kind")
	}
	got := pushSender.messages()
	if len(got) != 1 {
		t.Fatalf("web_push sent %d messages, want 1", len(got))
	}
	if got[0].msg.Title != "WhatsApp disconnected" || got[0].msg.Kind != "whatsapp" || got[0].msg.URL != "#attn-wa-offline" || got[0].msg.Badge != 1 {
		t.Fatalf("whatsapp kind push msg = %+v", got[0].msg)
	}
}

func TestWebPushChannelURLEscaping(t *testing.T) {
	sender := &fakePushSender{subs: map[int64]int{1: 1}}
	ch := NewWebPushChannel(sender, nil)

	oddID := "weird id/with?query#hash&%20"
	if err := ch.Send(context.Background(), Batch{
		UserID: 1,
		Items:  []Item{{ID: oddID, Kind: "blocked", Title: "Sale blocked", Detail: "x"}},
	}); err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	wantURL := "#attn-" + url.PathEscape(oddID)
	if len(got) != 1 || got[0].msg.URL != wantURL {
		t.Fatalf("URL = %q, want %q", got[0].msg.URL, wantURL)
	}
	if strings.Count(got[0].msg.URL, "#") != 1 || strings.ContainsAny(got[0].msg.URL, " ?") {
		t.Fatalf("URL not safely escaped: %q", got[0].msg.URL)
	}
}

func TestWebPushChannelRecapTextSender(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	sender := &fakePushSender{subs: map[int64]int{1: 1}}
	ch := NewWebPushChannel(sender, func(context.Context) int { return 2 })

	// Multi-line recap keeps first 3 non-empty lines.
	recap := "\nWeekly recap\n\nSold 4 meals for ₹180.\nSaved ₹60 vs waste.\nFourth line dropped.\n"
	if err := ch.SendText(ctx, 1, recap); err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 1 {
		t.Fatalf("sent %d recaps, want 1", len(got))
	}
	want := webpush.Message{
		Title: "messwa",
		Body:  "Weekly recap\nSold 4 meals for ₹180.\nSaved ₹60 vs waste.",
		Tag:   "messwa-recap",
		URL:   "./",
		Badge: 2,
		ID:    "messwa-recap",
	}
	if got[0].msg != want {
		t.Fatalf("recap msg = %+v, want %+v", got[0].msg, want)
	}

	// Long recap trims to <= 180 runes.
	longText := strings.Repeat("a", 250)
	if err := ch.SendText(ctx, 1, longText); err != nil {
		t.Fatal(err)
	}
	got = sender.messages()
	if n := utf8.RuneCountInString(got[1].msg.Body); n > maxRecapRunes || !strings.HasSuffix(got[1].msg.Body, "...") {
		t.Fatalf("long recap body len=%d body=%q", n, got[1].msg.Body)
	}

	// Zero subscriptions returns ErrChannelUnavailable; blank text skips sending.
	if err := ch.SendText(ctx, 2, "Should report unavailable"); !errors.Is(err, ErrChannelUnavailable) {
		t.Fatalf("zero-sub SendText err = %v, want ErrChannelUnavailable", err)
	}
	if err := ch.SendText(ctx, 1, "   \n  "); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 2 {
		t.Fatalf("expected 2 recap messages total, got %d", len(sender.messages()))
	}

	// Works via Dispatcher.SendWeeklyRecap.
	loc, _ := time.LoadLocation("Asia/Kolkata")
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, loc)
	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return nil, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(ch)
	d.SetWeeklyRecap(func(context.Context, int64, time.Time) (string, error) {
		return "3 meals sold this week.", nil
	})
	if err := d.SendWeeklyRecap(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 3 || sender.messages()[2].msg.Body != "3 meals sold this week." {
		t.Fatalf("dispatcher recap = %+v", sender.messages())
	}
}

// A push that reached no device (every subscription was gone and got pruned)
// is recorded offline, not sent, so it retries once the user subscribes again.
func TestWebPushDispatcherAllDevicesGoneRecordsOffline(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	sender := &fakePushSender{subs: map[int64]int{1: 1}, sendErr: webpush.ErrNoDevices}
	now := istTime(t, 13, 0, 0)
	items := []Item{{ID: "ref-gone", Kind: "refund", Title: "Refund due", Detail: "Send ₹30 back.", Meal: "lunch"}}

	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWebPushChannel(sender, func(context.Context) int { return 1 }))
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	deliv, err := st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if err != nil {
		t.Fatal(err)
	}
	if deliv["ref-gone"].Status != store.AlertOffline {
		t.Fatalf("status = %+v, want offline", deliv["ref-gone"])
	}
	if sends, err := st.CountAlertSendsSince(ctx, 1, ChannelWebPush, now.Add(-time.Hour)); err != nil || sends != 0 {
		t.Fatalf("alert_sends = %d, err=%v; want 0", sends, err)
	}

	sender.mu.Lock()
	sender.sendErr = nil
	sender.mu.Unlock()
	d.ChannelOnline(ChannelWebPush)
	now = now.Add(5 * time.Second)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.messages(); len(got) != 1 || got[0].msg.ID != "ref-gone" {
		t.Fatalf("after resubscribe sent = %+v, want ref-gone", got)
	}
}

func TestWebPushSendTextNoDevicesIsUnavailable(t *testing.T) {
	sender := &fakePushSender{subs: map[int64]int{1: 1}, sendErr: webpush.ErrNoDevices}
	ch := NewWebPushChannel(sender, nil)
	if err := ch.SendText(context.Background(), 1, "This week: 3 sales."); !errors.Is(err, ErrChannelUnavailable) {
		t.Fatalf("SendText err = %v, want ErrChannelUnavailable", err)
	}
}
