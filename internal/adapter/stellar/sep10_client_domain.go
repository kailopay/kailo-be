package stellar

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
)

const (
	sep10ClientDomainMaxBytes = 64 << 10
	sep10ClientDomainCacheTTL = 5 * time.Minute
	sep10ClientDomainCacheMax = 1024
)

var sep10SigningKeyPattern = regexp.MustCompile(`(?m)^\s*SIGNING_KEY\s*=\s*["']?(G[A-Z2-7]{55})["']?\s*$`)

// SEP10ClientDomainResolver fetches and validates the SIGNING_KEY advertised by
// a wallet's https://<domain>/.well-known/stellar.toml. The fetch is SSRF-safe:
// only HTTPS on port 443, no redirects, DNS answers are filtered to public
// addresses, and the connection is pinned to the validated address.
type SEP10ClientDomainResolver struct {
	client  *http.Client
	now     func() time.Time
	mu      sync.Mutex
	cache   map[string]cachedClientDomainKey
	resolve func(ctx context.Context, host string) ([]net.IPAddr, error)
}

type cachedClientDomainKey struct {
	key       string
	expiresAt time.Time
}

func NewSEP10ClientDomainResolver(timeout time.Duration) *SEP10ClientDomainResolver {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &SEP10ClientDomainResolver{
		client:  &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		now:     time.Now,
		cache:   map[string]cachedClientDomainKey{},
		resolve: net.DefaultResolver.LookupIPAddr,
	}
}

func (r *SEP10ClientDomainResolver) SigningKey(ctx context.Context, domain string) (string, error) {
	domain, err := NormalizeSEP10ClientDomain(domain)
	if err != nil {
		return "", err
	}
	now := r.now().UTC()
	r.mu.Lock()
	if cached, ok := r.cache[domain]; ok && now.Before(cached.expiresAt) {
		r.mu.Unlock()
		return cached.key, nil
	}
	r.mu.Unlock()

	key, err := r.fetchSigningKey(ctx, domain)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	if len(r.cache) >= sep10ClientDomainCacheMax {
		r.cache = map[string]cachedClientDomainKey{}
	}
	r.cache[domain] = cachedClientDomainKey{key: key, expiresAt: now.Add(sep10ClientDomainCacheTTL)}
	r.mu.Unlock()
	return key, nil
}

func (r *SEP10ClientDomainResolver) fetchSigningKey(ctx context.Context, domain string) (string, error) {
	addresses, err := r.resolve(ctx, domain)
	if err != nil {
		return "", fmt.Errorf("resolving SEP-10 client domain: %w", err)
	}
	if len(addresses) == 0 {
		return "", errors.New("SEP-10 client domain has no addresses")
	}
	for _, address := range addresses {
		if !isPublicAddress(address.IP) {
			return "", errors.New("SEP-10 client domain resolved to a non-public address")
		}
	}
	pinned := addresses[0].IP.String()
	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, ServerName: domain},
		ForceAttemptHTTP2: false,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(pinned, "443"))
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/.well-known/stellar.toml", nil)
	if err != nil {
		return "", errors.New("creating SEP-10 client domain request")
	}
	request.Header.Set("Accept", "text/plain")
	response, err := (&http.Client{Transport: transport, Timeout: r.client.Timeout, CheckRedirect: r.client.CheckRedirect}).Do(request)
	if err != nil {
		return "", fmt.Errorf("fetching SEP-10 client domain: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, sep10ClientDomainMaxBytes))
		return "", fmt.Errorf("SEP-10 client domain returned status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, sep10ClientDomainMaxBytes+1))
	if err != nil || len(body) > sep10ClientDomainMaxBytes {
		return "", errors.New("reading SEP-10 client domain metadata")
	}
	key, err := ParseStellarTomlSigningKey(string(body))
	if err != nil {
		return "", err
	}
	return key, nil
}

// NormalizeSEP10ClientDomain is exported for the adapter tests; the canonical
// rule set lives in the usecase package.
func NormalizeSEP10ClientDomain(domain string) (string, error) {
	return usecase.NormalizeSEP10ClientDomain(domain)
}

// ParseStellarTomlSigningKey extracts SIGNING_KEY from a stellar.toml body and
// validates that it is a Stellar account address.
func ParseStellarTomlSigningKey(body string) (string, error) {
	match := sep10SigningKeyPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return "", errors.New("SEP-10 client domain metadata has no SIGNING_KEY")
	}
	if _, err := keypair.ParseAddress(match[1]); err != nil {
		return "", errors.New("SEP-10 client domain SIGNING_KEY is not a Stellar account")
	}
	return match[1], nil
}

var (
	sep10PrivateNetworks = mustCIDRs(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8", "2001:db8::/32",
	)
)

func mustCIDRs(values ...string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, len(values))
	for _, value := range values {
		_, network, err := net.ParseCIDR(value)
		if err == nil {
			networks = append(networks, network)
		}
	}
	return networks
}

func isPublicAddress(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, network := range sep10PrivateNetworks {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}
