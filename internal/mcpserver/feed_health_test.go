package mcpserver

import (
	"context"
	"testing"
	"time"
)

// A health read of a consumer that does not exist answers with zeros and
// does not create it: a created consumer would be charged for the
// messages a later prune drops, and report them as lost.
func TestHealthReadDoesNotCreateTheConsumer(t *testing.T) {
	fd := newFeed(t)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	storeMsg(t, fd, 1)

	out, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "new"})
	if errText != "" {
		t.Fatal(errText)
	}
	for _, k := range []string{"cursor", "lost", "dead_letters"} {
		if out[k] != float64(0) {
			t.Errorf("%s = %v, want 0", k, out[k])
		}
	}
	if out["last_read"] != nil {
		t.Errorf("last_read = %v, want none", out["last_read"])
	}
	// A new consumer reads everything buffered.
	if out["pending"] != float64(1) || out["pending_waking"] != float64(1) {
		t.Errorf("pending %v, pending_waking %v; want 1 and 1", out["pending"], out["pending_waking"])
	}

	if _, err := fd.Store.Prune(context.Background(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	storeMsg(t, fd, 2)
	r := result(t, getNew(context.Background(), t, cs, map[string]any{"consumer": "new"}))
	if r.err != nil || r.batch.Gap || r.batch.Lost != 0 || len(r.batch.Messages) != 1 {
		t.Fatalf("after the prune: %+v; the health read must not have created the consumer", r)
	}
}
