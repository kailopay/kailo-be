package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
)

type depositExpiryFake struct {
	calls int
	now   time.Time
	limit int
	count int
}

func (f *depositExpiryFake) ExpirePendingDeposits(_ context.Context, now time.Time, limit int) (int, error) {
	f.calls++
	f.now = now
	f.limit = limit
	return f.count, nil
}

func TestDepositScannerExpireDepositsDelegatesToRepository(t *testing.T) {
	expiry := &depositExpiryFake{count: 3}
	scanner := DepositScanner{Expiry: expiry}
	now := time.Date(2026, 9, 13, 5, 0, 0, 0, time.FixedZone("test", 7*60*60))

	got, err := scanner.ExpireDeposits(context.Background(), now)
	if err != nil {
		t.Fatalf("ExpireDeposits() error = %v", err)
	}
	if got != 3 || expiry.calls != 1 {
		t.Fatalf("ExpireDeposits() = %d with %d calls, want 3 with 1 call", got, expiry.calls)
	}
	if !expiry.now.Equal(now.UTC()) {
		t.Fatalf("expiry timestamp = %v, want %v", expiry.now, now.UTC())
	}
	if expiry.limit != 100 {
		t.Fatalf("expiry limit = %d, want 100", expiry.limit)
	}
}

func TestDepositScannerExpireDepositsWithoutRepositoryIsNoOp(t *testing.T) {
	got, err := (DepositScanner{}).ExpireDeposits(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("ExpireDeposits() error = %v", err)
	}
	if got != 0 {
		t.Fatalf("ExpireDeposits() = %d, want 0", got)
	}
}

type depositScanSourceFake struct {
	candidates []OrderView
	cursor     string
}

func (f *depositScanSourceFake) FindDepositCandidates(context.Context, string, int) ([]OrderView, error) {
	return f.candidates, nil
}

func (f *depositScanSourceFake) FindPendingDepositByMemo(_ context.Context, _ string, memo string) (OrderView, bool, error) {
	for _, c := range f.candidates {
		expected := c.StellarMemo
		if expected == "" {
			expected = OfframpDepositMemo(c.ID)
		}
		if expected == memo {
			return c, true, nil
		}
	}
	return OrderView{}, false, nil
}

func (f *depositScanSourceFake) GetDepositScanCursor(context.Context, string) (string, error) {
	return f.cursor, nil
}
func (f *depositScanSourceFake) SaveDepositScanCursor(_ context.Context, _ string, cursor string) error {
	f.cursor = cursor
	return nil
}

type depositPaymentsFake struct {
	payments []ObservedPayment
}

func (f *depositPaymentsFake) RecentPayments(context.Context, string, int) ([]ObservedPayment, error) {
	return f.payments, nil
}

type depositSinkFake struct {
	received        []string
	reconciliations []struct {
		orderID string
		hash    string
		reason  string
	}
}

func (f *depositSinkFake) RecordAssetReceived(_ context.Context, orderID string, _ ObservedPayment) error {
	f.received = append(f.received, orderID)
	return nil
}

func (f *depositSinkFake) RecordDepositReconciliation(_ context.Context, orderID string, payment ObservedPayment, reason string) error {
	f.reconciliations = append(f.reconciliations, struct {
		orderID string
		hash    string
		reason  string
	}{orderID: orderID, hash: payment.TransactionHash, reason: reason})
	return nil
}

func TestDepositScannerRequiresTransactionHashAndKeepsMismatchCorrelation(t *testing.T) {
	account := "GDEPOSIT"
	candidates := &depositScanSourceFake{candidates: []OrderView{
		{ID: "order-valid", AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(40_000_000)},
		{ID: "order-empty-hash", AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(40_000_000)},
		{ID: "order-mismatch", AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(60_000_000)},
	}}
	payments := &depositPaymentsFake{payments: []ObservedPayment{
		{TransactionHash: "hash-valid", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(40_000_000), Memo: OfframpDepositMemo("order-valid"), LedgerAt: time.Now()},
		{To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(40_000_000), Memo: OfframpDepositMemo("order-empty-hash"), LedgerAt: time.Now()},
		{TransactionHash: "hash-mismatch", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(40_000_000), Memo: OfframpDepositMemo("order-mismatch"), LedgerAt: time.Now()},
	}}
	sink := &depositSinkFake{}
	scanner := DepositScanner{Candidates: candidates, Payments: payments, Repository: sink}

	matched, err := scanner.ScanDeposits(context.Background(), account, time.Now())
	if err != nil {
		t.Fatalf("ScanDeposits() error = %v", err)
	}
	if matched != 1 || len(sink.received) != 1 || sink.received[0] != "order-valid" {
		t.Fatalf("matched=%d received=%v, want one valid deposit", matched, sink.received)
	}
	if len(sink.reconciliations) != 1 || sink.reconciliations[0].orderID != "order-mismatch" || sink.reconciliations[0].hash != "hash-mismatch" {
		t.Fatalf("reconciliations=%+v, want mismatch order and hash recorded for reconciliation", sink.reconciliations)
	}
}

func TestDepositScannerRejectsInexactAmount(t *testing.T) {
	account := "GDEPOSIT"
	candidates := &depositScanSourceFake{candidates: []OrderView{
		{ID: "order-under", AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(40_000_000)},
	}}
	payments := &depositPaymentsFake{payments: []ObservedPayment{
		{TransactionHash: "hash-under", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(38_000_000), Memo: OfframpDepositMemo("order-under"), LedgerAt: time.Now()},
	}}
	sink := &depositSinkFake{}
	scanner := DepositScanner{Candidates: candidates, Payments: payments, Repository: sink}

	matched, err := scanner.ScanDeposits(context.Background(), account, time.Now())
	if err != nil {
		t.Fatalf("ScanDeposits() error = %v", err)
	}
	if matched != 0 || len(sink.received) != 0 {
		t.Fatalf("matched=%d received=%v, want inexact deposit rejected", matched, sink.received)
	}
	if len(sink.reconciliations) != 1 || sink.reconciliations[0].orderID != "order-under" {
		t.Fatalf("reconciliations=%+v, want under-deposit recorded", sink.reconciliations)
	}
}

type depositPagerFake struct {
	pages map[string][]ObservedPayment
	next  map[string]string
	calls []string
}

func (f *depositPagerFake) RecentPayments(context.Context, string, int) ([]ObservedPayment, error) {
	return nil, errors.New("newest-N scan must not run when cursor paging is available")
}

func (f *depositPagerFake) RecentPaymentsAfter(_ context.Context, _ string, cursor string, _ int) ([]ObservedPayment, string, error) {
	f.calls = append(f.calls, cursor)
	return f.pages[cursor], f.next[cursor], nil
}

func TestDepositScannerPagesAfterStoredCursor(t *testing.T) {
	account := "GDEPOSIT"
	candidates := &depositScanSourceFake{
		cursor: "cursor-1",
		candidates: []OrderView{
			{ID: "order-page-2", AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(40_000_000)},
		},
	}
	pageOne := make([]ObservedPayment, depositScanPageSize)
	for i := range pageOne {
		pageOne[i] = ObservedPayment{TransactionHash: "hash-page-1", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(1), Memo: "unrelated", LedgerAt: time.Now()}
	}
	pager := &depositPagerFake{
		pages: map[string][]ObservedPayment{
			"cursor-1": pageOne,
			"cursor-2": {{TransactionHash: "hash-page-2", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(40_000_000), Memo: OfframpDepositMemo("order-page-2"), LedgerAt: time.Now()}},
		},
		next: map[string]string{"cursor-1": "cursor-2", "cursor-2": "cursor-3"},
	}
	sink := &depositSinkFake{}
	scanner := DepositScanner{Candidates: candidates, Payments: pager, Repository: sink}

	matched, err := scanner.ScanDeposits(context.Background(), account, time.Now())
	if err != nil {
		t.Fatalf("ScanDeposits() error = %v", err)
	}
	if matched != 1 || len(sink.received) != 1 || sink.received[0] != "order-page-2" {
		t.Fatalf("matched=%d received=%v, want second-page deposit", matched, sink.received)
	}
	if candidates.cursor != "cursor-3" {
		t.Fatalf("cursor = %q, want cursor-3", candidates.cursor)
	}
	if len(pager.calls) < 2 || pager.calls[0] != "cursor-1" || pager.calls[1] != "cursor-2" {
		t.Fatalf("pager calls = %v, want cursor-1 then cursor-2", pager.calls)
	}
}

func TestDepositScannerUsesPersistedMemo(t *testing.T) {
	const (
		account = "GDEPOSIT"
		orderID = "15854fb0-d7ea-489d-a773-b01d46f948a9"
		memo    = "offlegacy-memo"
	)
	candidates := &depositScanSourceFake{candidates: []OrderView{
		{ID: orderID, StellarMemo: memo, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", AssetAmount: entity.Stroops(40_000_000)},
	}}
	payments := &depositPaymentsFake{payments: []ObservedPayment{
		{TransactionHash: "hash-persisted-memo", To: account, AssetCode: KXLMAssetCode, AssetIssuer: "GISSUER", Amount: entity.Stroops(40_000_000), Memo: memo, LedgerAt: time.Now()},
	}}
	sink := &depositSinkFake{}
	scanner := DepositScanner{Candidates: candidates, Payments: payments, Repository: sink}

	matched, err := scanner.ScanDeposits(context.Background(), account, time.Now())
	if err != nil {
		t.Fatalf("ScanDeposits() error = %v", err)
	}
	if matched != 1 || len(sink.received) != 1 || sink.received[0] != orderID {
		t.Fatalf("matched=%d received=%v, want persisted memo to match", matched, sink.received)
	}
}

type retirementWorkerRepositoryFake struct {
	simulatedIntentID string
	simulatedAt       time.Time
}

func (f *retirementWorkerRepositoryFake) SaveRetirementHash(context.Context, string, string, time.Time) error {
	return nil
}

func (f *retirementWorkerRepositoryFake) ResetRetirementHash(context.Context, string, string, string, time.Time) error {
	return nil
}

func (f *retirementWorkerRepositoryFake) SimulateRetirement(_ context.Context, intentID string, now time.Time) error {
	f.simulatedIntentID = intentID
	f.simulatedAt = now
	return nil
}

func (f *retirementWorkerRepositoryFake) ConfirmRetirement(context.Context, string, string, time.Time) error {
	return nil
}

func (f *retirementWorkerRepositoryFake) FailRetirement(context.Context, string, string) error {
	return nil
}

type retirementIntentReaderFake struct {
	intent RetirementIntent
}

func (f retirementIntentReaderFake) LoadRetirement(context.Context, string) (RetirementIntent, error) {
	return f.intent, nil
}

type retirementNetworkFake struct {
	buildCalls int
	findCalls  int
	findResult Submission
}

func (f *retirementNetworkFake) Build(context.Context, Transfer) (BuiltTransaction, error) {
	f.buildCalls++
	return BuiltTransaction{}, nil
}

func (*retirementNetworkFake) Submit(context.Context, BuiltTransaction) (Submission, error) {
	return Submission{}, nil
}

func (f *retirementNetworkFake) FindByHash(context.Context, string) (Submission, error) {
	f.findCalls++
	return f.findResult, nil
}

func (*retirementNetworkFake) SpendableBalance(context.Context, string) (entity.Stroops, error) {
	return 0, nil
}

func TestRetireWorkerSimulatesUnsubmittedRetirementWithoutNetwork(t *testing.T) {
	now := time.Date(2026, 9, 22, 18, 0, 0, 0, time.UTC)
	repository := &retirementWorkerRepositoryFake{}
	worker := RetireWorker{
		Repository: repository,
		Intents: retirementIntentReaderFake{intent: RetirementIntent{
			IntentID: "retirement-intent", OrderID: "order-id", Source: "GDEPOSIT",
		}},
		Config:   SettlementConfig{Now: func() time.Time { return now }},
		Simulate: true,
	}

	if err := worker.RunOnce(context.Background(), "retirement-intent"); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if repository.simulatedIntentID != "retirement-intent" || !repository.simulatedAt.Equal(now) {
		t.Fatalf("simulated intent/time = %q/%v, want %q/%v", repository.simulatedIntentID, repository.simulatedAt, "retirement-intent", now)
	}
}

func TestRetireWorkerReconcilesSubmittedHashBeforeSimulation(t *testing.T) {
	repository := &retirementWorkerRepositoryFake{}
	network := &retirementNetworkFake{findResult: Submission{Result: SubmissionPending}}
	worker := RetireWorker{
		Repository: repository,
		Intents: retirementIntentReaderFake{intent: RetirementIntent{
			IntentID: "retirement-intent", TransactionHash: "submitted-hash",
		}},
		Network:  network,
		Config:   SettlementConfig{Now: time.Now},
		Simulate: true,
	}

	if err := worker.RunOnce(context.Background(), "retirement-intent"); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if network.findCalls != 1 || network.buildCalls != 0 {
		t.Fatalf("network calls: find=%d build=%d, want find=1 build=0", network.findCalls, network.buildCalls)
	}
	if repository.simulatedIntentID != "" {
		t.Fatalf("SimulateRetirement() called for submitted hash %q", repository.simulatedIntentID)
	}
}
