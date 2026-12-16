// Command bootstrap provisions and verifies the Stellar testnet roles used by
// automatic native-XLM redemption. It is idempotent and never prints secrets.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	stellaradapter "github.com/febry3/kailopay-be/internal/adapter/stellar"
	"github.com/febry3/kailopay-be/internal/platform"
	"github.com/febry3/kailopay-be/internal/repository"
	"github.com/febry3/kailopay-be/internal/usecase"
)

func main() {
	fundStroops := flag.Int64("fund-stroops", 0, "native XLM stroops to move from the issuer to the reserve account")
	recordFunding := flag.Bool("record-funding", true, "record the funded amount as a reserve ledger credit")
	flag.Parse()

	if err := run(context.Background(), *fundStroops, *recordFunding); err != nil {
		slog.Error("bootstrap stopped", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, fundStroops int64, recordFunding bool) error {
	cfg, err := platform.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if !cfg.Week1.Onramp.NativeDelivery() {
		return fmt.Errorf("bootstrap is for native XLM delivery; current delivery asset is %q", cfg.Week1.Onramp.DeliveryAsset)
	}
	issuerSecret, err := platform.LoadWorkerTreasurySecret()
	if err != nil {
		return err
	}
	redemptionSecret, err := platform.LoadWorkerRedemptionSecret()
	if err != nil {
		return err
	}
	reserveSecret, err := platform.LoadWorkerReserveSecret()
	if err != nil {
		return err
	}
	bootstrapCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result, err := stellaradapter.BootstrapAccount(bootstrapCtx, stellaradapter.BootstrapConfig{
		HorizonURL:         cfg.Week1.Stellar.HorizonURL,
		NetworkPassphrase:  cfg.Week1.Stellar.NetworkPassphrase,
		IssuerAccount:      cfg.Week1.Stellar.TreasuryAccount,
		IssuerSecret:       issuerSecret,
		RedemptionAccount:  cfg.Week1.Stellar.RedemptionAccount,
		RedemptionSecret:   redemptionSecret,
		ReserveAccount:     cfg.Week1.Stellar.EffectiveReserveAccount(),
		ReserveSecret:      reserveSecret,
		AssetCode:          usecase.KXLMAssetCode,
		AssetAuthRequired:  cfg.Week1.Stellar.AssetAuthRequired,
		FundReserveStroops: fundStroops,
		Timeout:            cfg.Week1.Stellar.Timeout,
	})
	if err != nil {
		return fmt.Errorf("provisioning Stellar testnet roles: %w", err)
	}
	slog.Info("Stellar testnet roles verified",
		slog.Bool("issuer_flags_updated", result.IssuerFlagsUpdated),
		slog.Bool("redemption_created", result.RedemptionCreated),
		slog.Bool("trustline_created", result.TrustlineCreated),
		slog.Bool("trustline_authorized", result.TrustlineAuthorized),
		slog.Bool("reserve_created", result.ReserveCreated),
		slog.Int64("reserve_funded_stroops", result.ReserveFundedStroops))

	if fundStroops > 0 && recordFunding {
		db, closeDB, err := platform.Open(ctx, platform.DBConfig{
			DSN: cfg.Database.DSN, MaxOpenConns: cfg.Database.MaxOpenConns, MaxIdleConns: cfg.Database.MaxIdleConns,
			ConnMaxLifetime: cfg.Database.ConnMaxLifetime, ConnMaxIdleTime: cfg.Database.ConnMaxIdleTime,
			PingTimeout: cfg.Database.PingTimeout,
		}, slog.Default())
		if err != nil {
			return fmt.Errorf("opening database: %w", err)
		}
		defer closeDB()
		reference := fmt.Sprintf("bootstrap:fund:%s:%d", cfg.Week1.Stellar.EffectiveReserveAccount(), fundStroops)
		if err := repository.NewReserveRepository(db).RecordFunding(ctx, usecase.StellarTestnetNetwork,
			cfg.Week1.Stellar.TreasuryAccount, fundStroops, reference, time.Now().UTC()); err != nil {
			return fmt.Errorf("recording reserve funding: %w", err)
		}
		slog.Info("reserve ledger credit recorded", slog.String("reference", reference))
	}
	fmt.Println("bootstrap complete: Stellar TESTNET only; no real IDR moved")
	return nil
}
