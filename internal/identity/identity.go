// Package identity issues and verifies the tokens that identify agents to the
// tool servers and agents they call. Tokens are JWTs signed with ES256, and the public
// keys are published as a JSON Web Key Set.
package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// TokenTTL is the lifetime of identity tokens.
const TokenTTL = 5 * time.Minute

// Algorithm is the JWS algorithm of identity tokens.
const Algorithm = "ES256"

// Claims are the claims of an identity token.
type Claims struct {
	Issuer    string   `json:"iss"`
	Subject   string   `json:"sub"`
	Audience  []string `json:"aud"`
	IssuedAt  int64    `json:"iat"`
	NotBefore int64    `json:"nbf"`
	Expiry    int64    `json:"exp"`
	ID        string   `json:"jti"`
	// Kap carries the identity of the calling agent.
	Kap AgentClaims `json:"kap.dev"`
}

// AgentClaims identify the agent, pod and run that a token was issued for.
type AgentClaims struct {
	Namespace      string `json:"namespace"`
	Agent          string `json:"agent"`
	ServiceAccount string `json:"serviceAccount"`
	Pod            Pod    `json:"pod"`
	// Run is the run of the request, if it belongs to one.
	Run string `json:"run,omitempty"`
	// Delegation is present in the tokens of calls to other agents, and in no
	// other token.
	Delegation *Delegation `json:"delegation,omitempty"`
}

// Delegation describes the chain of agent calls that a call to another agent
// belongs to.
type Delegation struct {
	// Depth is the number of calls in the chain, including this one.
	Depth int `json:"depth"`
	// Root is the run at the start of the chain. It is omitted if the calling
	// run is.
	Root *RunRef `json:"root,omitempty"`
}

// RunRef identifies a run of an agent.
type RunRef struct {
	Namespace string `json:"namespace"`
	Agent     string `json:"agent"`
	Run       string `json:"run"`
}

// Pod identifies a pod.
type Pod struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// Subject returns the subject of the tokens of an agent.
func Subject(namespace, agent string) string {
	return "kap:agent:" + namespace + ":" + agent
}

// KeyID returns the ID of a public key: the first eight bytes of the SHA-256
// of its PKIX encoding, in hexadecimal.
func KeyID(pub *ecdsa.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8]), nil
}

// Signer signs identity tokens.
type Signer struct {
	key   *ecdsa.PrivateKey
	keyID string
}

// NewSigner returns a signer for a P-256 private key.
func NewSigner(key *ecdsa.PrivateKey) (*Signer, error) {
	if key.Curve != elliptic.P256() {
		return nil, errors.New("identity keys must use the P-256 curve")
	}
	id, err := KeyID(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	return &Signer{key: key, keyID: id}, nil
}

// KeyID returns the ID of the signing key.
func (s *Signer) KeyID() string { return s.keyID }

// Sign returns a signed token with the claims.
func (s *Signer) Sign(c *Claims) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": Algorithm, "typ": "JWT", "kid": s.keyID})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	input := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(input))
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sv.FillBytes(sig[32:])
	return input + "." + b64(sig), nil
}

// JWK is a public key in the JSON Web Key format.
type JWK struct {
	KeyType   string `json:"kty"`
	Curve     string `json:"crv"`
	X         string `json:"x"`
	Y         string `json:"y"`
	KeyID     string `json:"kid"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
}

// JWKS is a JSON Web Key Set.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// PublicJWK returns the JWK of a P-256 public key.
func PublicJWK(pub *ecdsa.PublicKey) (JWK, error) {
	id, err := KeyID(pub)
	if err != nil {
		return JWK{}, err
	}
	// The uncompressed point is 0x04 || X || Y.
	point, err := pub.Bytes()
	if err != nil {
		return JWK{}, err
	}
	return JWK{
		KeyType: "EC", Curve: "P-256", Use: "sig", Algorithm: Algorithm, KeyID: id,
		X: b64(point[1:33]), Y: b64(point[33:]),
	}, nil
}

// Add adds a key to the set unless a key with its ID is present, and reports
// whether it did.
func (s *JWKS) Add(k JWK) bool {
	for _, existing := range s.Keys {
		if existing.KeyID == k.KeyID {
			return false
		}
	}
	s.Keys = append(s.Keys, k)
	return true
}

func (k *JWK) publicKey() (*ecdsa.PublicKey, error) {
	if k.KeyType != "EC" || k.Curve != "P-256" {
		return nil, fmt.Errorf("key %s is not a P-256 key", k.KeyID)
	}
	x, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(x) != 32 {
		return nil, fmt.Errorf("key %s has an invalid x coordinate", k.KeyID)
	}
	y, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(y) != 32 {
		return nil, fmt.Errorf("key %s has an invalid y coordinate", k.KeyID)
	}
	point := append(append([]byte{4}, x...), y...)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, fmt.Errorf("key %s: %w", k.KeyID, err)
	}
	return pub, nil
}

// Errors of Verify.
var (
	ErrMalformed   = errors.New("malformed token")
	ErrUnknownKey  = errors.New("token signed with an unknown key")
	ErrSignature   = errors.New("invalid token signature")
	ErrExpired     = errors.New("token expired or not yet valid")
	ErrNotAudience = errors.New("token not issued for this audience")
)

// Verify checks a token's signature against a key set, its validity period at
// now, and that it was issued for the audience, and returns its claims.
func Verify(token string, keys JWKS, audience string, now time.Time) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrMalformed
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeJSON(parts[0], &header); err != nil || header.Alg != Algorithm {
		return nil, ErrMalformed
	}
	var pub *ecdsa.PublicKey
	for i := range keys.Keys {
		if keys.Keys[i].KeyID == header.Kid {
			k, err := keys.Keys[i].publicKey()
			if err != nil {
				return nil, err
			}
			pub = k
		}
	}
	if pub == nil {
		return nil, ErrUnknownKey
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, ErrSignature
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, ErrSignature
	}
	var c Claims
	if err := decodeJSON(parts[1], &c); err != nil {
		return nil, ErrMalformed
	}
	if t := now.Unix(); t < c.NotBefore || t >= c.Expiry {
		return nil, ErrExpired
	}
	for _, a := range c.Audience {
		if a == audience {
			return &c, nil
		}
	}
	return nil, ErrNotAudience
}

func decodeJSON(part string, v any) error {
	data, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// GenerateKey returns a new P-256 key.
func GenerateKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}
