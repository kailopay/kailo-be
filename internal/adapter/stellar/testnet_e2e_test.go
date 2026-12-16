package stellar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// TestTestnetAutomaticRedemptionE2E is the optional Stellar testnet proof for
// automatic native-XLM delivery. It is skipped unless STELLAR_TESTNET_E2E=1 and
// the operational secrets/accounts are present. It never prints secrets.
//
// Required environment:
//
//	STELLAR_TESTNET_E2E=1
//	STELLAR_TREASURY_SECRET, STELLAR_TREASURY_ACCOUNT
//	STELLAR_REDEMPTION_ACCOUNT
//	STELLAR_RESERVE_ACCOUNT (optional; defaults to issuer)
//	STELLAR_RESERVE_SECRET (required only when reserve differs)
func TestTestnetAutomaticRedemptionE2E(t *testing.T) {
	if os.Getenv("STELLAR_TESTNET_E2E") != "1" {
		t.Skip("STELLAR_TESTNET_E2E is not set")
	}
	issuerSecret := os.Getenv("STELLAR_TREASURY_SECRET")
	issuerAccount := os.Getenv("STELLAR_TREASURY_ACCOUNT")
	redemption := os.Getenv("STELLAR_REDEMPTION_ACCOUNT")
	reserve := os.Getenv("STELLAR_RESERVE_ACCOUNT")
	if reserve == "" {
		reserve = issuerAccount
	}
	if issuerSecret == "" || issuerAccount == "" || redemption == "" {
		t.Fatal("issuer and redemption testnet configuration is required")
	}
	signers := []Signer{}
	if reserve != issuerAccount {
		reserveSigner, err := NewLocalSigner(os.Getenv("STELLAR_RESERVE_SECRET"))
		if err != nil {
			t.Fatal("STELLAR_RESERVE_SECRET is required for a separated reserve account")
		}
		signers = append(signers, reserveSigner)
	}
	client, err := New(Config{HorizonURL: "https://horizon-testnet.stellar.org",
		NetworkPassphrase: "Test SDF Network ; September 2015", TreasurySecret: issuerSecret, Signers: signers,
		ExpectedSignerAddress: issuerAccount, AllowClawback: true,
		HTTPClient: &http.Client{Timeout: 20 * time.Second}, TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	buyer := keypair.MustRandom()
	if err := client.submitOperations(ctx, issuerAccount, []txnbuild.Operation{
		&txnbuild.CreateAccount{Destination: buyer.Address(), Amount: "2"},
	}); err != nil {
		t.Fatalf("creating testnet buyer: %v", err)
	}
	buyerBefore := testnetNativeBalance(t, ctx, client, buyer.Address())
	supplyBefore := testnetKXLMSupply(t, ctx, client, issuerAccount)
	redemptionBefore := testnetKXLMBalance(t, ctx, client, redemption, issuerAccount)

	const amount = entity.Stroops(10_000_000)
	built, err := client.Build(ctx, usecase.Transfer{OrderID: "testnet-e2e-1", Source: issuerAccount,
		Destination: buyer.Address(), AssetCode: usecase.NativeXLMAssetCode, Amount: amount,
		RedemptionAccount: redemption, ReserveAccount: reserve})
	if err != nil {
		t.Fatalf("building native redemption: %v", err)
	}
	submission, err := client.Submit(ctx, built)
	if err != nil || submission.Result != usecase.SubmissionConfirmed {
		t.Fatalf("native redemption not confirmed: %v/%s", err, submission.SafeError)
	}
	buyerAfter := testnetNativeBalance(t, ctx, client, buyer.Address())
	if buyerAfter-buyerBefore != int64(amount) {
		t.Fatalf("buyer native balance delta = %d, want %d", buyerAfter-buyerBefore, amount)
	}
	if balance := testnetKXLMBalance(t, ctx, client, redemption, issuerAccount); balance != redemptionBefore {
		t.Fatalf("redemption KXLM balance = %d, want %d", balance, redemptionBefore)
	}
	if supply := testnetKXLMSupply(t, ctx, client, issuerAccount); supply != supplyBefore {
		t.Fatalf("KXLM supply changed from %d to %d", supplyBefore, supply)
	}

	// A delivery that cannot be funded must not leave KXLM at redemption or
	// change supply. Use an amount far above the issuer balance so Horizon
	// rejects the transaction atomically.
	failing := usecase.Transfer{OrderID: "testnet-e2e-2", Source: issuerAccount, Destination: buyer.Address(),
		AssetCode: usecase.NativeXLMAssetCode, Amount: 9_000_000_000_000_000, RedemptionAccount: redemption, ReserveAccount: reserve}
	failingBuilt, buildErr := client.Build(ctx, failing)
	if buildErr == nil {
		if result, submitErr := client.Submit(ctx, failingBuilt); submitErr != nil || result.Result == usecase.SubmissionConfirmed {
			t.Fatalf("oversized native redemption unexpectedly confirmed: %v/%s", submitErr, result.SafeError)
		}
	}
	if balance := testnetKXLMBalance(t, ctx, client, redemption, issuerAccount); balance != redemptionBefore {
		t.Fatalf("failed delivery left KXLM at redemption: %d", balance)
	}
	if supply := testnetKXLMSupply(t, ctx, client, issuerAccount); supply != supplyBefore {
		t.Fatalf("failed delivery changed KXLM supply from %d to %d", supplyBefore, supply)
	}
}

// Aliases keep the test independent of txnbuild import churn in the adapter.

func testnetNativeBalance(t *testing.T, ctx context.Context, client *Client, account string) int64 {
	t.Helper()
	result, err := client.account(ctx, account)
	if err != nil {
		t.Fatalf("reading native balance: %v", err)
	}
	return result.NativeBalance
}

func testnetKXLMBalance(t *testing.T, ctx context.Context, client *Client, account, issuer string) int64 {
	t.Helper()
	request, err := client.request(ctx, http.MethodGet, "/accounts/"+account, nil)
	if err != nil {
		t.Fatal(err)
	}
	status, body, err := client.do(request)
	if err != nil || status != http.StatusOK {
		t.Fatalf("reading account balances: status=%d err=%v", status, err)
	}
	var payload struct {
		Balances []struct {
			AssetCode string `json:"asset_code"`
			Issuer    string `json:"asset_issuer"`
			Balance   string `json:"balance"`
		} `json:"balances"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	for _, balance := range payload.Balances {
		if balance.AssetCode == usecase.KXLMAssetCode && balance.Issuer == issuer {
			value, err := strconv.ParseFloat(balance.Balance, 64)
			if err != nil {
				t.Fatal(err)
			}
			return int64(value * 10_000_000)
		}
	}
	return 0
}

func testnetKXLMSupply(t *testing.T, ctx context.Context, client *Client, issuer string) int64 {
	t.Helper()
	request, err := client.request(ctx, http.MethodGet,
		fmt.Sprintf("/assets?asset_code=%s&asset_issuer=%s", usecase.KXLMAssetCode, issuer), nil)
	if err != nil {
		t.Fatal(err)
	}
	status, body, err := client.do(request)
	if err != nil || status != http.StatusOK {
		t.Fatalf("reading KXLM supply: status=%d err=%v", status, err)
	}
	var payload struct {
		Embedded struct {
			Records []struct {
				Amount string `json:"amount"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Embedded.Records) == 0 {
		return 0
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(payload.Embedded.Records[0].Amount), 64)
	if err != nil {
		t.Fatal(err)
	}
	return int64(value * 10_000_000)
}
