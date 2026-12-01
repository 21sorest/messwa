package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"messwa/internal/payshot"
	"messwa/internal/store"
)

// "transferred" after a quote agrees that price; before any quote it is
// only a claim.
func TestHagglePaidAfterQuoteAgrees(t *testing.T) {
	end := time.Date(2026, 12, 1, 15, 30, 0, 0, time.UTC)
	h := newHaggle(15, 30, 30, true, false, end, testLines("veg", ""))
	s := h.decide(haggleState{ask: 30, botMsgs: 1, quoted: []int{30}}, parseBuyer("transferred"), end.Add(-4*time.Hour), false)
	if s.agree != 30 || !s.paidClaim || len(s.reply) > 0 {
		t.Fatalf("paid after a ₹30 quote: %+v, want agreed at 30 with the claim", s)
	}
	s = h.decide(haggleState{}, parseBuyer("transferred"), end.Add(-4*time.Hour), false)
	if s.agree != 0 || !s.paidClaim {
		t.Fatalf("paid before any quote: %+v, want only the claim", s)
	}
	quoted := haggleState{ask: 30, botMsgs: 1, quoted: []int{30}}
	// A paid message naming another amount, in the message or the burst,
	// isn't a yes to the quote.
	for _, burst := range [][]string{{"sent 20"}, {"I paid 20"}, {"20", "transferred"}} {
		s = h.decide(quoted, combineIntents(burst), end.Add(-4*time.Hour), false)
		if s.agree != 0 || !s.paidClaim {
			t.Errorf("%q after a ₹30 quote: %+v, want only the claim", burst, s)
		}
	}
	if s = h.decide(quoted, combineIntents([]string{"sent 30"}), end.Add(-4*time.Hour), false); s.agree != 30 || !s.paidClaim {
		t.Errorf("sent 30 after a ₹30 quote: %+v, want agreed with the claim", s)
	}
	// Not paid yet isn't paid.
	for _, text := range []string{"not sent yet", "haven't sent the money", "will send 30"} {
		if in := parseBuyer(text); in.kind == intentPaid {
			t.Errorf("%q = %+v, want not paid", text, in)
		}
	}
	// "dn" is "done": a yes to the price, not a payment.
	if s = h.decide(quoted, combineIntents([]string{"dn"}), end.Add(-4*time.Hour), false); s.agree != 30 || s.paidClaim {
		t.Errorf("dn after a ₹30 quote: %+v, want a plain agreement", s)
	}
}

// TestPaidAfterQuoteGetsTheMeal is the 1 Dec case: the bot said "30 for
// it", the buyer paid from a UPI app and wrote "transferred" without ever
// saying ok. The bot waited three minutes in silence, set them aside, then
// armed the meal for a ₹20 buyer. Now "transferred" takes the ₹30, the
// turn asks for the screenshot instead of a second payment, and the
// screenshot gets the meal QR.
func TestPaidAfterQuoteGetsTheMeal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, map[string]payshot.Receipt{
			"a30": paidShot(30, "Shourya Dixit", "333"),
		}, nil)
		m := f.negotiatingManager(ctx, 30)
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		quote := texts(sentTo(f.conn.messages(), buyerA))
		if len(quote) != 1 || !strings.Contains(quote[0], "30") {
			t.Fatalf("A got %q, want one ₹30 quote", quote)
		}
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerOffered || a.Amount != "30.00" {
			t.Fatalf("A = %+v, want holding the turn at ₹30", a)
		}
		got := texts(sentTo(f.conn.messages(), buyerA))
		if want := append(slices.Clone(quote), "can u send payment screenshot"); !slices.Equal(got, want) {
			t.Fatalf("A got %q, want %q: the screenshot ask, not a pay prompt or a UPI QR", got, want)
		}
		// Past the old 3-minute grace: still holding, not set aside.
		time.Sleep(screenshotGrace + 10*time.Second)
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerOffered || a.Note != "" {
			t.Fatalf("A = %+v after the grace, want still holding with no note", a)
		}
		f.shot(buyerA, "a30")
		settle()
		if got := lastText(f, buyerA); got != "[QR]" {
			t.Fatalf("A got %q, want the meal QR", texts(sentTo(f.conn.messages(), buyerA)))
		}
		if task := f.task(id); task.State != store.TaskSold {
			t.Fatalf("task is %s (%s)", task.State, task.Detail)
		}
		if d, state, _ := f.st.TaskDelivery(ctx, id); state != "sent" || d.Peer != buyerA.String() || d.Amount != "30.00" {
			t.Fatalf("delivery = %+v %q", d, state)
		}
		if a := buyerState(t, f, id, buyerA); a.Refund != "" {
			t.Fatalf("A got the meal but is marked for a refund: %+v", a)
		}
	})
}

// A screenshot after the ask gets the QR, and a second "paid" doesn't
// repeat the ask.
func TestPaidAfterQuoteWithScreenshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, map[string]payshot.Receipt{
			"a30": paidShot(30, "Shourya Dixit", "333"),
		}, nil)
		m := f.negotiatingManager(ctx, 30)
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		f.conn.emit(dm(buyerA, "paid"))
		settle()
		f.shot(buyerA, "a30")
		settle()
		got := texts(sentTo(f.conn.messages(), buyerA))
		if len(got) != 3 || got[1] != "can u send payment screenshot" || got[2] != "[QR]" {
			t.Fatalf("A got %q, want the quote, one screenshot ask and the meal QR", got)
		}
		if task := f.task(id); task.State != store.TaskSold {
			t.Fatalf("task is %s (%s)", task.State, task.Detail)
		}
	})
}

// A claimant who never shows proof times out at the end of the turn with
// a note to check, and the meal stays on sale.
func TestPaidAfterQuoteNoProofTimesOutWithNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, nil, nil)
		m := f.negotiatingManager(ctx, 30)
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		time.Sleep(payTurn + payGrace + time.Second)
		settle()
		a := buyerState(t, f, id, buyerA)
		if a.State != store.BuyerTimedOut || !strings.Contains(a.Note, "said they paid") {
			t.Fatalf("A = %+v after the turn, want timed out with a note", a)
		}
		if task := f.task(id); task.State == store.TaskSold {
			t.Fatalf("task sold with no payment: %s", task.Detail)
		}
	})
}

// Without screenshots counting, "transferred" after a quote still agrees
// it, and the usual WhatsApp Pay prompt goes out: only a WhatsApp Pay
// payment can count.
func TestPaidAfterQuoteWithoutScreenshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	synctest.Test(t, func(t *testing.T) {
		f := newSellFixture(t, path)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := f.negotiatingManager(ctx, 30)
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerOffered || a.Amount != "30.00" {
			t.Fatalf("A = %+v, want holding the turn at ₹30", a)
		}
		if got := strings.Join(texts(sentTo(f.conn.messages(), buyerA)), "|"); !strings.Contains(got, "whatsapp pay") {
			t.Fatalf("A got %q, want the WhatsApp Pay prompt", got)
		}
		// Past the 60s paid grace: their own turn isn't cut short.
		time.Sleep(paidGrace + 10*time.Second)
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerOffered {
			t.Fatalf("A = %+v after the grace, want still holding the turn", a)
		}
		f.conn.emit(paymentOf(buyerA, "pay-a", "30.00", time.Now()))
		synctest.Wait()
		settle()
		if got := lastText(f, buyerA); got != "[QR]" {
			t.Fatalf("A got %q, want the meal QR", texts(sentTo(f.conn.messages(), buyerA)))
		}
	})
}

// Without screenshots, a claimant whose turn runs out with no WhatsApp Pay
// payment still leaves you a note to check.
func TestPaidAfterQuoteWithoutScreenshotsTimesOutWithNote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	synctest.Test(t, func(t *testing.T) {
		f := newSellFixture(t, path)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := f.negotiatingManager(ctx, 30)
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		time.Sleep(payTurn + payGrace + time.Second)
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerTimedOut || !strings.Contains(a.Note, "said they paid") {
			t.Fatalf("A = %+v after the turn, want timed out with a note", a)
		}
	})
}
