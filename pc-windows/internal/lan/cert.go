package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// CertBundle holds the persisted self-signed ECDSA P-256 TLS certificate and its SHA-256 fingerprint.
type CertBundle struct {
	TLSCert     tls.Certificate
	Fingerprint string // 64-char lowercase hex SHA-256 of leaf DER bytes
	CertPath    string
	KeyPath     string
}

// LoadOrCreateCert loads cert.pem & key.pem from dir, or generates and persists a new 10-year
// self-signed ECDSA P-256 certificate if absent or expired.
func LoadOrCreateCert(dir string) (*CertBundle, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create cert dir: %w", err)
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	if bundle, err := loadExistingCert(certPath, keyPath); err == nil {
		return bundle, nil
	}

	return generateAndSaveCert(certPath, keyPath)
}

func loadExistingCert(certPath, keyPath string) (*CertBundle, error) {
	tlsCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	if len(tlsCert.Certificate) == 0 {
		return nil, fmt.Errorf("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter.Add(-24*time.Hour)) {
		return nil, fmt.Errorf("certificate expired or not yet valid")
	}
	tlsCert.Leaf = leaf

	fp := CertFingerprintDER(leaf.Raw)
	return &CertBundle{
		TLSCert:     tlsCert,
		Fingerprint: fp,
		CertPath:    certPath,
		KeyPath:     keyPath,
	}, nil
}

func generateAndSaveCert(certPath, keyPath string) (*CertBundle, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ECDSA P-256 key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, fmt.Errorf("generate serial number: %w", err)
	}

	now := time.Now().UTC()
	ipSANs := []net.IP{
		net.ParseIP("127.0.0.1"),
		net.ParseIP("::1"),
	}
	for _, ipStr := range ListLocalIPv4s() {
		if ip := net.ParseIP(ipStr); ip != nil {
			ipSANs = append(ipSANs, ip)
		}
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "AirClip Local Receiver",
			Organization: []string{"AirClip"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost", "airclip.local"},
		IPAddresses:           ipSANs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("create self-signed certificate: %w", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal EC private key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("write cert.pem: %w", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write key.pem: %w", err)
	}

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load generated keypair: %w", err)
	}
	leaf, err := x509.ParseCertificate(derBytes)
	if err != nil {
		return nil, err
	}
	tlsCert.Leaf = leaf

	return &CertBundle{
		TLSCert:     tlsCert,
		Fingerprint: CertFingerprintDER(derBytes),
		CertPath:    certPath,
		KeyPath:     keyPath,
	}, nil
}

// CertFingerprintDER returns the 64-char lowercase hex SHA-256 fingerprint of raw DER certificate bytes.
func CertFingerprintDER(derBytes []byte) string {
	sum := sha256.Sum256(derBytes)
	return hex.EncodeToString(sum[:])
}
