package eventlog

import (
	"github.com/yurika0211/Noema/internal/protocol"
	"testing"
)

func BenchmarkReplayTail(b *testing.B) {
	s := New()
	events := make([]protocol.Envelope, 100000)
	for i := range events {
		events[i].Seq = int64(i + 1)
	}
	s.sessions["bench"] = &sessionLog{events: events, loaded: true, seq: int64(len(events))}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := s.After("bench", 99999); len(got) != 1 || got[0].Seq != 100000 {
			b.Fatal("wrong tail")
		}
	}
}

func TestReplaySnapshotAndGaps(t *testing.T) {
	s := New()
	s.sessions["gaps"] = &sessionLog{events: []protocol.Envelope{{Seq: 2}, {Seq: 8}, {Seq: 13}}, seq: 13, loaded: true}
	for _, tc := range []struct {
		cursor int64
		want   int
	}{{0, 3}, {2, 2}, {6, 2}, {13, 0}, {99, 0}} {
		got := s.After("gaps", tc.cursor)
		if len(got) != tc.want {
			t.Errorf("after %d: %d", tc.cursor, len(got))
		}
		if len(got) > 0 {
			got[0].Seq = 0
		}
	}
	if s.After("gaps", 0)[0].Seq != 2 {
		t.Fatal("snapshot modified ledger")
	}
}
