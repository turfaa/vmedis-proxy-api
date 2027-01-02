package cmd

import (
	"context"
	"crypto/tls"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"log"
	"net"
	"net/smtp"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/viper"
	bifast "github.com/turfaa/ocbc-bifast-generator"
	"golang.org/x/time/rate"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/debtpayment"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/explorer"
	"github.com/turfaa/vmedis-proxy-api/journal"
	"github.com/turfaa/vmedis-proxy-api/pkg2/email2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/procurement"
	"github.com/turfaa/vmedis-proxy-api/purchaseorder"
	"github.com/turfaa/vmedis-proxy-api/rejecteddrug"
	"github.com/turfaa/vmedis-proxy-api/sale"
	"github.com/turfaa/vmedis-proxy-api/shift"
	"github.com/turfaa/vmedis-proxy-api/stockopname"
	"github.com/turfaa/vmedis-proxy-api/supplier"
	vmedisv1 "github.com/turfaa/vmedis-proxy-api/vmedis/v1"
	token2 "github.com/turfaa/vmedis-proxy-api/vmedis/v1/token"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

var (
	db                 atomic.Pointer[gorm.DB]
	vmedisClient       atomic.Pointer[vmedisv1.Client]
	vmedisV2Client     atomic.Pointer[vmedisv2.Client]
	redisClient        atomic.Pointer[redis.UniversalClient]
	drugRefreshQueue   atomic.Pointer[drug.Queue]
	tokenProvider      atomic.Pointer[token2.Provider]
	vmedisRateLimiter  atomic.Pointer[rate.Limiter]
	tokenRefresher     atomic.Pointer[token2.Refresher]
	drugService        atomic.Pointer[drug.Service]
	drugDatabase       atomic.Pointer[drug.Database]
	procurementService atomic.Pointer[procurement.Service]
	saleService        atomic.Pointer[sale.Service]
	emailer            atomic.Pointer[email2.Emailer]
	stockOpnameService atomic.Pointer[stockopname.Service]
	drugHandler        atomic.Pointer[drug.ApiHandler]
	saleHandler        atomic.Pointer[sale.ApiHandler]
	procurementHandler atomic.Pointer[procurement.ApiHandler]
	stockOpnameHandler atomic.Pointer[stockopname.ApiHandler]
	authService        atomic.Pointer[auth.Service]
	authHandler        atomic.Pointer[auth.ApiHandler]
	shiftService       atomic.Pointer[shift.Service]
	shiftHandler       atomic.Pointer[shift.ApiHandler]
	tokenService       atomic.Pointer[token2.Service]
	tokenHandler       atomic.Pointer[token2.Handler]

	rejectedDrugService atomic.Pointer[rejecteddrug.Service]
	rejectedDrugHandler atomic.Pointer[rejecteddrug.ApiHandler]

	supplierService atomic.Pointer[supplier.Service]
	supplierHandler atomic.Pointer[supplier.ApiHandler]

	purchaseOrderService atomic.Pointer[purchaseorder.Service]
	purchaseOrderHandler atomic.Pointer[purchaseorder.ApiHandler]
	debtPaymentService   atomic.Pointer[debtpayment.Service]
	debtPaymentHandler   atomic.Pointer[debtpayment.ApiHandler]

	journalService atomic.Pointer[journal.Service]
	journalHandler atomic.Pointer[journal.ApiHandler]

	explorerHandler atomic.Pointer[explorer.ApiHandler]
)

func getDatabase() *gorm.DB {
	if val := db.Load(); val != nil {
		return val
	}

	var (
		newDB *gorm.DB
		err   error
	)

	if viper.GetString("postgres_dsn") == "" {
		newDB, err = database.SqliteDB(viper.GetString("sqlite_path"))
	} else {
		newDB, err = database.PostgresDB(viper.GetString("postgres_dsn"))
	}

	if err != nil {
		log.Fatalf("Error opening database: %s", err)
	}

	// Query arguments hold patient, sales and salary data: keep them out of
	// spans.
	if err := newDB.Use(database.Tracing{}); err != nil {
		log.Fatalf("Error instrumenting database: %s", err)
	}

	if !db.CompareAndSwap(nil, newDB) {
		return db.Load()
	}

	return newDB
}

func getVmedisClient() *vmedisv1.Client {
	if val := vmedisClient.Load(); val != nil {
		return val
	}

	newClient := vmedisv1.New(
		viper.GetString("base_url"),
		viper.GetInt("concurrency"),
		getVmedisRateLimiter(),
		getTokenProvider(),
	)

	if !vmedisClient.CompareAndSwap(nil, newClient) {
		return vmedisClient.Load()
	}

	return newClient
}

func getVmedisV2Client() *vmedisv2.Client {
	if val := vmedisV2Client.Load(); val != nil {
		return val
	}

	newClient := vmedisv2.New(
		vmedisv2.NewGatewayClient(
			viper.GetString("vmedis_v2.gateway_url"),
			vmedisv2.NewCrypt(viper.GetString("vmedis_v2.crypt_key")),
		),
		viper.GetString("vmedis_v2.app_id"),
		viper.GetString("vmedis_v2.reg"),
	).WithUserID(viper.GetInt("vmedis_v2.uid"))

	if !vmedisV2Client.CompareAndSwap(nil, newClient) {
		return vmedisV2Client.Load()
	}

	return newClient
}

func getRedisClient() redis.UniversalClient {
	if val := redisClient.Load(); val != nil {
		return *val
	}

	options := &redis.UniversalOptions{
		Addrs:    []string{viper.GetString("redis_address")},
		Password: viper.GetString("redis_password"),
		DB:       viper.GetInt("redis_db"),
	}

	if viper.GetBool("redis_sentinel_mode") {
		options.MasterName = viper.GetString("redis_sentinel_master_name")
	}

	newClient := redis.NewUniversalClient(options)

	// Commands outside a request or job, and connection dials (go-redis dials
	// in the background), are not traced: each would be a trace of its own.
	if err := redisotel.InstrumentTracing(newClient,
		redisotel.WithDBStatement(false),
		redisotel.WithTracerProvider(telemetry.ChildOnly(nil)),
	); err != nil {
		log.Fatalf("Error instrumenting Redis tracing: %s", err)
	}
	// Each command's name and key, never its values (see RedisStatementHook):
	// WithDBStatement(true) would record cached responses in full.
	newClient.AddHook(telemetry.RedisStatementHook{})
	if err := redisotel.InstrumentMetrics(newClient); err != nil {
		log.Fatalf("Error instrumenting Redis metrics: %s", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := newClient.Ping(ctx).Result(); err != nil {
		log.Fatalf("Error pinging Redis: %s", err)
	}

	if !redisClient.CompareAndSwap(nil, &newClient) {
		return *redisClient.Load()
	}

	return newClient
}

func getDrugRefreshQueue() *drug.Queue {
	if val := drugRefreshQueue.Load(); val != nil {
		return val
	}

	newQueue := drug.NewQueue(getDatabase(), drug.NewCache(getRedisClient()))

	if !drugRefreshQueue.CompareAndSwap(nil, newQueue) {
		return drugRefreshQueue.Load()
	}

	return newQueue
}

func getTokenProvider() *token2.Provider {
	if val := tokenProvider.Load(); val != nil {
		return val
	}

	// The v1 client opens v1 pages, so it can only use v1 tokens.
	newProvider, err := token2.NewProvider(getDatabase(), models.TokenVersionV1, viper.GetDuration("refresh_interval"))
	if err != nil {
		log.Fatalf("Error creating token provider: %s", err)
	}

	if !tokenProvider.CompareAndSwap(nil, newProvider) {
		return tokenProvider.Load()
	}

	return newProvider
}

func getTokenRefresher() *token2.Refresher {
	if val := tokenRefresher.Load(); val != nil {
		return val
	}

	newRefresher := token2.NewRefresher(getDatabase(), getVmedisClient())

	if !tokenRefresher.CompareAndSwap(nil, newRefresher) {
		return tokenRefresher.Load()
	}

	return newRefresher
}

func getVmedisRateLimiter() *rate.Limiter {
	if val := vmedisRateLimiter.Load(); val != nil {
		return val
	}

	newLimiter := rate.NewLimiter(rate.Limit(viper.GetFloat64("rate_limit")), 1)
	if !vmedisRateLimiter.CompareAndSwap(nil, newLimiter) {
		return vmedisRateLimiter.Load()
	}

	return newLimiter
}

func getDrugService() *drug.Service {
	if val := drugService.Load(); val != nil {
		return val
	}

	newService := drug.NewService(
		getRedisClient(),
		getDatabase(),
		getVmedisV2Client(),
	)

	if !drugService.CompareAndSwap(nil, newService) {
		return drugService.Load()
	}

	return newService
}

func getDrugDatabase() *drug.Database {
	if val := drugDatabase.Load(); val != nil {
		return val
	}

	newDatabase := drug.NewDatabase(getDatabase())

	if !drugDatabase.CompareAndSwap(nil, newDatabase) {
		return drugDatabase.Load()
	}

	return newDatabase
}

func getProcurementService() *procurement.Service {
	if val := procurementService.Load(); val != nil {
		return val
	}

	newService := procurement.NewService(
		getDatabase(),
		getRedisClient(),
		getVmedisV2Client(),
		getDrugRefreshQueue(),
		getDrugDatabase(),
	).WithLastDumps(getDumpStatusStore())

	if !procurementService.CompareAndSwap(nil, newService) {
		return procurementService.Load()
	}

	return newService
}

func getSaleService() *sale.Service {
	if val := saleService.Load(); val != nil {
		return val
	}

	newService := sale.NewService(
		getDatabase(),
		getVmedisV2Client(),
		getDrugService(),
		getDrugRefreshQueue(),
	).WithLastDumps(getDumpStatusStore()).WithSaleReturnsSince(getSaleReturnsSince())

	if !saleService.CompareAndSwap(nil, newService) {
		return saleService.Load()
	}

	return newService
}

func getEmailer() *email2.Emailer {
	if val := emailer.Load(); val != nil {
		return val
	}

	smtpAddress := viper.GetString("email.smtp_address")
	smtpHost, _, err := net.SplitHostPort(smtpAddress)
	if err != nil {
		log.Fatalf("Error parsing SMTP address '%s': %s", smtpAddress, err)
	}

	newPool := email2.NewEmailer(
		smtpAddress,
		smtp.PlainAuth(
			"",
			viper.GetString("email.smtp_username"),
			viper.GetString("email.smtp_password"),
			smtpHost,
		),
		&tls.Config{ServerName: smtpHost, InsecureSkipVerify: true},
	)

	if !emailer.CompareAndSwap(nil, newPool) {
		return emailer.Load()
	}

	return newPool
}

func getStockOpnameService() *stockopname.Service {
	if val := stockOpnameService.Load(); val != nil {
		return val
	}

	newService := stockopname.NewService(
		getDatabase(),
		getVmedisV2Client(),
		getDrugRefreshQueue(),
	)

	if !stockOpnameService.CompareAndSwap(nil, newService) {
		return stockOpnameService.Load()
	}

	return newService
}

func getDrugHandler(stockOpnameLookupStartDate time.Time) *drug.ApiHandler {
	if val := drugHandler.Load(); val != nil {
		return val
	}

	newHandler := drug.NewApiHandler(
		drug.ApiHandlerConfig{
			Service:                    getDrugService(),
			StockOpnameLookupStartDate: stockOpnameLookupStartDate.Local(),
		},
	)

	if !drugHandler.CompareAndSwap(nil, newHandler) {
		return drugHandler.Load()
	}

	return newHandler
}

func getSaleHandler() *sale.ApiHandler {
	if val := saleHandler.Load(); val != nil {
		return val
	}

	newHandler := sale.NewApiHandler(getSaleService()).WithLastDumps(getDumpStatusStore())

	if !saleHandler.CompareAndSwap(nil, newHandler) {
		return saleHandler.Load()
	}

	return newHandler
}

func getProcurementHandler() *procurement.ApiHandler {
	if val := procurementHandler.Load(); val != nil {
		return val
	}

	newHandler := procurement.NewApiHandler(getProcurementService()).WithLastDumps(getDumpStatusStore())

	if !procurementHandler.CompareAndSwap(nil, newHandler) {
		return procurementHandler.Load()
	}

	return newHandler
}

func getStockOpnameHandler() *stockopname.ApiHandler {
	if val := stockOpnameHandler.Load(); val != nil {
		return val
	}

	newHandler := stockopname.NewApiHandler(getStockOpnameService())

	if !stockOpnameHandler.CompareAndSwap(nil, newHandler) {
		return stockOpnameHandler.Load()
	}

	return newHandler
}

func getAuthService() *auth.Service {
	if val := authService.Load(); val != nil {
		return val
	}

	newService := auth.NewService(getRedisClient(), getDatabase())

	if !authService.CompareAndSwap(nil, newService) {
		return authService.Load()
	}

	return newService
}

func getAuthHandler() *auth.ApiHandler {
	if val := authHandler.Load(); val != nil {
		return val
	}

	newHandler := auth.NewApiHandler(getAuthService())

	if !authHandler.CompareAndSwap(nil, newHandler) {
		return authHandler.Load()
	}

	return newHandler
}

func getShiftService() *shift.Service {
	if val := shiftService.Load(); val != nil {
		return val
	}

	newService := shift.NewService(getDatabase(), getRedisClient(), getVmedisV2Client())

	if !shiftService.CompareAndSwap(nil, newService) {
		return shiftService.Load()
	}

	return newService
}

func getShiftHandler() *shift.ApiHandler {
	if val := shiftHandler.Load(); val != nil {
		return val
	}

	newHandler := shift.NewApiHandler(getShiftService())

	if !shiftHandler.CompareAndSwap(nil, newHandler) {
		return shiftHandler.Load()
	}

	return newHandler
}

func getTokenService() *token2.Service {
	if val := tokenService.Load(); val != nil {
		return val
	}

	newService := token2.NewService(getDatabase(), getRedisClient(), getTokenRefresher())

	if !tokenService.CompareAndSwap(nil, newService) {
		return tokenService.Load()
	}

	return newService
}

func getTokenHandler() *token2.Handler {
	if val := tokenHandler.Load(); val != nil {
		return val
	}

	newHandler := token2.NewHandler(getTokenService())

	if !tokenHandler.CompareAndSwap(nil, newHandler) {
		return tokenHandler.Load()
	}

	return newHandler
}

func getRejectedDrugService() *rejecteddrug.Service {
	if val := rejectedDrugService.Load(); val != nil {
		return val
	}

	newService := rejecteddrug.NewService(getDatabase())

	if !rejectedDrugService.CompareAndSwap(nil, newService) {
		return rejectedDrugService.Load()
	}

	return newService
}

func getRejectedDrugHandler() *rejecteddrug.ApiHandler {
	if val := rejectedDrugHandler.Load(); val != nil {
		return val
	}

	newHandler := rejecteddrug.NewApiHandler(getRejectedDrugService())

	if !rejectedDrugHandler.CompareAndSwap(nil, newHandler) {
		return rejectedDrugHandler.Load()
	}

	return newHandler
}

func getSupplierService() *supplier.Service {
	if val := supplierService.Load(); val != nil {
		return val
	}

	newService := supplier.NewService(getDatabase(), getRedisClient(), getVmedisV2Client())

	if !supplierService.CompareAndSwap(nil, newService) {
		return supplierService.Load()
	}

	return newService
}

func getSupplierHandler() *supplier.ApiHandler {
	if val := supplierHandler.Load(); val != nil {
		return val
	}

	newHandler := supplier.NewApiHandler(getSupplierService())

	if !supplierHandler.CompareAndSwap(nil, newHandler) {
		return supplierHandler.Load()
	}

	return newHandler
}

func getPurchaseOrderConfig() purchaseorder.Config {
	return purchaseorder.Config{
		PharmacyName:            viper.GetString("pharmacy_name"),
		PharmacyLicenseNumber:   viper.GetString("pharmacy_license_number"),
		PharmacyAddress:         viper.GetString("pharmacy_address"),
		PharmacyEmail:           viper.GetString("pharmacy_email"),
		PharmacyPhone:           viper.GetString("pharmacy_phone"),
		PharmacyCity:            viper.GetString("pharmacy_city"),
		PharmacistName:          viper.GetString("pharmacist_name"),
		PharmacistLicenseNumber: viper.GetString("pharmacist_license_number"),
		VmedisBaseURL:           viper.GetString("base_url"),
	}
}

func getPurchaseOrderService() *purchaseorder.Service {
	if val := purchaseOrderService.Load(); val != nil {
		return val
	}

	config := getPurchaseOrderConfig()
	if err := config.Validate(); err != nil {
		log.Fatalf("Error configuring purchase orders: %s", err)
	}

	if !config.Enabled() {
		log.Println("Purchase orders are not configured, their endpoints respond with 503")
	}

	newService := purchaseorder.NewService(getDatabase(), config, getDrugService())

	if !purchaseOrderService.CompareAndSwap(nil, newService) {
		return purchaseOrderService.Load()
	}

	return newService
}

func getPurchaseOrderHandler() *purchaseorder.ApiHandler {
	if val := purchaseOrderHandler.Load(); val != nil {
		return val
	}

	newHandler := purchaseorder.NewApiHandler(getPurchaseOrderService())

	if !purchaseOrderHandler.CompareAndSwap(nil, newHandler) {
		return purchaseOrderHandler.Load()
	}

	return newHandler
}

func getDebtPaymentConfig() debtpayment.Config {
	return debtpayment.Config{
		BankTransfer: bifast.Config{
			OrgID:             viper.GetString("debt_payment.bank_transfer.org_id"),
			DebitAccountNo:    viper.GetString("debt_payment.bank_transfer.debit_account_no"),
			SenderName:        viper.GetString("debt_payment.bank_transfer.sender_name"),
			PurposeCode:       viper.GetString("debt_payment.bank_transfer.purpose_code"),
			NotifySenderEmail: viper.GetString("debt_payment.bank_transfer.notify_sender_email"),
		},
		RemarkMaxLen: viper.GetInt("debt_payment.remark_max_len"),
	}
}

func getDebtPaymentService() *debtpayment.Service {
	if val := debtPaymentService.Load(); val != nil {
		return val
	}

	config := getDebtPaymentConfig()
	if err := config.Validate(); err != nil {
		log.Fatalf("Error configuring debt payments: %s", err)
	}

	if !config.BankTransfer.Configured() {
		log.Println("Debt payment OCBC settings are not configured, creating files responds with 503")
	}

	newService := debtpayment.NewService(debtpayment.NewDatabase(getDatabase()), config, getVmedisV2Client())

	if !debtPaymentService.CompareAndSwap(nil, newService) {
		return debtPaymentService.Load()
	}

	return newService
}

func getDebtPaymentHandler() *debtpayment.ApiHandler {
	if val := debtPaymentHandler.Load(); val != nil {
		return val
	}

	newHandler := debtpayment.NewApiHandler(getDebtPaymentService())

	if !debtPaymentHandler.CompareAndSwap(nil, newHandler) {
		return debtPaymentHandler.Load()
	}

	return newHandler
}

func getJournalService() *journal.Service {
	if val := journalService.Load(); val != nil {
		return val
	}

	if viper.GetInt("vmedis_v2.uid") == 0 {
		log.Println("vmedis_v2.uid is not configured, creating journal entries fails")
	}

	newService := journal.NewService(
		journal.NewDatabase(getDatabase()),
		journal.NewRedisDatabase(getRedisClient()),
		getVmedisV2Client(),
		getVmedisRateLimiter(),
	)

	if !journalService.CompareAndSwap(nil, newService) {
		return journalService.Load()
	}

	return newService
}

func getJournalHandler() *journal.ApiHandler {
	if val := journalHandler.Load(); val != nil {
		return val
	}

	newHandler := journal.NewApiHandler(getJournalService())

	if !journalHandler.CompareAndSwap(nil, newHandler) {
		return journalHandler.Load()
	}

	return newHandler
}

// getSaleReturnsSince is the first date whose sale returns are in the DB
// (config sale_returns.since, YYYY-MM-DD; sale.DefaultSaleReturnsSince when
// not set). Return figures of a range starting earlier are unknown.
func getSaleReturnsSince() time.Time {
	value := viper.GetString("sale_returns.since")
	if value == "" {
		return sale.DefaultSaleReturnsSince
	}

	since, err := time.ParseInLocation(time.DateOnly, value, time.Local)
	if err != nil {
		log.Fatalf("invalid sale_returns.since %q: %s", value, err)
	}

	return since
}

// getSalesDayFinalAfter is the time of day from which a run of sales finalize
// can finalize its own day (config sales.day_final_after, HH:MM;
// sale.DefaultDayFinalAfter when not set).
func getSalesDayFinalAfter() time.Duration {
	value := viper.GetString("sales.day_final_after")
	if value == "" {
		return sale.DefaultDayFinalAfter
	}

	at, err := time.Parse("15:04", value)
	if err != nil {
		log.Fatalf("invalid sales.day_final_after %q: %s", value, err)
	}

	return time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute
}

func getDumpStatusStore() *dumpstatus.Store {
	return dumpstatus.NewStore(getRedisClient())
}

// markDumpSuccess records that a dump succeeded now. A failure is only
// logged: the data was dumped, only its freshness is unknown.
func markDumpSuccess(ctx context.Context, dump dumpstatus.Dump) {
	if err := getDumpStatusStore().MarkSuccess(ctx, dump, time.Now()); err != nil {
		telemetry.Printf(ctx, "Failed to record the %s dump success: %s", dump, err)
	}
}

func getExplorerHandler() *explorer.ApiHandler {
	if val := explorerHandler.Load(); val != nil {
		return val
	}

	v2 := getVmedisV2Client()
	newHandler := explorer.NewApiHandler(explorer.NewService(
		explorer.NewLookup(explorer.ReportDomain(viper.GetString("base_url")), getRedisClient(), v2.SecretValues()),
		v2,
		getDatabase(),
		v2.SecretValues(),
	))

	if !explorerHandler.CompareAndSwap(nil, newHandler) {
		return explorerHandler.Load()
	}

	return newHandler
}
