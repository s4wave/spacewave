// Package os_kconfig implements pinned SkiffOS layer composition, fragment
// provenance tracking, minimal override generation, and native Kconfig
// evaluation seams for Buildroot and Linux.
package os_kconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Engine loads a pinned Kconfig catalog and evaluates draft edits against a
// pinned Buildroot or Linux Kconfig tree.
type Engine interface {
	// Catalog returns the full Kconfig menu hierarchy and baseline symbol catalog
	// for the pinned source tree named in req.
	Catalog(ctx context.Context, req *EvaluateRequest) (*DomainCatalog, error)
	// Evaluate resolves baseline and edited configurations, provenance, blocking
	// prerequisites, minimal override fragments, and clean round-trip verification.
	Evaluate(ctx context.Context, req *EvaluateRequest) (*DomainResolution, error)
}

// DomainPrefix returns the canonical Kconfig symbol prefix for domain.
func DomainPrefix(domain KconfigDomain) string {
	switch domain {
	case KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		return "BR2_"
	case KconfigDomain_KCONFIG_DOMAIN_LINUX,
		KconfigDomain_KCONFIG_DOMAIN_BUSYBOX,
		KconfigDomain_KCONFIG_DOMAIN_UBOOT:
		return "CONFIG_"
	default:
		return ""
	}
}

// CanonicalSymbolName ensures name carries the canonical prefix for domain.
func CanonicalSymbolName(domain KconfigDomain, name string) string {
	// Normalize whitespace and prepend the domain prefix when missing.
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	prefix := DomainPrefix(domain)
	if prefix != "" && !strings.HasPrefix(trimmed, prefix) {
		return prefix + trimmed
	}
	return trimmed
}

// StripDomainPrefix removes the canonical domain prefix from name when present.
func StripDomainPrefix(domain KconfigDomain, name string) string {
	trimmed := strings.TrimSpace(name)
	prefix := DomainPrefix(domain)
	if prefix != "" {
		return strings.TrimPrefix(trimmed, prefix)
	}
	return trimmed
}

// DigestString returns the lowercase hex SHA-256 digest of text.
func DigestString(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// DigestBytes returns the lowercase hex SHA-256 digest of data.
func DigestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
