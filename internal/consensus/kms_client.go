package consensus

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

const maxKMSResponseBytes = 1 << 20 // 1 MiB response guard

// KMSClientConfig configures an HTTP/mTLS remote Cloud KMS or HSM signing endpoint.
type KMSClientConfig struct {
	Endpoint  string
	KeyURI    string
	AuthToken string
	TLSCACert string
	TLSCert   string
	TLSKey    string
	Timeout   time.Duration
}

type kmsSignRequest struct {
	KeyURI        string `json:"key_uri"`
	PayloadBase64 string `json:"payload_base64"`
}

type kmsSignResponse struct {
	SignatureBase64 string `json:"signature_base64"`
}

func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func validateKMSEndpoint(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("kms: invalid endpoint URL %q", rawURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u, nil
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("kms: insecure http scheme rejected for non-loopback host %q (require https)", u.Hostname())
		}
		return u, nil
	default:
		return nil, fmt.Errorf("kms: unsupported endpoint scheme %q", u.Scheme)
	}
}

// NewHTTPKMSSignerFn creates a remote ML-DSA-65 signing callback backed by an HTTPS/mTLS KMS service.
func NewHTTPKMSSignerFn(cfg KMSClientConfig) (func([]byte) ([]byte, error), error) {
	endpointURL, err := validateKMSEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.KeyURI) == "" {
		return nil, errors.New("kms: key_uri is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS13}
	if cfg.TLSCACert != "" {
		caPEM, err := os.ReadFile(cfg.TLSCACert) // #nosec G304 -- operator-configured KMS CA path
		if err != nil {
			return nil, fmt.Errorf("kms: read CA cert: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("kms: invalid CA certificate PEM")
		}
		tlsCfg.RootCAs = pool
	}
	if cfg.TLSCert != "" || cfg.TLSKey != "" {
		if cfg.TLSCert == "" || cfg.TLSKey == "" {
			return nil, errors.New("kms: both tls_cert and tls_key must be provided for mTLS")
		}
		cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return nil, fmt.Errorf("kms: load client key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: tlsCfg,
		},
	}

	endpoint := endpointURL.String()
	keyURI := strings.TrimSpace(cfg.KeyURI)
	token := strings.TrimSpace(cfg.AuthToken)

	return func(payload []byte) ([]byte, error) {
		reqBody, err := json.Marshal(kmsSignRequest{
			KeyURI:        keyURI,
			PayloadBase64: base64.StdEncoding.EncodeToString(payload),
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(reqBody)) // #nosec G107 -- endpoint validated as https or loopback
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := client.Do(req) // #nosec G704 -- URL validated above
		if err != nil {
			return nil, fmt.Errorf("kms request: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()

		rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxKMSResponseBytes+1))
		if err != nil {
			return nil, fmt.Errorf("kms read response: %w", err)
		}
		if len(rawResp) > maxKMSResponseBytes {
			return nil, errors.New("kms response exceeds size limit")
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("kms endpoint returned status %d", resp.StatusCode)
		}

		var out kmsSignResponse
		if err := json.Unmarshal(rawResp, &out); err != nil {
			return nil, fmt.Errorf("kms decode response: %w", err)
		}
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out.SignatureBase64))
		if err != nil {
			return nil, fmt.Errorf("kms decode signature: %w", err)
		}
		if len(sig) != crypto.SignatureSize {
			return nil, fmt.Errorf("kms returned invalid ML-DSA-65 signature length %d", len(sig))
		}
		return sig, nil
	}, nil
}
