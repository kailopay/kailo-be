package usecase

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/go-jose/go-jose/v4"
	"github.com/stellar/go-stellar-sdk/keypair"
)

type sep10SignerFake struct {
	challenge         string
	challengeHash     []byte
	account           string
	memo              string
	clientDomain      string
	builtClientDomain string
	buildErr          error
	verifyErr         error
	validateErr       error
}

func (f *sep10SignerFake) BuildChallenge(_, _, clientDomain string) (string, []byte, error) {
	if f.buildErr != nil {
		return "", nil, f.buildErr
	}
	f.builtClientDomain = clientDomain
	return f.challenge, append([]byte(nil), f.challengeHash...), nil
}

func (f *sep10SignerFake) VerifyChallenge(context.Context, string) (string, string, string, []byte, error) {
	if f.verifyErr != nil {
		return "", "", "", nil, f.verifyErr
	}
	return f.account, f.memo, f.clientDomain, append([]byte(nil), f.challengeHash...), nil
}

func (f *sep10SignerFake) ValidateAccount(string) error { return f.validateErr }

type sep10ChallengeRepositoryFake struct {
	created     *entity.SEP10Challenge
	stored      entity.SEP10Challenge
	findErr     error
	consumeErr  error
	withMemo    bool
	withoutMemo bool
	memoErr     error
}

func (f *sep10ChallengeRepositoryFake) Create(_ context.Context, challenge entity.SEP10Challenge) error {
	f.created = &challenge
	f.stored = challenge
	return nil
}

func (f *sep10ChallengeRepositoryFake) FindByHash(_ context.Context, _ []byte) (entity.SEP10Challenge, error) {
	if f.findErr != nil {
		return entity.SEP10Challenge{}, f.findErr
	}
	return f.stored, nil
}

func (f *sep10ChallengeRepositoryFake) Consume(_ context.Context, _ string, now time.Time) error {
	if f.consumeErr != nil {
		return f.consumeErr
	}
	f.stored.ConsumedAt = &now
	return nil
}

func (f *sep10ChallengeRepositoryFake) MemoUsage(_ context.Context, _ string) (bool, bool, error) {
	return f.withMemo, f.withoutMemo, f.memoErr
}

func newSEP10TestService(t *testing.T, signer *sep10SignerFake, repository *sep10ChallengeRepositoryFake, now *time.Time, audience string) *SEP10Usecase {
	t.Helper()
	service, err := NewSEP10Usecase(SEP10Dependencies{Challenges: repository, Signer: signer}, SEP10ServiceConfig{
		Network:       "testnet",
		HomeDomain:    "anchor.example.com",
		ChallengeTTL:  5 * time.Minute,
		TokenTTL:      2 * time.Minute,
		TokenIssuer:   "https://kailopay.test",
		TokenAudience: audience,
		TokenSecret:   "sep10-test-secret",
		Now:           func() time.Time { return *now },
		NewID:         func() (string, error) { return "token-id-1", nil },
	})
	if err != nil {
		t.Fatalf("NewSEP10Usecase() error = %v", err)
	}
	return service
}

func TestSEP10ChallengeStoresOnlyHashAndReturnsTransaction(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challenge: "signed-server-challenge", challengeHash: []byte("challenge-hash")}
	repository := &sep10ChallengeRepositoryFake{}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")

	view, err := service.Challenge(context.Background(), "GACCOUNT", "", "")
	if err != nil {
		t.Fatalf("Challenge() error = %v", err)
	}
	if view.Transaction != "signed-server-challenge" || view.ExpiresAt != now.Add(5*time.Minute) {
		t.Fatalf("challenge view = %+v", view)
	}
	if repository.created == nil || string(repository.created.ChallengeHash) != "challenge-hash" || repository.created.Account != "GACCOUNT" {
		t.Fatalf("stored challenge = %+v", repository.created)
	}
}

func TestSEP10ExchangeIssuesWalletBoundTokenAndRejectsReplay(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challengeHash: []byte("challenge-hash"), account: "GACCOUNT"}
	repository := &sep10ChallengeRepositoryFake{stored: entity.SEP10Challenge{
		ID: "challenge-id", ChallengeHash: []byte("challenge-hash"), Account: "GACCOUNT", Network: "testnet",
		ExpiresAt: now.Add(time.Minute), CreatedAt: now,
	}}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")

	view, err := service.Exchange(context.Background(), "wallet-signed-challenge")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	principal, err := service.Authenticate(context.Background(), view.Token)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if principal.Account != "GACCOUNT" || principal.TokenID != "token-id-1" {
		t.Fatalf("principal = %+v", principal)
	}

	repository.consumeErr = ErrSEP10ChallengeConsumed
	if _, err := service.Exchange(context.Background(), "wallet-signed-challenge"); !errors.Is(err, ErrSEP10ChallengeConsumed) {
		t.Fatalf("replayed Exchange() error = %v, want %v", err, ErrSEP10ChallengeConsumed)
	}
}

func TestSEP10ExchangeRejectsExpiredConsumedInvalidAndWrongAccountChallenges(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*time.Time, *sep10ChallengeRepositoryFake, *sep10SignerFake)
		wantError error
	}{
		{name: "expired", mutate: func(now *time.Time, repository *sep10ChallengeRepositoryFake, _ *sep10SignerFake) {
			repository.stored.ExpiresAt = now.Add(-time.Second)
		}, wantError: ErrSEP10ChallengeExpired},
		{name: "consumed", mutate: func(now *time.Time, repository *sep10ChallengeRepositoryFake, _ *sep10SignerFake) {
			consumedAt := now.Add(-time.Second)
			repository.stored.ConsumedAt = &consumedAt
		}, wantError: ErrSEP10ChallengeConsumed},
		{name: "invalid wallet signature", mutate: func(_ *time.Time, _ *sep10ChallengeRepositoryFake, signer *sep10SignerFake) {
			signer.verifyErr = ErrSEP10InvalidChallenge
		}, wantError: ErrSEP10InvalidChallenge},
		{name: "wrong wallet account", mutate: func(_ *time.Time, _ *sep10ChallengeRepositoryFake, signer *sep10SignerFake) {
			signer.account = "GOTHER"
		}, wantError: ErrSEP10AccountMismatch},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
			signer := &sep10SignerFake{challengeHash: []byte("challenge-hash"), account: "GACCOUNT"}
			repository := &sep10ChallengeRepositoryFake{stored: entity.SEP10Challenge{
				ID: "challenge-id", ChallengeHash: []byte("challenge-hash"), Account: "GACCOUNT", Network: "testnet",
				ExpiresAt: now.Add(time.Minute), CreatedAt: now,
			}}
			testCase.mutate(&now, repository, signer)
			service := newSEP10TestService(t, signer, repository, &now, "sep10")
			if _, err := service.Exchange(context.Background(), "wallet-signed-challenge"); !errors.Is(err, testCase.wantError) {
				t.Fatalf("Exchange() error = %v, want %v", err, testCase.wantError)
			}
		})
	}
}

func TestSEP10AuthenticateRejectsExpiredAndWrongAudienceTokens(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challengeHash: []byte("challenge-hash"), account: "GACCOUNT"}
	repository := &sep10ChallengeRepositoryFake{stored: entity.SEP10Challenge{
		ID: "challenge-id", ChallengeHash: []byte("challenge-hash"), Account: "GACCOUNT", Network: "testnet", ExpiresAt: now.Add(time.Minute), CreatedAt: now,
	}}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")
	token, err := service.Exchange(context.Background(), "wallet-signed-challenge")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	now = now.Add(3 * time.Minute)
	if _, err := service.Authenticate(context.Background(), token.Token); err == nil {
		t.Fatal("Authenticate() error = nil for expired token")
	}

	now = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	repository.stored.ConsumedAt = nil
	other := newSEP10TestService(t, signer, repository, &now, "other-audience")
	otherToken, err := other.Exchange(context.Background(), "wallet-signed-challenge")
	if err != nil {
		t.Fatalf("other Exchange() error = %v", err)
	}
	if _, err := service.Authenticate(context.Background(), otherToken.Token); err == nil {
		t.Fatal("Authenticate() error = nil for wrong audience")
	}
}

func TestSEP10AuthenticateRejectsAlgorithmConfusion(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challengeHash: []byte("challenge-hash"), account: "GACCOUNT"}
	repository := &sep10ChallengeRepositoryFake{stored: entity.SEP10Challenge{
		ID: "challenge-id", ChallengeHash: []byte("challenge-hash"), Account: "GACCOUNT", Network: "testnet", ExpiresAt: now.Add(time.Minute), CreatedAt: now,
	}}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://kailopay.test","sub":"GACCOUNT","aud":"sep10","exp":9999999999,"account":"GACCOUNT","typ":"sep10+jwt"}`))
	if _, err := service.Authenticate(context.Background(), header+"."+payload+"."); !errors.Is(err, ErrSEP10InvalidToken) {
		t.Fatalf("Authenticate(alg=none) error = %v, want ErrSEP10InvalidToken", err)
	}
}

func TestSEP10ChallengeEnforcesSharedAccountMemoConsistency(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challenge: "challenge", challengeHash: []byte("hash")}
	repository := &sep10ChallengeRepositoryFake{withMemo: true}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")
	if _, err := service.Challenge(context.Background(), "GACCOUNT", "", ""); !errors.Is(err, ErrSEP10MemoInconsistent) {
		t.Fatalf("Challenge(without memo) error = %v, want memo inconsistency", err)
	}
	repository.withMemo, repository.withoutMemo = false, true
	if _, err := service.Challenge(context.Background(), "GACCOUNT", "42", ""); !errors.Is(err, ErrSEP10MemoInconsistent) {
		t.Fatalf("Challenge(with memo) error = %v, want memo inconsistency", err)
	}
	repository.withoutMemo = false
	if _, err := service.Challenge(context.Background(), "GACCOUNT", "not-a-memo", ""); !errors.Is(err, ErrSEP10InvalidAccount) {
		t.Fatalf("Challenge(invalid memo) error = %v, want invalid account", err)
	}
}

func TestSEP10ExchangeAndTokenIncludeSharedAccountMemo(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challengeHash: []byte("hash"), account: "GACCOUNT", memo: "77"}
	repository := &sep10ChallengeRepositoryFake{stored: entity.SEP10Challenge{
		ID: "challenge-id", ChallengeHash: []byte("hash"), Account: "GACCOUNT", Memo: "77",
		ExpiresAt: now.Add(time.Minute), CreatedAt: now,
	}}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")
	view, err := service.Exchange(context.Background(), "signed-challenge")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	principal, err := service.Authenticate(context.Background(), view.Token)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if principal.Subject() != "GACCOUNT:77" || principal.Memo != "77" {
		t.Fatalf("principal = %+v, subject = %q", principal, principal.Subject())
	}
}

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

func TestSEP10AuthorizeChallengeVerifiesEdDSAAuthorizationHeader(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{}
	service := newSEP10TestService(t, signer, &sep10ChallengeRepositoryFake{}, &now, "sep10")
	key := sep10TestKey(t, "sep10-auth-header-seed")

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"EdDSA"}`))
	payloadJSON, err := json.Marshal(map[string]any{
		"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "account": key.Address(),
		"memo": "42", "web_auth_endpoint": "https://kailopay.test/auth",
	})
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadJSON)
	signature, err := key.Sign([]byte(header + "." + payload))
	if err != nil {
		t.Fatalf("Sign() error = %v", err)
	}
	authorization := "Bearer " + header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(signature)

	if err := service.AuthorizeChallenge(context.Background(), authorization, key.Address(), "42"); err != nil {
		t.Fatalf("AuthorizeChallenge() error = %v", err)
	}
	if err := service.AuthorizeChallenge(context.Background(), authorization, key.Address(), "43"); !errors.Is(err, ErrSEP10InvalidAuthHeader) {
		t.Fatalf("AuthorizeChallenge(memo mismatch) error = %v", err)
	}
	if err := service.AuthorizeChallenge(context.Background(), authorization[:len(authorization)-2]+"AA", key.Address(), "42"); !errors.Is(err, ErrSEP10InvalidAuthHeader) {
		t.Fatalf("AuthorizeChallenge(tampered) error = %v", err)
	}
}

func TestSEP10ClientDomainIsBoundToChallengeAndToken(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	signer := &sep10SignerFake{challenge: "challenge-x", challengeHash: []byte("hash"), account: "GACCOUNT"}
	repository := &sep10ChallengeRepositoryFake{}
	service := newSEP10TestService(t, signer, repository, &now, "sep10")

	view, err := service.Challenge(context.Background(), "GACCOUNT", "", "Wallet.Example.COM")
	if err != nil {
		t.Fatalf("Challenge(client_domain) error = %v", err)
	}
	if view.Transaction != "challenge-x" || signer.builtClientDomain != "wallet.example.com" {
		t.Fatalf("challenge = %+v, built domain = %q", view, signer.builtClientDomain)
	}
	if repository.created == nil || repository.created.ClientDomain != "wallet.example.com" {
		t.Fatalf("stored challenge client domain = %+v", repository.created)
	}

	signer.clientDomain = "other.example.com"
	if _, err := service.Exchange(context.Background(), "signed-challenge"); !errors.Is(err, ErrSEP10AccountMismatch) {
		t.Fatalf("Exchange(mismatched client_domain) error = %v, want account mismatch", err)
	}

	signer.clientDomain = "wallet.example.com"
	token, err := service.Exchange(context.Background(), "signed-challenge")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	signed, err := jose.ParseSigned(token.Token, []jose.SignatureAlgorithm{jose.HS256})
	if err != nil {
		t.Fatalf("ParseSigned() error = %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(signed.UnsafePayloadWithoutVerification(), &claims); err != nil {
		t.Fatalf("decoding claims: %v", err)
	}
	if claims["client_domain"] != "wallet.example.com" {
		t.Fatalf("token client_domain = %#v", claims["client_domain"])
	}
	principal, err := service.Authenticate(context.Background(), token.Token)
	if err != nil || principal.ClientDomain != "wallet.example.com" {
		t.Fatalf("Authenticate() = %+v, %v", principal, err)
	}
}

func TestSEP10RejectsMalformedClientDomain(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	service := newSEP10TestService(t, &sep10SignerFake{}, &sep10ChallengeRepositoryFake{}, &now, "sep10")
	for _, domain := range []string{"https://wallet.example.com", "wallet.example.com/path", "localhost", "127.0.0.1"} {
		if _, err := service.Challenge(context.Background(), "GACCOUNT", "", domain); !errors.Is(err, ErrSEP10InvalidClientDomain) {
			t.Errorf("Challenge(%q) error = %v, want invalid client domain", domain, err)
		}
	}
}
