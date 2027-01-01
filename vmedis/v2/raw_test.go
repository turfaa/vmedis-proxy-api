package vmedisv2

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/turfaa/vmedis-proxy-api/pkg2/retry"
)

func TestCallRaw_SetsIdentityAndSendsOnce(t *testing.T) {
	crypt := NewCrypt(testKey)
	var hits atomic.Int32
	var payload map[string]any
	var version string
	gw := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		version, _ = crypt.DecryptFromURLEncodedToString(r.Header.Get("Target-Version"))
		var body struct{ Params string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = crypt.Decrypt([]byte(body.Params), &payload)
		_ = json.NewEncoder(w).Encode(map[string]string{"data": encryptForTest(t, map[string]any{"data": []int{1, 2}})})
	})
	gw.retryConfig = retry.Config{MaxRetries: 3, InitialBackoff: time.Millisecond}
	c := New(gw, "app-1", "reg-1").WithUserID(9)

	raw, err := c.CallRaw(context.Background(), "x/index", map[string]any{"q": "v"}, RawOptions{})
	if err != nil {
		t.Fatalf("CallRaw: %v", err)
	}
	if string(raw) != `{"data":[1,2]}` {
		t.Errorf("raw = %s", raw)
	}
	if payload["a"] != "app-1" || payload["login_a"] != "app-1" || payload["reg"] != "reg-1" || payload["uid"] != float64(9) || payload["login_uid"] != float64(9) || payload["q"] != "v" {
		t.Errorf("payload = %v", payload)
	}
	if version != "" && version != "apivi" {
		t.Errorf("Target-Version = %q", version)
	}

	// A server error is never retried.
	hits.Store(0)
	gw2 := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	})
	gw2.retryConfig = retry.Config{MaxRetries: 3, InitialBackoff: time.Millisecond}
	if _, err := New(gw2, "a", "r").CallRaw(context.Background(), "x/index", nil, RawOptions{}); err == nil {
		t.Fatal("no error")
	}
	if hits.Load() != 1 {
		t.Errorf("sent %d times, want 1", hits.Load())
	}
}

func TestCallRaw_Errors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		check  func(error) bool
	}{
		{"refusal", 400, `{"error":{"message":"tgl wajib diisi"}}`, func(err error) bool {
			var r *RejectedError
			return errors.As(err, &r) && r.Message == "tgl wajib diisi"
		}},
		{"error in a 200", 200, `{"error":"data tidak ada"}`, func(err error) bool {
			var r *RejectedError
			return errors.As(err, &r)
		}},
		{"500 with a message", 500, `{"error":{"message":"Parameter 'x' wajib diisi."}}`, func(err error) bool {
			var u *UnknownOutcomeError
			return errors.As(err, &u) && strings.Contains(u.Message, "wajib")
		}},
		// An error field that says nothing isn't a refusal: 0, {} and []
		// are no error at all, anything else leaves the outcome unknown.
		{"error 0 in a 200", 200, `{"error":0}`, func(err error) bool { return err == nil }},
		{"empty error object in a 200", 200, `{"error":{}}`, func(err error) bool { return err == nil }},
		{"error true in a 200", 200, `{"error":true}`, func(err error) bool {
			var u *UnknownOutcomeError
			return errors.As(err, &u)
		}},
		{"error object without a message in a 200", 200, `{"error":{"code":3}}`, func(err error) bool {
			var u *UnknownOutcomeError
			return errors.As(err, &u)
		}},
		{"too large", 200, `{"data":"` + strings.Repeat("x", 200) + `"}`, func(err error) bool {
			return errors.Is(err, ErrTooLarge)
		}},
	}
	for _, tc := range cases {
		gw := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		})
		_, err := New(gw, "a", "r").CallRaw(context.Background(), "x/index", nil, RawOptions{MaxBytes: 100})
		if !tc.check(err) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		// Vmedis' message may repeat a parameter: an error's text, which
		// ends up in spans, never carries it.
		if err != nil && strings.Contains(err.Error(), "wajib") {
			t.Errorf("%s: the error's text carries vmedis' message: %v", tc.name, err)
		}
	}
}

func TestRawTargetVersion(t *testing.T) {
	if RawTargetVersion("penjualan-obat-v3/renew-token") != "api7" || RawTargetVersion("x/index") != "apivi" {
		t.Fatal("wrong versions")
	}
}

// The method vmedis is asked to use is in the Target-Options header: the
// gateway itself is always POSTed to, with the params in the encrypted body.
func TestCallRaw_TargetMethod(t *testing.T) {
	crypt := NewCrypt(testKey)
	for endpoint, want := range map[string]string{
		"lap-laba-rugi-v2/get-laba-rugi": "GET",
		// Any other endpoint stays POST, similar names included.
		"lap-laba-rugi-v2/index":               "POST",
		"x/get-laba-rugi":                      "POST",
		"hutang-obat/index":                    "POST",
		"jurnal/create":                        "POST",
		"penjualan-obat-v3/renew-token":        "POST",
		"apt-lap-penjualanobat-batch/index-v3": "POST",
	} {
		var httpMethod, options string
		var payload map[string]any
		gw := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			httpMethod = r.Method
			options, _ = crypt.DecryptFromURLEncodedToString(r.Header.Get("Target-Options"))
			var body struct{ Params string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = crypt.Decrypt([]byte(body.Params), &payload)
			_, _ = io.WriteString(w, `{}`)
		})
		if _, err := New(gw, "a", "r").CallRaw(context.Background(), endpoint, map[string]any{"q": "v"}, RawOptions{}); err != nil {
			t.Fatalf("%s: %v", endpoint, err)
		}
		if httpMethod != http.MethodPost {
			t.Errorf("%s: the gateway got %s, want POST", endpoint, httpMethod)
		}
		if wantOptions := `{"method":"` + want + `"}`; options != wantOptions {
			t.Errorf("%s: Target-Options = %s, want %s", endpoint, options, wantOptions)
		}
		if payload["q"] != "v" || payload["a"] != "a" {
			t.Errorf("%s: payload = %v", endpoint, payload)
		}
	}
}
