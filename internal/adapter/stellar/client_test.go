package stellar

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

func TestBuildCreatesSignedNativeXLMTransaction(t *testing.T) {
	var rawSeed [32]byte
	copy(rawSeed[:], []byte("kailopay-week-one-test-seed"))
	sourceKey, err := keypair.FromRawSeed(rawSeed)
	if err != nil {
		t.Fatal(err)
	}
	secret := sourceKey.Seed()
	source := sourceKey.Address()
	destination := keypair.MustRandom().Address()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts/"+source {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"sequence":"12345","balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: secret, HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	built, err := client.Build(context.Background(), usecase.Transfer{OrderID: "order-1", Source: source, Destination: destination, Amount: 10_000_000})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if built.Hash == "" || built.Envelope == "" {
		t.Fatalf("built = %+v", built)
	}
}

func newSigningTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	var rawSeed [32]byte
	copy(rawSeed[:], []byte("kailopay-week-one-test-seed"))
	sourceKey, err := keypair.FromRawSeed(rawSeed)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: sourceKey.Seed(), HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestSubmitClassifiesHorizonRejections(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantResult usecase.SubmissionResult
		wantError  string
	}{
		{
			name:       "sequence conflict is retryable",
			status:     http.StatusBadRequest,
			body:       `{"type":"https://stellar.org/horizon-errors/transaction_failed","title":"Transaction Failed","status":400,"detail":"The transaction failed when submitted to the stellar network.","extras":{"envelope_xdr":"AAAA","result_codes":{"transaction":"tx_bad_seq","operations":["op_bad_seq"]},"result_xdr":"AAAAAAAAAGT////7AAAAAA=="}}`,
			wantResult: usecase.SubmissionRetryable,
			wantError:  "Stellar sequence conflict",
		},
		{
			name:       "insufficient fee is retryable",
			status:     http.StatusBadRequest,
			body:       `{"type":"https://stellar.org/horizon-errors/transaction_failed","title":"Transaction Failed","status":400,"detail":"The transaction failed when submitted to the stellar network.","extras":{"envelope_xdr":"AAAA","result_codes":{"transaction":"tx_insufficient_fee"},"result_xdr":"AAAAAAAAAGT////5AAAAAA=="}}`,
			wantResult: usecase.SubmissionRetryable,
			wantError:  "Stellar fee too low",
		},
		{
			name:       "too late is retryable",
			status:     http.StatusBadRequest,
			body:       `{"type":"https://stellar.org/horizon-errors/transaction_failed","title":"Transaction Failed","status":400,"detail":"The transaction failed when submitted to the stellar network.","extras":{"envelope_xdr":"AAAA","result_codes":{"transaction":"tx_too_late"},"result_xdr":"AAAAAAAAAGT////4AAAAAA=="}}`,
			wantResult: usecase.SubmissionRetryable,
			wantError:  "Stellar transaction time bounds expired",
		},
		{
			name:       "rate limit is retryable",
			status:     http.StatusTooManyRequests,
			body:       `{"type":"https://stellar.org/horizon-errors/rate_limit_exceeded","title":"Rate Limit Exceeded","status":429,"detail":"The rate limit for the requesting IP address is over its alloted limit."}`,
			wantResult: usecase.SubmissionRetryable,
			wantError:  "Horizon rate limited",
		},
		{
			name:       "other rejection is permanent",
			status:     http.StatusBadRequest,
			body:       `{"type":"https://stellar.org/horizon-errors/transaction_failed","title":"Transaction Failed","status":400,"detail":"The transaction failed when submitted to the stellar network.","extras":{"envelope_xdr":"AAAA","result_codes":{"transaction":"tx_failed","operations":["op_no_destination"]},"result_xdr":"AAAAAAAAAGT/////AAAAAEAAAAAAAAAAB/////QAAAAA="}}`,
			wantResult: usecase.SubmissionPermanent,
			wantError:  "Stellar transaction rejected",
		},
		{
			name:       "server error is unknown",
			status:     http.StatusBadGateway,
			body:       `{"type":"https://stellar.org/horizon-errors/server_error","title":"Internal Server Error","status":502}`,
			wantResult: usecase.SubmissionUnknown,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			client := newSigningTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(testCase.status)
				_, _ = fmt.Fprint(w, testCase.body)
			})
			submission, err := client.Submit(context.Background(), usecase.BuiltTransaction{Hash: "hash-1", Envelope: "envelope"})
			if err != nil {
				t.Fatalf("Submit() error = %v", err)
			}
			if submission.Result != testCase.wantResult {
				t.Fatalf("result = %q, want %q (safe=%q)", submission.Result, testCase.wantResult, submission.SafeError)
			}
			if testCase.wantError != "" && submission.SafeError != testCase.wantError {
				t.Fatalf("safe error = %q, want %q", submission.SafeError, testCase.wantError)
			}
		})
	}
}

func TestFindByHashVerifiesReturnedTransaction(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantResult usecase.SubmissionResult
	}{
		{"confirmed success", `{"hash":"hash-1","created_at":"2026-08-22T00:00:00Z","successful":true}`, usecase.SubmissionConfirmed},
		{"failed transaction", `{"hash":"hash-1","successful":false}`, usecase.SubmissionPermanent},
		{"hash mismatch stays unknown", `{"hash":"hash-other","successful":true}`, usecase.SubmissionUnknown},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			client := newSigningTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprint(w, testCase.body)
			})
			submission, err := client.FindByHash(context.Background(), "hash-1")
			if err != nil {
				t.Fatalf("FindByHash() error = %v", err)
			}
			if submission.Result != testCase.wantResult {
				t.Fatalf("result = %q, want %q", submission.Result, testCase.wantResult)
			}
		})
	}
}

func TestRecentPaymentsParsesNativeAndCreditPaymentsWithMemos(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/accounts/GDEPOSIT/payments":
			if r.URL.Query().Get("order") != "desc" {
				t.Errorf("payments order = %q", r.URL.Query().Get("order"))
			}
			_, _ = fmt.Fprint(w, `{"_embedded":{"records":[
				{"type":"payment","transaction_hash":"hash-1","from":"GUSER","to":"GDEPOSIT","asset_type":"native","amount":"40.0000000"},
				{"type":"payment","transaction_hash":"hash-2","from":"GUSER","to":"GOTHER","asset_type":"credit_alphanum4","amount":"1.0000000"},
				{"type":"payment","transaction_hash":"hash-4","from":"GUSER","to":"GDEPOSIT","asset_type":"credit_alphanum4","asset_code":"KXLM","asset_issuer":"GISSUER","amount":"40.0000000"},
				{"type":"create_account","transaction_hash":"hash-3","asset_type":"native"}
			]}}`)
		case r.URL.Path == "/transactions/hash-1":
			_, _ = fmt.Fprint(w, `{"memo":"offorder-1","successful":true,"created_at":"2026-08-24T01:00:00Z"}`)
		case r.URL.Path == "/transactions/hash-4":
			_, _ = fmt.Fprint(w, `{"memo":"offorder-2","successful":true,"created_at":"2026-08-24T01:01:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewBalanceReader(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	payments, err := client.RecentPayments(context.Background(), "GDEPOSIT", 20)
	if err != nil {
		t.Fatalf("RecentPayments() error = %v", err)
	}
	if len(payments) != 2 {
		t.Fatalf("payments = %d, want native and KXLM payments", len(payments))
	}
	payment := payments[0]
	if payment.TransactionHash != "hash-1" || payment.To != "GDEPOSIT" || payment.Amount != 400_000_000 ||
		payment.Memo != "offorder-1" || payment.LedgerAt.IsZero() {
		t.Fatalf("payment = %+v", payment)
	}
	creditPayment := payments[1]
	if creditPayment.TransactionHash != "hash-4" || creditPayment.To != "GDEPOSIT" || creditPayment.AssetCode != "KXLM" ||
		creditPayment.AssetIssuer != "GISSUER" || creditPayment.Amount != 400_000_000 || creditPayment.Memo != "offorder-2" {
		t.Fatalf("credit payment = %+v", creditPayment)
	}
}

func TestRecentPaymentsAfterPagesWithCursor(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts/GDEPOSIT/payments" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("order") != "asc" {
			t.Errorf("payments order = %q, want asc", r.URL.Query().Get("order"))
		}
		cursor := r.URL.Query().Get("cursor")
		seen = append(seen, cursor)
		switch cursor {
		case "":
			_, _ = fmt.Fprint(w, `{"_embedded":{"records":[
				{"paging_token":"tok-1","type":"payment","transaction_hash":"hash-1","from":"GUSER","to":"GDEPOSIT","asset_type":"credit_alphanum4","asset_code":"KXLM","asset_issuer":"GISSUER","amount":"40.0000000","transaction":{"memo":"offorder-1","successful":true,"created_at":"2026-08-24T01:00:00Z"}}
			]}}`)
		case "tok-1":
			_, _ = fmt.Fprint(w, `{"_embedded":{"records":[
				{"paging_token":"tok-2","type":"payment","transaction_hash":"hash-2","from":"GUSER","to":"GDEPOSIT","asset_type":"credit_alphanum4","asset_code":"KXLM","asset_issuer":"GISSUER","amount":"40.0000000","transaction":{"memo":"offorder-2","successful":true,"created_at":"2026-08-24T01:01:00Z"}}
			]}}`)
		default:
			_, _ = fmt.Fprint(w, `{"_embedded":{"records":[]}}`)
		}
	}))
	defer server.Close()

	client, err := NewBalanceReader(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	first, next, err := client.RecentPaymentsAfter(context.Background(), "GDEPOSIT", "", 200)
	if err != nil {
		t.Fatalf("RecentPaymentsAfter() error = %v", err)
	}
	if len(first) != 1 || first[0].Memo != "offorder-1" || next != "tok-1" {
		t.Fatalf("first page = %+v next=%q", first, next)
	}
	second, next, err := client.RecentPaymentsAfter(context.Background(), "GDEPOSIT", next, 200)
	if err != nil {
		t.Fatalf("second RecentPaymentsAfter() error = %v", err)
	}
	if len(second) != 1 || second[0].Memo != "offorder-2" || next != "tok-2" {
		t.Fatalf("second page = %+v next=%q", second, next)
	}
	if len(seen) != 2 || seen[0] != "" || seen[1] != "tok-1" {
		t.Fatalf("cursors = %v, want empty then tok-1", seen)
	}
}

func TestBuildUsesCappedHorizonFeeStatistics(t *testing.T) {
	var rawSeed [32]byte
	copy(rawSeed[:], []byte("kailopay-fee-stats-test-seed"))
	sourceKey, err := keypair.FromRawSeed(rawSeed)
	if err != nil {
		t.Fatal(err)
	}
	destination := keypair.MustRandom().Address()
	charged := "700"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/" + sourceKey.Address():
			_, _ = fmt.Fprint(w, `{"sequence":"12345","balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
		case "/fee_stats":
			_, _ = fmt.Fprintf(w, `{"fee_charged":{"p90":%q,"mode":"100"}}`, charged)
		default:
			t.Errorf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: sourceKey.Seed(), ExpectedSignerAddress: sourceKey.Address(),
		HTTPClient: server.Client(), TransactionTimeout: time.Minute, MaxBaseFee: 1000})
	if err != nil {
		t.Fatal(err)
	}
	built, err := client.Build(context.Background(), usecase.Transfer{OrderID: "order-fee", Source: sourceKey.Address(),
		Destination: destination, Amount: 10_000_000})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	parsed, err := txnbuild.TransactionFromXDR(built.Envelope)
	if err != nil {
		t.Fatalf("TransactionFromXDR() error = %v", err)
	}
	tx, ok := parsed.Transaction()
	if !ok {
		t.Fatal("envelope is not a classic transaction")
	}
	if tx.BaseFee() != 700 {
		t.Fatalf("base fee = %d, want 700", tx.BaseFee())
	}

	charged = "5000"
	client.feeMu.Lock()
	client.feeExpires = time.Time{}
	client.feeMu.Unlock()
	built, err = client.Build(context.Background(), usecase.Transfer{OrderID: "order-fee-cap", Source: sourceKey.Address(),
		Destination: destination, Amount: 10_000_000})
	if err != nil {
		t.Fatalf("Build(capped) error = %v", err)
	}
	parsed, _ = txnbuild.TransactionFromXDR(built.Envelope)
	tx, _ = parsed.Transaction()
	if tx.BaseFee() != 1000 {
		t.Fatalf("capped base fee = %d, want 1000", tx.BaseFee())
	}
}

func TestNewRejectsMismatchedSignerAndMissingNetwork(t *testing.T) {
	source := keypair.MustRandom()
	other := keypair.MustRandom().Address()
	base := Config{HorizonURL: "https://horizon-testnet.stellar.org", NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: source.Seed(), HTTPClient: http.DefaultClient, TransactionTimeout: time.Minute}

	mismatched := base
	mismatched.ExpectedSignerAddress = other
	if _, err := New(mismatched); err == nil {
		t.Fatal("New() accepted a secret for a different account")
	}
	noNetwork := base
	noNetwork.NetworkPassphrase = ""
	if _, err := New(noNetwork); err == nil {
		t.Fatal("New() accepted a missing network passphrase")
	}
	badSecret := base
	badSecret.TreasurySecret = "not-a-secret"
	if _, err := New(badSecret); err == nil {
		t.Fatal("New() accepted an invalid signing secret")
	}
	if _, err := New(base); err != nil {
		t.Fatalf("New(valid) error = %v", err)
	}
}

func TestBuildSignsWithTheSecondaryTreasuryKey(t *testing.T) {
	primary := keypair.MustRandom()
	secondary := keypair.MustRandom()
	destination := keypair.MustRandom().Address()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"sequence":"12345","balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: primary.Seed(), SecondarySecret: secondary.Seed(), ExpectedSignerAddress: primary.Address(),
		HTTPClient: server.Client(), TransactionTimeout: time.Minute})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	built, err := client.Build(context.Background(), usecase.Transfer{OrderID: "order-ms", Source: primary.Address(),
		Destination: destination, Amount: 10_000_000})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	parsed, err := txnbuild.TransactionFromXDR(built.Envelope)
	if err != nil {
		t.Fatalf("TransactionFromXDR() error = %v", err)
	}
	tx, ok := parsed.Transaction()
	if !ok {
		t.Fatal("envelope is not a classic transaction")
	}
	if len(tx.Signatures()) != 2 {
		t.Fatalf("signatures = %d, want 2", len(tx.Signatures()))
	}

	duplicate := Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: primary.Seed(), SecondarySecret: primary.Seed(), HTTPClient: server.Client(), TransactionTimeout: time.Minute}
	if _, err := New(duplicate); err == nil {
		t.Fatal("New() accepted the same key twice")
	}
}

func TestBuildRejectsClawbackWhenDisabled(t *testing.T) {
	source := keypair.MustRandom()
	holder := keypair.MustRandom().Address()
	issuer := source.Address()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sequence":"12345","flags":{"auth_revocable":true,"auth_clawback_enabled":true},"balances":[{"asset_type":"native","balance":"100.0000000","selling_liabilities":"0.0000000"}]}`)
	}))
	defer server.Close()
	client, err := New(Config{HorizonURL: server.URL, NetworkPassphrase: "Test SDF Network ; September 2015",
		TreasurySecret: source.Seed(), ExpectedSignerAddress: issuer, HTTPClient: server.Client(), TransactionTimeout: time.Minute,
		AllowClawback: false})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Build(context.Background(), usecase.Transfer{OrderID: "order-claw", Source: issuer,
		AssetCode: usecase.KXLMAssetCode, AssetIssuer: issuer, ClawbackFrom: holder, Amount: 10_000_000})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("Build(clawback) error = %v, want disabled", err)
	}
}
