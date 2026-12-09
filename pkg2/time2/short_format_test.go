package time2_test

import (
	"testing"
	"time"

	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

func TestFormatShortDateTime(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load Asia/Jakarta: %s", err)
	}

	at := time.Date(2026, time.December, 9, 14, 30, 5, 0, jakarta)
	if got, want := time2.FormatShortDateTime(at), "09 Des 2026 14:30"; got != want {
		t.Errorf("FormatShortDateTime() = %q, want %q", got, want)
	}
	if got, want := time2.FormatShortDate(at), "09 Des 2026"; got != want {
		t.Errorf("FormatShortDate() = %q, want %q", got, want)
	}
}
