package usecase

import (
	"errors"
	"net"
	"strings"
)

// NormalizeSEP10ClientDomain accepts a bare DNS name, lowercases it, and
// rejects schemes, ports, paths, IP literals, and non-public suffixes.
func NormalizeSEP10ClientDomain(domain string) (string, error) {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, "/:@?# \t\r\n") {
		return "", errors.New("invalid SEP-10 client domain")
	}
	if net.ParseIP(domain) != nil {
		return "", errors.New("SEP-10 client domain must be a DNS name, not an IP address")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", errors.New("invalid SEP-10 client domain")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("invalid SEP-10 client domain")
		}
		for _, character := range label {
			if !(character >= 'a' && character <= 'z') && !(character >= '0' && character <= '9') && character != '-' {
				return "", errors.New("invalid SEP-10 client domain")
			}
		}
	}
	switch {
	case domain == "localhost", strings.HasSuffix(domain, ".localhost"),
		strings.HasSuffix(domain, ".local"), strings.HasSuffix(domain, ".internal"),
		strings.HasSuffix(domain, ".home.arpa"):
		return "", errors.New("SEP-10 client domain is not publicly routable")
	}
	return domain, nil
}
