package console

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// SessionCookieName is the name of the cookie that holds a signed-in user's
// encrypted session.
const SessionCookieName = "kap_console_session"

// SessionKeySize is the size of the session key in bytes.
const SessionKeySize = 32

// maxCookieValue keeps session cookies within the 4096 bytes that browsers
// store for a cookie, with room for its name and attributes.
const maxCookieValue = 3900

var errNoSession = errors.New("no session")

// errTokenTooLarge reports a token whose session would not fit in a cookie.
var errTokenTooLarge = errors.New("the token is too large to be kept in a session")

// session is the state of a signed-in user, kept encrypted in a cookie.
type session struct {
	Token   string    `json:"t"`
	User    string    `json:"u"`
	Groups  []string  `json:"g,omitempty"`
	Expires time.Time `json:"e"`
}

// sessionCodec encrypts and authenticates sessions with AES-GCM.
type sessionCodec struct {
	aead cipher.AEAD
	now  func() time.Time
}

func newSessionCodec(key []byte, now func() time.Time) (*sessionCodec, error) {
	if len(key) != SessionKeySize {
		return nil, fmt.Errorf("the session key must be %d bytes, not %d", SessionKeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &sessionCodec{aead: aead, now: now}, nil
}

func (c *sessionCodec) encode(s *session) (string, error) {
	plain, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	// A session that does not fit in a cookie is refused before it is sealed.
	if len(plain) > maxCookieValue {
		return "", errTokenTooLarge
	}
	nonce := make([]byte, c.aead.NonceSize(), c.aead.NonceSize()+len(plain)+c.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	value := base64.RawURLEncoding.EncodeToString(c.aead.Seal(nonce, nonce, plain, []byte(SessionCookieName)))
	if len(value) > maxCookieValue {
		return "", errTokenTooLarge
	}
	return value, nil
}

// decode returns the session in a cookie value, or errNoSession if the value
// is not a valid, unexpired session.
func (c *sessionCodec) decode(value string) (*session, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < c.aead.NonceSize() {
		return nil, errNoSession
	}
	n := c.aead.NonceSize()
	plain, err := c.aead.Open(nil, raw[:n], raw[n:], []byte(SessionCookieName))
	if err != nil {
		return nil, errNoSession
	}
	s := &session{}
	if err := json.Unmarshal(plain, s); err != nil || s.Token == "" || !c.now().Before(s.Expires) {
		return nil, errNoSession
	}
	return s, nil
}

// read returns the session of a request.
func (c *sessionCodec) read(r *http.Request) (*session, error) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return nil, errNoSession
	}
	return c.decode(cookie.Value)
}

func sessionCookie(value string, expires time.Time, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	}
}

func clearedSessionCookie(secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	}
}
