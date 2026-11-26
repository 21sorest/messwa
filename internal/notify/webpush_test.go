package notify

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"messwa/internal/config"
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
		URL:   "/#attn-ref-1",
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
	if sum.Title != "2 more things need you" || sum.URL != "/" || sum.Tag != "messwa-more" || sum.Badge != 5 {
		t.Fatalf("summary = %+v", sum)
	}
	if !webpush.IsRedKind(sum.Kind) {
		t.Fatalf("summary Kind = %q, want red kind because remaining items include schedule", sum.Kind)
	}
}

func TestWebPushChannelZeroSubscriptionsSkips(t *testing.T) {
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
	if err != nil {
		t.Fatalf("zero subs returned error: %v", err)
	}
	if len(sender.messages()) != 0 || badgeCalled {
		t.Fatalf("zero subs should not send or count badge: sent=%d badgeCalled=%v", len(sender.messages()), badgeCalled)
	}
}

func TestWebPushChannelAllFailAndPartialSuccess(t *testing.T) {
	items := []Item{
		{ID: "i1", Kind: "refund", Title: "Refund due", Detail: "one"},
		{ID: "i2", Kind: "blocked", Title: "Sale blocked", Detail: "two"},
	}

	// All fail -> returns error so Dispatcher retries.
	allFail := &fakePushSender{
		subs:    map[int64]int{1: 1},
		sendErr: errors.New("push service HTTP 500"),
	}
	chFail := NewWebPushChannel(allFail, nil)
	if err := chFail.Send(context.Background(), Batch{UserID: 1, Items: items}); err == nil {
		t.Fatal("expected error when every send fails")
	}

	// Partial success -> returns nil.
	partial := &fakePushSender{
		subs:     map[int64]int{1: 1},
		sendErrs: []error{errors.New("push service HTTP 502"), nil},
	}
	chPartial := NewWebPushChannel(partial, nil)
	if err := chPartial.Send(context.Background(), Batch{UserID: 1, Items: items}); err != nil {
		t.Fatalf("partial success returned error: %v", err)
	}
	if got := partial.messages(); len(got) != 1 || got[0].msg.ID != "i2" {
		t.Fatalf("partial success sent = %+v, want only i2", got)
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
	if got[0].msg.Title != "WhatsApp disconnected" || got[0].msg.Kind != "whatsapp" || got[0].msg.URL != "/#attn-wa-offline" || got[0].msg.Badge != 1 {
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
	wantURL := "/#attn-" + url.PathEscape(oddID)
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
		URL:   "/",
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

	// Zero subscriptions and blank text skip sending.
	if err := ch.SendText(ctx, 2, "Should skip"); err != nil {
		t.Fatal(err)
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
