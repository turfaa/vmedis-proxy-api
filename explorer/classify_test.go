package explorer

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"
)

// TestClassify is the table of every endpoint name we know: the proxy's, and
// the ones seen in vmedis' page code (Lap Retur Penjualan Obat, Pembayaran
// Hutang Obat and the code every report page shares).
func TestClassify(t *testing.T) {
	tests := []struct {
		endpoint string
		known    bool
		class    string
		rule     string
		warning  bool
	}{
		// Used by the proxy today: reads are reads, writes need approval.
		{"hutang-obat/index", false, ClassRead, "rule 3", false},
		{"apt-lap-returpenjualanobat-batch/index-retur-v2", false, ClassRead, "rule 3", false},
		{"apt-lap-returpenjualanobat-batch/index-returdetail-v2", false, ClassRead, "rule 3", false},
		{"apt-lap-returpenjualanobat-batch/index-returcount-v2", false, ClassRead, "rule 3", false},
		{"apt-lap-penjualanobat-batch/index-v3", false, ClassRead, "rule 3", false},
		{"appenjualanobat-batch/datasales", false, ClassRead, "rule 3", false},
		{"aplaporangantishift/index", false, ClassRead, "rule 3", false},
		{"jurnal/list", false, ClassRead, "rule 3", false},
		{"jurnal/view", false, ClassRead, "rule 3", false},
		{"jurnal/akun-options", false, ClassRead, "rule 3", false},
		{"jurnal/create", false, ClassNeedsApproval, "rule 3", false},
		{"jurnal/delete", false, ClassNeedsApproval, "rule 3", false},
		{"jurnal/get-kode", false, ClassNeedsApproval, "rule 3", false},

		// Reviewed by hand, but not used by the proxy.
		{"lap-laba-rugi-v2/get-laba-rugi", false, ClassRead, "rule 3", false},
		{"lap-laba-rugi-v2/get-laba-rugi", true, ClassRead, "rule 3", false},

		// Rule 2, whatever the name looks like, and even if reviewed.
		{"backend-custom/customapiredis", true, ClassNeedsApproval, "rule 2", true},
		{"backend-custom/customjson", true, ClassNeedsApproval, "rule 2", true},
		{"redisvmedis/getdomaininduk-redis", true, ClassNeedsApproval, "rule 2", true},
		{"redisvmedis/identitasapotek", true, ClassNeedsApproval, "rule 2", true},
		{"log-user/create-baru", true, ClassNeedsApproval, "rule 2", true},
		{"log-user/index", true, ClassNeedsApproval, "rule 2", true},
		{"penjualan-obat-v3/renew-token", true, ClassNeedsApproval, "rule 2", true},

		// Unknown endpoints need approval, even with a read's name.
		{"hutang-obat/index-count", false, ClassNeedsApproval, "rule 4", false},
		{"something/list", false, ClassNeedsApproval, "rule 4", false},

		// Pembayaran Hutang Obat's own endpoints.
		{"hutang-obat/index-count", true, ClassRead, "rule 6", false},
		{"hutang-obat/index-detail", true, ClassRead, "rule 6", false},
		{"hutang-obat/data-pilih", true, ClassRead, "rule 6", false},
		{"hutang-obat/data-multi-pilih", true, ClassRead, "rule 6", false},
		{"hutang-obat/data-combo-index", true, ClassRead, "rule 6", false},
		{"hutang-obat/data-combo-bayar", true, ClassNeedsApproval, "rule 5", false},
		{"hutang-obat/create", true, ClassNeedsApproval, "rule 5", false},
		{"hutang-obat/create-multi-chunk", true, ClassNeedsApproval, "rule 5", false},
		{"hutang-obat/kode", true, ClassNeedsApproval, "rule 5", false},
		{"hutang-obat/cetak", true, ClassNeedsApproval, "rule 5", false},

		// Lap Retur Penjualan Obat's other endpoints.
		{"apt-lap-returpenjualanobat-batch/get-kop", true, ClassNeedsApproval, "rule 7", false},
		{"apt-lap-returpenjualanobat-batch/username-v2", true, ClassNeedsApproval, "rule 7", false},
		{"apt-lap-returpenjualanobat-batch/laporan-v2", true, ClassNeedsApproval, "rule 7", false},

		// The code every report page shares.
		{"menu/menu3-v2", true, ClassNeedsApproval, "rule 7", false},
		{"menu-favorite-pak-iwan/get", true, ClassNeedsApproval, "rule 7", false},
		{"menu-favorite-pak-iwan/click", true, ClassNeedsApproval, "rule 5", false},
		{"menu-favorite-pak-iwan/toggle-bookmark", true, ClassNeedsApproval, "rule 5", false},
		{"klinik/validate-domain", true, ClassNeedsApproval, "rule 5", false},
		{"penjualan-obat-v3/validate-token", true, ClassNeedsApproval, "rule 5", false},

		// Other read shapes, and words that ask for approval.
		{"data-supplier/akun-options", true, ClassRead, "rule 6", false},
		{"x/view-detail", true, ClassRead, "rule 6", false},
		{"x/index-hapus", true, ClassNeedsApproval, "rule 5", false},
		// Change words behind a read word, and read words that aren't whole.
		{"mutasi-stok/data-pindah", true, ClassNeedsApproval, "rule 5", false},
		{"po/detail-terima", true, ClassNeedsApproval, "rule 5", false},
		{"x/list-setujui", true, ClassNeedsApproval, "rule 5", false},
		{"x/data-nonaktif", true, ClassNeedsApproval, "rule 5", false},
		{"x/indexer", true, ClassNeedsApproval, "rule 7", false},
		{"x/datapilih", true, ClassNeedsApproval, "rule 7", false},
		{"x/list-count", true, ClassRead, "rule 6", false},
		{"x/index", true, ClassRead, "rule 6", false},
		{"x/list-update", true, ClassNeedsApproval, "rule 5", false},
		{"x/data-simpan", true, ClassNeedsApproval, "rule 5", false},
		{"x/detail-batal", true, ClassNeedsApproval, "rule 5", false},
		{"x/index-import", true, ClassNeedsApproval, "rule 5", false},
		{"x/list-kirim", true, ClassNeedsApproval, "rule 5", false},
		{"x/get", true, ClassNeedsApproval, "rule 7", false},
	}

	for _, tt := range tests {
		c, err := Classify(tt.endpoint, tt.known)
		if err != nil {
			t.Errorf("%s: %v", tt.endpoint, err)
			continue
		}
		if c.Class != tt.class || !regexp.MustCompile("^"+tt.rule+":").MatchString(c.Reason) || (c.Warning != "") != tt.warning {
			t.Errorf("Classify(%s, known=%v) = %+v, want %s by %s (warning %v)", tt.endpoint, tt.known, c, tt.class, tt.rule, tt.warning)
		}
	}
}

func TestClassifyRefusesInvalidNames(t *testing.T) {
	for _, name := range []string{
		"", "index", "a/b/c", "Hutang-Obat/index", "hutang obat/index", "hutang_obat/index", "../x", "a/", "/b",
		"hutang-obat/index?x=1", "https://report.vmedis.com/x", "a/b\n",
	} {
		if _, err := Classify(name, true); !errors.Is(err, ErrInvalidEndpoint) {
			t.Errorf("Classify(%q) = %v, want ErrInvalidEndpoint", name, err)
		}
	}
}

// TestUsedByProxyMatchesTheClient keeps the list of the proxy's endpoints in
// step with the vmedisv2 client: every endpoint it calls is reviewed, and
// nothing else is listed as used.
func TestUsedByProxyMatchesTheClient(t *testing.T) {
	files, err := filepath.Glob("../vmedis/v2/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob the client: %v", err)
	}

	call := regexp.MustCompile(`c\.call\w*\(ctx, "([a-z0-9-]+/[a-z0-9-]+)"`)
	var called []string
	for _, f := range files {
		if regexp.MustCompile(`_test\.go$`).MatchString(f) {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			called = append(called, m[1])
		}
	}
	sort.Strings(called)

	var listed []string
	for endpoint := range usedByProxy {
		listed = append(listed, endpoint)
	}
	sort.Strings(listed)

	want := map[string]bool{}
	for _, e := range called {
		want[e] = true
		if !usedByProxy[e] {
			t.Errorf("the client calls %s, which isn't reviewed", e)
		}
	}
	for _, e := range listed {
		if !want[e] {
			t.Errorf("%s is listed as used by the proxy, but the client doesn't call it", e)
		}
	}
	if len(called) < 20 {
		t.Errorf("found only %d endpoints in the client: the pattern may have gone stale", len(called))
	}
}
