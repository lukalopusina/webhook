package isolation

import (
	"maps"
	"testing"
)

func TestConcurrencyCapsInFlight(t *testing.T) {
	loads := []Load{
		{MerchantID: "slow", Due: 100, InFlight: 3},
		{MerchantID: "healthy", Due: 2, InFlight: 0},
		{MerchantID: "full", Due: 5, InFlight: 4},
	}
	got, err := Allocate(Concurrency, loads, 16, 4)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"slow": 1, "healthy": 2}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFairSharesSlotsMaxMin(t *testing.T) {
	// 16 slots, nothing running: the light merchants get all they need, the
	// two heavy ones split the rest equally.
	loads := []Load{
		{MerchantID: "slow", Due: 100},
		{MerchantID: "volume", Due: 100},
		{MerchantID: "light", Due: 2},
	}
	got, _ := Allocate(Fair, loads, 16, 0)
	want := map[string]int{"slow": 7, "volume": 7, "light": 2}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFairDoesNotGrowAnOverShareMerchant(t *testing.T) {
	// The slow merchant already runs 14 of 16 slots; the healthy merchant
	// must get the 2 free slots, the slow one nothing more.
	loads := []Load{
		{MerchantID: "slow", Due: 50, InFlight: 14},
		{MerchantID: "healthy", Due: 10},
	}
	got, _ := Allocate(Fair, loads, 2, 0)
	want := map[string]int{"healthy": 2}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFairUsesAllCapacityForOneMerchant(t *testing.T) {
	got, _ := Allocate(Fair, []Load{{MerchantID: "only", Due: 100}}, 16, 0)
	if got["only"] != 16 {
		t.Fatalf("a single busy merchant should get every slot, got %v", got)
	}
}

func TestTrimSpreadsTheCut(t *testing.T) {
	loads := []Load{{MerchantID: "a", Due: 10}, {MerchantID: "b", Due: 10}, {MerchantID: "c", Due: 1}}
	got, _ := Allocate(Concurrency, loads, 5, 10)
	want := map[string]int{"a": 2, "b": 2, "c": 1}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
