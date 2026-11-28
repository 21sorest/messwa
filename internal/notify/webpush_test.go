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
	"messwa/internal/store"
	"messwa/internal/webpush"
)

type fakePushSender struct {
	mu       sync.Mutex
	subs     map[int64]int
	countErr error
	sendErr  error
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
	if f.sendErr != nil {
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
	// Two post failures for the same task collapse into 1 entry -> 1 item notification.
	sender1 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch1 := NewWebPushChannel(sender1, func(context.Context) int { return 2 })
	err := ch1.Send(context.Background(), Batch{
		UserID: 1,
		Items: []Item{
			{ID: "p1", Kind: "post", Title: "Offer didn't post", Detail: "479", Date: "2026-11-20", Meal: "lunch", Task: 10},
			{ID: "p2", Kind: "post", Title: "Offer didn't post", Detail: "479", Date: "2026-11-20", Meal: "lunch", Task: 10},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got1 := sender1.messages()
	if len(got1) != 1 {
		t.Fatalf("collapsed single entry sent %d messages, want 1: %+v", len(got1), got1)
	}
	want1 := webpush.Message{
		Title: "Offer didn't post",
		Body:  "Lunch · Failed in 2 groups",
		Tag:   "p1",
		URL:   "#attn-p1",
		Badge: 2,
		ID:    "p1",
		Kind:  "post",
	}
	if got1[0].msg != want1 {
		t.Fatalf("collapsed single entry msg = %+v, want %+v", got1[0].msg, want1)
	}

	// Two collapsed post items + 1 separate post item -> 2 entries -> 1 batch notification.
	sender2 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch2 := NewWebPushChannel(sender2, func(context.Context) int { return 3 })
	err = ch2.Send(context.Background(), Batch{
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
	got2 := sender2.messages()
	if len(got2) != 1 {
		t.Fatalf("2 collapsed entries sent %d messages, want 1: %+v", len(got2), got2)
	}
	want2 := webpush.Message{
		Title: "2 things need you",
		Body:  "Offer didn't post · Offer didn't post",
		Tag:   "messwa-batch",
		URL:   "#attn-p1",
		Badge: 3,
		ID:    "messwa-batch",
		Kind:  "",
	}
	if got2[0].msg != want2 {
		t.Fatalf("2 collapsed entries msg = %+v, want %+v", got2[0].msg, want2)
	}
}

func TestWebPushChannelBatchOneTwoAndFiveEntries(t *testing.T) {
	items := []Item{
		{ID: "a", Kind: "refund", Title: "Refund due", Detail: "Send ₹40 back.", Meal: "lunch"},
		{ID: "b", Kind: "delivery", Title: "Check QR delivery", Detail: "Check buyer chat", Meal: "lunch"},
		{ID: "c", Kind: "blocked", Title: "Sale blocked", Detail: "Portal down", Meal: "dinner"},
		{ID: "d", Kind: "schedule", Title: "Schedule failed", Detail: "Retry failed", Meal: "breakfast"},
		{ID: "e", Kind: "post", Title: "Offer didn't post", Detail: "timeout", Meal: "dinner", Task: 11},
	}

	// 1 entry -> 1 item notification.
	sender1 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch1 := NewWebPushChannel(sender1, func(context.Context) int { return 1 })
	if err := ch1.Send(context.Background(), Batch{UserID: 1, Items: items[:1]}); err != nil {
		t.Fatal(err)
	}
	got1 := sender1.messages()
	if len(got1) != 1 {
		t.Fatalf("1 entry sent %d notifications, want 1: %+v", len(got1), got1)
	}
	want1 := webpush.Message{
		Title: "Refund due",
		Body:  "Lunch · Send ₹40 back.",
		Tag:   "a",
		URL:   "#attn-a",
		Badge: 1,
		ID:    "a",
		Kind:  "refund",
	}
	if got1[0].msg != want1 {
		t.Fatalf("1 entry msg = %+v, want %+v", got1[0].msg, want1)
	}

	// 2 entries -> 1 batch notification, no "+N more" suffix.
	sender2 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch2 := NewWebPushChannel(sender2, func(context.Context) int { return 2 })
	if err := ch2.Send(context.Background(), Batch{UserID: 1, Items: items[:2]}); err != nil {
		t.Fatal(err)
	}
	got2 := sender2.messages()
	if len(got2) != 1 {
		t.Fatalf("2 entries sent %d notifications, want 1: %+v", len(got2), got2)
	}
	want2 := webpush.Message{
		Title: "2 things need you",
		Body:  "Refund due · Check QR delivery",
		Tag:   "messwa-batch",
		URL:   "#attn-a",
		Badge: 2,
		ID:    "messwa-batch",
		Kind:  "refund",
	}
	if got2[0].msg != want2 {
		t.Fatalf("2 entries msg = %+v, want %+v", got2[0].msg, want2)
	}

	// 2 entries where only the second entry is red -> summaryKind still returns red.
	senderRedLater := &fakePushSender{subs: map[int64]int{1: 1}}
	chRedLater := NewWebPushChannel(senderRedLater, func(context.Context) int { return 2 })
	if err := chRedLater.Send(context.Background(), Batch{UserID: 1, Items: []Item{items[1], items[3]}}); err != nil {
		t.Fatal(err)
	}
	gotRedLater := senderRedLater.messages()
	if len(gotRedLater) != 1 || !webpush.IsRedKind(gotRedLater[0].msg.Kind) || gotRedLater[0].msg.URL != "#attn-b" {
		t.Fatalf("red-later 2 entries msg = %+v, want red kind and URL #attn-b", gotRedLater)
	}

	// 5 entries -> 1 batch notification with "+3 more".
	sender5 := &fakePushSender{subs: map[int64]int{1: 1}}
	ch5 := NewWebPushChannel(sender5, func(context.Context) int { return 5 })
	if err := ch5.Send(context.Background(), Batch{UserID: 1, Items: items}); err != nil {
		t.Fatal(err)
	}
	got5 := sender5.messages()
	if len(got5) != 1 {
		t.Fatalf("5 entries sent %d notifications, want 1: %+v", len(got5), got5)
	}
	want5 := webpush.Message{
		Title: "5 things need you",
		Body:  "Refund due · Check QR delivery +3 more",
		Tag:   "messwa-batch",
		URL:   "#attn-a",
		Badge: 5,
		ID:    "messwa-batch",
		Kind:  "refund",
	}
	if got5[0].msg != want5 {
		t.Fatalf("5 entries msg = %+v, want %+v", got5[0].msg, want5)
	}
	if !webpush.IsRedKind(got5[0].msg.Kind) {
		t.Fatalf("5 entries Kind = %q, want red kind", got5[0].msg.Kind)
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

func TestWebPushDispatcherFailureRetriesWholeBatch(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	sender := &fakePushSender{
		subs:    map[int64]int{1: 1},
		sendErr: errors.New("push service HTTP 502"),
	}
	now := istTime(t, 13, 0, 0)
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

	// Step 1: batch send fails; both items are recorded failed and no alert_sends row is written.
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	deliv, err := st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"i1", "i2"} {
		if deliv[id].Status != store.AlertFailed || deliv[id].Attempts != 1 {
			t.Fatalf("%s status = %+v, want failed attempts=1", id, deliv[id])
		}
	}
	if sends, _ := st.CountAlertSendsSince(ctx, 1, ChannelWebPush, now.Add(-time.Hour)); sends != 0 {
		t.Fatalf("alert_sends = %d, want 0", sends)
	}

	// Within backoff (10s later): nothing sent even if upstream recovers.
	sender.mu.Lock()
	sender.sendErr = nil
	sender.mu.Unlock()
	now = now.Add(10 * time.Second)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 0 {
		t.Fatalf("retried during backoff: %+v", sender.messages())
	}

	// After backoff (2m later): whole batch retries as 1 notification and both items are marked sent.
	now = now.Add(2 * time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 1 || got[0].msg.Tag != "messwa-batch" || got[0].msg.URL != "#attn-i1" {
		t.Fatalf("messages = %+v, want 1 batch notification pointing to #attn-i1", got)
	}
	deliv, _ = st.AlertDeliveries(ctx, 1, ChannelWebPush)
	if deliv["i1"].Status != store.AlertSent || deliv["i2"].Status != store.AlertSent {
		t.Fatalf("final deliveries = %+v, want both sent", deliv)
	}
}

func TestWebPushDispatcherMaxPerHour(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cfg := config.Default()
	cfg.Alerts.MaxPerHour = 2
	sender := &fakePushSender{subs: map[int64]int{1: 1}}
	now := istTime(t, 13, 0, 0)

	var items []Item
	d := NewDispatcher(DispatcherConfig{
		UserID:      1,
		Store:       st,
		Config:      func() *config.Config { return cfg },
		Source:      func(context.Context) ([]Item, error) { return items, nil },
		Now:         func() time.Time { return now },
		BatchWindow: NoBatch,
	})
	d.Register(NewWebPushChannel(sender, func(context.Context) int { return len(items) }))

	// Batch 1 (3 items) -> 1 notification.
	items = []Item{
		{ID: "b1-1", Kind: "refund", Title: "Refund due", Detail: "d1"},
		{ID: "b1-2", Kind: "blocked", Title: "Sale blocked", Detail: "d2"},
		{ID: "b1-3", Kind: "delivery", Title: "Check QR delivery", Detail: "d3"},
	}
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 1 {
		t.Fatalf("after batch 1 sent %d notifications, want 1", len(sender.messages()))
	}

	// Batch 2 (2 items, 10m later) -> 2nd notification.
	now = now.Add(10 * time.Minute)
	items = []Item{
		{ID: "b2-1", Kind: "schedule", Title: "Schedule failed", Detail: "d4"},
		{ID: "b2-2", Kind: "post", Title: "Offer didn't post", Detail: "d5", Task: 1},
	}
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 2 {
		t.Fatalf("after batch 2 sent %d notifications, want 2", len(sender.messages()))
	}

	// Batch 3 (4 items, 20m after batch 1) -> rate-limited, still at most 2 notifications in the hour.
	now = now.Add(10 * time.Minute)
	items = []Item{
		{ID: "b3-1", Kind: "refund", Title: "Refund due", Detail: "d6"},
		{ID: "b3-2", Kind: "delivery", Title: "Check QR delivery", Detail: "d7"},
		{ID: "b3-3", Kind: "blocked", Title: "Sale blocked", Detail: "d8"},
		{ID: "b3-4", Kind: "schedule", Title: "Schedule failed", Detail: "d9"},
	}
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.messages()) != 2 {
		t.Fatalf("after batch 3 within hour sent %d notifications, want at most 2", len(sender.messages()))
	}

	// Once batch 1 ages out of the 1-hour window, batch 3 flushes as 1 notification.
	now = istTime(t, 14, 1, 0)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	got := sender.messages()
	if len(got) != 3 {
		t.Fatalf("after hour window rolled over sent %d notifications, want 3", len(got))
	}
	if got[2].msg.Title != "4 things need you" || got[2].msg.URL != "#attn-b3-1" {
		t.Fatalf("batch 3 notification = %+v", got[2].msg)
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

	// Outage 1: both items sent once as a single batch notification.
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pushSender.messages(); len(got) != 1 || got[0].msg.Tag != "messwa-batch" {
		t.Fatalf("outage 1 sent %+v, want 1 batch notification", got)
	}

	// Still offline: deduped.
	now = now.Add(time.Minute)
	if err := d.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pushSender.messages()) != 1 {
		t.Fatalf("still offline sent %d messages, want 1", len(pushSender.messages()))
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
	if len(got) != 2 {
		t.Fatalf("after second outage sent %d messages (%+v), want 2 (only whatsapp re-alerted)", len(got), got)
	}
	if got[1].msg.ID != "wa-offline" || got[1].msg.Kind != "whatsapp" {
		t.Fatalf("second message = %+v, want wa-offline", got[1].msg)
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
