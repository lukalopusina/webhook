package main

import "testing"

func TestMatchReceipts(t *testing.T) {
	dels := map[string]Delivery{
		"dlv_1": {ID: "dlv_1", EventID: "evt_1", Status: "succeeded"},
		"dlv_2": {ID: "dlv_2", EventID: "evt_2", Status: "failed"},
		"dlv_3": {ID: "dlv_3", EventID: "evt_3", Status: "succeeded"},
		"dlv_4": {ID: "dlv_4", EventID: "evt_4", Status: "pending"},
	}
	receipts := []Receipt{
		{Receiver: "a", WebhookID: "dlv_1", EventID: "evt_1", Status: 500},
		{Receiver: "a", WebhookID: "dlv_1", EventID: "evt_1", Status: 200},
		{Receiver: "a", WebhookID: "dlv_1", EventID: "evt_1", Status: 200}, // after accepted
		{Receiver: "a", WebhookID: "dlv_2", EventID: "evt_2", Status: 200}, // accepted, sender: failed
		{Receiver: "a", WebhookID: "dlv_9", EventID: "evt_1", Status: 200}, // no delivery record
		{Receiver: "a", WebhookID: "dlv_x", EventID: "evt_other", Status: 200},
		// dlv_3 succeeded without a receipt; dlv_4 is open and not received.
	}
	got := matchReceipts(dels, receipts)
	want := ReceiptReport{
		Total: 4, Accepted: 3, DeliveredIDs: 2, AfterAccepted: 1,
		SucceededWithoutReceipt: 1, AcceptedFailed: 1, Unknown: 1,
	}
	if got != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestMatchReceiptsDuplicateEffect(t *testing.T) {
	// One event accepted by the same receiver under two delivery IDs.
	dels := map[string]Delivery{
		"dlv_1": {ID: "dlv_1", EventID: "evt_1", Status: "succeeded"},
		"dlv_2": {ID: "dlv_2", EventID: "evt_1", Status: "succeeded"},
	}
	got := matchReceipts(dels, []Receipt{
		{Receiver: "a", WebhookID: "dlv_1", EventID: "evt_1", Status: 200},
		{Receiver: "a", WebhookID: "dlv_2", EventID: "evt_1", Status: 200},
	})
	if got.DuplicateEffects != 1 || got.AfterAccepted != 0 {
		t.Fatalf("got %+v", got)
	}
}
