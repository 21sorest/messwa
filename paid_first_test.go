package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"messwa/internal/payshot"
	"messwa/internal/portal"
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
	for _, burst := range [][]string{{"sent 20"}, {"I paid 20"}, {"20", "transferred"}, {"paid 20", "transferred"}, {"sent 20 and 15"},
		{"sent 20 2 min ago"}, {"paid 20 5 mins ago"}, {"paid 20.00"}, {"paid ₹20.00"}, {"sent 30.50"},
		{"sent 30", "20"}, {"20", "sent 30"}, {"paid @20.00 rs"}, {"paid at 20.00"}, {"paid at 10.00"},
		{"20.00", "transferred"}, {"30.50", "transferred"}, {"20.00 ✅"}, {"20.00rs", "transferred"}, {"rs20.00", "transferred"}} {
		s = h.decide(quoted, combineIntents(burst), end.Add(-4*time.Hour), false)
		if s.agree != 0 || !s.paidClaim {
			t.Errorf("%q after a ₹30 quote: %+v, want only the claim", burst, s)
		}
	}
	for _, text := range []string{"sent 30", "paid 30.00", "paid rs 30", "paid 30.00 at 12.30", "sent 30 at 12:30pm", "transferred at 12:30", "paid 30 @ 1.15pm"} {
		if s = h.decide(quoted, combineIntents([]string{text}), end.Add(-4*time.Hour), false); s.agree != 30 || !s.paidClaim {
			t.Errorf("%q after a ₹30 quote: %+v, want agreed with the claim", text, s)
		}
	}
	// Not paid yet isn't paid.
	for _, text := range []string{"not sent yet", "haven't sent the money", "will send 30", "haven't transferred yet", "not sending 30", "not sent yet ✅",
		"not paid yet, will send ss once done", "haven't paid yet, will send screenshot",
		"haven't sent the screenshot", "not sent ss", "not sent yet, will send ss"} {
		if in := parseBuyer(text); in.kind == intentPaid {
			t.Errorf("%q = %+v, want not paid", text, in)
		}
	}
	// About the screenshot, or a time: still paid, with no amount.
	for _, text := range []string{"paid, will send ss", "transferred will send screenshot", "paid haven't sent ss yet", "transferred 2 min ago", "transferred 10 min ago", "sent 1 sec", "transferred 5 mins ago"} {
		if in := parseBuyer(text); in.kind != intentPaid || in.offer != 0 {
			t.Errorf("%q = %+v, want paid with no amount", text, in)
		}
	}
	// A payment for more than one meal goes to you.
	for _, burst := range [][]string{{"paid 30 for both"}, {"sent 60 for 2 meals"}, {"2 meals", "transferred"}} {
		if s = h.decide(quoted, combineIntents(burst), end.Add(-4*time.Hour), false); s.park == "" || s.agree != 0 {
			t.Errorf("%q after a ₹30 quote: %+v, want it parked for you", burst, s)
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

// In a pool, a claimant whose price only another meal's floor takes moves
// there with the claim: that task asks for the screenshot, not a payment.
func TestPaidAfterQuoteInPoolKeepsTheClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, map[string]payshot.Receipt{
			"a50": paidShot(50, "Shourya Dixit", "505"),
		}, nil)
		m := f.negotiatingManager(ctx, 45)
		first, err := m.Start(ctx, 0, f.date, "lunch", 55, 60, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		second, err := m.Start(ctx, 0, f.date, "lunch#2", 40, 50, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "40?"))
		settle()
		quote := texts(sentTo(f.conn.messages(), buyerA))
		if len(quote) != 1 || !strings.Contains(quote[0], "50") {
			t.Fatalf("A got %q, want one ₹50 counter, under the first meal's floor", quote)
		}
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		if b := buyerState(t, f, first, buyerA); b.State != store.BuyerMoved {
			t.Fatalf("A in the first task = %+v", b)
		}
		if b := buyerState(t, f, second, buyerA); b.State != store.BuyerOffered || b.Amount != "50.00" {
			t.Fatalf("A in the second task = %+v", b)
		}
		got := texts(sentTo(f.conn.messages(), buyerA))
		if want := append(slices.Clone(quote), "can u send payment screenshot"); !slices.Equal(got, want) {
			t.Fatalf("A got %q, want %q", got, want)
		}
		f.shot(buyerA, "a50")
		settle()
		if task := f.task(second); task.State != store.TaskSold {
			t.Fatalf("second task is %s (%s)", task.State, task.Detail)
		}
	})
}

// slowPortal takes delay to answer each registration check once armed,
// like the real portal over the campus VPN.
type slowPortal struct {
	fakeMealPortal
	delay *atomic.Int64
}

func (p slowPortal) RequireRegistration(ctx context.Context, date, meal string) (portal.Registration, error) {
	time.Sleep(time.Duration(p.delay.Load()))
	return p.fakeMealPortal.RequireRegistration(ctx, date, meal)
}

// A screenshot sent while the queue still checks the portal, before the
// claimant's turn listens, still counts: the turn replays it and sends the
// meal QR without asking for another.
func TestPaidAfterQuoteScreenshotBeforeTurnListens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, map[string]payshot.Receipt{
			"a30": paidShot(30, "Shourya Dixit", "333"),
		}, nil)
		m := f.negotiatingManager(ctx, 30)
		delay := new(atomic.Int64)
		m.portalFor = func(context.Context, int64) (mealPortal, error) {
			return slowPortal{fakeMealPortal{mess: "bakul-nonveg"}, delay}, nil
		}
		id, err := m.Start(ctx, 0, f.date, "lunch", 15, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "interested"))
		settle()
		delay.Store(int64(time.Minute))
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		f.shot(buyerA, "a30")
		time.Sleep(time.Minute)
		settle()
		got := texts(sentTo(f.conn.messages(), buyerA))
		if len(got) != 2 || got[1] != "[QR]" {
			t.Fatalf("A got %q, want the quote then the meal QR", got)
		}
		if task := f.task(id); task.State != store.TaskSold {
			t.Fatalf("task is %s (%s)", task.State, task.Detail)
		}
	})
}

// The screenshot and "transferred" often come together, before the reply
// debounce reads the text: the screenshot still counts, and the bot
// doesn't ask for it.
func TestPaidAfterQuoteScreenshotWithTheText(t *testing.T) {
	for _, shotFirst := range []bool{true, false} {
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
			if shotFirst {
				f.shot(buyerA, "a30")
				f.conn.emit(dm(buyerA, "transferred"))
			} else {
				f.conn.emit(dm(buyerA, "transferred"))
				f.shot(buyerA, "a30")
			}
			settle()
			got := texts(sentTo(f.conn.messages(), buyerA))
			if len(got) != 2 || got[1] != "[QR]" {
				t.Fatalf("shot first %v: A got %q, want the quote then the meal QR", shotFirst, got)
			}
			if task := f.task(id); task.State != store.TaskSold {
				t.Fatalf("task is %s (%s)", task.State, task.Detail)
			}
		})
	}
}

// In a pool, a screenshot sent with "transferred" moves with the claim:
// the other meal sends the QR on it without asking for another.
func TestPaidAfterQuoteInPoolKeepsTheScreenshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, _ := screenshotFixture(t, map[string]payshot.Receipt{
			"a50": paidShot(50, "Shourya Dixit", "505"),
		}, nil)
		m := f.negotiatingManager(ctx, 45)
		if _, err := m.Start(ctx, 0, f.date, "lunch", 55, 60, ""); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		second, err := m.Start(ctx, 0, f.date, "lunch#2", 40, 50, "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.conn.emit(f.reply(buyerA, "40?"))
		settle()
		f.shot(buyerA, "a50")
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		got := texts(sentTo(f.conn.messages(), buyerA))
		if len(got) != 2 || got[1] != "[QR]" {
			t.Fatalf("A got %q, want the ₹50 counter then the meal QR", got)
		}
		if task := f.task(second); task.State != store.TaskSold {
			t.Fatalf("second task is %s (%s)", task.State, task.Detail)
		}
	})
}

// A screenshot taken before the ask that WhatsApp delivers only after the
// claimant's turn ran out still counts: the late turn listens from the
// quote, like the first one did.
func TestPaidAfterQuoteLateDeliveredScreenshot(t *testing.T) {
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
		taken := time.Now()
		time.Sleep(time.Second)
		f.conn.emit(dm(buyerA, "transferred"))
		settle()
		time.Sleep(payTurn + payGrace + time.Second)
		settle()
		if a := buyerState(t, f, id, buyerA); a.State != store.BuyerTimedOut {
			t.Fatalf("A = %+v, want timed out", a)
		}
		f.conn.mu.Lock()
		f.conn.media["a30"] = []byte("a30")
		f.conn.mu.Unlock()
		f.conn.emit(&events.Message{
			Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: buyerA}, ID: "a30", Timestamp: taken},
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"),
				DirectPath: proto.String("a30"), FileSHA256: []byte("a30")}},
		})
		synctest.Wait()
		settle()
		if got := lastText(f, buyerA); got != "[QR]" {
			t.Fatalf("A got %q, want the meal QR", texts(sentTo(f.conn.messages(), buyerA)))
		}
	})
}
