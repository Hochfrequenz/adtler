package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GeneratePKCE generates a code_verifier (43 random URL-safe chars) and
// code_challenge = BASE64URL(SHA256(verifier)) as required by RFC 7636.
func GeneratePKCE() (verifier, challenge string, err error) {
	// 32 random bytes -> 43 base64url chars (no padding), satisfying the 43-128 range.
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate PKCE verifier: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)

	h := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(h[:])
	return verifier, challenge, nil
}

// AuthorizeURL builds the SAP on-premise OAuth2 authorization URL using PKCE
// (S256 method). It is OnPremiseConfig(host, clientID, false).AuthorizeURL.
// An empty codeChallenge leaves out the PKCE parameters (see
// Config.AuthorizeURL). With a challenge, the returned URL is:
//
//	{host}/sap/bc/sec/oauth2/authorize?response_type=code&client_id=...&redirect_uri=...&code_challenge=...&code_challenge_method=S256
func AuthorizeURL(host, clientID, redirectURI, codeChallenge string) string {
	return OnPremiseConfig(host, clientID, false).AuthorizeURL(redirectURI, codeChallenge)
}

// AuthorizeURL builds the authorization URL for c. An empty codeChallenge
// leaves out code_challenge and code_challenge_method (no PKCE); otherwise
// the S256 method is announced. A query string already present on AuthURL is
// kept.
func (c Config) AuthorizeURL(redirectURI, codeChallenge string) string {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", redirectURI)
	if codeChallenge != "" {
		q.Set("code_challenge", codeChallenge)
		q.Set("code_challenge_method", "S256")
	}

	sep := "?"
	if strings.Contains(c.AuthURL, "?") {
		sep = "&"
	}
	return c.AuthURL + sep + q.Encode()
}

// tokenResponse is the JSON shape returned by the SAP token endpoint.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
}

// errTokenRedirect: the token endpoint never legitimately redirects, and
// on a 307/308 net/http would replay the form — code_verifier or
// refresh_token — to the redirect target, whatever its host.
var errTokenRedirect = errors.New("auth: token endpoint answered with a redirect; not followed")

// tokenTimeout bounds a token request; http.DefaultClient, used before,
// has none.
const tokenTimeout = 30 * time.Second

// httpClient returns the *http.Client for token requests: no redirects
// followed, a timeout, and optionally no TLS certificate verification.
func httpClient(tlsSkipVerify bool) *http.Client {
	c := &http.Client{
		Timeout:       tokenTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errTokenRedirect },
	}
	if tlsSkipVerify {
		c.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		}
	}
	return c
}

// Config describes one OAuth2 authorization server and the client registered
// with it. OnPremiseConfig fills it for an SAP on-premise system. For SAP BTP
// it is meant to take the XSUAA binding values: AuthURL = uaa.url +
// "/oauth/authorize", TokenURL = uaa.url + "/oauth/token", ClientID =
// uaa.clientid, ClientSecret = uaa.clientsecret. That use is unverified
// against a BTP system.
type Config struct {
	AuthURL  string // authorization endpoint
	TokenURL string // token endpoint
	ClientID string
	// ClientSecret is optional. When set, token requests authenticate with
	// HTTP Basic and omit client_id from the body. With TLSSkipVerify the
	// secret travels over an unverified connection.
	ClientSecret  string
	TLSSkipVerify bool
}

// OnPremiseConfig returns the Config for an SAP on-premise system: public
// client, endpoints below {host}/sap/bc/sec/oauth2/.
func OnPremiseConfig(host, clientID string, tlsSkipVerify bool) Config {
	base := strings.TrimRight(host, "/") + "/sap/bc/sec/oauth2"
	return Config{
		AuthURL:       base + "/authorize",
		TokenURL:      base + "/token",
		ClientID:      clientID,
		TLSSkipVerify: tlsSkipVerify,
	}
}

// postToken posts form values to the token endpoint and returns the parsed TokenData.
func postToken(c Config, form url.Values) (TokenData, error) {
	// RFC 6749 section 2.3 allows one client authentication method per
	// request: Basic with a secret, client_id in the body without one.
	if c.ClientSecret == "" {
		form.Set("client_id", c.ClientID)
	}

	req, err := http.NewRequest(http.MethodPost, c.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenData{}, fmt.Errorf("token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.ClientSecret != "" {
		// Raw values, not the RFC 6749 section 2.3.1 form-encoding: XSUAA client
		// IDs contain "!" and "|", and SAP's own tooling sends them unencoded.
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}

	resp, err := httpClient(c.TLSSkipVerify).Do(req)
	if err != nil {
		return TokenData{}, fmt.Errorf("token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return TokenData{}, fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
	}

	var tr tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return TokenData{}, fmt.Errorf("decode token response: %w", err)
	}

	return TokenData{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}, nil
}

// ExchangeCode exchanges an authorization code for tokens. An empty
// codeVerifier sends no code_verifier (no PKCE).
func (c Config) ExchangeCode(code, codeVerifier, redirectURI string) (TokenData, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}

	return postToken(c, form)
}

// RefreshToken exchanges a refresh token for new tokens.
func (c Config) RefreshToken(refreshToken string) (TokenData, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)

	return postToken(c, form)
}

// ExchangeCode exchanges an authorization code for tokens using the PKCE flow
// against an SAP on-premise system; it is OnPremiseConfig(...).ExchangeCode.
// An empty codeVerifier leaves out the PKCE parameter (see Config.ExchangeCode).
// Use Config for any other authorization server.
func ExchangeCode(host, clientID, code, codeVerifier, redirectURI string, tlsSkipVerify bool) (TokenData, error) {
	return OnPremiseConfig(host, clientID, tlsSkipVerify).ExchangeCode(code, codeVerifier, redirectURI)
}

// RefreshToken exchanges a refresh token for new tokens against an SAP
// on-premise system; it is OnPremiseConfig(...).RefreshToken. Use Config for
// any other authorization server.
func RefreshToken(host, clientID, refreshToken string, tlsSkipVerify bool) (TokenData, error) {
	return OnPremiseConfig(host, clientID, tlsSkipVerify).RefreshToken(refreshToken)
}
