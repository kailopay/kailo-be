package stellar

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

const sep10TestNetwork = "Test SDF Network ; September 2015"

func sep10TestKey(t *testing.T, seed string) *keypair.Full {
	t.Helper()
	var raw [32]byte
	copy(raw[:], []byte(seed))
	key, err := keypair.FromRawSeed(raw)
	if err != nil {
		t.Fatalf("FromRawSeed() error = %v", err)
	}
	return key
}

func newSEP10SignerForTest(t *testing.T, network, homeDomain string) *SEP10Signer {
	t.Helper()
	server := sep10TestKey(t, "sep10-server-test-seed")
	signer, err := NewSEP10Signer(SEP10SignerConfig{
		ServerSecret: server.Seed(), Network: network, WebAuthDomain: "anchor.example.com",
		HomeDomain: homeDomain, Timebound: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewSEP10Signer() error = %v", err)
	}
	return signer
}

func signedSEP10Challenge(t *testing.T, signer *SEP10Signer, client *keypair.Full) string {
	t.Helper()
	challenge, _, err := signer.BuildChallenge(client.Address(), "", "")
	if err != nil {
		t.Fatalf("BuildChallenge() error = %v", err)
	}
	return signSEP10Challenge(t, challenge, client)
}

func signSEP10Challenge(t *testing.T, challenge string, client *keypair.Full) string {
	t.Helper()
	generic, err := txnbuild.TransactionFromXDR(challenge)
	if err != nil {
		t.Fatalf("TransactionFromXDR() error = %v", err)
	}
	tx, ok := generic.Transaction()
	if !ok {
		t.Fatal("challenge is not a classic transaction")
	}
	signed, err := tx.Sign(sep10TestNetwork, client)
	if err != nil {
		t.Fatalf("Sign() error = %v", err)
	}
	encoded, err := signed.Base64()
	if err != nil {
		t.Fatalf("Base64() error = %v", err)
	}
	return encoded
}

func TestSEP10SignerBuildsAndVerifiesClassicWalletChallenge(t *testing.T) {
	server := sep10TestKey(t, "sep10-server-test-seed")
	client := sep10TestKey(t, "sep10-client-test-seed")
	signer := newSEP10SignerForTest(t, sep10TestNetwork, "anchor.example.com")
	challenge, hash, err := signer.BuildChallenge(client.Address(), "", "")
	if err != nil {
		t.Fatalf("BuildChallenge() error = %v", err)
	}
	if challenge == "" || len(hash) != 32 || signer.ServerAccount() != server.Address() {
		t.Fatalf("challenge/hash/server = %q/%d/%q", challenge, len(hash), signer.ServerAccount())
	}
	signed := signSEP10Challenge(t, challenge, client)
	account, memo, _, verifiedHash, err := signer.VerifyChallenge(context.Background(), signed)
	if err != nil {
		t.Fatalf("VerifyChallenge() error = %v", err)
	}
	if account != client.Address() || memo != "" || string(verifiedHash) != string(hash) {
		t.Fatalf("verified account/hash = %q/%x, want %q/%x", account, verifiedHash, client.Address(), hash)
	}
}

func TestSEP10SignerRejectsWrongNetworkHomeDomainAndSignature(t *testing.T) {
	client := sep10TestKey(t, "sep10-client-test-seed")
	signer := newSEP10SignerForTest(t, sep10TestNetwork, "anchor.example.com")
	signed := signedSEP10Challenge(t, signer, client)

	wrongNetwork := newSEP10SignerForTest(t, "Public Global Stellar Network ; September 2015", "anchor.example.com")
	if _, _, _, _, err := wrongNetwork.VerifyChallenge(context.Background(), signed); err == nil {
		t.Fatal("VerifyChallenge() error = nil for wrong network")
	}
	wrongDomain := newSEP10SignerForTest(t, sep10TestNetwork, "other.example.com")
	if _, _, _, _, err := wrongDomain.VerifyChallenge(context.Background(), signed); err == nil {
		t.Fatal("VerifyChallenge() error = nil for wrong home domain")
	}
	wrongClient := sep10TestKey(t, "sep10-other-client-seed")
	challenge, _, err := signer.BuildChallenge(client.Address(), "", "")
	if err != nil {
		t.Fatalf("BuildChallenge() error = %v", err)
	}
	invalid := signSEP10Challenge(t, challenge, wrongClient)
	if _, _, _, _, err := signer.VerifyChallenge(context.Background(), invalid); err == nil {
		t.Fatal("VerifyChallenge() error = nil for invalid wallet signature")
	}
}

type sep10AccountLoaderFake struct {
	signers   map[string]int32
	threshold uint8
	exists    bool
	err       error
}

func (f sep10AccountLoaderFake) LoadSigners(context.Context, string) (map[string]int32, uint8, bool, error) {
	return f.signers, f.threshold, f.exists, f.err
}

func TestSEP10SignerSupportsMemoAccountsAndMuxedAccounts(t *testing.T) {
	client := sep10TestKey(t, "sep10-client-test-seed")
	signer := newSEP10SignerForTest(t, sep10TestNetwork, "anchor.example.com")

	challenge, _, err := signer.BuildChallenge(client.Address(), "4242", "")
	if err != nil {
		t.Fatalf("BuildChallenge(memo) error = %v", err)
	}
	account, memo, _, _, err := signer.VerifyChallenge(context.Background(), signSEP10Challenge(t, challenge, client))
	if err != nil || account != client.Address() || memo != "4242" {
		t.Fatalf("VerifyChallenge(memo) = %q/%q/%v", account, memo, err)
	}

	accountID := xdr.MustAddress(client.Address())
	muxed := xdr.MuxedAccount{
		Type:     xdr.CryptoKeyTypeKeyTypeMuxedEd25519,
		Med25519: &xdr.MuxedAccountMed25519{Id: 7, Ed25519: *accountID.Ed25519},
	}
	muxedAddress, err := muxed.GetAddress()
	if err != nil {
		t.Fatalf("muxed GetAddress() error = %v", err)
	}
	challenge, _, err = signer.BuildChallenge(muxedAddress, "", "")
	if err != nil {
		t.Fatalf("BuildChallenge(muxed) error = %v", err)
	}
	account, memo, _, _, err = signer.VerifyChallenge(context.Background(), signSEP10Challenge(t, challenge, client))
	if err != nil || account != muxedAddress || memo != "" {
		t.Fatalf("VerifyChallenge(muxed) = %q/%q/%v", account, memo, err)
	}
}

func TestSEP10SignerRequiresOnChainThresholdAndExcludesServerSigner(t *testing.T) {
	server := sep10TestKey(t, "sep10-server-test-seed")
	client := sep10TestKey(t, "sep10-client-test-seed")
	signer, err := NewSEP10Signer(SEP10SignerConfig{
		ServerSecret: server.Seed(), Network: sep10TestNetwork, WebAuthDomain: "anchor.example.com",
		HomeDomain: "anchor.example.com", Timebound: 5 * time.Minute,
		AccountLoader: sep10AccountLoaderFake{
			exists:    true,
			threshold: 2,
			// The server key has enough weight, but it must never count toward
			// the client threshold: a server signature is already present.
			signers: map[string]int32{server.Address(): 2, client.Address(): 1},
		},
	})
	if err != nil {
		t.Fatalf("NewSEP10Signer() error = %v", err)
	}
	challenge, _, err := signer.BuildChallenge(client.Address(), "", "")
	if err != nil {
		t.Fatalf("BuildChallenge() error = %v", err)
	}
	if _, _, _, _, err := signer.VerifyChallenge(context.Background(), signSEP10Challenge(t, challenge, client)); err == nil {
		t.Fatal("VerifyChallenge() error = nil when only the client signer meets weight 1")
	}
}

type sep10ClientDomainFake struct {
	key string
	err error
}

func (f sep10ClientDomainFake) SigningKey(context.Context, string) (string, error) {
	return f.key, f.err
}

func newSEP10SignerWithClientDomain(t *testing.T, resolver SEP10ClientDomainKeyResolver) *SEP10Signer {
	t.Helper()
	server := sep10TestKey(t, "sep10-server-test-seed")
	signer, err := NewSEP10Signer(SEP10SignerConfig{
		ServerSecret: server.Seed(), Network: sep10TestNetwork, WebAuthDomain: "anchor.example.com",
		HomeDomain: "anchor.example.com", Timebound: 5 * time.Minute,
		ClientDomains: resolver,
	})
	if err != nil {
		t.Fatalf("NewSEP10Signer() error = %v", err)
	}
	return signer
}

func signSEP10ChallengeWith(t *testing.T, challenge string, keys ...*keypair.Full) string {
	t.Helper()
	generic, err := txnbuild.TransactionFromXDR(challenge)
	if err != nil {
		t.Fatalf("TransactionFromXDR() error = %v", err)
	}
	tx, ok := generic.Transaction()
	if !ok {
		t.Fatal("challenge is not a classic transaction")
	}
	signed, err := tx.Sign(sep10TestNetwork, keys...)
	if err != nil {
		t.Fatalf("Sign() error = %v", err)
	}
	encoded, err := signed.Base64()
	if err != nil {
		t.Fatalf("Base64() error = %v", err)
	}
	return encoded
}

func TestSEP10SignerRequiresTheClientDomainSignature(t *testing.T) {
	client := sep10TestKey(t, "sep10-client-test-seed")
	walletDomainKey := sep10TestKey(t, "sep10-wallet-domain-seed")
	signer := newSEP10SignerWithClientDomain(t, sep10ClientDomainFake{key: walletDomainKey.Address()})

	challenge, hash, err := signer.BuildChallenge(client.Address(), "", "wallet.example.com")
	if err != nil {
		t.Fatalf("BuildChallenge(client_domain) error = %v", err)
	}
	walletOnly := signSEP10ChallengeWith(t, challenge, client)
	if _, _, _, _, err := signer.VerifyChallenge(context.Background(), walletOnly); err == nil {
		t.Fatal("VerifyChallenge() accepted a challenge without the client_domain signature")
	}
	both := signSEP10ChallengeWith(t, challenge, client, walletDomainKey)
	account, memo, domain, verifiedHash, err := signer.VerifyChallenge(context.Background(), both)
	if err != nil {
		t.Fatalf("VerifyChallenge(client_domain) error = %v", err)
	}
	if account != client.Address() || memo != "" || domain != "wallet.example.com" || string(verifiedHash) != string(hash) {
		t.Fatalf("verified = %q/%q/%q/%x", account, memo, domain, verifiedHash)
	}
}

func TestSEP10SignerRejectsClientDomainWhenDisabled(t *testing.T) {
	client := sep10TestKey(t, "sep10-client-test-seed")
	signer := newSEP10SignerForTest(t, sep10TestNetwork, "anchor.example.com")
	if _, _, err := signer.BuildChallenge(client.Address(), "", "wallet.example.com"); err == nil {
		t.Fatal("BuildChallenge(client_domain) succeeded with no resolver")
	}
}

func TestSEP10ClientDomainNormalization(t *testing.T) {
	for _, domain := range []string{"Wallet.Example.COM", "wallet.example.com."} {
		normalized, err := NormalizeSEP10ClientDomain(domain)
		if err != nil || normalized != "wallet.example.com" {
			t.Fatalf("Normalize(%q) = %q, %v", domain, normalized, err)
		}
	}
	for _, domain := range []string{"", "localhost", "127.0.0.1", "https://wallet.example.com", "wallet.example.com:443",
		"wallet.example.com/path", "-bad.example.com", "bad-.example.com", "wallet", "wallet.local"} {
		if _, err := NormalizeSEP10ClientDomain(domain); err == nil {
			t.Errorf("Normalize(%q) succeeded, want rejection", domain)
		}
	}
}

func TestSEP10ClientDomainResolverRejectsPrivateAddresses(t *testing.T) {
	resolver := NewSEP10ClientDomainResolver(time.Second)
	resolver.resolve = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	if _, err := resolver.SigningKey(context.Background(), "wallet.example.com"); err == nil {
		t.Fatal("SigningKey() fetched a loopback address")
	}
	resolver.resolve = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
	}
	if _, err := resolver.SigningKey(context.Background(), "wallet.example.com"); err == nil {
		t.Fatal("SigningKey() fetched a private address")
	}
}

func TestSEP10ClientDomainParsesSigningKey(t *testing.T) {
	key := sep10TestKey(t, "sep10-wallet-domain-seed").Address()
	body := "# wallet\nSIGNING_KEY = \"" + key + "\"\n"
	parsed, err := ParseStellarTomlSigningKey(body)
	if err != nil || parsed != key {
		t.Fatalf("ParseStellarTomlSigningKey() = %q, %v", parsed, err)
	}
	if _, err := ParseStellarTomlSigningKey("SIGNING_KEY = \"not-a-key\""); err == nil {
		t.Fatal("ParseStellarTomlSigningKey() accepted an invalid key")
	}
	if _, err := ParseStellarTomlSigningKey(""); err == nil {
		t.Fatal("ParseStellarTomlSigningKey() accepted empty metadata")
	}
}

func TestValidateAccountPolicyRequiresSignersAndThreshold(t *testing.T) {
	account := "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF"
	good := sep10AccountLoaderFake{exists: true, threshold: 2, signers: map[string]int32{
		"GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF": 1,
		"GBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB": 1,
	}}
	if err := ValidateAccountPolicy(context.Background(), good, account, 2, 2); err != nil {
		t.Fatalf("ValidateAccountPolicy(good) error = %v", err)
	}
	single := sep10AccountLoaderFake{exists: true, threshold: 1, signers: map[string]int32{account: 1}}
	if err := ValidateAccountPolicy(context.Background(), single, account, 2, 2); err == nil {
		t.Fatal("ValidateAccountPolicy(single signer) succeeded")
	}
	missing := sep10AccountLoaderFake{exists: false}
	if err := ValidateAccountPolicy(context.Background(), missing, account, 2, 2); err == nil {
		t.Fatal("ValidateAccountPolicy(missing account) succeeded")
	}
}
