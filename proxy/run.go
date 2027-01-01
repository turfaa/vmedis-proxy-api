package proxy

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/debtpayment"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/explorer"
	"github.com/turfaa/vmedis-proxy-api/journal"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/procurement"
	"github.com/turfaa/vmedis-proxy-api/purchaseorder"
	"github.com/turfaa/vmedis-proxy-api/rejecteddrug"
	"github.com/turfaa/vmedis-proxy-api/sale"
	"github.com/turfaa/vmedis-proxy-api/shift"
	"github.com/turfaa/vmedis-proxy-api/stockopname"
	"github.com/turfaa/vmedis-proxy-api/supplier"
	"github.com/turfaa/vmedis-proxy-api/vmedis/v1/token"
)

// Config is the proxy server configuration.
type Config struct {
	DB          *gorm.DB
	RedisClient redis.UniversalClient
	AuthService *auth.Service

	AuthHandler          *auth.ApiHandler
	DrugHandler          *drug.ApiHandler
	SaleHandler          *sale.ApiHandler
	ProcurementHandler   *procurement.ApiHandler
	StockOpnameHandler   *stockopname.ApiHandler
	ShiftHandler         *shift.ApiHandler
	TokenHandler         *token.Handler
	RejectedDrugHandler  *rejecteddrug.ApiHandler
	SupplierHandler      *supplier.ApiHandler
	PurchaseOrderHandler *purchaseorder.ApiHandler
	JournalHandler       *journal.ApiHandler
	DebtPaymentHandler   *debtpayment.ApiHandler
	ExplorerHandler      *explorer.ApiHandler
}

// Run runs the proxy server.
func Run(config Config) {
	log.Println("Starting proxy server")

	// Debug mode prints plain-text lines (routes, warnings) among the JSON
	// logs. GIN_MODE still overrides it.
	if os.Getenv(gin.EnvGinMode) == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	apiServer := NewApiServer(
		config.DB,
		config.RedisClient,
		config.AuthService,
		config.AuthHandler,
		config.DrugHandler,
		config.SaleHandler,
		config.ProcurementHandler,
		config.StockOpnameHandler,
		config.ShiftHandler,
		config.TokenHandler,
		config.RejectedDrugHandler,
		config.SupplierHandler,
		config.PurchaseOrderHandler,
		config.JournalHandler,
		config.DebtPaymentHandler,
		config.ExplorerHandler,
	)

	engine := apiServer.GinEngine()

	httpServer := http.Server{
		Addr:    ":8080",
		Handler: telemetry.HTTPHandler(engine),
	}

	serverError := make(chan error, 1)
	go func() {
		serverError <- httpServer.ListenAndServe()
	}()

	log.Println("Proxy server started")

	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM, syscall.SIGINT, syscall.SIGINT)

	select {
	case err := <-serverError:
		log.Fatalf("Error starting proxy server: %s\n", err)

	case <-done:
		log.Println("Stopping proxy server")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := httpServer.Shutdown(ctx); err != nil {
			log.Fatalf("Error stopping proxy server: %s\n", err)
		}
	}

	log.Println("Proxy server stopped")
}
