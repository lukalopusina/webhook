package webhook

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"id":"evt_1"}`)
	ts := time.Unix(1_700_000_000, 0)
	sig, err := Sign(secret, "dlv_1", ts, body)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set(HeaderID, "dlv_1")
	h.Set(HeaderTimestamp, "1700000000")
	h.Set(HeaderSignature, "v1,bogus "+sig)

	if err := Verify(secret, h, body, 5*time.Minute, ts.Add(time.Minute)); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := Verify(secret, h, []byte(`{"id":"evt_2"}`), 5*time.Minute, ts); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("tampered body: got %v", err)
	}
	if err := Verify(secret, h, body, 5*time.Minute, ts.Add(10*time.Minute)); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("stale timestamp: got %v", err)
	}
	other, _ := NewSecret()
	if err := Verify(other, h, body, 5*time.Minute, ts); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("wrong secret: got %v", err)
	}
}

// Known-answer test against the example in the Standard Webhooks specification.
func TestSignKnownVector(t *testing.T) {
	secret := "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	body := []byte(`{"test": 2432232314}`)
	got, err := Sign(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", time.Unix(1614265330, 0), body)
	if err != nil {
		t.Fatal(err)
	}
	const want = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
