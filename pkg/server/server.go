package server

import (
	"net/http"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"io"
	"strconv"
	"time"
	"os"
	"strings"
	"sync"

	keymaster "github.com/amxv/keymaster/resource"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var transport = mcp.NewStreamableHTTPHandler(
	func(*http.Request) *mcp.Server {
		return makeServer()
	},
	&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
)

// keymasterConfig reads KEYMASTER_URL and MCP_RESOURCE_URL. Tests replace it with a test issuer.
var keymasterConfig = keymaster.ConfigFromEnv

// verifiers keeps one verifier per configuration so a warm function instance
// reuses its cached keymaster signing keys across requests.
var verifiers struct {
	sync.Mutex
	key string
	v   *keymaster.Verifier
}

func verifier() (*keymaster.Verifier, error) {
	config, err := keymasterConfig()
	if err != nil {
		return nil, err
	}
	key := strings.Join([]string{config.Issuer, config.Resource, string(config.JWKS)}, "\x00")
	verifiers.Lock()
	defer verifiers.Unlock()
	if verifiers.v != nil && verifiers.key == key {
		return verifiers.v, nil
	}
	v, err := keymaster.New(config)
	if err != nil {
		return nil, err
	}
	verifiers.key, verifiers.v = key, v
	return v, nil
}

// protected serves protected resource metadata and requires a keymaster access
// token for this server on every MCP request. Missing or invalid configuration
// fails closed.
func protected(w http.ResponseWriter, r *http.Request, next http.Handler) {
	// Signed requests from the private Sites bridge. Only the public key is
	// deployed here; no private authentication key is copied to Vercel.
	if encodedKey, configured := os.LookupEnv("CURATOR_BRIDGE_PUBLIC_KEY"); configured {
		rawKey, err := base64.StdEncoding.DecodeString(encodedKey)
		if err != nil {
			http.Error(w, "MCP endpoint not configured", http.StatusServiceUnavailable)
			return
		}
		parsed, err := x509.ParsePKIXPublicKey(rawKey)
		publicKey, ok := parsed.(ed25519.PublicKey)
		if err != nil || !ok {
			http.Error(w, "MCP endpoint not configured", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || r.URL.RawQuery != "" {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		timestamp := r.Header.Get("X-Curator-Timestamp")
		unixTime, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil || time.Since(time.Unix(unixTime, 0)) > time.Minute || time.Until(time.Unix(unixTime, 0)) > time.Minute {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		sig, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Curator-Signature"))
		if err != nil || len(sig) != ed25519.SignatureSize {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "Request too large or invalid", http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()
		digest := sha256.Sum256(body)
		message := []byte("CURATOR/1\n"+timestamp+"\n"+base64.StdEncoding.EncodeToString(digest[:]))
		if !ed25519.Verify(publicKey, message, sig) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
		return
	}
	v, err := verifier()
	if err != nil {
		http.Error(w, "MCP endpoint not configured", http.StatusServiceUnavailable)
		return
	}
	// Vercel rewrites the metadata paths to this function with a marker.
	if r.URL.Query().Get("keymaster") == "metadata" || v.IsMetadataPath(r.URL.Path) {
		v.MetadataHandler().ServeHTTP(w, r)
		return
	}
	v.Protect(next).ServeHTTP(w, r)
}

// Handler serves the MCP endpoint behind keymaster OAuth.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Robots-Tag", "noindex")
		protected(w, r, transport)
	})
}
