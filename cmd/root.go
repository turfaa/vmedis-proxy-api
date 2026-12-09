package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/turfaa/vmedis-proxy-api/debtpayment"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

var (
	cfgFile string
)

var rootCmd = &cobra.Command{}

func Execute() {
	command := commandName(os.Args[1:])
	longRunning := longRunningCommands[command]

	shutdown, err := telemetry.Setup(context.Background(), command, longRunning)
	if err != nil {
		slog.Error("Setting up telemetry, continuing without it", "error", err)
		shutdown = func(context.Context) error { return nil }
	}

	// Every run of a one-shot command (a cron job) is one trace, so its calls
	// to vmedis and the database, and all its logs, can be seen together.
	// Long-running commands trace each request or job instead.
	ctx := context.Background()
	var span trace.Span
	if !longRunning {
		ctx, span = telemetry.Tracer().Start(ctx, command)
		telemetry.SetRunSpan(span)
	}

	err = rootCmd.ExecuteContext(ctx)

	if span != nil {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil {
		slog.Warn("Flushing telemetry", "error", err)
	}

	if err != nil {
		os.Exit(1)
	}
}

// longRunningCommands run until stopped: they are not one trace.
var longRunningCommands = map[string]bool{
	"serve":                            true,
	"drugs run-updated-drugs-consumer": true,
}

// commandName is the subcommand args run, e.g. "sales dump", without flags.
func commandName(args []string) string {
	cmd, _, err := rootCmd.Find(args)
	if err != nil || cmd == rootCmd {
		return "root"
	}

	return strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), rootCmd.CommandPath()))
}

func init() {
	cobra.OnInitialize(initConfig)

	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file")
}

// initConfig reads in config file and ENV variables if set.
func initConfig() {
	if cfgFile != "" {
		// Use config file from the flag.
		viper.SetConfigFile(cfgFile)
	} else {
		// Find home directory.
		home, err := os.UserHomeDir()
		cobra.CheckErr(err)

		viper.SetConfigType("yaml")
		viper.SetConfigName("config")

		viper.AddConfigPath("./config")
		viper.AddConfigPath(fmt.Sprintf("%s/.vmedis-proxy-api", home))
	}

	// Supplier payment files (pembayaran hutang): purpose 03 is Purchase, and
	// remarks may use OCBC's whole Remarks field.
	viper.SetDefault("debt_payment.bank_transfer.purpose_code", "03")
	viper.SetDefault("debt_payment.remark_max_len", debtpayment.DefaultRemarkMaxLen)

	viper.SetEnvPrefix("VMEDIS")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()

	// If a config file is found, read it in.
	if err := viper.ReadInConfig(); err == nil {
		fmt.Fprintln(os.Stderr, "Using config file:", viper.ConfigFileUsed())
	}
}

func initAppCommand(command *cobra.Command) {
	rootCmd.AddCommand(command)

	command.Flags().String("postgres-dsn", "", "postgres dsn, takes precedence over sqlite-path")
	command.Flags().String("sqlite-path", "data/db.sqlite", "path to the sqlite database")
	command.Flags().String("base-url", "http://localhost:8080", "base url of the vmedis proxy server")
	command.Flags().Duration("refresh-interval", time.Minute, "refresh interval of the session id in milliseconds")
	command.Flags().Int("concurrency", 50, "number of concurrent requests")
	command.Flags().Float64("rate-limit", 100, "rate limit of the requests per second")
	command.Flags().String("vmedis-v2.gateway-url", "https://apimwlap.vmedis.com/api/gateway", "url of the vmedis v2 api gateway")
	command.Flags().String("vmedis-v2.crypt-key", "", "key the vmedis v2 api gateway payloads are encrypted with")
	command.Flags().String("vmedis-v2.app-id", "", "vmedis v2 app id of the apotek (the \"a\" report parameter)")
	command.Flags().String("vmedis-v2.reg", "", "vmedis v2 reg of the apotek (the \"reg\" report parameter)")
	command.Flags().Int("vmedis-v2.uid", 0, "numeric vmedis user id (the \"uid\" parameter) journal entries are recorded under")
	command.Flags().String("redis-address", "localhost:6379", "redis address")
	command.Flags().String("redis-password", "", "redis password")
	command.Flags().String("redis-db", "0", "redis db")
	command.Flags().Bool("redis-sentinel-mode", false, "redis sentinel mode")
	command.Flags().String("redis-sentinel-master-name", "", "redis sentinel master name")
	command.Flags().String("email.smtp-address", "", "smtp address")
	command.Flags().String("email.smtp-username", "", "smtp username")
	command.Flags().String("email.smtp-password", "", "smtp password")
	command.Flags().String("email.from", "", "email from")

	viper.BindPFlag("postgres_dsn", command.Flags().Lookup("postgres-dsn"))
	viper.BindPFlag("sqlite_path", command.Flags().Lookup("sqlite-path"))
	viper.BindPFlag("base_url", command.Flags().Lookup("base-url"))
	viper.BindPFlag("refresh_interval", command.Flags().Lookup("refresh-interval"))
	viper.BindPFlag("concurrency", command.Flags().Lookup("concurrency"))
	viper.BindPFlag("rate_limit", command.Flags().Lookup("rate-limit"))
	viper.BindPFlag("vmedis_v2.gateway_url", command.Flags().Lookup("vmedis-v2.gateway-url"))
	viper.BindPFlag("vmedis_v2.crypt_key", command.Flags().Lookup("vmedis-v2.crypt-key"))
	viper.BindPFlag("vmedis_v2.app_id", command.Flags().Lookup("vmedis-v2.app-id"))
	viper.BindPFlag("vmedis_v2.reg", command.Flags().Lookup("vmedis-v2.reg"))
	viper.BindPFlag("vmedis_v2.uid", command.Flags().Lookup("vmedis-v2.uid"))
	viper.BindPFlag("redis_address", command.Flags().Lookup("redis-address"))
	viper.BindPFlag("redis_password", command.Flags().Lookup("redis-password"))
	viper.BindPFlag("redis_db", command.Flags().Lookup("redis-db"))
	viper.BindPFlag("redis_sentinel_mode", command.Flags().Lookup("redis-sentinel-mode"))
	viper.BindPFlag("redis_sentinel_master_name", command.Flags().Lookup("redis-sentinel-master-name"))
	viper.BindPFlag("email.smtp_address", command.Flags().Lookup("email.smtp-address"))
	viper.BindPFlag("email.smtp_username", command.Flags().Lookup("email.smtp-username"))
	viper.BindPFlag("email.smtp_password", command.Flags().Lookup("email.smtp-password"))
}
