package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// A request with no session identity must stay its own conversation across a
// restart. The in-memory path keys such a request by its trace id; the journal
// must store that same key, or every unidentified request rejoins into one
// bucket after a restart and the dashboard shows a conversation that never
// existed.
func TestUnsourcedRequestsSurviveRestartSeparately(t *testing.T) {
	dir := t.TempDir()

	first := newPlugin(nil)
	first.cfg.Enabled = true
	first.attachJournal(testStatePath(dir))
	for _, trace := range []string{"u1", "u2", "u3"} {
		usageRaw, _ := json.Marshal(map[string]any{
			"TraceID": trace, "Model": "m",
			"Detail": map[string]any{"InputTokens": 500, "TotalTokens": 500},
		})
		first.handle("usage.handle", usageRaw)
	}
	before := len(first.store.snapshotSessions())
	if before != 3 {
		t.Fatalf("in memory: %d conversations, want one per unidentified request", before)
	}
	first.shutdown()

	second := newPlugin(nil)
	second.attachJournal(testStatePath(dir))
	defer second.shutdown()
	after := second.store.snapshotSessions()
	if len(after) != before {
		t.Errorf("after restart: %d conversations, want %d", len(after), before)
	}
	for _, sess := range after {
		if sess.Requests != 1 {
			t.Errorf("conversation %q has %d requests after restart, want its own one", sess.ID, sess.Requests)
		}
		if !sess.Unsourced {
			t.Errorf("conversation %q lost its unsourced mark", sess.ID)
		}
	}
}

func TestJournalReplayDoesNotReemitEvents(t *testing.T) {
	path := testStatePath(t.TempDir())
	at := time.UnixMilli(time.Now().UnixMilli())
	legacy := event{At: at.Add(-time.Hour), SessionID: "archived", Kind: eventModelChange, Detail: "a → b"}
	j := openJournal(path)
	j.appendEvent(legacy)
	j.appendEvent(legacy)
	j.close()

	open := func() *plugin {
		p := newPlugin(nil)
		p.attachJournal(path)
		return p
	}
	p := open()
	defer func() { p.shutdown() }()
	checkHistory := func(want []event) {
		t.Helper()
		_, disk := p.store.journalOf().replay()
		if !slices.Equal(disk, want) {
			t.Fatalf("SQLite events = %+v, want %+v", disk, want)
		}
		visible := p.store.snapshotEvents("", 100)
		slices.Reverse(visible)
		if !slices.Equal(visible, want) {
			t.Fatalf("visible events = %+v, want %+v", visible, want)
		}
	}

	u := usage{TraceID: "first", SessionID: "chat", Model: "m", RequestedAt: at, InputTokens: 400, OutputTokens: 20, Total: 420}
	p.store.recordUsage(u)
	want := []event{legacy, legacy, {At: at, SessionID: "chat", Kind: eventFirstRequest, Delta: 400}}
	checkHistory(want)
	totals := p.overview().Totals
	if totals.Sessions != 1 || totals.Requests != 1 || totals.InputTokens != 400 || totals.OutputTokens != 20 {
		t.Fatalf("unexpected initial aggregates: %+v", totals)
	}
	for restart := 1; restart <= 2; restart++ {
		p.shutdown()
		p = open()
		checkHistory(want)
		if got := p.overview().Totals; got != totals {
			t.Fatalf("aggregates after restart %d = %+v, want %+v", restart, got, totals)
		}
	}

	u.TraceID, u.RequestedAt, u.InputTokens, u.Total = "next", at.Add(time.Second), 480, 500
	p.store.recordUsage(u)
	checkHistory(append(want, event{At: u.RequestedAt, SessionID: "chat", Kind: eventCacheMiss, Detail: "m", Delta: 80}))
	if sess := p.store.snapshotSession("chat"); sess == nil || sess.Requests != 2 || sess.InputTokens != 880 || sess.OutputTokens != 40 {
		t.Fatalf("session after new traffic: %+v", sess)
	}
}

// testStatePath keeps the journal file in one place for the tests in this file.
func testStatePath(dir string) string {
	return dir + string(pathSeparator()) + stateFileName
}

func pathSeparator() rune {
	return '/'
}
