package simulator

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRateLimitWindow(t *testing.T) {
	s := New(10)
	if _, err := s.Configure("r", ConfigPatch{Profile: ptr("rate-limited")}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	admitted := 0
	for range 8 {
		if _, ok := s.Admit("r", now); ok {
			admitted++
		}
	}
	if admitted != 5 {
		t.Fatalf("admitted %d in one second, want 5", admitted)
	}
	if _, ok := s.Admit("r", now.Add(time.Second)); !ok {
		t.Fatal("request in the next window was rejected")
	}
}

func TestDuplicatesAndEffects(t *testing.T) {
	s := New(2)
	s.Record("r", Received{WebhookID: "dlv_1", Status: 500})
	s.Record("r", Received{WebhookID: "dlv_1", Status: 200})
	if dup := s.Record("r", Received{WebhookID: "dlv_1", Status: 200}); !dup.Duplicate {
		t.Fatal("second accepted delivery not flagged as duplicate")
	}
	s.Record("r", Received{WebhookID: "dlv_2", Status: 200})

	v, _ := s.View("r", 10)
	want := Stats{Accepted: 3, Rejected: 1, Duplicates: 1, Effects: 2}
	if v.Stats != want {
		t.Fatalf("stats = %+v, want %+v", v.Stats, want)
	}
	if len(v.Received) != 2 || v.Received[0].WebhookID != "dlv_2" {
		t.Fatalf("history should hold the 2 newest entries, newest first: %+v", v.Received)
	}
}

func TestPatchValidation(t *testing.T) {
	s := New(0)
	if _, err := s.Configure("r", ConfigPatch{FailureRate: ptr(1.5)}); err == nil {
		t.Fatal("failure_rate 1.5 accepted")
	}
	v, err := s.Configure("slow", ConfigPatch{LatencyMaxMS: ptr(5000)})
	if err != nil {
		t.Fatal(err)
	}
	if v.Config.Profile != "custom" || v.Config.LatencyMinMS != 1000 {
		t.Fatalf("override should keep preset values and mark custom: %+v", v.Config)
	}
}

func TestStatePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receivers.json")
	s := New(0)
	if _, err := s.LoadState(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Configure("acme", ConfigPatch{Profile: ptr("slow"), Secret: ptr("whsec_abc")}); err != nil {
		t.Fatal(err)
	}

	restored := New(0)
	n, err := restored.LoadState(path)
	if err != nil || n != 1 {
		t.Fatalf("LoadState = %d, %v", n, err)
	}
	v, _ := restored.View("acme", 0)
	if v.Config.Profile != "slow" || v.Config.Secret != "whsec_abc" {
		t.Fatalf("restored config = %+v", v.Config)
	}
}

func TestSavingPresetValuesKeepsProfile(t *testing.T) {
	s := New(0)
	v, err := s.Configure("r", ConfigPatch{Profile: ptr("unstable")})
	if err != nil {
		t.Fatal(err)
	}
	v, _ = s.Configure("r", ConfigPatch{FailureRate: ptr(v.Config.FailureRate), LatencyMinMS: ptr(v.Config.LatencyMinMS)})
	if v.Config.Profile != "unstable" {
		t.Fatalf("profile = %q, want unstable", v.Config.Profile)
	}
}

func ptr[T any](v T) *T { return &v }
