package proxy

import (
	"net/http"
	"time"

	cache "github.com/chenyahui/gin-cache"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	gzip "github.com/turfaa/gin-gzip"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/debtpayment"
	"github.com/turfaa/vmedis-proxy-api/docs"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/explorer"
	"github.com/turfaa/vmedis-proxy-api/journal"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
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

// ApiServer is the proxy api server.
type ApiServer struct {
	db          *gorm.DB
	redisClient redis.UniversalClient
	authService *auth.Service

	authHandler          *auth.ApiHandler
	drugHandler          *drug.ApiHandler
	saleHandler          *sale.ApiHandler
	procurementHandler   *procurement.ApiHandler
	stockOpnameHandler   *stockopname.ApiHandler
	shiftHandler         *shift.ApiHandler
	tokenHandler         *token.Handler
	rejectedDrugHandler  *rejecteddrug.ApiHandler
	supplierHandler      *supplier.ApiHandler
	purchaseOrderHandler *purchaseorder.ApiHandler
	debtPaymentHandler   *debtpayment.ApiHandler
	journalHandler       *journal.ApiHandler
	explorerHandler      *explorer.ApiHandler
}

// GinEngine returns the gin engine of the proxy api server.
func (s *ApiServer) GinEngine() *gin.Engine {
	r := gin.New()

	// Registered before any middleware, so probes are not logged, compressed
	// or looked up as a user. Gin binds middleware at registration time.
	r.GET(HealthPath, handleHealth)

	r.Use(telemetry.GinMiddleware(), telemetry.GinRecovery())

	r.Use(gzip.Gzip(gzip.DefaultCompression))
	r.Use(cors.Default())
	r.Use(auth.GinMiddleware(s.authService))

	// Write the 404 body inside the middleware chain. Otherwise gin's serveError
	// writes it after the gzip middleware has already closed (and pooled) its
	// writer, failing with "flate: closed writer".
	r.NoRoute(func(c *gin.Context) {
		c.String(http.StatusNotFound, "404 page not found")
	})

	s.SetupRoute(&r.RouterGroup)
	return r
}

// HealthPath answers 200 while the process is serving. It is the
// Kubernetes readiness probe, so it checks no dependency: a database outage
// shows up through alerts, not by taking every pod out of the Service.
const HealthPath = "/health"

func handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// SetupRoute sets up the routes of the proxy api server.
func (s *ApiServer) SetupRoute(router *gin.RouterGroup) {
	store := gin2.NewRedisCacheAdapter(s.redisClient)

	router.GET("/docs", gin.WrapF(docs.RedocHandler))
	router.GET("/docs/openapi.yaml", gin.WrapF(docs.SpecHandler))

	v1 := router.Group("/api/v1")
	{
		sales := v1.Group("/sales")
		{
			sales.GET(
				"",
				s.saleHandler.GetSales,
			)

			sales.GET(
				"/drugs",
				s.saleHandler.GetSoldDrugs,
			)

			sales.GET(
				"/statistics/sensors",
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetSalesStatisticsSensors,
			)

			sales.GET(
				"/statistics",
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetSalesStatistics,
			)

			// Net sales per day, for the sales targets in apotek-hris. Never
			// cached: a salary bonus is paid from it.
			sales.GET(
				"/net-daily",
				auth.AllowedRoles(auth.RoleAdmin),
				s.saleHandler.GetNetDaily,
			)

			// Sale lines and accounts, for the ED sales bonus in apotek-hris.
			// Never cached: a line sold a minute ago must be searchable.
			saleLines := sales.Group("", auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff))
			{
				saleLines.GET("/units", s.saleHandler.SearchSaleLines)
				saleLines.GET("/units/lookup", s.saleHandler.LookupSaleLines)
				saleLines.GET("/accounts", s.saleHandler.GetSalesAccounts)

				// On-demand dump of the sales of some dates (today by
				// default), so staff don't wait for the scheduled dump to
				// find a sale just made. DELETE stops it.
				saleLines.GET("/dump", s.saleHandler.GetSalesDump)
				saleLines.POST("/dump", s.saleHandler.DumpSales)
				saleLines.DELETE("/dump", s.saleHandler.StopSalesDump)
			}

			// On-demand dump of the sale returns of some dates, for the
			// Retur Penjualan page. Returns carry patient names: admins only.
			saleReturns := sales.Group("/returns", auth.AllowedRoles(auth.RoleAdmin))
			{
				saleReturns.GET("/dump", s.saleHandler.GetSaleReturnsDump)
				saleReturns.POST("/dump", s.saleHandler.DumpSaleReturns)
				saleReturns.DELETE("/dump", s.saleHandler.StopSaleReturnsDump)
			}
		}

		procurementsHandlers := v1.Group("/procurements")
		{
			procurementsHandlers.GET(
				"/recommendations",
				s.procurementHandler.GetRecommendations,
			)

			procurementsHandlers.POST(
				"/recommendations/dump",
				s.procurementHandler.DumpRecommendations,
			)

			procurementsHandlers.GET(
				"/invoice-calculators",
				s.procurementHandler.GetInvoiceCalculators,
			)

			// On-demand dump of the procurements of some dates. DELETE
			// stops it.
			procurementsHandlers.GET(
				"/dump",
				s.procurementHandler.GetProcurementsDump,
			)

			procurementsHandlers.POST(
				"/dump",
				s.procurementHandler.DumpProcurements,
			)

			procurementsHandlers.DELETE(
				"/dump",
				s.procurementHandler.StopProcurementsDump,
			)

			procurementsHandlers.GET(
				"/recommendations/status",
				s.procurementHandler.GetRecommendationStatus,
			)

			// Purchase orders (surat pesanan) are never cached: they are
			// writes, one-off downloads, or lists that must show a new
			// purchase order immediately.
			purchaseOrders := procurementsHandlers.Group(
				"/purchase-orders",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
			)
			{
				purchaseOrders.GET("/options", s.purchaseOrderHandler.GetOptions)
				purchaseOrders.GET("/creators", s.purchaseOrderHandler.ListCreators)
				purchaseOrders.GET("/item-details", s.purchaseOrderHandler.GetItemDetails)
				purchaseOrders.POST("/item-details/refresh", s.purchaseOrderHandler.RefreshItemDetails)
				purchaseOrders.GET("", s.purchaseOrderHandler.List)
				purchaseOrders.POST("", s.purchaseOrderHandler.Create)
				purchaseOrders.GET("/:id", s.purchaseOrderHandler.Get)
				purchaseOrders.GET("/:id/pdf", s.purchaseOrderHandler.GetPDF)
				purchaseOrders.POST("/:id/cancel", s.purchaseOrderHandler.Cancel)
			}
		}

		// Debt payments (pembayaran hutang) are never cached: the debts must
		// be what vmedis has now, and the files must show at once.
		debtPayments := v1.Group(
			"/debt-payments",
			auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
		)
		{
			debtPayments.GET("/debts", s.debtPaymentHandler.ListDebts)
			debtPayments.GET("/bank-participants", s.debtPaymentHandler.GetBankParticipants)
			debtPayments.GET("/bank-accounts", s.debtPaymentHandler.ListBankAccounts)
			debtPayments.GET("/suppliers/:vmedisId/bank-account", s.debtPaymentHandler.GetBankAccount)
			debtPayments.PUT("/suppliers/:vmedisId/bank-account", s.debtPaymentHandler.PutBankAccount)
			debtPayments.GET("/payees", s.debtPaymentHandler.ListPayees)
			debtPayments.POST("/payees", s.debtPaymentHandler.CreatePayee)
			debtPayments.PUT("/payees/:id", s.debtPaymentHandler.UpdatePayee)
			debtPayments.DELETE("/payees/:id", s.debtPaymentHandler.DeletePayee)
			debtPayments.GET("/payees/:id/changes", s.debtPaymentHandler.GetPayeeChanges)
			debtPayments.POST("/preview", s.debtPaymentHandler.Preview)
			debtPayments.GET("/files", s.debtPaymentHandler.ListFiles)
			debtPayments.POST("/files", s.debtPaymentHandler.CreateFile)
			debtPayments.GET("/files/creators", s.debtPaymentHandler.ListCreators)
			debtPayments.GET("/files/:id", s.debtPaymentHandler.GetFile)
			debtPayments.GET("/files/:id/download", s.debtPaymentHandler.DownloadFile)
		}

		drugs := v1.Group("/drugs")
		{
			drugs.GET(
				"",
				cacheByRequestURI(store, time.Minute),
				s.drugHandler.GetDrugs,
			)

			drugs.GET(
				"/to-stock-opname",
				s.drugHandler.GetDrugsToStockOpname,
			)

			drugs.POST(
				"/dump",
				s.drugHandler.DumpDrugs,
			)
		}

		stockOpnames := v1.Group("/stock-opnames")
		{
			stockOpnames.GET(
				"",
				s.stockOpnameHandler.GetStockOpnames,
			)

			stockOpnames.GET(
				"/compacted",
				s.stockOpnameHandler.GetCompactedStockOpnames,
			)

			stockOpnames.GET(
				"/summaries",
				s.stockOpnameHandler.GetStockOpnameSummaries,
			)

			stockOpnames.POST(
				"/dump",
				s.stockOpnameHandler.DumpTodayStockOpnames,
			)
		}

		suppliers := v1.Group("/suppliers")
		{
			suppliers.GET(
				"",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.supplierHandler.GetSuppliers,
			)

			suppliers.POST(
				"/dump",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.supplierHandler.DumpSuppliers,
			)

			suppliers.GET(
				"/dump/status",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.supplierHandler.GetDumpStatus,
			)
		}

		// Journal entries (jurnal keuangan) in vmedis, e.g. salaries HRIS
		// posts. Never cached: creates are writes, and a lookup must see an
		// entry created a moment ago.
		journalEntries := v1.Group(
			"/vmedis/journal-entries",
			auth.AllowedRoles(auth.RoleAdmin),
		)
		{
			journalEntries.GET("", s.journalHandler.Find)
			journalEntries.GET("/:id", s.journalHandler.Get)
			journalEntries.POST("", s.journalHandler.Create)
		}

		// One account's journal entries, e.g. the employee receivables HRIS
		// deducts from salaries. Never cached: balances are summed from it.
		v1.GET(
			"/vmedis/ledger-entries",
			auth.AllowedRoles(auth.RoleAdmin),
			s.journalHandler.Ledger,
		)

		// Riset Vmedis: look up vmedis' v2 pages and call their endpoints,
		// for apotek-mcp's research tools. Admin only and never cached: the
		// answers are live and may hold any data.
		explorer := v1.Group(
			"/vmedis/explorer",
			auth.AllowedRoles(auth.RoleAdmin),
		)
		{
			explorer.GET("/pages", s.explorerHandler.Pages)
			explorer.GET("/page", s.explorerHandler.Page)
			explorer.GET("/endpoint", s.explorerHandler.Endpoint)
			explorer.POST("/read", s.explorerHandler.Read)
			explorer.POST("/approved-calls", s.explorerHandler.ApprovedCall)
		}

		users := v1.Group("/users")
		{
			users.POST(
				"/login",
				s.authHandler.Login,
			)
		}

		authGroup := v1.Group("/auth")
		{
			authGroup.POST(
				"/login",
				s.authHandler.Login,
			)
		}
	}

	// v2 is the new api version where:
	// 	- Response is already generated on the server side.
	// 	- Authentication might affect the response.
	v2 := router.Group("/api/v2")
	{
		drugs := v2.Group("/drugs")
		{
			drugs.GET(
				"",
				cache.Cache(store, time.Minute, cache.WithCacheStrategyByRequest(func(c *gin.Context) (bool, cache.Strategy) {
					return true, cache.Strategy{
						CacheKey:   c.Request.RequestURI + "$$" + string(auth.FromGinContext(c).Role),
						CacheStore: store.WithContext(c.Request.Context()),
					}
				})),
				s.drugHandler.GetDrugsV2,
			)
		}

		sales := v2.Group("/sales")
		{
			sales.GET(
				"/drugs/:drug_code/last",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetLastDrugSales,
			)

			// The invoice number is a catch-all, so numbers with a slash
			// (common in supplier invoices) still route.
			sales.GET(
				"/invoices",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetInvoices,
			)

			sales.GET(
				"/invoices/*invoice_number",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetInvoice,
			)

			sales.GET(
				"/returns",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetReturns,
			)

			sales.GET(
				"/returns/:id",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.saleHandler.GetReturn,
			)
		}

		procurements := v2.Group("/procurements")
		{
			procurements.GET(
				"/drugs/:drug_code/last",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				cacheByRequestURI(store, time.Minute),
				s.procurementHandler.GetLastDrugProcurements,
			)

			procurements.GET(
				"/suppliers/recap",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				cacheByRequestURI(store, time.Minute),
				s.procurementHandler.GetSupplierProcurementRecaps,
			)

			procurements.GET(
				"/invoices",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.procurementHandler.GetInvoices,
			)

			procurements.GET(
				"/invoices/*invoice_number",
				auth.AllowedRoles(auth.RoleAdmin),
				cacheByRequestURI(store, time.Minute),
				s.procurementHandler.GetInvoice,
			)
		}

		shifts := v2.Group("/shifts")
		{
			shifts.GET(
				"",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.shiftHandler.GetShifts,
			)

			shifts.POST(
				"/dump",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.shiftHandler.DumpShiftsFromVmedisToDB,
			)

			shifts.GET(
				"/dump/status",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.shiftHandler.GetShiftDumpStatus,
			)

			shifts.GET(
				"/:vmedis_id",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.shiftHandler.GetShiftByVmedisID,
			)

			shifts.GET(
				"/:vmedis_id/show",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.shiftHandler.ShowShift,
			)
		}

		rejectedDrugs := v2.Group("/rejected-drugs")
		{
			rejectedDrugs.GET(
				"",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.GetRejectedDrugs,
			)

			rejectedDrugs.POST(
				"",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.CreateRejectedDrug,
			)

			rejectedDrugs.GET(
				"/resolutions",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.GetResolutions,
			)

			rejectedDrugs.GET(
				"/form",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.GetCreateRejectedDrugForm,
			)

			rejectedDrugs.GET(
				"/:id",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.GetRejectedDrug,
			)

			rejectedDrugs.GET(
				"/:id/form",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.GetUpdateRejectedDrugForm,
			)

			rejectedDrugs.PATCH(
				"/:id",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.UpdateRejectedDrug,
			)

			rejectedDrugs.DELETE(
				"/:id",
				auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
				s.rejectedDrugHandler.DeleteRejectedDrug,
			)
		}

		vm := v2.Group("/vmedis")
		{
			tokens := vm.Group("/tokens")
			{
				tokens.GET(
					"",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.GetTokens,
				)

				tokens.POST(
					"",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.InsertToken,
				)

				tokens.POST(
					"/refresh",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.RefreshTokens,
				)

				tokens.GET(
					"/refresh/status",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.GetRefreshStatus,
				)

				tokens.DELETE(
					"/expired",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.DeleteExpiredTokens,
				)

				tokens.DELETE(
					"/:id",
					auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff),
					s.tokenHandler.DeleteToken,
				)
			}
		}
	}
}

// NewApiServer creates a new api server.
func NewApiServer(
	db *gorm.DB,
	redisClient redis.UniversalClient,
	authService *auth.Service,

	authHandler *auth.ApiHandler,
	drugHandler *drug.ApiHandler,
	saleHandler *sale.ApiHandler,
	procurementHandler *procurement.ApiHandler,
	stockOpnameHandler *stockopname.ApiHandler,
	shiftHandler *shift.ApiHandler,
	tokenHandler *token.Handler,
	rejectedDrugHandler *rejecteddrug.ApiHandler,
	supplierHandler *supplier.ApiHandler,
	purchaseOrderHandler *purchaseorder.ApiHandler,
	journalHandler *journal.ApiHandler,
	debtPaymentHandler *debtpayment.ApiHandler,
	explorerHandler *explorer.ApiHandler,
) *ApiServer {
	return &ApiServer{
		db:          db,
		redisClient: redisClient,
		authService: authService,

		authHandler:          authHandler,
		drugHandler:          drugHandler,
		saleHandler:          saleHandler,
		procurementHandler:   procurementHandler,
		stockOpnameHandler:   stockOpnameHandler,
		shiftHandler:         shiftHandler,
		tokenHandler:         tokenHandler,
		rejectedDrugHandler:  rejectedDrugHandler,
		supplierHandler:      supplierHandler,
		purchaseOrderHandler: purchaseOrderHandler,
		journalHandler:       journalHandler,
		debtPaymentHandler:   debtPaymentHandler,
		explorerHandler:      explorerHandler,
	}
}

// cacheByRequestURI caches responses by request URI, like
// cache.CacheByRequestURI, with each request's Redis calls made with its
// context, so they are part of its trace.
func cacheByRequestURI(store *gin2.RedisCacheAdapter, expire time.Duration) gin.HandlerFunc {
	return cache.Cache(store, expire, cache.WithCacheStrategyByRequest(func(c *gin.Context) (bool, cache.Strategy) {
		return true, cache.Strategy{
			CacheKey:   c.Request.RequestURI,
			CacheStore: store.WithContext(c.Request.Context()),
		}
	}))
}
