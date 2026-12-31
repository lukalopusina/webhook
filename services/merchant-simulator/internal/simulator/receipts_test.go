package simulator

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func readReceipts(t *testing.T, s *Simulator, since time.Time) []Receipt {
	t.Helper()
	var buf bytes.Buffer
	if err := s.WriteReceipts(&buf, since); err != nil {
		t.Fatal(err)
	}
	var out []Receipt
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		var r Receipt
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestReceiptLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipts.jsonl")
	s := New(1)
	if err := s.OpenReceipts(path); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Record("a", Received{WebhookID: "dlv_1", Attempt: 1, Status: 500, ReceivedAt: t0})
	s.Record("a", Received{WebhookID: "dlv_1", Attempt: 2, Status: 200, ReceivedAt: t0.Add(time.Second)})
	s.Record("b", Received{WebhookID: "dlv_1", Attempt: 3, Status: 200, ReceivedAt: t0.Add(2 * time.Second)})

	// The ring buffer holds one entry; the log keeps all three.
	all := readReceipts(t, s, time.Time{})
	if len(all) != 3 || all[1].Attempt != 2 || all[2].Receiver != "b" {
		t.Fatalf("receipts = %+v", all)
	}
	if late := readReceipts(t, s, t0.Add(time.Second)); len(late) != 2 {
		t.Fatalf("since filter kept %d receipts, want 2", len(late))
	}

	// Reopening appends to the existing file, as after a restart.
	if err := s.CloseReceipts(); err != nil {
		t.Fatal(err)
	}
	s = New(1)
	if err := s.OpenReceipts(path); err != nil {
		t.Fatal(err)
	}
	s.Record("a", Received{WebhookID: "dlv_2", Status: 200, ReceivedAt: t0.Add(3 * time.Second)})
	if n := len(readReceipts(t, s, time.Time{})); n != 4 {
		t.Fatalf("after reopen %d receipts, want 4", n)
	}

	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if n := len(readReceipts(t, s, time.Time{})); n != 0 {
		t.Fatalf("after reset %d receipts, want 0", n)
	}
}
