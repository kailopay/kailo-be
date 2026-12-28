package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	mail "github.com/febry3/kailopay-be/internal/adapter/mail"
	stellaradapter "github.com/febry3/kailopay-be/internal/adapter/stellar"
	"github.com/febry3/kailopay-be/internal/adapter/xendit"
	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/platform"
	"github.com/febry3/kailopay-be/internal/repository"
	"github.com/febry3/kailopay-be/internal/usecase"
)

// outboxTopics are drained in order each tick; a topic with work keeps the
// loop running before other topics are polled.
var outboxTopics = []string{"stellar.settle_onramp", "stellar.retire_offramp", usecase.SandboxPayoutTopic, "webhook.deliver"}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("worker stopped", slog.Any("error", err))
		os.Exit(1)
	}
}

// validateNativeDeliveryReadiness refuses to settle native deliveries against
// an issuer or redemption account that cannot satisfy the atomic redemption
// contract. Local and test environments may be offline during development, so
// the on-chain check is enforced in production.
func validateNativeDeliveryReadiness(ctx context.Context, cfg platform.Config, network *stellaradapter.Client) error {
	if !cfg.Week1.Onramp.NativeDelivery() || !strings.EqualFold(cfg.App.Environment, "production") {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, cfg.Week1.Stellar.Timeout)
	defer cancel()
	if err := network.ValidateNativeDeliveryReadiness(checkCtx, cfg.Week1.Stellar.RedemptionAccount,
		cfg.Week1.Stellar.EffectiveReserveAccount(), cfg.Week1.Stellar.TreasuryAccount); err != nil {
		return fmt.Errorf("validating native delivery accounts: %w", err)
	}
	return nil
}

func run(ctx context.Context) error {
	cfg, err := platform.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger, err := platform.NewLogger(cfg.Logging.Level, cfg.Logging.Format, os.Stdout)
	if err != nil {
		return fmt.Errorf("creating logger: %w", err)
	}
	logger = platform.WithMetadata(logger, "kailopay", "worker", cfg.App.Environment, cfg.App.Version)
	slog.SetDefault(logger)
	db, closeDB, err := platform.Open(ctx, platform.DBConfig{DSN: cfg.Database.DSN, MaxOpenConns: cfg.Database.MaxOpenConns,
		MaxIdleConns: cfg.Database.MaxIdleConns, ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
		ConnMaxIdleTime: cfg.Database.ConnMaxIdleTime, PingTimeout: cfg.Database.PingTimeout}, logger)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer func() {
		if err := closeDB(); err != nil {
			logger.Error("closing worker database failed", slog.Any("error", err))
		}
	}()
	emailRootKey, err := base64.StdEncoding.DecodeString(cfg.Auth.EmailEncryptionKey)
	if err != nil {
		return fmt.Errorf("decoding email encryption key: %w", err)
	}
	var previousEmailRootKey []byte
	if cfg.Auth.PreviousEmailKey != "" {
		previousEmailRootKey, err = base64.StdEncoding.DecodeString(cfg.Auth.PreviousEmailKey)
		if err != nil {
			return fmt.Errorf("decoding previous email encryption key: %w", err)
		}
	}
	emailSender, err := mail.NewSender(mail.SenderConfig{
		Provider: cfg.Email.Provider,
		Gmail: mail.GmailConfig{
			Username:    cfg.Email.Gmail.Username,
			AppPassword: cfg.Email.Gmail.AppPassword,
			FromName:    cfg.Email.Gmail.FromName,
			Timeout:     cfg.Email.Gmail.Timeout,
		},
	}, logger)
	if err != nil {
		return fmt.Errorf("creating email sender: %w", err)
	}
	emailStore := repository.NewEmailRepository(db, cfg.Week1.Worker.MaxAttempts)
	emailService, err := usecase.NewEmailDeliveryUsecase(emailStore, emailSender, usecase.EmailDeliveryConfig{
		EncryptionKey:         usecase.DeriveSubkey(emailRootKey, usecase.SubkeyEmailPayload),
		PreviousEncryptionKey: usecase.DeriveSubkey(previousEmailRootKey, usecase.SubkeyEmailPayload),
		LeaseDuration:         cfg.Week1.Worker.LeaseDuration,
		RetryDelay:            cfg.Week1.Worker.RetryDelay,
		MaxAttempts:           cfg.Week1.Worker.MaxAttempts,
		Now:                   time.Now,
	})
	if err != nil {
		return fmt.Errorf("creating email delivery service: %w", err)
	}
	httpClient := &http.Client{Timeout: cfg.Week1.Stellar.Timeout}
	signerMode := strings.ToLower(strings.TrimSpace(cfg.Week1.Stellar.SignerMode))
	if signerMode == "" {
		signerMode = platform.SignerModeLocal
	}
	var treasurySecondary, reserveSecret, reserveSecondary string
	signers := make([]stellaradapter.Signer, 0, 4)
	if signerMode == platform.SignerModeExternal {
		token, err := platform.LoadWorkerExternalSignerToken()
		if err != nil {
			return fmt.Errorf("loading external signer token: %w", err)
		}
		signer, err := stellaradapter.NewExternalHTTPSSigner(stellaradapter.ExternalHTTPSignerConfig{
			URL: cfg.Week1.Stellar.ExternalSignerURL, Token: token, PublicKey: cfg.Week1.Stellar.TreasuryAccount,
			HTTPClient: httpClient, Timeout: cfg.Week1.Stellar.Timeout,
		})
		if err != nil {
			return fmt.Errorf("creating external issuer signer: %w", err)
		}
		signers = append(signers, signer)
	} else {
		treasurySecret, err := platform.LoadWorkerTreasurySecret()
		if err != nil {
			return fmt.Errorf("loading treasury secret: %w", err)
		}
		treasurySecondary, err = platform.LoadWorkerTreasurySecondarySecret()
		if err != nil {
			return fmt.Errorf("loading treasury secondary secret: %w", err)
		}
		primary, err := stellaradapter.NewLocalSigner(treasurySecret)
		if err != nil {
			return fmt.Errorf("creating treasury signer: %w", err)
		}
		signers = append(signers, primary)
		if strings.TrimSpace(treasurySecondary) != "" {
			secondary, err := stellaradapter.NewLocalSigner(treasurySecondary)
			if err != nil {
				return fmt.Errorf("creating treasury secondary signer: %w", err)
			}
			signers = append(signers, secondary)
		}
	}
	if cfg.Week1.Onramp.NativeDelivery() {
		reserveAccount := cfg.Week1.Stellar.EffectiveReserveAccount()
		if reserveAccount != "" && reserveAccount != cfg.Week1.Stellar.TreasuryAccount {
			if signerMode == platform.SignerModeExternal {
				return errors.New("separated reserve account requires a local reserve signer")
			}
			reserveSecret, err = platform.LoadWorkerReserveSecret()
			if err != nil {
				return fmt.Errorf("loading reserve secret: %w", err)
			}
			if strings.TrimSpace(reserveSecret) == "" {
				return errors.New("separated reserve account requires STELLAR_RESERVE_SECRET")
			}
			reserveSecondary, err = platform.LoadWorkerReserveSecondarySecret()
			if err != nil {
				return fmt.Errorf("loading reserve secondary secret: %w", err)
			}
			reserveSigner, err := stellaradapter.NewLocalSigner(reserveSecret)
			if err != nil {
				return fmt.Errorf("creating reserve signer: %w", err)
			}
			signers = append(signers, reserveSigner)
			if strings.TrimSpace(reserveSecondary) != "" {
				secondary, err := stellaradapter.NewLocalSigner(reserveSecondary)
				if err != nil {
					return fmt.Errorf("creating reserve secondary signer: %w", err)
				}
				signers = append(signers, secondary)
			}
		}
	}
	network, err := stellaradapter.New(stellaradapter.Config{HorizonURL: cfg.Week1.Stellar.HorizonURL,
		NetworkPassphrase: cfg.Week1.Stellar.NetworkPassphrase, Signers: signers,
		ExpectedSignerAddress: cfg.Week1.Stellar.TreasuryAccount,
		AllowClawback:         cfg.Week1.Stellar.AllowClawback,
		HTTPClient:            httpClient, TransactionTimeout: cfg.Week1.Worker.SubmissionTimeout,
		MaxBaseFee: cfg.Week1.Stellar.MaxBaseFee})
	if err != nil {
		return fmt.Errorf("creating Stellar client: %w", err)
	}
	depositSecret, err := platform.LoadWorkerDepositSecret()
	if err != nil {
		return fmt.Errorf("loading deposit secret: %w", err)
	}
	depositSecondary, err := platform.LoadWorkerDepositSecondarySecret()
	if err != nil {
		return fmt.Errorf("loading deposit secondary secret: %w", err)
	}
	if cfg.Week1.Stellar.RequireMultisig && (treasurySecondary == "" || depositSecondary == "") {
		return errors.New("multi-signature custody requires treasury and deposit secondary secrets")
	}
	if cfg.Week1.Stellar.RequireMultisig && cfg.Week1.Stellar.EffectiveReserveAccount() != cfg.Week1.Stellar.TreasuryAccount && reserveSecondary == "" {
		return errors.New("multi-signature custody requires a reserve secondary secret for separated reserve accounts")
	}
	if cfg.Week1.Stellar.RequireMultisig {
		loader, loaderErr := stellaradapter.NewHorizonSEP10AccountLoader(cfg.Week1.Stellar.HorizonURL, httpClient)
		if loaderErr != nil {
			return fmt.Errorf("creating account policy loader: %w", loaderErr)
		}
		accounts := []string{cfg.Week1.Stellar.TreasuryAccount, cfg.Week1.Offramp.DepositAccount}
		if reserve := cfg.Week1.Stellar.EffectiveReserveAccount(); reserve != cfg.Week1.Stellar.TreasuryAccount {
			accounts = append(accounts, reserve)
		}
		for _, account := range accounts {
			if policyErr := stellaradapter.ValidateAccountPolicy(ctx, loader, account, 2, 2); policyErr != nil {
				return fmt.Errorf("validating Stellar account policy: %w", policyErr)
			}
		}
	}
	retirementNetwork, err := stellaradapter.New(stellaradapter.Config{HorizonURL: cfg.Week1.Stellar.HorizonURL,
		NetworkPassphrase: cfg.Week1.Stellar.NetworkPassphrase, TreasurySecret: depositSecret,
		SecondarySecret:       depositSecondary,
		ExpectedSignerAddress: cfg.Week1.Offramp.DepositAccount,
		AllowClawback:         cfg.Week1.Stellar.AllowClawback,
		HTTPClient:            httpClient, TransactionTimeout: cfg.Week1.Worker.SubmissionTimeout,
		MaxBaseFee: cfg.Week1.Stellar.MaxBaseFee})
	if err != nil {
		return fmt.Errorf("creating deposit signer client: %w", err)
	}

	onrampRepository := repository.NewOnrampRepository(db, cfg.Week1.Stellar.TreasuryAccount,
		cfg.Week1.Stellar.RedemptionAccount, cfg.Week1.Stellar.EffectiveReserveAccount(),
		usecase.StellarTestnetNetwork, entity.Stroops(cfg.Week1.Stellar.OperatingBufferStroops))
	reserveService, err := usecase.NewReserveUsecase(repository.NewReserveRepository(db), usecase.StellarTestnetNetwork,
		cfg.Week1.Stellar.TreasuryAccount, cfg.Week1.Stellar.MinimumReserveStroops,
		cfg.Week1.Stellar.OperatingBufferStroops, time.Now)
	if err != nil {
		return fmt.Errorf("creating reserve service: %w", err)
	}
	if cfg.Week1.Onramp.NativeDelivery() && cfg.Week1.Stellar.MinimumReserveStroops > 0 {
		if err := reserveService.EnsureFloor(ctx); err != nil {
			return fmt.Errorf("native XLM reserve floor check: %w", err)
		}
	}
	if err := validateNativeDeliveryReadiness(ctx, cfg, network); err != nil {
		return err
	}
	xenditClient, err := xendit.New(xendit.Config{BaseURL: cfg.Week1.Xendit.BaseURL, SecretKey: cfg.Week1.Xendit.SecretKey,
		CallbackToken: cfg.Week1.Xendit.CallbackToken, APIVersion: cfg.Week1.Xendit.APIVersion,
		QRISChannel: cfg.Week1.Xendit.QRISChannel, VAChannel: cfg.Week1.Xendit.VAChannel,
		HTTPClient: &http.Client{Timeout: cfg.Week1.Xendit.Timeout}})
	if err != nil {
		return fmt.Errorf("creating Xendit client: %w", err)
	}
	checkoutReconciler, err := usecase.NewCheckoutReconciliationUsecase(onrampRepository, xenditClient, usecase.CheckoutReconciliationConfig{BatchSize: 20})
	if err != nil {
		return fmt.Errorf("creating checkout reconciler: %w", err)
	}
	settlementStore := repository.NewSettlementRepository(db, cfg.Week1.Worker.MaxAttempts)
	settlementService, err := usecase.NewSettlementUsecase(settlementStore, network, usecase.SettlementConfig{
		LeaseDuration: cfg.Week1.Worker.LeaseDuration, RetryDelay: cfg.Week1.Worker.RetryDelay, Now: time.Now})
	if err != nil {
		return fmt.Errorf("creating settlement service: %w", err)
	}
	offrampRepo := repository.NewOfframpRepository(db, cfg.Week1.Offramp.DepositAccount, usecase.StellarTestnetNetwork)
	requeued, err := offrampRepo.RequeueUnsubmittedRetirements(ctx, time.Now().UTC(), cfg.Week1.Worker.MaxAttempts)
	if err != nil {
		return fmt.Errorf("requeueing unsubmitted off-ramp retirements: %w", err)
	}
	if requeued > 0 {
		logger.InfoContext(ctx, "requeued unsubmitted off-ramp retirements for on-chain submission", slog.Int64("count", requeued))
	}
	retireWorker := usecase.RetireWorker{Repository: offrampRepo, Intents: offrampRepo,
		Network: network, LegacyNetwork: retirementNetwork, Simulate: false, Config: usecase.SettlementConfig{
			LeaseDuration: cfg.Week1.Worker.LeaseDuration, RetryDelay: cfg.Week1.Worker.RetryDelay, Now: time.Now}}
	payoutWorker, err := usecase.NewSandboxPayoutWorker(offrampRepo,
		usecase.SandboxPayoutMode(cfg.Week1.Offramp.PayoutMode), time.Now)
	if err != nil {
		return fmt.Errorf("creating sandbox payout worker: %w", err)
	}
	webhookSecretBox, err := usecase.NewWebhookSecretBox(usecase.DeriveSubkey([]byte(cfg.Week1.APIKeyPepper), usecase.SubkeyWebhookSecret))
	if err != nil {
		return fmt.Errorf("creating webhook secret protector: %w", err)
	}
	webhookDeliveryService, err := usecase.NewWebhookDeliveryUsecase(repository.NewWebhookRepository(db), webhookSecretBox, usecase.WebhookDeliveryConfig{
		Timeout: cfg.Week1.Worker.WebhookTimeout, LeaseDuration: cfg.Week1.Worker.LeaseDuration,
		RetryDelay: cfg.Week1.Worker.RetryDelay, MaxAttempts: cfg.Week1.Worker.MaxAttempts,
		Now: time.Now, Client: usecase.NewSafeWebhookHTTPClient(cfg.Week1.Worker.WebhookTimeout, nil),
	})
	if err != nil {
		return fmt.Errorf("creating webhook delivery service: %w", err)
	}
	paymentWatcher := stellarDepositWatcher{client: network}
	scanner := usecase.DepositScanner{Candidates: offrampRepo, Expiry: offrampRepo, Payments: paymentWatcher, Repository: offrampRepo}

	workerID, err := platform.NewID()
	if err != nil {
		return fmt.Errorf("generating worker id: %w", err)
	}
	runSettlement := func() (bool, error) { return settlementService.RunOnce(ctx, workerID) }
	runEmail := func() (bool, error) { return emailService.RunOnce(ctx, workerID) }
	runRetirement := func() (bool, error) {
		job, err := settlementStore.LeaseOutbox(ctx, "stellar.retire_offramp", workerID, time.Now().UTC(),
			cfg.Week1.Worker.LeaseDuration, intentPayloadDecoder)
		if errors.Is(err, usecase.ErrNoJob) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := retireWorker.RunOnce(ctx, job.IntentID); err != nil {
			_ = settlementStore.RecordOutboxFailure(ctx, job.OutboxID, time.Now().UTC().Add(cfg.Week1.Worker.RetryDelay), err.Error())
			return true, err
		}
		return true, nil
	}
	runPayout := func() (bool, error) {
		if payoutWorker.Mode == usecase.SandboxPayoutDisabled {
			return false, nil
		}
		job, err := settlementStore.LeaseOutbox(ctx, usecase.SandboxPayoutTopic, workerID, time.Now().UTC(),
			cfg.Week1.Worker.LeaseDuration, payoutPayloadDecoder)
		if errors.Is(err, usecase.ErrNoJob) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := payoutWorker.RunOnce(ctx, job); err != nil {
			_ = settlementStore.RecordOutboxFailure(ctx, job.OutboxID, time.Now().UTC().Add(cfg.Week1.Worker.RetryDelay), err.Error())
			return true, err
		}
		return true, nil
	}
	runWebhook := func() (bool, error) {
		job, err := settlementStore.LeaseOutbox(ctx, "webhook.deliver", workerID, time.Now().UTC(),
			cfg.Week1.Worker.LeaseDuration, webhookPayloadDecoder)
		if errors.Is(err, usecase.ErrNoJob) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := webhookDeliveryService.RunOnce(ctx, usecase.WebhookDeliveryJob{
			OutboxID: job.OutboxID, EventID: job.IntentID, WorkerID: workerID,
		}); err != nil {
			_ = settlementStore.RecordOutboxFailure(ctx, job.OutboxID, time.Now().UTC().Add(cfg.Week1.Worker.RetryDelay), err.Error())
			return true, err
		}
		return true, nil
	}
	drain := map[string]func() (bool, error){
		"stellar.settle_onramp":    runSettlement,
		"stellar.retire_offramp":   runRetirement,
		usecase.SandboxPayoutTopic: runPayout,
		"webhook.deliver":          runWebhook,
	}

	depositPollInterval := cfg.Week1.Worker.PollInterval * 10
	ticker := time.NewTicker(cfg.Week1.Worker.PollInterval)
	defer ticker.Stop()
	var lastSweep time.Time
	var lastScan time.Time
	for {
		if time.Since(lastSweep) >= cfg.Week1.Worker.PollInterval {
			released, sweepErr := settlementService.ReleaseExpired(ctx)
			if sweepErr != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "releasing expired reservations failed", slog.Any("error", sweepErr))
			} else if released > 0 {
				logger.InfoContext(ctx, "released expired treasury reservations", slog.Int("released", released))
			}
			if exhausted, exhaustErr := settlementStore.SweepExhaustedOutbox(ctx, time.Now().UTC()); exhaustErr != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "dead-lettering exhausted outbox jobs failed", slog.Any("error", exhaustErr))
			} else if exhausted > 0 {
				logger.InfoContext(ctx, "dead-lettered exhausted outbox jobs", slog.Int("count", exhausted))
			}
			lastSweep = time.Now()
		}
		if time.Since(lastScan) >= depositPollInterval {
			scanAt := time.Now().UTC()
			expired, expireErr := scanner.ExpireDeposits(ctx, scanAt)
			if expireErr != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "expiring off-ramp deposits failed", slog.Any("error", expireErr))
			} else if expired > 0 {
				logger.InfoContext(ctx, "expired off-ramp deposits", slog.Int("expired", expired))
			}
			matched, scanErr := scanner.ScanDeposits(ctx, cfg.Week1.Offramp.DepositAccount, scanAt)
			if scanErr != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "deposit scan failed", slog.Any("error", scanErr))
			} else if matched > 0 {
				logger.InfoContext(ctx, "verified off-ramp deposits", slog.Int("matched", matched))
			}
			lastScan = scanAt
		}
		if resolved, reconcileErr := checkoutReconciler.RunOnce(ctx); reconcileErr != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "reconciling unknown checkouts failed", slog.Any("error", reconcileErr))
		} else if resolved > 0 {
			logger.InfoContext(ctx, "reconciled unknown checkouts", slog.Int("resolved", resolved))
		}
		workDone := false
		if processed, emailErr := runEmail(); emailErr != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "email job failed", slog.Any("error", emailErr))
		} else if processed {
			logger.InfoContext(ctx, "email job processed")
			workDone = true
		}
		if workDone {
			continue
		}
		for _, topic := range outboxTopics {
			processed, jobErr := drain[topic]()
			if jobErr != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, topic+" job failed", slog.Any("error", jobErr))
			}
			if processed {
				workDone = true
				break // keep draining this topic before polling the next
			}
		}
		if workDone {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func intentPayloadDecoder(payload []byte) (usecase.Job, error) {
	var decoded struct {
		IntentID string `json:"intent_id"`
	}
	if json.Unmarshal(payload, &decoded) != nil || decoded.IntentID == "" {
		return usecase.Job{}, errors.New("invalid intent payload")
	}
	return usecase.Job{IntentID: decoded.IntentID}, nil
}

func payoutPayloadDecoder(payload []byte) (usecase.Job, error) {
	var decoded struct {
		OrderID string `json:"order_id"`
	}
	if json.Unmarshal(payload, &decoded) != nil || decoded.OrderID == "" {
		return usecase.Job{}, errors.New("invalid payout payload")
	}
	return usecase.Job{IntentID: decoded.OrderID}, nil
}

func webhookPayloadDecoder(payload []byte) (usecase.Job, error) {
	var decoded struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(payload, &decoded) != nil || decoded.EventID == "" {
		return usecase.Job{}, errors.New("invalid webhook payload")
	}
	return usecase.Job{IntentID: decoded.EventID}, nil
}

// stellarDepositWatcher adapts Horizon payment history to the usecase ports,
// including cursor continuation so scans are not limited to the newest window.
type stellarDepositWatcher struct {
	client *stellaradapter.Client
}

func (w stellarDepositWatcher) RecentPayments(ctx context.Context, account string, limit int) ([]usecase.ObservedPayment, error) {
	observed, err := w.client.RecentPayments(ctx, account, limit)
	if err != nil {
		return nil, err
	}
	return convertObservedPayments(observed), nil
}

func (w stellarDepositWatcher) RecentPaymentsAfter(ctx context.Context, account, cursor string, limit int) ([]usecase.ObservedPayment, string, error) {
	observed, next, err := w.client.RecentPaymentsAfter(ctx, account, cursor, limit)
	if err != nil {
		return nil, cursor, err
	}
	return convertObservedPayments(observed), next, nil
}

func convertObservedPayments(observed []stellaradapter.ObservedPayment) []usecase.ObservedPayment {
	converted := make([]usecase.ObservedPayment, 0, len(observed))
	for _, payment := range observed {
		converted = append(converted, usecase.ObservedPayment{TransactionHash: payment.TransactionHash,
			From: payment.From, To: payment.To, AssetCode: payment.AssetCode, AssetIssuer: payment.AssetIssuer,
			Amount: payment.Amount, Memo: payment.Memo, LedgerAt: payment.LedgerAt})
	}
	return converted
}
