package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
)

var (
	ErrInvalidWithdrawal = errors.New("invalid withdrawal request")
)

const offrampRequestOperation = "offramp.create"

const (
	StellarTestnetNetwork = "stellar_testnet"
	NativeXLMAssetCode    = "XLM"
	KXLMAssetCode         = "KXLM"
	IDRCurrency           = "IDR"
)

// DepositWatcher supplies recent Stellar payments credited to the deposit
// account. The stellar adapter implements it from Horizon payment history.
type DepositWatcher interface {
	RecentPayments(ctx context.Context, account string, limit int) ([]ObservedPayment, error)
}

// ObservedPayment mirrors the adapter observation so the usecase owns its
// view of external facts.
type ObservedPayment struct {
	TransactionHash string
	From            string
	To              string
	AssetCode       string
	AssetIssuer     string
	Amount          entity.Stroops
	Memo            string
	LedgerAt        time.Time
}

// RetirementSinkAddress is the standard all-zero public-key sink (ADR-003).
const RetirementSinkAddress = "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF"

const (
	offrampMemoPrefix       = "off"
	stellarTextMemoMaxBytes = 28
	offrampMemoPayloadBytes = 16
)

// OfframpDepositMemo returns the deterministic deposit memo for an order.
// UUID order IDs are encoded compactly so the memo preserves the full order
// identity while staying within Stellar's 28-byte text-memo limit.
func OfframpDepositMemo(orderID string) string {
	normalized := strings.ReplaceAll(orderID, "-", "")
	if decoded, err := hex.DecodeString(normalized); err == nil && len(decoded) == offrampMemoPayloadBytes {
		return offrampMemoPrefix + base64.RawURLEncoding.EncodeToString(decoded)
	}

	memo := offrampMemoPrefix + normalized
	if len([]byte(memo)) <= stellarTextMemoMaxBytes {
		return memo
	}

	digest := sha256.Sum256([]byte(orderID))
	return offrampMemoPrefix + base64.RawURLEncoding.EncodeToString(digest[:offrampMemoPayloadBytes])
}

// WithdrawalMethod names the fiat rail; only simulation exists in sandbox.
type WithdrawalMethod = entity.WithdrawalMethod

// OfframpRepository is the persistence port consumed by the off-ramp
// workflows and worker jobs.
type OfframpRepository interface {
	FindOfframpReplay(ctx context.Context, principal OrderPrincipal, idempotencyKeyHash, requestHash string) (OrderView, bool, error)
	CreateOfframp(ctx context.Context, record OfframpCreateRecord) error
	Get(ctx context.Context, principal OrderPrincipal, orderID string) (OrderView, error)
	List(ctx context.Context, principal OrderPrincipal, limit int, cursor string) ([]OrderView, string, error)

	FindDepositCandidates(ctx context.Context, depositAccount string, limit int) ([]OrderView, error)
	RecordAssetReceived(ctx context.Context, orderID string, payment ObservedPayment) error
	RecordAssetInvalid(ctx context.Context, orderID string, hash, safeReason string) error

	LoadRetirement(ctx context.Context, intentID string) (RetirementIntent, error)
	SaveRetirementHash(ctx context.Context, intentID, hash string, now time.Time) error
	ConfirmRetirement(ctx context.Context, intentID, hash string, now time.Time) error
	FailRetirement(ctx context.Context, intentID, safeError string) error
}

// OfframpCreateRecord carries everything needed to persist one off-ramp
// order with its deposit instructions atomically.
type OfframpCreateRecord struct {
	OrderID            string
	Principal          OrderPrincipal
	WalletAccount      string
	QuoteID            string
	IdempotencyKeyHash string
	RequestHash        string
	AssetAmount        entity.Stroops
	AssetIssuer        string
	Quote              Quote
	WithdrawalMethod   entity.WithdrawalMethod
	DestinationToken   []byte
	Memo               string
	ExpiresAt          time.Time
	CreatedAt          time.Time
}

// RetirementIntent is the worker-side view of a pending retirement submission.
type RetirementIntent struct {
	IntentID        string
	OrderID         string
	Source          string
	ClawbackFrom    string
	AssetCode       string
	AssetIssuer     string
	Destination     string
	Amount          entity.Stroops
	Memo            string
	TransactionHash string
}

// PayoutView is the public sandbox payout representation. Its disclosure must
// describe burn/clawback or legacy retirement evidence accurately and clarify
// that no real IDR moved.
type PayoutView struct {
	Reference   string
	Method      string
	AmountMinor int64
	State       string
	Simulated   *bool
	Disclosure  string
}

func (view PayoutView) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Reference   string `json:"reference"`
		Method      string `json:"method"`
		AmountMinor string `json:"amount_minor"`
		State       string `json:"state"`
		Simulated   *bool  `json:"simulated,omitempty"`
		Disclosure  string `json:"disclosure"`
	}{
		Reference: view.Reference, Method: view.Method,
		AmountMinor: strconv.FormatInt(view.AmountMinor, 10), State: view.State,
		Simulated: view.Simulated, Disclosure: view.Disclosure,
	})
}

const (
	SandboxPayoutDisclosure                         = "Sandbox simulation: the asset deposit was received, but no on-chain burn or retirement was submitted; no real IDR moved."
	SandboxPayoutAfterConfirmedRetirementDisclosure = "Sandbox simulation: the sell asset's on-chain burn or retirement was confirmed on Stellar testnet, but no real IDR moved."
	SandboxPayoutUnknownRetirementDisclosure        = "Sandbox payout simulation: no real IDR moved; check the sell asset's on-chain transaction status separately."
)

func SandboxPayoutDisclosureForRetirementStatus(status string) string {
	switch status {
	case "simulated":
		return SandboxPayoutDisclosure
	case "confirmed":
		return SandboxPayoutAfterConfirmedRetirementDisclosure
	default:
		return SandboxPayoutUnknownRetirementDisclosure
	}
}

// OfframpDependencies bundles the ports the off-ramp create flow consumes.
type OfframpDependencies struct {
	Repository   OfframpRepository
	Prices       PriceReader
	Destinations DestinationValidator
	Trustlines   AssetTrustlineValidator
	KYC          KYCStatusReader
}

// OfframpServiceConfig configures the off-ramp create flow.
type OfframpServiceConfig struct {
	QuotePolicy    QuotePolicy
	MinIDR         entity.IDR
	MaxIDR         entity.IDR
	DepositAccount string
	AssetIssuer    string
	DepositExpiry  time.Duration
	NewID          func() (string, error)
	Now            func() time.Time
}

// OfframpCommand is the public create-off-ramp input.
type OfframpCommand struct {
	Principal        OrderPrincipal
	WalletAccount    string
	QuoteID          string
	IdempotencyKey   string
	AssetNetwork     string
	AssetCode        string
	FiatCurrency     string
	AssetAmount      string
	WithdrawalMethod entity.WithdrawalMethod
	DestinationToken string
}

// OfframpUsecase implements the sell-side application workflow.
type OfframpUsecase struct {
	dependencies OfframpDependencies
	config       OfframpServiceConfig
}

func NewOfframpUsecase(dependencies OfframpDependencies, config OfframpServiceConfig) (*OfframpUsecase, error) {
	if dependencies.Repository == nil || dependencies.Prices == nil || dependencies.Destinations == nil || dependencies.KYC == nil ||
		config.NewID == nil || config.Now == nil ||
		strings.TrimSpace(config.DepositAccount) == "" || config.DepositExpiry <= 0 ||
		config.MinIDR <= 0 || config.MaxIDR < config.MinIDR {
		return nil, errors.New("valid off-ramp dependencies and configuration are required")
	}
	if err := dependencies.Destinations.ValidateDestination(config.DepositAccount); err != nil {
		return nil, errors.New("off-ramp deposit account must be a valid Stellar testnet address")
	}
	return &OfframpUsecase{dependencies: dependencies, config: config}, nil
}

// Create validates the sell command, prices it against the current market,
// and persists the order with deterministic deposit instructions.
func (s *OfframpUsecase) Create(ctx context.Context, command OfframpCommand) (OrderView, bool, error) {
	if err := command.Principal.Validate(); err != nil {
		return OrderView{}, false, ErrInvalidWithdrawal
	}
	command.IdempotencyKey = strings.TrimSpace(command.IdempotencyKey)
	command.AssetNetwork = strings.TrimSpace(command.AssetNetwork)
	command.AssetCode = strings.TrimSpace(command.AssetCode)
	command.FiatCurrency = strings.TrimSpace(command.FiatCurrency)
	command.AssetAmount = strings.TrimSpace(command.AssetAmount)
	command.DestinationToken = strings.TrimSpace(command.DestinationToken)
	if command.IdempotencyKey == "" || len(command.IdempotencyKey) > 255 ||
		command.AssetNetwork != StellarTestnetNetwork || command.AssetCode != KXLMAssetCode || command.FiatCurrency != IDRCurrency ||
		command.WithdrawalMethod != entity.WithdrawalMethodSandboxTransfer || command.DestinationToken == "" || len(command.DestinationToken) > 200 {
		return OrderView{}, false, ErrInvalidWithdrawal
	}
	stroops, err := parseDecimalStroops(command.AssetAmount)
	if err != nil {
		return OrderView{}, false, ErrInvalidWithdrawal
	}
	idempotencyHash := digest(command.IdempotencyKey)
	requestHash := orderRequestHash(offrampRequestOperation, command.AssetNetwork, command.AssetCode,
		strconv.FormatInt(int64(stroops), 10), command.FiatCurrency, string(command.WithdrawalMethod), command.DestinationToken)
	replayed, found, err := s.dependencies.Repository.FindOfframpReplay(ctx, command.Principal, idempotencyHash, requestHash)
	if err != nil {
		return OrderView{}, false, fmt.Errorf("checking idempotency: %w", err)
	}
	if found {
		return replayed, true, nil
	}
	approved, err := s.dependencies.KYC.IsApproved(ctx, command.Principal.OwnerUserID)
	if err != nil {
		return OrderView{}, false, fmt.Errorf("checking kyc status: %w", err)
	}
	if !approved {
		return OrderView{}, false, ErrKYCRequired
	}
	if strings.TrimSpace(s.config.AssetIssuer) == "" {
		return OrderView{}, false, ErrInvalidWithdrawal
	}
	if s.dependencies.Trustlines != nil {
		if err := s.dependencies.Trustlines.ValidateCreditAssetTrustline(ctx, s.config.DepositAccount, KXLMAssetCode, s.config.AssetIssuer); err != nil {
			return OrderView{}, false, ErrInvalidWithdrawal
		}
	}

	now := s.config.Now().UTC()
	market, err := s.dependencies.Prices.LatestXLMIDR(ctx)
	if err != nil {
		return OrderView{}, false, fmt.Errorf("reading XLM IDR price: %w", err)
	}
	quote, err := s.config.QuotePolicy.CreateReverse(now, stroops, market)
	if err != nil {
		return OrderView{}, false, fmt.Errorf("creating quote: %w", err)
	}
	if quote.FiatAmount < s.config.MinIDR || quote.FiatAmount > s.config.MaxIDR {
		return OrderView{}, false, ErrAmountOutOfRange
	}

	orderID, err := s.config.NewID()
	if err != nil {
		return OrderView{}, false, fmt.Errorf("generating order id: %w", err)
	}
	destinationJSON, err := json.Marshal(map[string]string{"destination_token": command.DestinationToken})
	if err != nil {
		return OrderView{}, false, fmt.Errorf("encoding withdrawal destination: %w", err)
	}
	record := OfframpCreateRecord{
		OrderID:            orderID,
		Principal:          command.Principal,
		WalletAccount:      strings.TrimSpace(command.WalletAccount),
		QuoteID:            strings.TrimSpace(command.QuoteID),
		IdempotencyKeyHash: idempotencyHash,
		RequestHash:        requestHash,
		AssetAmount:        stroops,
		AssetIssuer:        s.config.AssetIssuer,
		Quote:              quote,
		WithdrawalMethod:   command.WithdrawalMethod,
		DestinationToken:   destinationJSON,
		Memo:               OfframpDepositMemo(orderID),
		ExpiresAt:          now.Add(s.config.DepositExpiry),
		CreatedAt:          now,
	}
	if err := s.dependencies.Repository.CreateOfframp(ctx, record); err != nil {
		if replayed, found, replayErr := s.dependencies.Repository.FindOfframpReplay(ctx, command.Principal, idempotencyHash, requestHash); replayErr == nil && found {
			return replayed, true, nil
		} else if replayErr != nil && errors.Is(replayErr, ErrIdempotencyConflict) {
			return OrderView{}, false, replayErr
		}
		return OrderView{}, false, fmt.Errorf("creating off-ramp order: %w", err)
	}
	view, err := s.dependencies.Repository.Get(ctx, command.Principal, orderID)
	if err != nil {
		return OrderView{}, false, fmt.Errorf("loading created order: %w", err)
	}
	return view, false, nil
}

// parseDecimalStroops converts an exact decimal XLM string (up to 7
// fractional digits) into stroops without any floating-point arithmetic.
func parseDecimalStroops(value string) (entity.Stroops, error) {
	whole, fraction, ok := strings.Cut(value, ".")
	if !ok {
		fraction = ""
	}
	if whole == "" && fraction == "" {
		return 0, errors.New("empty XLM amount")
	}
	if len(fraction) > 7 {
		return 0, errors.New("more than stroop precision")
	}
	for _, character := range whole + fraction {
		if character < '0' || character > '9' {
			return 0, errors.New("non-numeric XLM amount")
		}
	}
	if len(whole) > 0 && whole[0] == '0' && len(whole) > 1 {
		return 0, errors.New("leading zero in XLM amount")
	}
	digits := whole + fraction + strings.Repeat("0", 7-len(fraction))
	number, ok := new(big.Int).SetString(digits, 10)
	if !ok || !number.IsInt64() || number.Sign() <= 0 {
		return 0, errors.New("XLM amount out of range")
	}
	return entity.Stroops(number.Int64()), nil
}
