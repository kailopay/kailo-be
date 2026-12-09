package usecase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stellar/go-stellar-sdk/keypair"
)

var (
	ErrSEP10InvalidAccount      = errors.New("invalid sep-10 account")
	ErrSEP10InvalidChallenge    = errors.New("invalid sep-10 challenge")
	ErrSEP10ChallengeExpired    = errors.New("sep-10 challenge expired")
	ErrSEP10ChallengeConsumed   = errors.New("sep-10 challenge already consumed")
	ErrSEP10AccountMismatch     = errors.New("sep-10 account mismatch")
	ErrSEP10InvalidToken        = errors.New("invalid sep-10 token")
	ErrSEP10ChallengeNotFound   = errors.New("sep-10 challenge not found")
	ErrSEP10MemoInconsistent    = errors.New("sep-10 shared account memo is inconsistent")
	ErrSEP10InvalidAuthHeader   = errors.New("invalid sep-10 authorization header")
	ErrSEP10InvalidClientDomain = errors.New("invalid sep-10 client domain")
)

// SEP10Principal identifies the Stellar account authenticated by a SEP-10
// bearer token. Memo is set for shared accounts authenticated with a memo ID.
type SEP10Principal struct {
	Account      string
	Memo         string
	ClientDomain string
	TokenID      string
}

// Subject returns the SEP-10 `sub` value: a muxed account, a classic account,
// or the account plus memo for shared accounts.
func (p SEP10Principal) Subject() string {
	return sep10Subject(p.Account, p.Memo)
}

func sep10Subject(account, memo string) string {
	account = strings.TrimSpace(account)
	memo = strings.TrimSpace(memo)
	if memo == "" {
		return account
	}
	return account + ":" + memo
}

type SEP10ChallengeView struct {
	Transaction       string    `json:"transaction"`
	NetworkPassphrase string    `json:"network_passphrase,omitempty"`
	ExpiresAt         time.Time `json:"expires_at,omitempty"`
}

type SEP10TokenView struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

type SEP10ChallengeRepository interface {
	Create(ctx context.Context, challenge entity.SEP10Challenge) error
	FindByHash(ctx context.Context, challengeHash []byte) (entity.SEP10Challenge, error)
	Consume(ctx context.Context, challengeID string, now time.Time) error
	// MemoUsage reports whether the account has previously completed
	// challenges with a memo and without one. It enforces shared-account
	// consistency so an account cannot switch between shared and individual
	// authentication.
	MemoUsage(ctx context.Context, account string) (withMemo, withoutMemo bool, err error)
}

type SEP10Signer interface {
	BuildChallenge(account, memo, clientDomain string) (challenge string, challengeHash []byte, err error)
	VerifyChallenge(ctx context.Context, challenge string) (account, memo, clientDomain string, challengeHash []byte, err error)
	ValidateAccount(account string) error
}

type SEP10Dependencies struct {
	Challenges SEP10ChallengeRepository
	Signer     SEP10Signer
}

type SEP10ServiceConfig struct {
	Network       string
	HomeDomain    string
	ChallengeTTL  time.Duration
	TokenTTL      time.Duration
	TokenIssuer   string
	TokenAudience string
	TokenSecret   string
	// WebAuthEndpoint is the public GET/POST authentication URL used to bind
	// the optional Ed25519-signed Authorization header. It defaults to the
	// token issuer plus /auth.
	WebAuthEndpoint string
	Now             func() time.Time
	NewID           func() (string, error)
}

type SEP10Service interface {
	Challenge(ctx context.Context, account, memo, clientDomain string) (SEP10ChallengeView, error)
	Exchange(ctx context.Context, signedChallenge string) (SEP10TokenView, error)
	Authenticate(ctx context.Context, token string) (SEP10Principal, error)
	AuthorizeChallenge(ctx context.Context, authorization, account, memo string) error
}

type SEP10Usecase struct {
	dependencies SEP10Dependencies
	config       SEP10ServiceConfig
	signer       jose.Signer
	key          []byte
}

func NewSEP10Usecase(dependencies SEP10Dependencies, config SEP10ServiceConfig) (*SEP10Usecase, error) {
	if dependencies.Challenges == nil || dependencies.Signer == nil || config.Now == nil || config.NewID == nil ||
		strings.TrimSpace(config.Network) == "" || strings.TrimSpace(config.HomeDomain) == "" ||
		config.ChallengeTTL <= 0 || config.TokenTTL <= 0 || strings.TrimSpace(config.TokenIssuer) == "" ||
		strings.TrimSpace(config.TokenAudience) == "" || strings.TrimSpace(config.TokenSecret) == "" {
		return nil, errors.New("valid SEP-10 dependencies and configuration are required")
	}
	issuer, err := url.Parse(strings.TrimSpace(config.TokenIssuer))
	if err != nil || issuer.Host == "" || (issuer.Scheme != "https" && !(issuer.Scheme == "http" && isLoopbackHost(issuer.Hostname()))) {
		return nil, errors.New("SEP-10 token issuer must be an https URI")
	}
	key := sep10TokenKey(config.TokenSecret)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", sep10TokenKeyID))
	if err != nil {
		return nil, fmt.Errorf("creating SEP-10 token signer: %w", err)
	}
	return &SEP10Usecase{dependencies: dependencies, config: config, signer: signer, key: key}, nil
}

func (s *SEP10Usecase) Challenge(ctx context.Context, account, memo, clientDomain string) (SEP10ChallengeView, error) {
	account = strings.TrimSpace(account)
	memo = strings.TrimSpace(memo)
	clientDomain = strings.TrimSpace(clientDomain)
	if account == "" || s.dependencies.Signer.ValidateAccount(account) != nil {
		return SEP10ChallengeView{}, ErrSEP10InvalidAccount
	}
	if strings.HasPrefix(account, "M") && memo != "" {
		return SEP10ChallengeView{}, ErrSEP10InvalidAccount
	}
	if memo != "" && !validSEP10Memo(memo) {
		return SEP10ChallengeView{}, ErrSEP10InvalidAccount
	}
	if clientDomain != "" {
		normalized, err := NormalizeSEP10ClientDomain(clientDomain)
		if err != nil {
			return SEP10ChallengeView{}, ErrSEP10InvalidClientDomain
		}
		clientDomain = normalized
	}
	withMemo, withoutMemo, err := s.dependencies.Challenges.MemoUsage(ctx, account)
	if err != nil {
		return SEP10ChallengeView{}, fmt.Errorf("checking SEP-10 account memo usage: %w", err)
	}
	if (memo != "" && withoutMemo) || (memo == "" && withMemo) {
		return SEP10ChallengeView{}, ErrSEP10MemoInconsistent
	}
	transaction, challengeHash, err := s.dependencies.Signer.BuildChallenge(account, memo, clientDomain)
	if err != nil {
		return SEP10ChallengeView{}, fmt.Errorf("building SEP-10 challenge: %w", ErrSEP10InvalidChallenge)
	}
	if strings.TrimSpace(transaction) == "" || len(challengeHash) == 0 {
		return SEP10ChallengeView{}, ErrSEP10InvalidChallenge
	}
	now := s.config.Now().UTC()
	expiresAt := now.Add(s.config.ChallengeTTL)
	id, err := s.config.NewID()
	if err != nil {
		return SEP10ChallengeView{}, fmt.Errorf("generating SEP-10 challenge id: %w", err)
	}
	if err := s.dependencies.Challenges.Create(ctx, entity.SEP10Challenge{
		ID: id, ChallengeHash: append([]byte(nil), challengeHash...), Account: account, Memo: memo,
		ClientDomain: clientDomain, HomeDomain: s.config.HomeDomain, Network: s.config.Network,
		ExpiresAt: expiresAt, CreatedAt: now,
	}); err != nil {
		return SEP10ChallengeView{}, fmt.Errorf("storing SEP-10 challenge: %w", err)
	}
	return SEP10ChallengeView{Transaction: transaction, NetworkPassphrase: s.config.Network, ExpiresAt: expiresAt}, nil
}

func (s *SEP10Usecase) Exchange(ctx context.Context, signedChallenge string) (SEP10TokenView, error) {
	signedChallenge = strings.TrimSpace(signedChallenge)
	if signedChallenge == "" || len(signedChallenge) > 1<<20 {
		return SEP10TokenView{}, ErrSEP10InvalidChallenge
	}
	account, memo, clientDomain, challengeHash, err := s.dependencies.Signer.VerifyChallenge(ctx, signedChallenge)
	if err != nil {
		return SEP10TokenView{}, ErrSEP10InvalidChallenge
	}
	challenge, err := s.dependencies.Challenges.FindByHash(ctx, challengeHash)
	if err != nil {
		if errors.Is(err, ErrSEP10ChallengeNotFound) {
			return SEP10TokenView{}, ErrSEP10InvalidChallenge
		}
		return SEP10TokenView{}, fmt.Errorf("finding SEP-10 challenge: %w", err)
	}
	if !bytes.Equal(challenge.ChallengeHash, challengeHash) {
		return SEP10TokenView{}, ErrSEP10InvalidChallenge
	}
	now := s.config.Now().UTC()
	if challenge.ConsumedAt != nil {
		return SEP10TokenView{}, ErrSEP10ChallengeConsumed
	}
	if !now.Before(challenge.ExpiresAt) {
		return SEP10TokenView{}, ErrSEP10ChallengeExpired
	}
	if account != challenge.Account || memo != challenge.Memo || clientDomain != challenge.ClientDomain {
		return SEP10TokenView{}, ErrSEP10AccountMismatch
	}
	if err := s.dependencies.Challenges.Consume(ctx, challenge.ID, now); err != nil {
		if errors.Is(err, ErrSEP10ChallengeConsumed) {
			return SEP10TokenView{}, ErrSEP10ChallengeConsumed
		}
		return SEP10TokenView{}, fmt.Errorf("consuming SEP-10 challenge: %w", err)
	}
	tokenID, err := s.config.NewID()
	if err != nil {
		return SEP10TokenView{}, fmt.Errorf("generating SEP-10 token id: %w", err)
	}
	expiresAt := now.Add(s.config.TokenTTL)
	subject := sep10Subject(account, memo)
	claims := sep10TokenClaims{
		Claims: jwt.Claims{
			Issuer:   s.config.TokenIssuer,
			Subject:  subject,
			Audience: jwt.Audience{s.config.TokenAudience},
			Expiry:   jwt.NewNumericDate(expiresAt),
			IssuedAt: jwt.NewNumericDate(now),
			ID:       tokenID,
		},
		Account:      account,
		Memo:         memo,
		ClientDomain: clientDomain,
		TokenType:    "sep10+jwt",
	}
	token, err := jwt.Signed(s.signer).Claims(claims).Serialize()
	if err != nil {
		return SEP10TokenView{}, fmt.Errorf("signing SEP-10 token: %w", err)
	}
	return SEP10TokenView{Token: token, ExpiresAt: expiresAt}, nil
}

func (s *SEP10Usecase) Authenticate(ctx context.Context, token string) (SEP10Principal, error) {
	_ = ctx
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 8192 {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	signed, err := jose.ParseSigned(token, []jose.SignatureAlgorithm{jose.HS256})
	if err != nil {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	payload, err := signed.Verify(s.key)
	if err != nil {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	var claims sep10TokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{
		Issuer:      s.config.TokenIssuer,
		AnyAudience: jwt.Audience{s.config.TokenAudience},
		Time:        s.config.Now().UTC(),
	}, 0); err != nil {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	if claims.Account == "" || claims.Subject != sep10Subject(claims.Account, claims.Memo) ||
		claims.ID == "" || claims.TokenType != "sep10+jwt" ||
		s.dependencies.Signer.ValidateAccount(claims.Account) != nil {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	if claims.Memo != "" && !validSEP10Memo(claims.Memo) {
		return SEP10Principal{}, ErrSEP10InvalidToken
	}
	if claims.ClientDomain != "" {
		normalized, err := NormalizeSEP10ClientDomain(claims.ClientDomain)
		if err != nil || normalized != claims.ClientDomain {
			return SEP10Principal{}, ErrSEP10InvalidToken
		}
	}
	return SEP10Principal{Account: claims.Account, Memo: claims.Memo, ClientDomain: claims.ClientDomain, TokenID: claims.ID}, nil
}

func (s *SEP10Usecase) AuthorizeChallenge(ctx context.Context, authorization, account, memo string) error {
	_ = ctx
	authorization = strings.TrimSpace(authorization)
	if authorization == "" {
		return nil
	}
	const bearer = "bearer "
	if len(authorization) < len(bearer) || !strings.EqualFold(authorization[:len(bearer)], bearer) {
		return ErrSEP10InvalidAuthHeader
	}
	token := strings.TrimSpace(authorization[len(bearer):])
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > 8192 {
		return ErrSEP10InvalidAuthHeader
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return ErrSEP10InvalidAuthHeader
	}
	var header struct {
		Algorithm string `json:"alg"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil || header.Algorithm != string(jose.EdDSA) {
		return ErrSEP10InvalidAuthHeader
	}
	if !strings.HasPrefix(account, "G") {
		return ErrSEP10InvalidAuthHeader
	}
	key, err := keypair.ParseAddress(account)
	if err != nil {
		return ErrSEP10InvalidAuthHeader
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || key.Verify([]byte(parts[0]+"."+parts[1]), signature) != nil {
		return ErrSEP10InvalidAuthHeader
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ErrSEP10InvalidAuthHeader
	}
	var claims struct {
		IssuedAt        jwt.NumericDate `json:"iat"`
		Expiry          jwt.NumericDate `json:"exp"`
		Account         string          `json:"account"`
		Memo            string          `json:"memo"`
		WebAuthEndpoint string          `json:"web_auth_endpoint"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ErrSEP10InvalidAuthHeader
	}
	now := s.config.Now().UTC()
	if claims.Expiry.Time().IsZero() || !now.Before(claims.Expiry.Time()) ||
		claims.IssuedAt.Time().After(now.Add(30*time.Second)) ||
		claims.Account != account || strings.TrimSpace(claims.Memo) != strings.TrimSpace(memo) ||
		strings.TrimRight(claims.WebAuthEndpoint, "/") != s.webAuthEndpoint() {
		return ErrSEP10InvalidAuthHeader
	}
	return nil
}

func (s *SEP10Usecase) webAuthEndpoint() string {
	if endpoint := strings.TrimSpace(s.config.WebAuthEndpoint); endpoint != "" {
		return strings.TrimRight(endpoint, "/")
	}
	return strings.TrimRight(s.config.TokenIssuer, "/") + "/auth"
}

type sep10TokenClaims struct {
	jwt.Claims
	Account      string `json:"account"`
	Memo         string `json:"memo,omitempty"`
	ClientDomain string `json:"client_domain,omitempty"`
	TokenType    string `json:"typ,omitempty"`
}

const sep10TokenKeyID = "sep10-hs256-v1"

// sep10TokenKey derives a purpose-scoped 256-bit HMAC key with HKDF so the JWT
// signing key is independent from the SEP-10 challenge signing seed even when
// operators configure a single secret.
func sep10TokenKey(secret string) []byte {
	reader := hkdf.New(sha256.New, []byte(secret), []byte("kailopay/sep10/salt/v1"), []byte("kailopay/sep10/jwt/hs256/v1"))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil
	}
	return key
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// validSEP10Memo accepts the SEP-10 memo parameter: a base-10 unsigned 64-bit
// identifier without leading sign or whitespace.
func validSEP10Memo(memo string) bool {
	if memo == "" || len(memo) > 20 {
		return false
	}
	for _, character := range memo {
		if character < '0' || character > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(memo, 10, 64)
	return err == nil
}
