package stellar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

const maxHorizonResponseBytes int64 = 2 << 20

type Config struct {
	HorizonURL            string
	NetworkPassphrase     string
	TreasurySecret        string
	SecondarySecret       string
	ExpectedSignerAddress string
	HTTPClient            *http.Client
	TransactionTimeout    time.Duration
	// MaxBaseFee enables Horizon fee-statistics pricing when greater than the
	// network minimum fee. Zero keeps the minimum fee (useful for tests).
	MaxBaseFee int64
	// AllowClawback gates the issuer clawback operation used by retirement.
	AllowClawback bool
	// Signers overrides secret-based signing. Composition roots can inject
	// local or external signers, including a separate reserve-account signer.
	Signers []Signer
}

type Client struct {
	baseURL       *url.URL
	passphrase    string
	signers       []Signer
	signerByAddr  map[string]Signer
	httpClient    *http.Client
	txTimeout     time.Duration
	maxBaseFee    int64
	allowClawback bool
	feeMu         sync.Mutex
	fee           int64
	feeExpires    time.Time
}

func New(config Config) (*Client, error) {
	client, err := NewBalanceReader(config.HorizonURL, config.HTTPClient)
	if err != nil || config.NetworkPassphrase == "" || config.TransactionTimeout <= 0 {
		return nil, errors.New("valid Stellar configuration is required")
	}
	signers := make([]Signer, 0, len(config.Signers)+2)
	signers = append(signers, config.Signers...)
	if strings.TrimSpace(config.TreasurySecret) != "" {
		primary, err := NewLocalSigner(config.TreasurySecret)
		if err != nil {
			return nil, errors.New("valid Stellar signing secret is required")
		}
		signers = append(signers, primary)
	}
	if strings.TrimSpace(config.SecondarySecret) != "" {
		secondary, err := NewLocalSigner(config.SecondarySecret)
		if err != nil {
			return nil, errors.New("valid and distinct secondary Stellar signing secret is required")
		}
		signers = append(signers, secondary)
	}
	if len(signers) == 0 {
		return nil, errors.New("valid Stellar signing secret is required")
	}
	signerByAddr := make(map[string]Signer, len(signers))
	for _, signer := range signers {
		address := strings.TrimSpace(signer.Address())
		if address == "" {
			return nil, errors.New("Stellar signer has no address")
		}
		if _, exists := signerByAddr[address]; exists {
			return nil, errors.New("valid and distinct secondary Stellar signing secret is required")
		}
		signerByAddr[address] = signer
	}
	if expected := strings.TrimSpace(config.ExpectedSignerAddress); expected != "" {
		if _, ok := signerByAddr[expected]; !ok {
			return nil, errors.New("stellar signer does not match the configured account")
		}
	}
	client.passphrase = config.NetworkPassphrase
	client.signers = signers
	client.signerByAddr = signerByAddr
	client.allowClawback = config.AllowClawback
	client.txTimeout = config.TransactionTimeout
	if config.MaxBaseFee > txnbuild.MinBaseFee {
		client.maxBaseFee = config.MaxBaseFee
	}
	return client, nil
}

func NewBalanceReader(horizonURL string, httpClient *http.Client) (*Client, error) {
	baseURL, err := url.Parse(strings.TrimRight(horizonURL, "/"))
	if err != nil || !baseURL.IsAbs() || httpClient == nil {
		return nil, errors.New("valid Stellar Horizon configuration is required")
	}
	return &Client{baseURL: baseURL, httpClient: httpClient}, nil
}

func (c *Client) Build(ctx context.Context, transfer usecase.Transfer) (usecase.BuiltTransaction, error) {
	if transfer.Source == "" || c.signerByAddr[transfer.Source] == nil || transfer.Amount.Validate() != nil {
		return usecase.BuiltTransaction{}, errors.New("invalid Stellar transfer")
	}
	account, err := c.account(ctx, transfer.Source)
	if err != nil {
		return usecase.BuiltTransaction{}, err
	}
	source := txnbuild.NewSimpleAccount(transfer.Source, account.Sequence)
	memo := transfer.Memo
	if memo == "" {
		memo = "kp-" + strings.ReplaceAll(transfer.OrderID, "-", "")
		if len(memo) > txnbuild.MemoTextMaxLength {
			memo = memo[:txnbuild.MemoTextMaxLength]
		}
	}
	assetCode := transfer.AssetCode
	if assetCode == "" { // Old persisted intents predate explicit asset metadata.
		assetCode = usecase.NativeXLMAssetCode
	}
	var operations []txnbuild.Operation
	switch {
	case assetCode == usecase.NativeXLMAssetCode && transfer.AssetIssuer == "":
		if transfer.RedemptionAccount != "" {
			operations, err = c.nativeRedemptionOperations(ctx, account, transfer)
			if err != nil {
				return usecase.BuiltTransaction{}, err
			}
			break
		}
		if transfer.ClawbackFrom != "" {
			return usecase.BuiltTransaction{}, errors.New("invalid Stellar clawback")
		}
		if transfer.Destination == "" {
			return usecase.BuiltTransaction{}, errors.New("invalid Stellar destination")
		}
		operations = []txnbuild.Operation{&txnbuild.Payment{Destination: transfer.Destination, Amount: transfer.Amount.String(), Asset: txnbuild.NativeAsset{}}}
	case assetCode == usecase.KXLMAssetCode && transfer.AssetIssuer == transfer.Source:
		if !account.AuthRevocable || !account.AuthClawbackEnabled {
			return usecase.BuiltTransaction{}, errors.New("KXLM issuer clawback flags are not enabled")
		}
		asset := txnbuild.CreditAsset{Code: assetCode, Issuer: transfer.AssetIssuer}
		if transfer.RedemptionAccount != "" {
			return usecase.BuiltTransaction{}, errors.New("native redemption requires native delivery")
		}
		if transfer.ClawbackFrom != "" {
			if !c.allowClawback {
				return usecase.BuiltTransaction{}, errors.New("issuer clawback is disabled")
			}
			if transfer.Destination != "" || transfer.ClawbackFrom == transfer.Source {
				return usecase.BuiltTransaction{}, errors.New("invalid Stellar clawback")
			}
			holder, err := c.account(ctx, transfer.ClawbackFrom)
			if err != nil {
				return usecase.BuiltTransaction{}, err
			}
			if !holder.hasClawbackTrustline(assetCode, transfer.AssetIssuer) {
				return usecase.BuiltTransaction{}, errors.New("KXLM holder trustline is missing or not clawback-enabled")
			}
			operations = []txnbuild.Operation{&txnbuild.Clawback{From: transfer.ClawbackFrom, Amount: transfer.Amount.String(), Asset: asset}}
		} else {
			if transfer.Destination == "" {
				return usecase.BuiltTransaction{}, errors.New("invalid Stellar destination")
			}
			destination, err := c.account(ctx, transfer.Destination)
			if err != nil {
				return usecase.BuiltTransaction{}, err
			}
			if !destination.hasClawbackTrustline(assetCode, transfer.AssetIssuer) {
				return usecase.BuiltTransaction{}, errors.New("KXLM destination trustline is missing or not clawback-enabled")
			}
			operations = []txnbuild.Operation{&txnbuild.Payment{Destination: transfer.Destination, Amount: transfer.Amount.String(), Asset: asset}}
		}
	default:
		return usecase.BuiltTransaction{}, errors.New("unsupported Stellar asset or issuer")
	}
	transaction, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount: &source, IncrementSequenceNum: true, Operations: operations,
		BaseFee: c.baseFee(ctx), Memo: txnbuild.MemoText(memo),
		Preconditions: txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(int64(c.txTimeout.Seconds()))},
	})
	if err != nil {
		return usecase.BuiltTransaction{}, fmt.Errorf("building Stellar transaction: %w", err)
	}
	signed, err := c.sign(ctx, transaction)
	if err != nil {
		return usecase.BuiltTransaction{}, err
	}
	hash, err := signed.HashHex(c.passphrase)
	if err != nil {
		return usecase.BuiltTransaction{}, fmt.Errorf("hashing Stellar transaction: %w", err)
	}
	envelope, err := signed.Base64()
	if err != nil {
		return usecase.BuiltTransaction{}, fmt.Errorf("encoding Stellar transaction: %w", err)
	}
	return usecase.BuiltTransaction{Hash: hash, Envelope: envelope}, nil
}

// nativeRedemptionOperations returns issue, clawback, and native payment
// operations for one atomic redemption. The order matters: KXLM is issued to
// the redemption account, immediately clawed back by the issuer, and only then
// is native XLM paid to the buyer. If any operation fails, Stellar aborts the
// whole transaction, so no KXLM can remain at the redemption account.
func (c *Client) nativeRedemptionOperations(ctx context.Context, issuer horizonAccount, transfer usecase.Transfer) ([]txnbuild.Operation, error) {
	if !c.allowClawback {
		return nil, errors.New("issuer clawback is disabled")
	}
	redemption := strings.TrimSpace(transfer.RedemptionAccount)
	reserve := strings.TrimSpace(transfer.ReserveAccount)
	if reserve == "" {
		reserve = transfer.Source
	}
	if redemption == "" || redemption == transfer.Source || redemption == transfer.Destination || transfer.Destination == "" {
		return nil, errors.New("invalid native redemption accounts")
	}
	if c.signerByAddr[reserve] == nil && reserve != transfer.Source {
		return nil, errors.New("reserve account signer is not configured")
	}
	if !issuer.AuthRevocable || !issuer.AuthClawbackEnabled {
		return nil, errors.New("KXLM issuer clawback flags are not enabled")
	}
	redemptionAccount, err := c.account(ctx, redemption)
	if err != nil {
		return nil, err
	}
	if !redemptionAccount.hasClawbackTrustline(usecase.KXLMAssetCode, transfer.Source) {
		return nil, errors.New("redemption account trustline is missing or not clawback-enabled")
	}
	asset := txnbuild.CreditAsset{Code: usecase.KXLMAssetCode, Issuer: transfer.Source}
	return []txnbuild.Operation{
		&txnbuild.Payment{Destination: redemption, Amount: transfer.Amount.String(), Asset: asset},
		&txnbuild.Clawback{From: redemption, Amount: transfer.Amount.String(), Asset: asset},
		&txnbuild.Payment{Destination: transfer.Destination, Amount: transfer.Amount.String(), Asset: txnbuild.NativeAsset{}, SourceAccount: reserve},
	}, nil
}

func (c *Client) sign(ctx context.Context, transaction *txnbuild.Transaction) (*txnbuild.Transaction, error) {
	hash, err := transaction.Hash(c.passphrase)
	if err != nil {
		return nil, fmt.Errorf("hashing Stellar transaction for signing: %w", err)
	}
	signed := transaction
	for _, signer := range c.signers {
		signature, err := signer.SignHash(ctx, hash[:])
		if err != nil {
			return nil, fmt.Errorf("signing Stellar transaction: %w", err)
		}
		signed, err = signed.AddSignatureBase64(c.passphrase, signer.Address(), signature)
		if err != nil {
			return nil, fmt.Errorf("applying Stellar signature: %w", err)
		}
	}
	return signed, nil
}

func (c *Client) ValidateDestination(account string) error {
	parsed, err := keypair.ParseAddress(account)
	if err != nil || parsed.Address() != account {
		return errors.New("invalid Stellar destination")
	}
	return nil
}

func (c *Client) Submit(ctx context.Context, transaction usecase.BuiltTransaction) (usecase.Submission, error) {
	form := url.Values{"tx": []string{transaction.Envelope}}
	request, err := c.request(ctx, http.MethodPost, "/transactions", strings.NewReader(form.Encode()))
	if err != nil {
		return usecase.Submission{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := c.do(request)
	if err != nil {
		return usecase.Submission{Result: usecase.SubmissionUnknown, SafeError: "Horizon submission unavailable"}, err
	}
	if status == http.StatusTooManyRequests {
		return usecase.Submission{Result: usecase.SubmissionRetryable, SafeError: "Horizon rate limited"}, nil
	}
	if status >= 500 {
		return usecase.Submission{Result: usecase.SubmissionUnknown, SafeError: "Horizon server error"}, nil
	}
	if status < 200 || status >= 300 {
		codes := horizonResultCodes(body)
		if status < 500 && codes.retryable() {
			return usecase.Submission{Result: usecase.SubmissionRetryable, SafeError: codes.safeError()}, nil
		}
		return usecase.Submission{Result: usecase.SubmissionPermanent, SafeError: "Stellar transaction rejected"}, nil
	}
	var response struct {
		Hash       string `json:"hash"`
		CreatedAt  string `json:"created_at"`
		Successful bool   `json:"successful"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Hash != transaction.Hash || !response.Successful {
		return usecase.Submission{Result: usecase.SubmissionUnknown, SafeError: "invalid Horizon submission response"}, nil
	}
	ledgerAt, _ := time.Parse(time.RFC3339Nano, response.CreatedAt)
	return usecase.Submission{Result: usecase.SubmissionConfirmed, LedgerAt: ledgerAt.UTC()}, nil
}

func (c *Client) FindByHash(ctx context.Context, hash string) (usecase.Submission, error) {
	request, err := c.request(ctx, http.MethodGet, "/transactions/"+url.PathEscape(hash), nil)
	if err != nil {
		return usecase.Submission{}, err
	}
	status, body, err := c.do(request)
	if err != nil {
		return usecase.Submission{}, err
	}
	if status == http.StatusNotFound {
		return usecase.Submission{Result: usecase.SubmissionPending}, nil
	}
	if status < 200 || status >= 300 {
		return usecase.Submission{Result: usecase.SubmissionUnknown}, nil
	}
	var response struct {
		Hash       string `json:"hash"`
		CreatedAt  string `json:"created_at"`
		Successful bool   `json:"successful"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return usecase.Submission{}, err
	}
	if response.Hash != hash {
		return usecase.Submission{Result: usecase.SubmissionUnknown, SafeError: "Horizon reconciliation hash mismatch"}, nil
	}
	if !response.Successful {
		return usecase.Submission{Result: usecase.SubmissionPermanent, SafeError: "Stellar transaction failed"}, nil
	}
	ledgerAt, _ := time.Parse(time.RFC3339Nano, response.CreatedAt)
	return usecase.Submission{Result: usecase.SubmissionConfirmed, LedgerAt: ledgerAt.UTC()}, nil
}

type horizonCodes struct {
	Transaction string
	Operations  []string
}

func horizonResultCodes(body []byte) horizonCodes {
	// Horizon RFC 7807 problem details expose result codes at top-level extras.
	var top struct {
		Extras struct {
			ResultCodes struct {
				Transaction string   `json:"transaction"`
				Operations  []string `json:"operations"`
			} `json:"result_codes"`
		} `json:"extras"`
	}
	if err := json.Unmarshal(body, &top); err == nil && (top.Extras.ResultCodes.Transaction != "" || len(top.Extras.ResultCodes.Operations) > 0) {
		return horizonCodes{Transaction: top.Extras.ResultCodes.Transaction, Operations: top.Extras.ResultCodes.Operations}
	}
	// Tolerate older nested fixtures.
	var nested struct {
		Error struct {
			Extras struct {
				ResultCodes struct {
					Transaction string   `json:"transaction"`
					Operations  []string `json:"operations"`
				} `json:"result_codes"`
			} `json:"extras"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &nested); err == nil {
		return horizonCodes{Transaction: nested.Error.Extras.ResultCodes.Transaction, Operations: nested.Error.Extras.ResultCodes.Operations}
	}
	return horizonCodes{}
}

func (c horizonCodes) retryable() bool {
	switch c.Transaction {
	case "tx_bad_seq", "tx_insufficient_fee", "tx_too_late":
		return true
	}
	for _, op := range c.Operations {
		switch op {
		case "op_bad_seq":
			return true
		}
	}
	return false
}

func (c horizonCodes) safeError() string {
	switch c.Transaction {
	case "tx_bad_seq":
		return "Stellar sequence conflict"
	case "tx_insufficient_fee":
		return "Stellar fee too low"
	case "tx_too_late":
		return "Stellar transaction time bounds expired"
	default:
		return "Stellar transaction rejected"
	}
}

func (c *Client) SpendableBalance(ctx context.Context, accountID string) (entity.Stroops, error) {
	account, err := c.account(ctx, accountID)
	if err != nil {
		return 0, err
	}
	request, err := c.request(ctx, http.MethodGet, "/ledgers?order=desc&limit=1", nil)
	if err != nil {
		return 0, err
	}
	status, body, err := c.do(request)
	if err != nil || status < 200 || status >= 300 {
		return 0, errors.New("reading Stellar base reserve")
	}
	var ledgers struct {
		Embedded struct {
			Records []struct {
				BaseReserve int64 `json:"base_reserve_in_stroops"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := json.Unmarshal(body, &ledgers); err != nil || len(ledgers.Embedded.Records) == 0 {
		return 0, errors.New("invalid Stellar ledger response")
	}
	minimumReserve := int64(2+account.SubentryCount+account.NumSponsoring-account.NumSponsored) * ledgers.Embedded.Records[0].BaseReserve
	spendable := account.NativeBalance - account.NativeSellingLiabilities - minimumReserve
	if spendable <= 0 {
		return 0, errors.New("Stellar account has no spendable balance")
	}
	return entity.Stroops(spendable), nil
}

// ObservedPayment is one successful Stellar payment credited to an account,
// as seen from Horizon's payment history.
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

// RecentPayments returns successful native and credit-asset payments to accountID, newest
// first, up to limit. It backs off-ramp deposit detection; the caller owns
// memo/amount matching against its own order state.
func (c *Client) RecentPayments(ctx context.Context, accountID string, limit int) ([]ObservedPayment, error) {
	request, err := c.request(ctx, http.MethodGet,
		fmt.Sprintf("/accounts/%s/payments?order=desc&limit=%d", url.PathEscape(accountID), limit), nil)
	if err != nil {
		return nil, err
	}
	status, body, err := c.do(request)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("reading Stellar payment history: status %d", status)
	}
	var payload struct {
		Embedded struct {
			Records []struct {
				Type            string `json:"type"`
				TransactionHash string `json:"transaction_hash"`
				From            string `json:"from"`
				To              string `json:"to"`
				AssetType       string `json:"asset_type"`
				AssetCode       string `json:"asset_code"`
				AssetIssuer     string `json:"asset_issuer"`
				Amount          string `json:"amount"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("invalid Horizon payments response")
	}

	transactions := make(map[string]paymentTxMeta)
	payments := make([]ObservedPayment, 0, len(payload.Embedded.Records))
	for _, record := range payload.Embedded.Records {
		if record.Type != "payment" || (record.AssetType != "native" &&
			record.AssetType != "credit_alphanum4" && record.AssetType != "credit_alphanum12") {
			continue
		}
		amount, err := stroops(record.Amount)
		if err != nil {
			continue
		}
		meta, err := c.transactionMeta(ctx, record.TransactionHash, transactions)
		if err != nil {
			return nil, err
		}
		if !meta.successful {
			continue
		}
		payments = append(payments, ObservedPayment{
			TransactionHash: record.TransactionHash,
			From:            record.From,
			To:              record.To,
			AssetCode:       record.AssetCode,
			AssetIssuer:     record.AssetIssuer,
			Amount:          entity.Stroops(amount),
			Memo:            meta.memo,
			LedgerAt:        meta.ledgerAt,
		})
	}
	return payments, nil
}

type paymentTxMeta struct {
	memo       string
	successful bool
	ledgerAt   time.Time
}

func (c *Client) transactionMeta(ctx context.Context, hash string, cache map[string]paymentTxMeta) (paymentTxMeta, error) {
	if meta, ok := cache[hash]; ok {
		return meta, nil
	}
	request, err := c.request(ctx, http.MethodGet, "/transactions/"+url.PathEscape(hash), nil)
	if err != nil {
		return paymentTxMeta{}, err
	}
	status, body, err := c.do(request)
	if err != nil {
		return paymentTxMeta{}, err
	}
	if status == http.StatusNotFound {
		return paymentTxMeta{}, nil
	}
	if status < 200 || status >= 300 {
		return paymentTxMeta{}, fmt.Errorf("reading Stellar transaction %s: status %d", hash, status)
	}
	var payload struct {
		Memo       string `json:"memo"`
		Successful bool   `json:"successful"`
		CreatedAt  string `json:"created_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return paymentTxMeta{}, errors.New("invalid Horizon transaction response")
	}
	ledgerAt, _ := time.Parse(time.RFC3339Nano, payload.CreatedAt)
	meta := paymentTxMeta{memo: payload.Memo, successful: payload.Successful, ledgerAt: ledgerAt.UTC()}
	cache[hash] = meta
	return meta, nil
}

type horizonAccount struct {
	Sequence                 int64 `json:"sequence,string"`
	SubentryCount            int64 `json:"subentry_count"`
	NumSponsoring            int64 `json:"num_sponsoring"`
	NumSponsored             int64 `json:"num_sponsored"`
	NativeBalance            int64
	NativeSellingLiabilities int64
	AuthRevocable            bool
	AuthClawbackEnabled      bool
	CreditBalances           []creditBalance
}

type creditBalance struct {
	Code            string
	Issuer          string
	Authorized      bool
	ClawbackEnabled bool
}

func (account horizonAccount) hasClawbackTrustline(code, issuer string) bool {
	for _, balance := range account.CreditBalances {
		if balance.Code == code && balance.Issuer == issuer && balance.Authorized && balance.ClawbackEnabled {
			return true
		}
	}
	return false
}

// ValidateCreditAssetTrustline checks that a wallet can receive and later
// return KXLM through the issuer's clawback operation.
func (c *Client) ValidateCreditAssetTrustline(ctx context.Context, accountID, code, issuer string) error {
	account, err := c.account(ctx, accountID)
	if err != nil {
		return err
	}
	if !account.hasClawbackTrustline(code, issuer) {
		return errors.New("KXLM trustline is missing or not clawback-enabled")
	}
	return nil
}

// ValidateNativeDeliveryReadiness fails closed when the issuer, reserve, or
// redemption roles cannot support the atomic issue/clawback/pay transaction.
func (c *Client) ValidateNativeDeliveryReadiness(ctx context.Context, redemption, reserve, issuer string) error {
	redemption = strings.TrimSpace(redemption)
	reserve = strings.TrimSpace(reserve)
	issuer = strings.TrimSpace(issuer)
	if redemption == "" || issuer == "" {
		return errors.New("native delivery requires issuer and redemption accounts")
	}
	if redemption == issuer {
		return errors.New("redemption account must differ from the issuer")
	}
	if reserve == "" {
		reserve = issuer
	}
	if reserve == redemption {
		return errors.New("redemption account must differ from the reserve account")
	}
	issuerAccount, err := c.account(ctx, issuer)
	if err != nil {
		return fmt.Errorf("reading KXLM issuer: %w", err)
	}
	if !issuerAccount.AuthRevocable || !issuerAccount.AuthClawbackEnabled {
		return errors.New("KXLM issuer clawback flags are not enabled")
	}
	redemptionAccount, err := c.account(ctx, redemption)
	if err != nil {
		return fmt.Errorf("reading redemption account: %w", err)
	}
	if !redemptionAccount.hasClawbackTrustline(usecase.KXLMAssetCode, issuer) {
		return errors.New("redemption account trustline is missing or not clawback-enabled")
	}
	if reserve != issuer {
		if _, err := c.account(ctx, reserve); err != nil {
			return fmt.Errorf("reading reserve account: %w", err)
		}
	}
	return nil
}

// baseFee returns a fee-statistics price capped by the configured maximum. A
// failed or malformed lookup falls back to the network minimum so pricing never
// blocks settlement.
func (c *Client) baseFee(ctx context.Context) int64 {
	if c.maxBaseFee <= txnbuild.MinBaseFee {
		return txnbuild.MinBaseFee
	}
	c.feeMu.Lock()
	if c.fee > 0 && time.Now().Before(c.feeExpires) {
		fee := c.fee
		c.feeMu.Unlock()
		return fee
	}
	c.feeMu.Unlock()

	fee := int64(txnbuild.MinBaseFee)
	request, err := c.request(ctx, http.MethodGet, "/fee_stats", nil)
	if err == nil {
		if status, body, doErr := c.do(request); doErr == nil && status == http.StatusOK {
			var payload struct {
				FeeCharged struct {
					P90  string `json:"p90"`
					Mode string `json:"mode"`
				} `json:"fee_charged"`
			}
			if json.Unmarshal(body, &payload) == nil {
				for _, candidate := range []string{payload.FeeCharged.P90, payload.FeeCharged.Mode} {
					if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(candidate), 10, 64); parseErr == nil && parsed > 0 {
						fee = parsed
						break
					}
				}
			}
		}
	}
	if fee > c.maxBaseFee {
		fee = c.maxBaseFee
	}
	if fee < txnbuild.MinBaseFee {
		fee = txnbuild.MinBaseFee
	}
	c.feeMu.Lock()
	c.fee = fee
	c.feeExpires = time.Now().Add(30 * time.Second)
	c.feeMu.Unlock()
	return fee
}

func (c *Client) account(ctx context.Context, accountID string) (horizonAccount, error) {
	request, err := c.request(ctx, http.MethodGet, "/accounts/"+url.PathEscape(accountID), nil)
	if err != nil {
		return horizonAccount{}, err
	}
	status, body, err := c.do(request)
	if err != nil || status < 200 || status >= 300 {
		return horizonAccount{}, errors.New("reading Stellar account")
	}
	var payload struct {
		Sequence      string `json:"sequence"`
		SubentryCount int64  `json:"subentry_count"`
		NumSponsoring int64  `json:"num_sponsoring"`
		NumSponsored  int64  `json:"num_sponsored"`
		Flags         struct {
			AuthRevocable       bool `json:"auth_revocable"`
			AuthClawbackEnabled bool `json:"auth_clawback_enabled"`
		} `json:"flags"`
		Balances []struct {
			AssetType          string `json:"asset_type"`
			AssetCode          string `json:"asset_code"`
			AssetIssuer        string `json:"asset_issuer"`
			Balance            string `json:"balance"`
			SellingLiabilities string `json:"selling_liabilities"`
			Authorized         bool   `json:"is_authorized"`
			ClawbackEnabled    bool   `json:"is_clawback_enabled"`
		} `json:"balances"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return horizonAccount{}, errors.New("invalid Stellar account response")
	}
	sequence, err := strconv.ParseInt(payload.Sequence, 10, 64)
	if err != nil {
		return horizonAccount{}, errors.New("invalid Stellar account sequence")
	}
	result := horizonAccount{Sequence: sequence, SubentryCount: payload.SubentryCount, NumSponsoring: payload.NumSponsoring,
		NumSponsored: payload.NumSponsored, AuthRevocable: payload.Flags.AuthRevocable,
		AuthClawbackEnabled: payload.Flags.AuthClawbackEnabled, CreditBalances: make([]creditBalance, 0, len(payload.Balances))}
	for _, balance := range payload.Balances {
		if balance.AssetType == "native" {
			result.NativeBalance, err = stroops(balance.Balance)
			if err != nil {
				return horizonAccount{}, err
			}
			if balance.SellingLiabilities != "" {
				result.NativeSellingLiabilities, err = stroops(balance.SellingLiabilities)
			}
			if err != nil {
				return horizonAccount{}, err
			}
			continue
		}
		if balance.AssetType == "credit_alphanum4" || balance.AssetType == "credit_alphanum12" {
			result.CreditBalances = append(result.CreditBalances, creditBalance{Code: balance.AssetCode,
				Issuer: balance.AssetIssuer, Authorized: balance.Authorized, ClawbackEnabled: balance.ClawbackEnabled})
		}
	}
	if result.NativeBalance == 0 {
		return horizonAccount{}, errors.New("native XLM balance missing")
	}
	return result, nil
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	endpoint := *c.baseURL
	if strings.Contains(path, "?") {
		parts := strings.SplitN(path, "?", 2)
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + parts[0]
		endpoint.RawQuery = parts[1]
	} else {
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	}
	return http.NewRequestWithContext(ctx, method, endpoint.String(), body)
}

func (c *Client) do(request *http.Request) (int, []byte, error) {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxHorizonResponseBytes+1))
	if err != nil || int64(len(body)) > maxHorizonResponseBytes {
		return response.StatusCode, nil, errors.New("invalid Horizon response")
	}
	return response.StatusCode, body, nil
}

func stroops(decimal string) (int64, error) {
	value, ok := new(big.Rat).SetString(decimal)
	if !ok || value.Sign() < 0 {
		return 0, errors.New("invalid XLM amount")
	}
	value.Mul(value, new(big.Rat).SetInt64(int64(entity.StroopsPerXLM)))
	if !value.IsInt() || !value.Num().IsInt64() {
		return 0, errors.New("XLM amount exceeds stroop precision")
	}
	return value.Num().Int64(), nil
}

func (c *Client) RecentPaymentsAfter(ctx context.Context, accountID, cursor string, limit int) ([]ObservedPayment, string, error) {
	if limit <= 0 {
		limit = 200
	}
	path := fmt.Sprintf("/accounts/%s/payments?order=asc&limit=%d&join=transactions", url.PathEscape(accountID), limit)
	if strings.TrimSpace(cursor) != "" {
		path += "&cursor=" + url.QueryEscape(cursor)
	}
	request, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, cursor, err
	}
	status, body, err := c.do(request)
	if err != nil {
		return nil, cursor, err
	}
	if status < 200 || status >= 300 {
		return nil, cursor, fmt.Errorf("reading Stellar payment history: status %d", status)
	}
	var payload struct {
		Embedded struct {
			Records []struct {
				PagingToken     string `json:"paging_token"`
				Type            string `json:"type"`
				TransactionHash string `json:"transaction_hash"`
				From            string `json:"from"`
				To              string `json:"to"`
				AssetType       string `json:"asset_type"`
				AssetCode       string `json:"asset_code"`
				AssetIssuer     string `json:"asset_issuer"`
				Amount          string `json:"amount"`
				Transaction     struct {
					Memo       string `json:"memo"`
					Successful bool   `json:"successful"`
					CreatedAt  string `json:"created_at"`
				} `json:"transaction"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, cursor, errors.New("invalid Horizon payments response")
	}
	payments := make([]ObservedPayment, 0, len(payload.Embedded.Records))
	next := cursor
	for _, record := range payload.Embedded.Records {
		if record.PagingToken != "" {
			next = record.PagingToken
		}
		if record.Type != "payment" || (record.AssetType != "native" && record.AssetType != "credit_alphanum4" && record.AssetType != "credit_alphanum12") {
			continue
		}
		if !record.Transaction.Successful {
			continue
		}
		amount, err := stroops(record.Amount)
		if err != nil {
			continue
		}
		ledgerAt, _ := time.Parse(time.RFC3339Nano, record.Transaction.CreatedAt)
		payments = append(payments, ObservedPayment{
			TransactionHash: record.TransactionHash,
			From:            record.From,
			To:              record.To,
			AssetCode:       record.AssetCode,
			AssetIssuer:     record.AssetIssuer,
			Amount:          entity.Stroops(amount),
			Memo:            record.Transaction.Memo,
			LedgerAt:        ledgerAt.UTC(),
		})
	}
	return payments, next, nil
}
