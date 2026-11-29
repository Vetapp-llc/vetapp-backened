package services

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
	"time"
)

// AppleRootCAPEM is Apple's Root CA - G3 certificate in PEM format.
// This is used to verify the x5c certificate chain in JWS signed transactions.
// Source: https://www.apple.com/certificateauthority/AppleRootCA-G3.cer
const AppleRootCAPEM = `-----BEGIN CERTIFICATE-----
MIICQzCCAcmgAwIBAgIILcX8iNLFS5UwCgYIKoZIzj0EAwMwZzEbMBkGA1UEAwwS
QXBwbGUgUm9vdCBDQSAtIEczMSYwJAYDVQQLDB1BcHBsZSBDZXJ0aWZpY2F0aW9u
IEF1dGhvcml0eTETMBEGA1UECgwKQXBwbGUgSW5jLjELMAkGA1UEBhMCVVMwHhcN
MTQwNDMwMTgxOTA2WhcNMzkwNDMwMTgxOTA2WjBnMRswGQYDVQQDDBJBcHBsZSBS
b290IENBIC0gRzMxJjAkBgNVBAsMHUFwcGxlIENlcnRpZmljYXRpb24gQXV0aG9y
aXR5MRMwEQYDVQQKDApBcHBsZSBJbmMuMQswCQYDVQQGEwJVUzB2MBAGByqGSM49
AgEGBSuBBAAiA2IABJjpLz1AcqTtkyJygRMc3RCV8cWjTnHcFBbZDuWmBSp3ZHtf
TjjTuxxEtX/1H7YyYl3J6YRbTzBPEVoA/VhYDKX1DyxNB0cTddqXl5dvMVztK517
IDvYuVTZXpmkOlEKMaNCMEAwHQYDVR0OBBYEFLuw3qFYM4iapIqZ3r6966/ayySr
MA8GA1UdEwEB/wQFMAMBAf8wDgYDVR0PAQH/BAQDAgEGMAoGCCqGSM49BAMDA2gA
MGUCMQCD6cHEFl4aXTQY2e3v9GwOAEZLuN+yRhHFD/3meoyhpmvOwgPUnPWTxnS4
at+qIxUCMG1mihDK1A3UT82NQz60imOlM27jbdoXt2QfyFMm+YhidDkLF1vLUagM
6BgD56KyKA==
-----END CERTIFICATE-----`

// appleRootPool caches the parsed Apple Root CA G3 pool — built once
// on first verify and reused. Lazy (rather than init-time) so that a
// PEM/parse problem surfaces as a per-receipt error instead of a
// process panic at boot, which would hold up every other endpoint too.
var (
	appleRootPool *x509.CertPool
	appleRootOnce sync.Once
	appleRootErr  error
)

func getAppleRootPool() (*x509.CertPool, error) {
	appleRootOnce.Do(func() {
		block, _ := pem.Decode([]byte(AppleRootCAPEM))
		if block == nil {
			appleRootErr = errors.New("apple_iap: failed to decode embedded Root CA PEM")
			return
		}
		root, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			appleRootErr = errors.New("apple_iap: failed to parse embedded Root CA: " + err.Error())
			return
		}
		appleRootPool = x509.NewCertPool()
		appleRootPool.AddCert(root)
	})
	return appleRootPool, appleRootErr
}

// AppleTransactionInfo contains the decoded fields from a StoreKit 2 signed transaction.
type AppleTransactionInfo struct {
	TransactionID      string `json:"transactionId"`
	OriginalTxID       string `json:"originalTransactionId"`
	BundleID           string `json:"bundleId"`
	ProductID          string `json:"productId"`
	PurchaseDate       int64  `json:"purchaseDate"`
	ExpiresDate        int64  `json:"expiresDate,omitempty"`
	Type               string `json:"type"`
	InAppOwnershipType string `json:"inAppOwnershipType"`
	Environment        string `json:"environment"`
	SignedDate         int64  `json:"signedDate"`
	AppAccountToken    string `json:"appAccountToken"`
	RevocationDate     int64  `json:"revocationDate"`
}

// VerifyAppleJWS verifies a StoreKit 2 JWS signed transaction.
// It validates the x5c certificate chain against Apple's Root CA G3
// and verifies the ES256 signature.
func VerifyAppleJWS(signedTransaction string) (*AppleTransactionInfo, error) {
	payload, err := verifyAppleSignedPayload(signedTransaction)
	if err != nil {
		return nil, err
	}
	var info AppleTransactionInfo
	if err := json.Unmarshal(payload, &info); err != nil {
		return nil, errors.New("failed to parse transaction info")
	}
	return &info, nil
}

var (
	storeKitSignerOID       = asn1.ObjectIdentifier{1, 2, 840, 113635, 100, 6, 11, 1}
	storeKitIntermediateOID = asn1.ObjectIdentifier{1, 2, 840, 113635, 100, 6, 2, 1}
)

func hasAppleCertificateOID(cert *x509.Certificate, oid asn1.ObjectIdentifier) bool {
	for _, field := range cert.Extensions {
		if field.Id.Equal(oid) {
			return true
		}
	}
	return false
}

func verifyAppleSignedPayload(signedPayload string) ([]byte, error) {
	parts := strings.Split(signedPayload, ".")
	if len(parts) != 3 {
		return nil, errors.New("invalid JWS format: expected 3 parts")
	}

	headerBytes, err := base64URLDecode(parts[0])
	if err != nil {
		return nil, errors.New("failed to decode JWS header")
	}

	payloadBytes, err := base64URLDecode(parts[1])
	if err != nil {
		return nil, errors.New("failed to decode JWS payload")
	}

	sigBytes, err := base64URLDecode(parts[2])
	if err != nil {
		return nil, errors.New("failed to decode JWS signature")
	}

	// Parse header to get x5c chain and algorithm
	var header struct {
		Alg string   `json:"alg"`
		X5C []string `json:"x5c"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errors.New("failed to parse JWS header")
	}
	if header.Alg != "ES256" {
		return nil, errors.New("unsupported algorithm: " + header.Alg)
	}
	if len(header.X5C) != 3 {
		return nil, errors.New("unexpected x5c chain length")
	}

	// Parse x5c certificates (DER encoded, base64)
	certs := make([]*x509.Certificate, len(header.X5C))
	for i, certB64 := range header.X5C {
		certDER, err := base64.StdEncoding.DecodeString(certB64)
		if err != nil {
			return nil, errors.New("failed to decode x5c certificate")
		}
		cert, err := x509.ParseCertificate(certDER)
		if err != nil {
			return nil, errors.New("failed to parse x5c certificate")
		}
		certs[i] = cert
	}

	rootPool, err := getAppleRootPool()
	if err != nil {
		return nil, err
	}
	intermediatePool := x509.NewCertPool()
	intermediatePool.AddCert(certs[1])
	if !hasAppleCertificateOID(certs[0], storeKitSignerOID) ||
		!hasAppleCertificateOID(certs[1], storeKitIntermediateOID) {
		return nil, errors.New("unexpected Apple signing certificate purpose")
	}

	var envelope struct {
		SignedDate int64 `json:"signedDate"`
	}
	if err := json.Unmarshal(payloadBytes, &envelope); err != nil || envelope.SignedDate <= 0 ||
		envelope.SignedDate > time.Now().Add(time.Minute).UnixMilli() {
		return nil, errors.New("invalid signed date")
	}
	// As in Apple's offline verifier, an old receipt is assessed at its
	// signed time. The time is trusted only after the signature succeeds.
	opts := x509.VerifyOptions{
		Roots: rootPool, Intermediates: intermediatePool,
		CurrentTime: time.UnixMilli(envelope.SignedDate),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}
	if _, err := certs[0].Verify(opts); err != nil {
		return nil, errors.New("Apple signing certificate chain did not verify")
	}

	pubKey, ok := certs[0].PublicKey.(*ecdsa.PublicKey)
	if !ok || pubKey.Curve != elliptic.P256() {
		return nil, errors.New("Apple signing key is not P-256")
	}

	signedContent := parts[0] + "." + parts[1]
	hash := sha256.Sum256([]byte(signedContent))

	// ES256 signature is r || s, each 32 bytes
	if len(sigBytes) != 64 {
		return nil, errors.New("invalid ES256 signature length")
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])

	if !ecdsa.Verify(pubKey, hash[:], r, s) {
		return nil, errors.New("signature verification failed")
	}

	return payloadBytes, nil
}

// base64URLDecode handles base64url decoding with optional padding.
func base64URLDecode(s string) ([]byte, error) {
	// Add padding if missing
	switch len(s) % 4 {
	case 2:
		s += "=="
	case 3:
		s += "="
	}
	return base64.URLEncoding.DecodeString(s)
}
