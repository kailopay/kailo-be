package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrRetirementHashAlreadySaved indicates another worker persisted a
// retirement transaction first. The caller must reconcile that hash instead
// of submitting its newly built transaction.
var ErrRetirementHashAlreadySaved = errors.New("retirement transaction hash already saved")

// OfframpWorkerRepository is the persistence port for off-ramp retirement
// worker jobs.
type OfframpWorkerRepository interface {
	SaveRetirementHash(ctx context.Context, intentID, hash string, now time.Time) error
	ResetRetirementHash(ctx context.Context, intentID, hash, safeError string, now time.Time) error
	SimulateRetirement(ctx context.Context, intentID string, now time.Time) error
	ConfirmRetirement(ctx context.Context, intentID, hash string, ledgerAt time.Time) error
	FailRetirement(ctx context.Context, intentID, safeError string) error
}

// DepositScanner combines the ports the deposit-verification job needs.
type DepositScanner struct {
	Candidates DepositWatcherSource
	Expiry     DepositExpirySource
	Payments   DepositWatcher
	Repository OfframpDepositSink
}

// DepositWatcherSource lists asset_pending orders awaiting deposits.
type DepositWatcherSource interface {
	FindDepositCandidates(ctx context.Context, depositAccount string, limit int) ([]OrderView, error)
	FindPendingDepositByMemo(ctx context.Context, depositAccount, memo string) (OrderView, bool, error)
	GetDepositScanCursor(ctx context.Context, account string) (string, error)
	SaveDepositScanCursor(ctx context.Context, account, cursor string) error
}

// DepositExpirySource expires asset_pending orders whose deposit window has
// elapsed. It is separate from DepositWatcherSource so the worker can run the
// local state transition even when no external payment history is available.
type DepositExpirySource interface {
	ExpirePendingDeposits(ctx context.Context, now time.Time, limit int) (int, error)
}

// OfframpDepositSink persists verified or stray deposits.
type OfframpDepositSink interface {
	RecordAssetReceived(ctx context.Context, orderID string, payment ObservedPayment) error
	RecordDepositReconciliation(ctx context.Context, orderID string, payment ObservedPayment, reason string) error
}

// ExpireDeposits advances expired off-ramp orders before a payment scan. The
// repository operation is idempotent, and a scanner without an expiry source
// remains usable by lightweight callers and tests.
func (s DepositScanner) ExpireDeposits(ctx context.Context, now time.Time) (int, error) {
	if s.Expiry == nil {
		return 0, nil
	}
	expired, err := s.Expiry.ExpirePendingDeposits(ctx, now.UTC(), 100)
	if err != nil {
		return 0, fmt.Errorf("expiring pending deposits: %w", err)
	}
	return expired, nil
}

// DepositWatcherPage pages Horizon payments after a stored cursor so a scan
// cannot miss deposits that arrived outside the newest payment window.
type DepositWatcherPage interface {
	RecentPaymentsAfter(ctx context.Context, account, cursor string, limit int) ([]ObservedPayment, string, error)
}

const depositScanPageSize = 200
const depositScanMaxPages = 20

// ScanDeposits checks payments to the deposit account and matches them to
// pending off-ramp orders by memo. Matching requires the exact quoted stroop
// amount plus asset, issuer, memo, and destination. Correlated mismatches are
// recorded for reconciliation and leave the order pending. Per-order errors
// are collected so one bad candidate does not halt the batch. The scan cursor
// advances only after a page is processed without persistence errors.
func (s DepositScanner) ScanDeposits(ctx context.Context, depositAccount string, now time.Time) (int, error) {
	matched := 0
	var errs []error
	seenOrders := map[string]bool{}
	pager, paged := s.Payments.(DepositWatcherPage)
	cursor := ""
	if paged && s.Candidates != nil {
		loaded, err := s.Candidates.GetDepositScanCursor(ctx, depositAccount)
		if err != nil {
			return 0, fmt.Errorf("loading deposit scan cursor: %w", err)
		}
		cursor = loaded
	}
	pages := 1
	if paged {
		pages = depositScanMaxPages
	}
	for page := 0; page < pages; page++ {
		var (
			payments   []ObservedPayment
			nextCursor string
			err        error
		)
		if paged {
			payments, nextCursor, err = pager.RecentPaymentsAfter(ctx, depositAccount, cursor, depositScanPageSize)
		} else {
			payments, err = s.Payments.RecentPayments(ctx, depositAccount, depositScanPageSize)
		}
		if err != nil {
			return matched, fmt.Errorf("reading recent payments: %w", err)
		}
		pageErrs := s.matchDepositPage(ctx, depositAccount, payments, seenOrders, &matched)
		if len(pageErrs) > 0 {
			errs = append(errs, pageErrs...)
			break
		}
		previousCursor := cursor
		if paged && nextCursor != "" && nextCursor != previousCursor && s.Candidates != nil {
			if err := s.Candidates.SaveDepositScanCursor(ctx, depositAccount, nextCursor); err != nil {
				errs = append(errs, fmt.Errorf("saving deposit scan cursor: %w", err))
				break
			}
			cursor = nextCursor
		}
		// Horizon page length is counted before non-payment records are dropped,
		// so a short filtered page is not end-of-history. Keep paging while the
		// cursor advances, up to depositScanMaxPages.
		if !paged || nextCursor == "" || nextCursor == previousCursor {
			break
		}
	}
	if len(errs) > 0 {
		return matched, errors.Join(errs...)
	}
	return matched, nil
}

func (s DepositScanner) matchDepositPage(ctx context.Context, depositAccount string, payments []ObservedPayment, seenOrders map[string]bool, matched *int) []error {
	var errs []error
	for _, payment := range payments {
		if payment.To != depositAccount || payment.TransactionHash == "" || payment.LedgerAt.IsZero() || payment.Amount <= 0 || strings.TrimSpace(payment.Memo) == "" {
			continue
		}
		order, found, err := s.Candidates.FindPendingDepositByMemo(ctx, depositAccount, payment.Memo)
		if err != nil {
			errs = append(errs, fmt.Errorf("looking up memo %q: %w", payment.Memo, err))
			continue
		}
		if !found || seenOrders[order.ID] {
			continue
		}
		if payment.AssetCode != order.AssetCode || payment.AssetIssuer != order.AssetIssuer {
			if err := s.Repository.RecordDepositReconciliation(ctx, order.ID, payment, "deposit asset does not match the configured KXLM issuer"); err != nil {
				errs = append(errs, fmt.Errorf("recording reconciliation for %s: %w", order.ID, err))
			}
			continue
		}
		if payment.Amount != order.AssetAmount {
			if err := s.Repository.RecordDepositReconciliation(ctx, order.ID, payment, "deposit amount does not match the quoted amount"); err != nil {
				errs = append(errs, fmt.Errorf("recording reconciliation for %s: %w", order.ID, err))
			}
			continue
		}
		if err := s.Repository.RecordAssetReceived(ctx, order.ID, payment); err != nil {
			errs = append(errs, fmt.Errorf("recording deposit for %s: %w", order.ID, err))
			continue
		}
		seenOrders[order.ID] = true
		*matched++
	}
	return errs
}

// RetireWorker processes retirement intents. Persisted hashes are always
// reconciled before any other action. Simulation remains available for
// explicit test configurations; the worker process submits testnet transfers.
type RetireWorker struct {
	Repository    OfframpWorkerRepository
	Intents       RetirementIntentReader
	Network       Network
	LegacyNetwork Network
	Config        SettlementConfig
	Simulate      bool
}

// RetirementIntentReader loads one pending retirement intent by ID.
type RetirementIntentReader interface {
	LoadRetirement(ctx context.Context, intentID string) (RetirementIntent, error)
}

// RunOnce processes one leased retirement job.
func (w RetireWorker) RunOnce(ctx context.Context, intentID string) error {
	now := w.Config.Now().UTC()
	intent, err := w.Intents.LoadRetirement(ctx, intentID)
	if err != nil {
		return fmt.Errorf("loading retirement intent: %w", err)
	}
	if intent.TransactionHash != "" {
		if w.networkFor(intent) == nil {
			return errors.New("stellar network is required to reconcile a retirement hash")
		}
		return w.reconcile(ctx, intent.IntentID, intent.TransactionHash)
	}
	if w.Simulate {
		return w.Repository.SimulateRetirement(ctx, intent.IntentID, now)
	}
	network := w.networkFor(intent)
	if network == nil {
		return errors.New("stellar network is required to submit a retirement")
	}
	destination := intent.Destination
	if destination == "" && intent.ClawbackFrom == "" {
		destination = RetirementSinkAddress
	}
	transfer := Transfer{OrderID: intent.OrderID, Source: intent.Source, Destination: destination,
		AssetCode: intent.AssetCode, AssetIssuer: intent.AssetIssuer, ClawbackFrom: intent.ClawbackFrom,
		Amount: intent.Amount, Memo: intent.Memo}
	built, buildErr := network.Build(ctx, transfer)
	if buildErr != nil {
		return fmt.Errorf("building retirement transaction: %w", buildErr)
	}
	if built.Hash == "" || built.Envelope == "" {
		return errors.New("Stellar adapter returned incomplete retirement transaction")
	}
	if err := w.Repository.SaveRetirementHash(ctx, intent.IntentID, built.Hash, now); err != nil {
		if errors.Is(err, ErrRetirementHashAlreadySaved) {
			current, loadErr := w.Intents.LoadRetirement(ctx, intent.IntentID)
			if loadErr != nil {
				return fmt.Errorf("loading saved retirement transaction: %w", loadErr)
			}
			if current.TransactionHash == "" {
				return errors.New("retirement transaction hash changed before reconciliation")
			}
			return w.reconcile(ctx, intent.IntentID, current.TransactionHash)
		}
		return fmt.Errorf("persisting retirement hash: %w", err)
	}
	submission, submitErr := network.Submit(ctx, built)
	if submitErr != nil {
		return w.reconcile(ctx, intent.IntentID, built.Hash)
	}
	switch submission.Result {
	case SubmissionConfirmed:
		return w.Repository.ConfirmRetirement(ctx, intent.IntentID, built.Hash, submission.LedgerAt)
	case SubmissionPermanent:
		return w.Repository.FailRetirement(ctx, intent.IntentID, "retirement transaction rejected")
	case SubmissionUnknown:
		return w.reconcile(ctx, intent.IntentID, built.Hash)
	case SubmissionRetryable:
		if err := w.Repository.ResetRetirementHash(ctx, intent.IntentID, built.Hash, submission.SafeError, now); err != nil {
			return fmt.Errorf("resetting rejected retirement submission: %w", err)
		}
		return errors.New("stellar retirement transaction was rejected before application and will be retried")
	case SubmissionPending:
		return nil // lease expiry schedules the retry
	default:
		return errors.New("invalid retirement submission result")
	}
}

func (w RetireWorker) reconcile(ctx context.Context, intentID, hash string) error {
	intent, err := w.Intents.LoadRetirement(ctx, intentID)
	if err != nil {
		return fmt.Errorf("loading retirement intent for reconciliation: %w", err)
	}
	network := w.networkFor(intent)
	if network == nil {
		return errors.New("stellar network is required to reconcile a retirement hash")
	}
	result, err := network.FindByHash(ctx, hash)
	if err != nil {
		return nil // lease expiry schedules the next reconciliation pass
	}
	switch result.Result {
	case SubmissionConfirmed:
		return w.Repository.ConfirmRetirement(ctx, intentID, hash, result.LedgerAt)
	case SubmissionPermanent:
		return w.Repository.FailRetirement(ctx, intentID, "retirement transaction failed on chain")
	default:
		return nil // transient: retried on the next lease
	}
}

func (w RetireWorker) networkFor(intent RetirementIntent) Network {
	if intent.ClawbackFrom != "" || w.LegacyNetwork == nil {
		return w.Network
	}
	return w.LegacyNetwork
}
