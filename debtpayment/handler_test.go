package debtpayment

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	bifast "github.com/turfaa/ocbc-bifast-generator"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
)

func newTestRouter(t testing.TB, env *testEnv) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := NewApiHandler(env.service)

	r := gin.New()
	r.Use(apicontract.Middleware(t, "/api/v1/debt-payments"))
	r.GET("/debts", h.ListDebts)
	r.GET("/bank-accounts", h.ListBankAccounts)
	r.POST("/files", h.CreateFile)
	r.GET("/files/:id/download", h.DownloadFile)
	r.PUT("/suppliers/:vmedisId/bank-account", h.PutBankAccount)
	return r
}

func do(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

const createBody = `{"requestId":"r1","transfers":[{"supplierVmedisId":1,"invoices":[{"vmedisId":12,"outstanding":"400000.40"},{"vmedisId":11,"outstanding":"1000000"}],"amount":"1400001","remark":"FAK-A, FAK-B"}]}`

func TestHandlerCreateAndDownload(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")
	r := newTestRouter(t, env)

	w := do(r, http.MethodPost, "/files", createBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="OCBC_BIFAST_HUTANG_20261210_001.txt"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	id := w.Header().Get("X-File-Id")
	if id == "" || w.Body.Len() != bifast.LineLength+2 {
		t.Errorf("X-File-Id %q, %d bytes", id, w.Body.Len())
	}

	// A retry returns the same file with 200.
	if again := do(r, http.MethodPost, "/files", createBody); again.Code != http.StatusOK || again.Body.String() != w.Body.String() {
		t.Errorf("retry status %d", again.Code)
	}

	if dl := do(r, http.MethodGet, "/files/"+id+"/download", ""); dl.Code != http.StatusOK || dl.Body.String() != w.Body.String() {
		t.Errorf("download status %d", dl.Code)
	}
	if dl := do(r, http.MethodGet, "/files/999/download", ""); dl.Code != http.StatusNotFound {
		t.Errorf("missing file status %d", dl.Code)
	}
}

func TestHandlerErrorStatuses(t *testing.T) {
	env := newTestEnv(t)
	r := newTestRouter(t, env)

	// No saved account: 422 with the problems.
	w := do(r, http.MethodPost, "/files", createBody)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var body struct {
		Problems []Problem `json:"problems"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Problems) != 1 || body.Problems[0].Field != "bankAccount" {
		t.Errorf("body = %s", w.Body)
	}

	// A changed invoice: 409 with the invoices.
	conflict := strings.Replace(createBody, `"1000000"`, `"999"`, 1)
	if w := do(r, http.MethodPost, "/files", conflict); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "outstanding_changed") {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}

	if w := do(r, http.MethodPost, "/files", `{"transfers":[]}`); w.Code != http.StatusBadRequest {
		t.Errorf("missing request ID status %d", w.Code)
	}

	if w := do(r, http.MethodPut, "/suppliers/1/bank-account", `{"bankBIC":"XXXXIDJA","accountNumber":"1","accountName":"A"}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown bank status %d", w.Code)
	}

	env.debts.err = errors.New("timeout")
	if w := do(r, http.MethodGet, "/debts", ""); w.Code != http.StatusBadGateway {
		t.Errorf("vmedis down status %d", w.Code)
	}

	env.service.config.BankTransfer = bifast.Config{}
	if w := do(r, http.MethodPost, "/files", strings.Replace(createBody, "r1", "r2", 1)); w.Code != http.StatusServiceUnavailable {
		t.Errorf("not configured status %d", w.Code)
	}
}

func TestHandlerListBankAccounts(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")
	r := newTestRouter(t, env)

	w := do(r, http.MethodGet, "/bank-accounts", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["supplierVmedisId"] != float64(1) || got[0]["updatedByEmail"] != "admin@example.com" || got[0]["updatedAt"] == nil {
		t.Errorf("body = %s", w.Body)
	}
	account, _ := got[0]["bankAccount"].(map[string]any)
	if account["bankBIC"] != "CENAIDJA" || account["accountNumber"] != "1234567890" || account["bankName"] == "" {
		t.Errorf("bankAccount = %v", account)
	}
}
