package stellar

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

func TestBuildNativeRedemptionIsOneAtomicIssueClawbackPayTransaction(t *testing.T) {
	issuerKey := keypair.MustRandom()
	reserveKey := keypair.MustRandom()
	redemption := keypair.MustRandom().Address()
	destination := keypair.MustRandom().Address()
	reserveSigner, err := NewLocalSigner(reserveKey.Seed())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/" + issuerKey.Address():
			_, _ = fmt.Fprint(w, `{"sequence":"12345","flags":{"auth_revocable":true,"auth_clawback_enabled":true},"balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
		case "/accounts/" + redemption:
			_, _ = fmt.Fprintf(w, `{"sequence":"99","balances":[{"asset_type":"native","balance":"10.0000000","selling_liabilities":"0.0000000"},{"asset_type":"credit_alphanum4","asset_code":"KXLM","asset_issuer":"%s","balance":"0.0000000","is_authorized":true,"is_clawback_enabled":true}]}`, issuerKey.Address())
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: issuerKey.Seed(), Signers: []Signer{reserveSigner},
		ExpectedSignerAddress: issuerKey.Address(), AllowClawback: true,
		HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	built, err := client.Build(context.Background(), usecase.Transfer{
		OrderID: "order-native-1", Source: issuerKey.Address(), Destination: destination,
		AssetCode: usecase.NativeXLMAssetCode, Amount: 10_000_000,
		RedemptionAccount: redemption, ReserveAccount: reserveKey.Address(),
	})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	parsed, err := txnbuild.TransactionFromXDR(built.Envelope)
	if err != nil {
		t.Fatalf("TransactionFromXDR() error = %v", err)
	}
	transaction, ok := parsed.Transaction()
	if !ok {
		t.Fatal("envelope is not a classic transaction")
	}
	operations := transaction.Operations()
	if len(operations) != 3 {
		t.Fatalf("operations = %d, want issue, clawback, pay", len(operations))
	}
	issue, ok := operations[0].(*txnbuild.Payment)
	if !ok || issue.Destination != redemption {
		t.Fatalf("operation[0] = %T, want KXLM payment to redemption account", operations[0])
	}
	if asset, ok := issue.Asset.(txnbuild.CreditAsset); !ok || asset.Code != usecase.KXLMAssetCode || asset.Issuer != issuerKey.Address() {
		t.Fatalf("operation[0] asset = %#v, want KXLM issued by source", issue.Asset)
	}
	clawback, ok := operations[1].(*txnbuild.Clawback)
	if !ok || clawback.From != redemption {
		t.Fatalf("operation[1] = %T, want clawback from redemption account", operations[1])
	}
	pay, ok := operations[2].(*txnbuild.Payment)
	if !ok || pay.Destination != destination || !pay.Asset.IsNative() {
		t.Fatalf("operation[2] = %#v, want native XLM payment to buyer", operations[2])
	}
	if pay.SourceAccount != reserveKey.Address() {
		t.Fatalf("native payment source = %q, want reserve account", pay.SourceAccount)
	}
	if len(transaction.Signatures()) != 2 {
		t.Fatalf("signatures = %d, want issuer and reserve", len(transaction.Signatures()))
	}
}

func TestBuildNativeRedemptionRequiresReserveSigner(t *testing.T) {
	issuerKey := keypair.MustRandom()
	redemption := keypair.MustRandom().Address()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sequence":"12345","flags":{"auth_revocable":true,"auth_clawback_enabled":true},"balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"},{"asset_type":"credit_alphanum4","asset_code":"KXLM","asset_issuer":"%s","balance":"0.0000000","is_authorized":true,"is_clawback_enabled":true}]}`, issuerKey.Address())
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: issuerKey.Seed(), AllowClawback: true,
		HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Build(context.Background(), usecase.Transfer{OrderID: "order-native-2", Source: issuerKey.Address(),
		Destination: keypair.MustRandom().Address(), AssetCode: usecase.NativeXLMAssetCode, Amount: 10_000_000,
		RedemptionAccount: redemption, ReserveAccount: keypair.MustRandom().Address()})
	if err == nil {
		t.Fatal("Build() accepted a separated reserve account without a signer")
	}
}

func TestBuildNativeRedemptionRejectsMissingClawbackTrustline(t *testing.T) {
	issuerKey := keypair.MustRandom()
	redemption := keypair.MustRandom().Address()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/" + issuerKey.Address():
			_, _ = fmt.Fprint(w, `{"sequence":"12345","flags":{"auth_revocable":true,"auth_clawback_enabled":true},"balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
		default:
			_, _ = fmt.Fprint(w, `{"sequence":"99","balances":[{"asset_type":"native","balance":"10.0000000","selling_liabilities":"0.0000000"}]}`)
		}
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: issuerKey.Seed(), AllowClawback: true,
		HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Build(context.Background(), usecase.Transfer{OrderID: "order-native-3", Source: issuerKey.Address(),
		Destination: keypair.MustRandom().Address(), AssetCode: usecase.NativeXLMAssetCode, Amount: 10_000_000,
		RedemptionAccount: redemption})
	if err == nil {
		t.Fatal("Build() accepted a redemption account without a clawback trustline")
	}
}
