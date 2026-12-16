package stellar

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// BootstrapConfig describes the testnet-only provisioning of the automatic
// redemption roles. Secrets are supplied only to the bootstrap process and are
// never printed or persisted.
type BootstrapConfig struct {
	HorizonURL         string
	NetworkPassphrase  string
	IssuerAccount      string
	IssuerSecret       string
	RedemptionAccount  string
	RedemptionSecret   string
	ReserveAccount     string
	ReserveSecret      string
	AssetCode          string
	AssetAuthRequired  bool
	StartingBalanceXLM string
	FundReserveStroops int64
	Timeout            time.Duration
}

type BootstrapResult struct {
	IssuerFlagsUpdated   bool
	RedemptionCreated    bool
	TrustlineCreated     bool
	TrustlineAuthorized  bool
	ReserveCreated       bool
	ReserveFundedStroops int64
}

// BootstrapAccount creates or verifies the redemption account, its authorized
// clawback-enabled KXLM trustline, and the native-XLM reserve. Account and
// trustline steps are idempotent; FundReserveStroops intentionally moves value
// whenever it is positive.
func BootstrapAccount(ctx context.Context, config BootstrapConfig) (BootstrapResult, error) {
	if strings.TrimSpace(config.IssuerSecret) == "" || strings.TrimSpace(config.IssuerAccount) == "" ||
		strings.TrimSpace(config.RedemptionAccount) == "" || config.Timeout <= 0 {
		return BootstrapResult{}, errors.New("issuer credentials, redemption account, and timeout are required")
	}
	issuerKey, err := keypair.ParseFull(config.IssuerSecret)
	if err != nil || issuerKey.Address() != config.IssuerAccount {
		return BootstrapResult{}, errors.New("issuer secret does not match the configured issuer account")
	}
	if config.AssetCode == "" {
		config.AssetCode = usecase.KXLMAssetCode
	}
	signers := []Signer{}
	if config.RedemptionSecret != "" {
		signer, err := NewLocalSigner(config.RedemptionSecret)
		if err != nil || signer.Address() != config.RedemptionAccount {
			return BootstrapResult{}, errors.New("redemption secret does not match the configured redemption account")
		}
		signers = append(signers, signer)
	}
	reserveAccount := strings.TrimSpace(config.ReserveAccount)
	if reserveAccount == "" {
		reserveAccount = config.IssuerAccount
	}
	if reserveAccount != config.IssuerAccount && config.ReserveSecret != "" {
		signer, err := NewLocalSigner(config.ReserveSecret)
		if err != nil || signer.Address() != reserveAccount {
			return BootstrapResult{}, errors.New("reserve secret does not match the configured reserve account")
		}
		signers = append(signers, signer)
	}
	client, err := New(Config{HorizonURL: config.HorizonURL, NetworkPassphrase: config.NetworkPassphrase,
		TreasurySecret: config.IssuerSecret, Signers: signers, AllowClawback: true,
		HTTPClient: newBootstrapHTTPClient(config.Timeout), TransactionTimeout: config.Timeout})
	if err != nil {
		return BootstrapResult{}, err
	}
	result := BootstrapResult{}
	issuer, err := client.account(ctx, config.IssuerAccount)
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("reading issuer account: %w", err)
	}
	if !issuer.AuthRevocable || !issuer.AuthClawbackEnabled {
		if err := client.submitOperations(ctx, config.IssuerAccount, []txnbuild.Operation{
			&txnbuild.SetOptions{SetFlags: []txnbuild.AccountFlag{txnbuild.AuthRevocable, txnbuild.AuthClawbackEnabled}},
		}); err != nil {
			return BootstrapResult{}, fmt.Errorf("enabling issuer clawback flags: %w", err)
		}
		result.IssuerFlagsUpdated = true
	}
	startingBalance := strings.TrimSpace(config.StartingBalanceXLM)
	if startingBalance == "" {
		startingBalance = "5"
	}
	redemptionExists, err := client.AccountExists(ctx, config.RedemptionAccount)
	if err != nil {
		return BootstrapResult{}, err
	}
	if !redemptionExists {
		if err := client.submitOperations(ctx, config.IssuerAccount, []txnbuild.Operation{
			&txnbuild.CreateAccount{Destination: config.RedemptionAccount, Amount: startingBalance},
		}); err != nil {
			return BootstrapResult{}, fmt.Errorf("creating redemption account: %w", err)
		}
		result.RedemptionCreated = true
	}
	redemption, err := client.account(ctx, config.RedemptionAccount)
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("reading redemption account: %w", err)
	}
	asset := txnbuild.CreditAsset{Code: config.AssetCode, Issuer: config.IssuerAccount}
	if !redemption.hasClawbackTrustline(config.AssetCode, config.IssuerAccount) {
		trustlineExists := false
		for _, balance := range redemption.CreditBalances {
			if balance.Code == config.AssetCode && balance.Issuer == config.IssuerAccount {
				trustlineExists = true
				break
			}
		}
		if !trustlineExists {
			if strings.TrimSpace(config.RedemptionSecret) == "" {
				return BootstrapResult{}, errors.New("redemption secret is required to create the trustline")
			}
			if err := client.submitOperations(ctx, config.RedemptionAccount, []txnbuild.Operation{
				&txnbuild.ChangeTrust{Line: txnbuild.ChangeTrustAssetWrapper{Asset: asset}, Limit: txnbuild.MaxTrustlineLimit},
			}); err != nil {
				return BootstrapResult{}, fmt.Errorf("creating redemption trustline: %w", err)
			}
			result.TrustlineCreated = true
		}
		flags := []txnbuild.TrustLineFlag{txnbuild.TrustLineClawbackEnabled}
		if config.AssetAuthRequired {
			flags = append(flags, txnbuild.TrustLineAuthorized)
		}
		if err := client.submitOperations(ctx, config.IssuerAccount, []txnbuild.Operation{
			&txnbuild.SetTrustLineFlags{Trustor: config.RedemptionAccount, Asset: asset, SetFlags: flags},
		}); err != nil {
			return BootstrapResult{}, fmt.Errorf("authorizing redemption trustline: %w", err)
		}
		result.TrustlineAuthorized = true
	}
	if reserveAccount != config.IssuerAccount {
		reserveExists, err := client.AccountExists(ctx, reserveAccount)
		if err != nil {
			return BootstrapResult{}, err
		}
		if !reserveExists {
			if strings.TrimSpace(config.ReserveSecret) == "" {
				return BootstrapResult{}, errors.New("reserve secret is required to create the reserve account")
			}
			if err := client.submitOperations(ctx, config.IssuerAccount, []txnbuild.Operation{
				&txnbuild.CreateAccount{Destination: reserveAccount, Amount: startingBalance},
			}); err != nil {
				return BootstrapResult{}, fmt.Errorf("creating reserve account: %w", err)
			}
			result.ReserveCreated = true
		}
	}
	if config.FundReserveStroops > 0 {
		if reserveAccount != config.IssuerAccount {
			amount, err := stroopsToDecimal(config.FundReserveStroops)
			if err != nil {
				return BootstrapResult{}, err
			}
			if err := client.submitOperations(ctx, config.IssuerAccount, []txnbuild.Operation{
				&txnbuild.Payment{Destination: reserveAccount, Amount: amount, Asset: txnbuild.NativeAsset{}},
			}); err != nil {
				return BootstrapResult{}, fmt.Errorf("funding native XLM reserve: %w", err)
			}
		}
		// When the issuer is also the reserve, the XLM is already present; the
		// operator only needs to record the credit against the reserve ledger.
		result.ReserveFundedStroops = config.FundReserveStroops
	}
	return result, nil
}

func (c *Client) AccountExists(ctx context.Context, account string) (bool, error) {
	request, err := c.request(ctx, "GET", "/accounts/"+account, nil)
	if err != nil {
		return false, err
	}
	status, _, err := c.do(request)
	if err != nil {
		return false, err
	}
	if status == 404 {
		return false, nil
	}
	if status < 200 || status >= 300 {
		return false, fmt.Errorf("reading Stellar account %s: status %d", account, status)
	}
	return true, nil
}

func (c *Client) submitOperations(ctx context.Context, sourceAccount string, operations []txnbuild.Operation) error {
	account, err := c.account(ctx, sourceAccount)
	if err != nil {
		return err
	}
	if c.signerByAddr[sourceAccount] == nil {
		return errors.New("no signer configured for Stellar operation source")
	}
	source := txnbuild.NewSimpleAccount(sourceAccount, account.Sequence)
	transaction, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount: &source, IncrementSequenceNum: true, Operations: operations,
		BaseFee: c.baseFee(ctx), Preconditions: txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(int64(c.txTimeout.Seconds()))},
	})
	if err != nil {
		return fmt.Errorf("building bootstrap transaction: %w", err)
	}
	signed, err := c.sign(ctx, transaction)
	if err != nil {
		return err
	}
	hash, err := signed.HashHex(c.passphrase)
	if err != nil {
		return err
	}
	envelope, err := signed.Base64()
	if err != nil {
		return err
	}
	submission, err := c.Submit(ctx, usecase.BuiltTransaction{Hash: hash, Envelope: envelope})
	if err != nil {
		return err
	}
	if submission.Result != usecase.SubmissionConfirmed {
		return fmt.Errorf("bootstrap transaction not confirmed: %s", submission.SafeError)
	}
	return nil
}

func newBootstrapHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

func stroopsToDecimal(stroops int64) (string, error) {
	if stroops <= 0 {
		return "", errors.New("reserve funding must be positive")
	}
	return strconv.FormatInt(stroops/10_000_000, 10) + "." + fmt.Sprintf("%07d", stroops%10_000_000), nil
}
