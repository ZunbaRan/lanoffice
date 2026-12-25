package apps

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// EnsureLocalTLSCert ensures a valid self-signed ECDSA P-256 TLS certificate exists under
// <homeDir>/tls/ covering localhost, 127.0.0.1, ::1, and all provided LAN IPv4 addresses.
// Providing a companion HTTPS listener allows LAN browsers (Chrome/Safari/Edge) to establish
// a Secure Context (`window.isSecureContext === true`) required for live `getUserMedia`
// microphone recording without cloud relays.
func EnsureLocalTLSCert(homeDir string, lanIPs []string) (certPath string, keyPath string, err error) {
	tlsDir := filepath.Join(homeDir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return "", "", err
	}
	certPath = filepath.Join(tlsDir, "lan-cert.pem")
	keyPath = filepath.Join(tlsDir, "lan-key.pem")

	targetIPs := collectCertIPs(lanIPs)
	if certCoversIPs(certPath, keyPath, targetIPs) {
		return certPath, keyPath, nil
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate ecdsa key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return "", "", fmt.Errorf("generate serial: %w", err)
	}

	dnsNames := []string{"localhost", "lanoffice.local"}
	if hn, hErr := os.Hostname(); hErr == nil {
		hn = strings.TrimSpace(hn)
		if hn != "" && !strings.EqualFold(hn, "localhost") {
			dnsNames = append(dnsNames, hn)
		}
	}

	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"LanOffice Local Secure Audio"},
			CommonName:   "LanOffice LAN HTTPS",
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
		IPAddresses:           targetIPs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return "", "", fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", fmt.Errorf("marshal ec key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := writeRawAtomic(certPath, certPEM); err != nil {
		return "", "", err
	}
	_ = os.Chmod(certPath, 0o644)
	if err := writeRawAtomic(keyPath, keyPEM); err != nil {
		return "", "", err
	}
	_ = os.Chmod(keyPath, 0o600)
	return certPath, keyPath, nil
}

func collectCertIPs(lanIPs []string) []net.IP {
	seen := map[string]bool{}
	var out []net.IP
	add := func(raw string) {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			return
		}
		k := ip.String()
		if !seen[k] {
			seen[k] = true
			out = append(out, ip)
		}
	}
	add("127.0.0.1")
	add("::1")
	for _, raw := range lanIPs {
		add(raw)
	}
	return out
}

func certCoversIPs(certPath, keyPath string, required []net.IP) bool {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || len(pair.Certificate) == 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return false
	}
	if time.Now().Add(30 * 24 * time.Hour).After(leaf.NotAfter) {
		return false
	}
	have := map[string]bool{}
	for _, ip := range leaf.IPAddresses {
		have[ip.String()] = true
	}
	for _, req := range required {
		if !have[req.String()] {
			return false
		}
	}
	return true
}

// StartCompanionTLSServer binds an HTTPS listener starting at preferredPort (trying up to +15 ports)
// and serves the same HTTP mux over TLS 1.2+ in a background goroutine.
func StartCompanionTLSServer(host string, preferredPort int, handler http.Handler, certPath, keyPath string) (*http.Server, int, error) {
	if preferredPort <= 0 {
		return nil, 0, nil
	}
	var ln net.Listener
	var actualPort int
	for p := preferredPort; p <= preferredPort+15; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, p))
		if err == nil {
			ln = l
			actualPort = l.Addr().(*net.TCPAddr).Port
			break
		}
	}
	if ln == nil {
		return nil, 0, fmt.Errorf("unable to bind companion HTTPS port near %d", preferredPort)
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	go func() {
		_ = srv.ServeTLS(ln, certPath, keyPath)
	}()
	return srv, actualPort, nil
}
