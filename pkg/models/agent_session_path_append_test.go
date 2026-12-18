package models

import "testing"

func appendTestPath() *AgentSessionPath {
	leaf := &AgentSession{ID: "lane", NextSequence: 3}
	return &AgentSessionPath{
		Session: leaf, Chain: []*AgentSession{leaf}, Tokens: 30,
		Entries: []*SessionEntry{
			{ID: "e1", SessionID: "lane", Sequence: 1, Type: SessionEntryUser, Tokens: 10},
			{ID: "e2", SessionID: "lane", Sequence: 2, Type: SessionEntryNote, Tokens: 20},
		},
	}
}

func TestWithAppendedAddsTheLeafsNextEntries(t *testing.T) {
	path := appendTestPath()
	after := &AgentSession{ID: "lane", NextSequence: 5, Revision: 9}
	entries := []*SessionEntry{
		{ID: "e3", SessionID: "lane", Sequence: 3, Type: SessionEntryNote, Tokens: 5},
		{ID: "e4", SessionID: "lane", Sequence: 4, Type: SessionEntryUser, Tokens: 7},
	}
	next, ok := path.WithAppended(after, entries)
	if !ok {
		t.Fatal("the leaf's next entries must append in memory")
	}
	if next.Session != after || next.Chain[len(next.Chain)-1] != after || next.Tokens != 42 || len(next.Entries) != 4 || next.Entries[3].ID != "e4" {
		t.Fatalf("appended path = %+v", next)
	}
	if len(path.Entries) != 2 || path.Tokens != 30 || path.Session.NextSequence != 3 {
		t.Fatal("WithAppended must not change the receiver")
	}
	if same, ok := path.WithAppended(&AgentSession{ID: "lane", NextSequence: 3}, nil); !ok || len(same.Entries) != 2 {
		t.Fatal("an empty append keeps the path")
	}
}

func TestWithAppendedRefusesWhatOnlyTheStoreCanResolve(t *testing.T) {
	note := func(seq int64) *SessionEntry {
		return &SessionEntry{ID: "n", SessionID: "lane", Sequence: seq, Type: SessionEntryNote}
	}
	cases := map[string]struct {
		session *AgentSession
		entries []*SessionEntry
	}{
		"another session":             {&AgentSession{ID: "child", NextSequence: 4}, []*SessionEntry{{ID: "n", SessionID: "child", Sequence: 3}}},
		"a gap before the append":     {&AgentSession{ID: "lane", NextSequence: 5}, []*SessionEntry{note(4)}},
		"an entry appended meanwhile": {&AgentSession{ID: "lane", NextSequence: 5}, []*SessionEntry{note(3)}},
		"a compaction":                {&AgentSession{ID: "lane", NextSequence: 4}, []*SessionEntry{{ID: "c", SessionID: "lane", Sequence: 3, Type: SessionEntryCompaction}}},
		"no session":                  {nil, []*SessionEntry{note(3)}},
	}
	for name, tc := range cases {
		if _, ok := appendTestPath().WithAppended(tc.session, tc.entries); ok {
			t.Errorf("%s: appended in memory, want a reload", name)
		}
	}
}
