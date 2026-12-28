package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
)

var (
	ErrNoJob      = errors.New("no settlement job available")
	ErrSourceBusy = errors.New("stellar source account is already submitting")
)

type SubmissionResult string

const (
	SubmissionUnknown   SubmissionResult = "unknown"
	SubmissionConfirmed SubmissionResult = "confirmed"
	SubmissionPending   SubmissionResult = "pending"
	SubmissionPermanent SubmissionResult = "permanent_failure"
	SubmissionRetryable SubmissionResult = "retryable"
)

type Job struct {
	OutboxID string
	IntentID string
}

type Transfer struct {
	OrderID      string
	Source       string
	Destination  string
	AssetCode    string
	AssetIssuer  string
	ClawbackFrom string
	Amount       entity.Stroops
	Memo         string
	// RedemptionAccount is the anchor-owned account used for the native-XLM
	// delivery flow: issue KXLM to it, claw it back, then pay native XLM to
	// Destination in the same atomic transaction. Empty for direct deliveries.
	RedemptionAccount string
	// ReserveAccount sources the native XLM payment when it differs from the
	// issuer/source account, requiring a separate signer.
	ReserveAccount string
}

type Intent struct {
	IntentID        string
	TransactionHash string
	Transfer        Transfer
}

type BuiltTransaction struct {
	Hash     string
	Envelope string
}

type Submission struct {
	Result    SubmissionResult
	LedgerAt  time.Time
	SafeError string
}

type SettlementRepository interface {
	Lease(ctx context.Context, workerID string, now time.Time, duration time.Duration) (Job, error)
	LoadIntent(ctx context.Context, intentID string) (Intent, error)
	// AcquireSourceLock serializes build-and-submit for one source account so
	// concurrent workers cannot race the same sequence number.
	AcquireSourceLock(ctx context.Context, source string) (release func(), err error)
	MarkSubmitted(ctx context.Context, intentID, hash string, now time.Time) error
	Confirm(ctx context.Context, intentID, hash string, ledgerAt time.Time) error
	MarkUnknown(ctx context.Context, intentID, safeError string) error
	FailPermanent(ctx context.Context, intentID, safeError string) error
	RetryLater(ctx context.Context, intentID string, availableAt time.Time, safeError string) error
	ResetSubmitted(ctx context.Context, intentID, safeError string) error
	ReleaseExpiredReservations(ctx context.Context, now time.Time, limit int) (int, error)
}

type Network interface {
	Build(ctx context.Context, transfer Transfer) (BuiltTransaction, error)
	Submit(ctx context.Context, transaction BuiltTransaction) (Submission, error)
	FindByHash(ctx context.Context, hash string) (Submission, error)
	SpendableBalance(ctx context.Context, account string) (entity.Stroops, error)
}

type SettlementConfig struct {
	LeaseDuration time.Duration
	RetryDelay    time.Duration
	Now           func() time.Time
}

type SettlementUsecase struct {
	repository SettlementRepository
	network    Network
	config     SettlementConfig
}

func NewSettlementUsecase(repository SettlementRepository, network Network, config SettlementConfig) (*SettlementUsecase, error) {
	if repository == nil || network == nil || config.LeaseDuration <= 0 || config.RetryDelay <= 0 || config.Now == nil {
		return nil, errors.New("valid settlement dependencies and configuration are required")
	}
	return &SettlementUsecase{repository: repository, network: network, config: config}, nil
}

const expiredReservationBatchLimit = 100

// ReleaseExpired releases treasury inventory held by reservations whose expiry
// has passed and returns the number of released reservations.
func (s *SettlementUsecase) ReleaseExpired(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.repository.ReleaseExpiredReservations(ctx, s.config.Now().UTC(), expiredReservationBatchLimit)
		if err != nil {
			return total, err
		}
		total += n
		if n < expiredReservationBatchLimit {
			return total, nil
		}
	}
}

func (s *SettlementUsecase) RunOnce(ctx context.Context, workerID string) (bool, error) {
	now := s.config.Now().UTC()
	job, err := s.repository.Lease(ctx, workerID, now, s.config.LeaseDuration)
	if errors.Is(err, ErrNoJob) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("leasing settlement: %w", err)
	}
	intent, err := s.repository.LoadIntent(ctx, job.IntentID)
	if err != nil {
		_ = s.repository.RetryLater(ctx, job.IntentID, now.Add(s.config.RetryDelay), "loading settlement intent failed")
		return true, fmt.Errorf("loading settlement intent: %w", err)
	}
	if intent.TransactionHash != "" {
		return true, s.reconcile(ctx, intent.IntentID, intent.TransactionHash)
	}
	release, err := s.repository.AcquireSourceLock(ctx, intent.Transfer.Source)
	if errors.Is(err, ErrSourceBusy) {
		return true, s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), "source account busy")
	}
	if err != nil {
		_ = s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), "source lock unavailable")
		return true, fmt.Errorf("locking Stellar source account: %w", err)
	}
	defer release()
	built, err := s.network.Build(ctx, intent.Transfer)
	if err != nil {
		_ = s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), "building transaction failed")
		return true, fmt.Errorf("building Stellar transaction: %w", err)
	}
	if built.Hash == "" || built.Envelope == "" {
		_ = s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), "incomplete Stellar transaction")
		return true, errors.New("Stellar adapter returned incomplete transaction")
	}
	if err := s.repository.MarkSubmitted(ctx, intent.IntentID, built.Hash, now); err != nil {
		_ = s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), "persisting transaction hash failed")
		return true, fmt.Errorf("persisting Stellar transaction hash: %w", err)
	}
	submission, err := s.network.Submit(ctx, built)
	if err != nil {
		_ = s.repository.MarkUnknown(ctx, intent.IntentID, "submission outcome unknown")
		return true, s.reconcile(ctx, intent.IntentID, built.Hash)
	}
	if submission.Result == SubmissionRetryable {
		// Horizon rejected the transaction before it could apply, so the
		// persisted hash can never confirm; clear it and rebuild later.
		if err := s.repository.ResetSubmitted(ctx, intent.IntentID, submission.SafeError); err != nil {
			return true, fmt.Errorf("resetting rejected submission: %w", err)
		}
		return true, s.repository.RetryLater(ctx, intent.IntentID, now.Add(s.config.RetryDelay), submission.SafeError)
	}
	return true, s.handleSubmission(ctx, intent.IntentID, built.Hash, submission)
}

func (s *SettlementUsecase) reconcile(ctx context.Context, intentID, hash string) error {
	result, err := s.network.FindByHash(ctx, hash)
	if err != nil {
		return s.repository.RetryLater(ctx, intentID, s.config.Now().UTC().Add(s.config.RetryDelay), "transaction reconciliation unavailable")
	}
	if result.Result == SubmissionUnknown || result.Result == SubmissionPending || result.Result == SubmissionRetryable {
		return s.repository.RetryLater(ctx, intentID, s.config.Now().UTC().Add(s.config.RetryDelay), result.SafeError)
	}
	return s.handleSubmission(ctx, intentID, hash, result)
}

func (s *SettlementUsecase) handleSubmission(ctx context.Context, intentID, hash string, submission Submission) error {
	switch submission.Result {
	case SubmissionConfirmed:
		return s.repository.Confirm(ctx, intentID, hash, submission.LedgerAt.UTC())
	case SubmissionPermanent:
		return s.repository.FailPermanent(ctx, intentID, submission.SafeError)
	case SubmissionUnknown:
		if err := s.repository.MarkUnknown(ctx, intentID, submission.SafeError); err != nil {
			return err
		}
		return s.reconcile(ctx, intentID, hash)
	case SubmissionPending, SubmissionRetryable:
		return s.repository.RetryLater(ctx, intentID, s.config.Now().UTC().Add(s.config.RetryDelay), submission.SafeError)
	default:
		return errors.New("invalid Stellar submission result")
	}
}
