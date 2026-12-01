package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestPushVAPID(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	got, err := st.VAPID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Public != "" || got.Private != "" {
		t.Fatalf("expected empty VAPID initially, got %+v", got)
	}

	first := VAPIDKeys{Public: "pub-1", Private: "priv-1"}
	saved, err := st.SaveVAPID(ctx, first, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if saved != first {
		t.Fatalf("SaveVAPID = %+v, want %+v", saved, first)
	}

	// Second SaveVAPID keeps the existing pair so concurrent callers agree.
	second := VAPIDKeys{Public: "pub-2", Private: "priv-2"}
	saved, err = st.SaveVAPID(ctx, second, time.Unix(1700000100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if saved != first {
		t.Fatalf("second SaveVAPID overwrote keys: got %+v, want %+v", saved, first)
	}
}

func TestPushSubscriptions(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	t0 := time.Unix(1700000000, 0)
	t1 := time.Unix(1700000500, 0)
	t2 := time.Unix(1700001000, 0)

	sub1 := PushSubscription{
		UserID:    1,
		Endpoint:  "https://push.example/ep1",
		P256dh:    "p256-a",
		Auth:      "auth-a",
		UserAgent: "Browser/1",
		CreatedAt: t0,
	}
	if err := st.UpsertPushSubscription(ctx, sub1); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  "https://push.example/ep2",
		P256dh:    "p256-b",
		Auth:      "auth-b",
		UserAgent: "Browser/2",
		CreatedAt: t1,
	}); err != nil {
		t.Fatal(err)
	}

	if n, err := st.CountPushSubscriptions(ctx, 1); err != nil || n != 2 {
		t.Fatalf("count user 1 = %d, %v", n, err)
	}
	if err := st.MarkPushSubscriptionOK(ctx, sub1.Endpoint, t1); err != nil {
		t.Fatal(err)
	}
	list, err := st.PushSubscriptions(ctx, 1)
	if err != nil || len(list) != 2 {
		t.Fatalf("list user 1 = %+v, %v", list, err)
	}
	if list[0].Endpoint != sub1.Endpoint || !list[0].LastOKAt.Equal(t1) || !list[1].LastOKAt.IsZero() {
		t.Fatalf("unexpected list state: %+v", list)
	}

	// Re-subscribing the same endpoint for the same user keeps created_at and last_ok_at.
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  sub1.Endpoint,
		P256dh:    "p256-a2",
		Auth:      "auth-a2",
		UserAgent: "Browser/1.1",
		CreatedAt: t2,
	}); err != nil {
		t.Fatal(err)
	}
	list, _ = st.PushSubscriptions(ctx, 1)
	if list[0].P256dh != "p256-a2" || list[0].UserAgent != "Browser/1.1" || !list[0].CreatedAt.Equal(t0) || !list[0].LastOKAt.Equal(t1) {
		t.Fatalf("same-user upsert: %+v", list[0])
	}

	// Shared browser sign-in switch: endpoint moves from user 1 to user 2 (one row, one owner).
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    2,
		Endpoint:  sub1.Endpoint,
		P256dh:    "p256-u2",
		Auth:      "auth-u2",
		UserAgent: "Browser/2",
		CreatedAt: t2,
	}); err != nil {
		t.Fatal(err)
	}
	var totalRows int
	if err := st.boardDB().QueryRowContext(ctx, `SELECT count(*) FROM push_subscriptions WHERE endpoint = ?`, sub1.Endpoint).Scan(&totalRows); err != nil {
		t.Fatal(err)
	}
	if totalRows != 1 {
		t.Fatalf("rows for moved endpoint = %d, want 1", totalRows)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 1); n != 1 {
		t.Fatalf("user 1 count after move = %d, want 1", n)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 2 count after move = %d, want 1", n)
	}
	u2, _ := st.PushSubscriptions(ctx, 2)
	if len(u2) != 1 || u2[0].UserID != 2 || u2[0].P256dh != "p256-u2" || !u2[0].CreatedAt.Equal(t2) || !u2[0].LastOKAt.IsZero() {
		t.Fatalf("moved sub = %+v", u2)
	}

	// User-scoped delete cannot remove another user's endpoint.
	if err := st.DeletePushSubscription(ctx, 1, sub1.Endpoint); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 1 deleted user 2's subscription")
	}
	// Owner can delete their own endpoint.
	if err := st.DeletePushSubscription(ctx, 2, sub1.Endpoint); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 0 {
		t.Fatalf("user 2 count after delete = %d, want 0", n)
	}

	// Unscoped prune removes regardless of owner.
	if err := st.PrunePushSubscription(ctx, "https://push.example/ep2"); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 1); n != 0 {
		t.Fatalf("user 1 count after prune = %d, want 0", n)
	}
}

func TestPushSharedAcrossPrivateStores(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := Open(filepath.Join(dir, "root.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	priv, err := OpenPrivate(filepath.Join(dir, "user-2.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()

	keys := VAPIDKeys{Public: "shared-pub", Private: "shared-priv"}
	if _, err := root.SaveVAPID(ctx, keys, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := priv.VAPID(ctx)
	if err != nil || got != keys {
		t.Fatalf("private store VAPID = %+v, %v; want %+v", got, err, keys)
	}

	ep := "https://push.example/shared-browser"
	if err := root.UpsertPushSubscription(ctx, PushSubscription{UserID: 1, Endpoint: ep, P256dh: "k1", Auth: "a1"}); err != nil {
		t.Fatal(err)
	}
	if err := priv.UpsertPushSubscription(ctx, PushSubscription{UserID: 2, Endpoint: ep, P256dh: "k2", Auth: "a2"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 1); n != 0 {
		t.Fatalf("user 1 still owns moved endpoint: count=%d", n)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("root store does not see user 2 endpoint: count=%d", n)
	}
}

func TestPushSubscriptionCap(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Unix(1700000000, 0)
	// Fill user 1 to the cap (20) and give user 2 one subscription.
	for i := range MaxPushSubscriptionsPerUser {
		if err := st.UpsertPushSubscription(ctx, PushSubscription{
			UserID:    1,
			Endpoint:  fmt.Sprintf("https://push.example/ep-%02d", i),
			P256dh:    "k",
			Auth:      "a",
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    2,
		Endpoint:  "https://push.example/u2",
		P256dh:    "k",
		Auth:      "a",
		CreatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}

	// Mark ep-00 (oldest created) as OK very recently so ep-01 becomes the least
	// recently OK/created subscription.
	if err := st.MarkPushSubscriptionOK(ctx, "https://push.example/ep-00", base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Insert 21st subscription for user 1.
	epNew := "https://push.example/ep-new"
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  epNew,
		P256dh:    "k-new",
		Auth:      "a-new",
		CreatedAt: base.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	subs, err := st.PushSubscriptions(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != MaxPushSubscriptionsPerUser {
		t.Fatalf("user 1 count = %d, want %d", len(subs), MaxPushSubscriptionsPerUser)
	}
	has := map[string]bool{}
	for _, s := range subs {
		has[s.Endpoint] = true
	}
	if !has["https://push.example/ep-00"] {
		t.Fatal("recently OK ep-00 was evicted")
	}
	if has["https://push.example/ep-01"] {
		t.Fatal("least recently OK/created ep-01 was not evicted")
	}
	if !has[epNew] {
		t.Fatal("newly inserted ep-new missing")
	}
	// User 2 was unaffected.
	if n, _ := st.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 2 count = %d, want 1", n)
	}

	// Re-upserting an existing subscription at the cap does not drop any device.
	if err := st.UpsertPushSubscription(ctx, PushSubscription{
		UserID:    1,
		Endpoint:  "https://push.example/ep-02",
		P256dh:    "k-updated",
		Auth:      "a-updated",
		CreatedAt: base.Add(3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountPushSubscriptions(ctx, 1); n != MaxPushSubscriptionsPerUser {
		t.Fatalf("count after existing upsert = %d, want %d", n, MaxPushSubscriptionsPerUser)
	}
}

func TestClearAlertDeliveriesForItem(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "alerts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000000, 0)
	if err := st.RecordAlertSentBatch(ctx, 1, "web_push", []string{"wa", "other"}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAlertOutcome(ctx, 1, "whatsapp", []string{"wa"}, AlertOffline, "down", time.Time{}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAlertSentBatch(ctx, 2, "web_push", []string{"wa"}, now); err != nil {
		t.Fatal(err)
	}

	if err := st.ClearAlertDeliveriesForItem(ctx, 1, "wa"); err != nil {
		t.Fatal(err)
	}
	u1Push, _ := st.AlertDeliveries(ctx, 1, "web_push")
	if _, ok := u1Push["wa"]; ok {
		t.Fatal("user 1 web_push wa row still present")
	}
	if _, ok := u1Push["other"]; !ok {
		t.Fatal("user 1 web_push other row was deleted")
	}
	u1WA, _ := st.AlertDeliveries(ctx, 1, "whatsapp")
	if _, ok := u1WA["wa"]; ok {
		t.Fatal("user 1 whatsapp wa row still present")
	}
	u2Push, _ := st.AlertDeliveries(ctx, 2, "web_push")
	if _, ok := u2Push["wa"]; !ok {
		t.Fatal("user 2 wa row was deleted")
	}
}

func TestCheckPushEndpoint(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := Open(filepath.Join(dir, "root.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	priv, err := OpenPrivate(filepath.Join(dir, "user-2.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer priv.Close()

	epA1 := "https://push.example/ep-a1"
	epA2 := "https://push.example/ep-a2"
	epB := "https://push.example/ep-b"
	for _, sub := range []PushSubscription{
		{UserID: 1, Endpoint: epA1, P256dh: "k1", Auth: "a1"},
		{UserID: 1, Endpoint: epA2, P256dh: "k2", Auth: "a2"},
		{UserID: 2, Endpoint: epB, P256dh: "k3", Auth: "a3"},
	} {
		if err := root.UpsertPushSubscription(ctx, sub); err != nil {
			t.Fatal(err)
		}
	}

	// Owner checking their own endpoint reports owned=true and keeps the row.
	owned, err := root.CheckPushEndpoint(ctx, 1, epA1)
	if err != nil || !owned {
		t.Fatalf("CheckPushEndpoint own = %v, %v; want true, nil", owned, err)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 1); n != 2 {
		t.Fatalf("user 1 count after own check = %d, want 2", n)
	}

	// Unknown endpoint reports owned=false and leaves all rows untouched.
	owned, err = priv.CheckPushEndpoint(ctx, 2, "https://push.example/unknown")
	if err != nil || owned {
		t.Fatalf("CheckPushEndpoint unknown = %v, %v; want false, nil", owned, err)
	}
	if n, _ := root.CountPushSubscriptions(ctx, 1); n != 2 {
		t.Fatalf("user 1 count after unknown check = %d, want 2", n)
	}
	if n, _ := priv.CountPushSubscriptions(ctx, 2); n != 1 {
		t.Fatalf("user 2 count after unknown check = %d, want 1", n)
	}

	// Different user checking user 1's endpoint deletes user 1's row without moving ownership.
	owned, err = priv.CheckPushEndpoint(ctx, 2, epA1)
	if err != nil || owned {
		t.Fatalf("CheckPushEndpoint foreign = %v, %v; want false, nil", owned, err)
	}
	var rows int
	if err := root.boardDB().QueryRowContext(ctx, `SELECT count(*) FROM push_subscriptions WHERE endpoint = ?`, epA1).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("foreign endpoint rows remaining = %d, want 0", rows)
	}
	// User 1's other subscription is intact; user 2's count is unchanged.
	u1Subs, err := root.PushSubscriptions(ctx, 1)
	if err != nil || len(u1Subs) != 1 || u1Subs[0].Endpoint != epA2 {
		t.Fatalf("user 1 subs after foreign check = %+v, %v; want [%s]", u1Subs, err, epA2)
	}
	u2Subs, err := priv.PushSubscriptions(ctx, 2)
	if err != nil || len(u2Subs) != 1 || u2Subs[0].Endpoint != epB {
		t.Fatalf("user 2 subs after foreign check = %+v, %v; want [%s]", u2Subs, err, epB)
	}
}
