// Package explorer lets admins (through apotek-mcp's Riset Vmedis tools) look
// up the vmedis v2 report pages, see the gateway endpoints each one calls,
// run the ones that only read, and run any other one once an admin approved
// that exact call. Nothing here is cached by gin-cache.
package explorer

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Classes of an endpoint.
const (
	ClassRead          = "read"
	ClassNeedsApproval = "needs_approval"
)

// ErrInvalidEndpoint is returned for a name that isn't name/action.
var ErrInvalidEndpoint = errors.New("invalid endpoint name: expected name/action, in lowercase letters, digits and hyphens")

// Classification is an endpoint's class and why.
type Classification struct {
	Class  string
	Reason string
	// Warning is set for the special endpoints of rule 2.
	Warning string
}

var endpointPattern = regexp.MustCompile(`^[a-z0-9-]+/[a-z0-9-]+$`)

// ValidEndpoint reports whether name is of the form name/action.
func ValidEndpoint(name string) bool {
	return len(name) <= 120 && endpointPattern.MatchString(name)
}

// specialEndpoint is a rule-2 endpoint: it always needs approval, with its
// own warning, whatever its name looks like.
type specialEndpoint struct {
	matches func(name, action string) bool
	warning string
}

var specialEndpoints = []specialEndpoint{
	{
		matches: func(name, _ string) bool { return name == "backend-custom" },
		warning: "backend-custom/* is a general-purpose service of Vmedis, not one page's data: it may reach beyond our apotek. Reject it unless it clearly concerns only our apotek.",
	},
	{
		matches: func(name, _ string) bool { return name == "redisvmedis" },
		warning: "redisvmedis/* is a general-purpose service of Vmedis (its shared cache), not one page's data: it may reach beyond our apotek. Reject it unless it clearly concerns only our apotek.",
	},
	{
		matches: func(name, _ string) bool { return name == "log-user" },
		warning: "log-user/* writes Vmedis' audit log of who did what: an approved call can add an entry that misleads it.",
	},
	{
		matches: func(_, action string) bool { return action == "renew-token" },
		warning: "*/renew-token renews a Vmedis token, which may affect a session in use. The token it returns is never shown.",
	},
}

// reviewed are the endpoints the proxy uses, whose class was checked by hand
// (rule 3). One it doesn't use goes in reviewedUnused.
var reviewed = map[string]string{
	// Used by the proxy: reads.
	"aplaporangantishift/index":                             ClassRead,
	"appenjualanobat-batch/datasales":                       ClassRead,
	"apt-lap-penjualanobat-batch/index-v3":                  ClassRead,
	"apt-lap-penjualanobat-batch/indexcount-v2":             ClassRead,
	"apt-lap-penjualanobat-batch/indexdetail-v2":            ClassRead,
	"apt-lap-returpenjualanobat-batch/index-retur-v2":       ClassRead,
	"apt-lap-returpenjualanobat-batch/index-returcount-v2":  ClassRead,
	"apt-lap-returpenjualanobat-batch/index-returdetail-v2": ClassRead,
	"apt-lap-stok-opname-batch/index":                       ClassRead,
	"apt-obat-batch/index":                                  ClassRead,
	"apt-obat-batch/view":                                   ClassRead,
	"data-supplier/list":                                    ClassRead,
	"hutang-obat/index":                                     ClassRead,
	"jurnal/akun-options":                                   ClassRead,
	"laporan-buku-besar/index":                              ClassRead,
	"jurnal/list":                                           ClassRead,
	"jurnal/list-count":                                     ClassRead,
	"jurnal/username-options":                               ClassRead,
	"jurnal/view":                                           ClassRead,
	"lap-obat-habis/list":                                   ClassRead,
	"laporan-transaksi-pembelian-obat-batch/detail":         ClassRead,
	"laporan-transaksi-pembelian-obat-batch/index-v2":       ClassRead,
	// Used by the proxy: writes. jurnal/get-kode sounds like a read but
	// reserves a voucher number.
	"jurnal/create":   ClassNeedsApproval,
	"jurnal/delete":   ClassNeedsApproval,
	"jurnal/get-kode": ClassNeedsApproval,
}

// reviewedUnused are endpoints the proxy doesn't use, whose class was checked
// by hand (rule 3). Add a harmless endpoint that rule 5 or 7 catches here
// once checked.
var reviewedUnused = map[string]string{
	// The profit and loss report (/apt-lap-laba-rugi-v2): its page only reads
	// it, with GET.
	"lap-laba-rugi-v2/get-laba-rugi": ClassRead,
}

// changeWords are parts of an action that suggest it changes data (rule 5).
// A match only ever asks for approval, so the list errs on the side of more.
var changeWords = []string{
	"create", "update", "delete", "hapus", "simpan", "batal", "bayar", "kode", "cetak", "import", "kirim",
	"save", "insert", "edit", "ubah", "tambah", "proses", "posting", "approve", "upload", "send", "toggle",
	"click", "generate", "reset", "restore", "sync", "login", "logout", "renew", "validate", "set-", "-set",
	"add", "remove", "lock", "close", "tutup", "buka", "void", "post", "bookmark",
	"terima", "tolak", "setuju", "konfirmasi", "verifikasi", "aktif", "pindah", "kunci", "selesai",
	"hitung", "rekap", "gabung", "salin", "duplikat", "retur", "mutasi", "koreksi", "sesuai", "opname",
	"merge", "copy", "move", "transfer", "accept", "reject", "confirm", "verify", "finish", "apply",
	"assign", "calculate", "adjust", "receive", "commit", "execute", "run", "start", "stop",
}

var readPrefixes = []string{"index", "list", "view", "detail", "data"}

// Classify classes an endpoint by the first rule that matches (see the Riset
// Vmedis PRD, "Classifying endpoints"). known reports whether the endpoint
// was found in a vmedis page or is used by the proxy; unknown endpoints need
// approval.
func Classify(endpoint string, known bool) (Classification, error) {
	// Rule 1.
	if !ValidEndpoint(endpoint) {
		return Classification{}, ErrInvalidEndpoint
	}
	name, action, _ := strings.Cut(endpoint, "/")

	// Rule 2: rule 3 can't change these.
	for _, special := range specialEndpoints {
		if special.matches(name, action) {
			return Classification{Class: ClassNeedsApproval, Reason: "rule 2: a general-purpose service, the audit log or a token renewal", Warning: special.warning}, nil
		}
	}

	// Rule 3.
	class, ok := reviewed[endpoint]
	if !ok {
		class, ok = reviewedUnused[endpoint]
	}
	if ok {
		return Classification{Class: class, Reason: "rule 3: reviewed by hand"}, nil
	}

	// Rule 4.
	if !known && !UsedByProxy(endpoint) {
		return Classification{Class: ClassNeedsApproval, Reason: "rule 4: not found in any vmedis page looked up so far, and not used by the proxy"}, nil
	}

	// Rule 5.
	for _, word := range changeWords {
		if strings.Contains(action, word) {
			return Classification{Class: ClassNeedsApproval, Reason: fmt.Sprintf("rule 5: the action contains %q, which suggests a change", strings.Trim(word, "-"))}, nil
		}
	}

	// Rule 6: the read word must be a whole part of the action: index-v2 and
	// list-count, not indexer or datapindah.
	for _, prefix := range readPrefixes {
		if action == prefix || strings.HasPrefix(action, prefix+"-") {
			return Classification{Class: ClassRead, Reason: fmt.Sprintf("rule 6: the action starts with %q", prefix)}, nil
		}
	}
	if action == "options" || strings.HasSuffix(action, "-options") {
		return Classification{Class: ClassRead, Reason: `rule 6: the action ends with "options"`}, nil
	}

	// Rule 7.
	return Classification{Class: ClassNeedsApproval, Reason: "rule 7: the name doesn't show it only reads"}, nil
}

// usedByProxy are the endpoints vmedisv2 calls (TestUsedByProxyMatchesTheClient
// keeps the list in step).
var usedByProxy = map[string]bool{}

func init() {
	for endpoint := range reviewed {
		usedByProxy[endpoint] = true
	}
}

// UsedByProxy reports whether the proxy calls endpoint itself.
func UsedByProxy(endpoint string) bool {
	return usedByProxy[endpoint]
}
