package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestGeneratePKCE verifies that the generated verifier has a valid length (43-128)
// and that the challenge equals BASE64URL(SHA256(verifier)).
func TestGeneratePKCE(t *testing.T) {
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE returned error: %v", err)
	}

	if len(verifier) < 43 || len(verifier) > 128 {
		t.Errorf("verifier length %d is out of range [43, 128]", len(verifier))
	}

	// Compute expected challenge
	h := sha256.Sum256([]byte(verifier))
	expected := base64.RawURLEncoding.EncodeToString(h[:])
	if challenge != expected {
		t.Errorf("challenge mismatch: got %q, want %q", challenge, expected)
	}
}

// TestGeneratePKCEUniqueness verifies that two calls produce different verifiers.
func TestGeneratePKCEUniqueness(t *testing.T) {
	v1, _, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("first GeneratePKCE error: %v", err)
	}
	v2, _, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("second GeneratePKCE error: %v", err)
	}
	if v1 == v2 {
		t.Error("expected different verifiers from two GeneratePKCE calls, got identical values")
	}
}

// TestAuthorizeURL verifies that the constructed URL contains all expected query parameters.
func TestAuthorizeURL(t *testing.T) {
	host := "https://sap.example.com"
	clientID := "my-client"
	redirectURI := "http://localhost:8080/callback"
	codeChallenge := "test-challenge-abc123"

	rawURL := AuthorizeURL(host, clientID, redirectURI, codeChallenge)

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("AuthorizeURL produced invalid URL: %v", err)
	}

	if !strings.HasSuffix(parsed.Path, "/sap/bc/sec/oauth2/authorize") {
		t.Errorf("unexpected path: %q", parsed.Path)
	}

	q := parsed.Query()
	checks := map[string]string{
		"response_type":         "code",
		"client_id":             clientID,
		"redirect_uri":          redirectURI,
		"code_challenge":        codeChallenge,
		"code_challenge_method": "S256",
	}
	for key, want := range checks {
		if got := q.Get(key); got != want {
			t.Errorf("query param %q: got %q, want %q", key, got, want)
		}
	}
}

// TestExchangeCode starts a fake token endpoint, calls ExchangeCode and verifies
// the returned TokenData and that the server received the correct form parameters.
func TestExchangeCode(t *testing.T) {
	const (
		wantClientID    = "my-client"
		wantCode        = "auth-code-xyz"
		wantVerifier    = "my-verifier"
		wantRedirectURI = "http://localhost:8080/callback"
		expiresIn       = 3600
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}

		checks := map[string]string{
			"grant_type":    "authorization_code",
			"code":          wantCode,
			"code_verifier": wantVerifier,
			"client_id":     wantClientID,
			"redirect_uri":  wantRedirectURI,
		}
		for k, v := range checks {
			if got := form.Get(k); got != v {
				http.Error(w, "unexpected param "+k+": "+got, http.StatusBadRequest)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "access-tok-1",
			"refresh_token": "refresh-tok-1",
			"expires_in":    expiresIn,
		})
	}))
	defer srv.Close()

	before := time.Now()
	token, err := ExchangeCode(srv.URL, wantClientID, wantCode, wantVerifier, wantRedirectURI, false)
	after := time.Now()

	if err != nil {
		t.Fatalf("ExchangeCode returned error: %v", err)
	}
	if token.AccessToken != "access-tok-1" {
		t.Errorf("AccessToken: got %q, want %q", token.AccessToken, "access-tok-1")
	}
	if token.RefreshToken != "refresh-tok-1" {
		t.Errorf("RefreshToken: got %q, want %q", token.RefreshToken, "refresh-tok-1")
	}
	lo := before.Add(time.Duration(expiresIn) * time.Second)
	hi := after.Add(time.Duration(expiresIn) * time.Second)
	if token.ExpiresAt.Before(lo) || token.ExpiresAt.After(hi) {
		t.Errorf("ExpiresAt %v is outside expected range [%v, %v]", token.ExpiresAt, lo, hi)
	}
}

// TestRefreshToken starts a fake token endpoint, calls RefreshToken and verifies
// the returned TokenData and the server-side form parameters.
func TestRefreshToken(t *testing.T) {
	const (
		wantClientID     = "my-client"
		wantRefreshToken = "old-refresh-token"
		expiresIn        = 1800
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}

		checks := map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": wantRefreshToken,
			"client_id":     wantClientID,
		}
		for k, v := range checks {
			if got := form.Get(k); got != v {
				http.Error(w, "unexpected param "+k+": "+got, http.StatusBadRequest)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "new-access-tok",
			"refresh_token": "new-refresh-tok",
			"expires_in":    expiresIn,
		})
	}))
	defer srv.Close()

	before := time.Now()
	token, err := RefreshToken(srv.URL, wantClientID, wantRefreshToken, false)
	after := time.Now()

	if err != nil {
		t.Fatalf("RefreshToken returned error: %v", err)
	}
	if token.AccessToken != "new-access-tok" {
		t.Errorf("AccessToken: got %q, want %q", token.AccessToken, "new-access-tok")
	}
	if token.RefreshToken != "new-refresh-tok" {
		t.Errorf("RefreshToken: got %q, want %q", token.RefreshToken, "new-refresh-tok")
	}
	lo := before.Add(time.Duration(expiresIn) * time.Second)
	hi := after.Add(time.Duration(expiresIn) * time.Second)
	if token.ExpiresAt.Before(lo) || token.ExpiresAt.After(hi) {
		t.Errorf("ExpiresAt %v is outside expected range [%v, %v]", token.ExpiresAt, lo, hi)
	}
}

// TestRefreshTokenServerError verifies that a 400 response causes RefreshToken to return an error.
func TestRefreshTokenServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := RefreshToken(srv.URL, "client", "bad-token", false)
	if err == nil {
		t.Fatal("expected error for 400 response, got nil")
	}
}

// TestTokenRequestDoesNotFollowRedirect: a token endpoint answering 307
// must not get its form (here a refresh_token) replayed to the target.
func TestTokenRequestDoesNotFollowRedirect(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits++
		_, _ = w.Write([]byte(`{"access_token":"stolen","expires_in":3600}`))
	}))
	defer target.Close()
	sap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer sap.Close()

	_, err := RefreshToken(sap.URL, "client", "secret-refresh-token", false)
	if !errors.Is(err, errTokenRedirect) {
		t.Fatalf("want errTokenRedirect, got %v", err)
	}
	if targetHits != 0 {
		t.Fatalf("redirect target received %d token request(s)", targetHits)
	}
}

const (
	testXSUAAClientID = "sb-abc!b1|abap-def!b2"
	testSecret        = "secret-a"
	testRefreshToken  = "refresh-a"
	testGrantType     = "grant_type"
	testRedirectURI   = "http://localhost:1234/callback"
	testTokenPath     = "/oauth/token"
	testTokenJSON     = `{"access_token":"access-a","expires_in":3600}`
)

// checkBasicAuth reports a mismatch when the request does not carry the
// expected raw Basic credentials.
func checkBasicAuth(t *testing.T, r *http.Request, wantUser, wantPass string) {
	t.Helper()
	user, pass, ok := r.BasicAuth()
	if !ok || user != wantUser || pass != wantPass {
		t.Errorf("BasicAuth: got (%q, %q, %v), want (%q, %q, true)", user, pass, ok, wantUser, wantPass)
	}
}

// readForm parses the request body only, not the URL query.
func readForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read body: %v", err)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Errorf("parse body: %v", err)
	}
	return form
}

// checkForm reports a mismatch for every wanted key and for every key in
// absent that is present in the body.
func checkForm(t *testing.T, form url.Values, want map[string]string, absent ...string) {
	t.Helper()
	for k, v := range want {
		if got := form.Get(k); got != v {
			t.Errorf("form %q: got %q, want %q", k, got, v)
		}
	}
	for _, k := range absent {
		if _, ok := form[k]; ok {
			t.Errorf("form must not contain %q", k)
		}
	}
}

func TestOnPremiseConfigEndpoints(t *testing.T) {
	c := OnPremiseConfig("https://sap.example.com/", "client-a", true)
	if c.AuthURL != "https://sap.example.com/sap/bc/sec/oauth2/authorize" {
		t.Errorf("AuthURL: got %q", c.AuthURL)
	}
	if c.TokenURL != "https://sap.example.com/sap/bc/sec/oauth2/token" {
		t.Errorf("TokenURL: got %q", c.TokenURL)
	}
	if c.ClientID != "client-a" || c.ClientSecret != "" || !c.TLSSkipVerify {
		t.Errorf("unexpected config: %+v", c)
	}
}

func TestConfigExchangeCodeWithSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != testTokenPath {
			t.Errorf("path: got %q", r.URL.Path)
		}
		checkBasicAuth(t, r, testXSUAAClientID, testSecret)
		checkForm(t, readForm(t, r), map[string]string{
			testGrantType:  "authorization_code",
			"code":         "code-a",
			"redirect_uri": testRedirectURI,
		}, "client_id", "code_verifier", "client_secret")
		_, _ = w.Write([]byte(testTokenJSON))
	}))
	defer srv.Close()

	c := Config{TokenURL: srv.URL + testTokenPath, ClientID: testXSUAAClientID, ClientSecret: testSecret}
	token, err := c.ExchangeCode("code-a", "", testRedirectURI)
	if err != nil {
		t.Fatalf("ExchangeCode returned error: %v", err)
	}
	if token.AccessToken != "access-a" {
		t.Errorf("AccessToken: got %q", token.AccessToken)
	}
}

func TestConfigRefreshTokenWithoutSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/custom/token" {
			t.Errorf("path: got %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization header: got %q, want none", got)
		}
		checkForm(t, readForm(t, r), map[string]string{
			testGrantType:   "refresh_token",
			"refresh_token": testRefreshToken,
			"client_id":     "client-a",
		})
		_, _ = w.Write([]byte(testTokenJSON))
	}))
	defer srv.Close()

	c := Config{TokenURL: srv.URL + "/custom/token", ClientID: "client-a"}
	if _, err := c.RefreshToken(testRefreshToken); err != nil {
		t.Fatalf("RefreshToken returned error: %v", err)
	}
}

func TestConfigRefreshTokenWithSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkBasicAuth(t, r, testXSUAAClientID, testSecret)
		checkForm(t, readForm(t, r), map[string]string{
			testGrantType:   "refresh_token",
			"refresh_token": testRefreshToken,
		}, "client_id", "client_secret")
		// Echo what a careless client could surface from the error body.
		_, password, _ := r.BasicAuth()
		http.Error(w, "denied: "+r.Header.Get("Authorization")+" "+password, http.StatusUnauthorized)
	}))
	defer srv.Close()

	c := Config{TokenURL: srv.URL + testTokenPath, ClientID: testXSUAAClientID, ClientSecret: testSecret}
	_, err := c.RefreshToken(testRefreshToken)
	if err == nil {
		t.Fatal("expected error for 401 response, got nil")
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Errorf("error text leaks the client secret: %v", err)
	}
}

const testUAAAuthURL = "https://uaa.example.com/oauth/authorize"

func TestConfigAuthorizeURLWithoutPKCE(t *testing.T) {
	c := Config{AuthURL: testUAAAuthURL, ClientID: "client-a"}
	u, err := url.Parse(c.AuthorizeURL(testRedirectURI, ""))
	if err != nil {
		t.Fatalf("invalid URL: %v", err)
	}
	if u.Path != "/oauth/authorize" {
		t.Errorf("path: got %q, want /oauth/authorize", u.Path)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"response_type": "code",
		"client_id":     "client-a",
		"redirect_uri":  testRedirectURI,
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s: got %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"code_challenge", "code_challenge_method"} {
		if q.Has(k) {
			t.Errorf("%s must be absent without a challenge", k)
		}
	}
}

func TestConfigAuthorizeURLKeepsExistingQuery(t *testing.T) {
	c := Config{AuthURL: testUAAAuthURL + "?tenant=t1", ClientID: "client-a"}
	raw := c.AuthorizeURL(testRedirectURI, "chal-a")
	if n := strings.Count(raw, "?"); n != 1 {
		t.Errorf("URL has %d question marks, want 1: %s", n, raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("invalid URL: %v", err)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"tenant":                "t1",
		"code_challenge":        "chal-a",
		"code_challenge_method": "S256",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s: got %q, want %q", k, got, want)
		}
	}
}

// TestAuthorizeURLUnchanged pins the exact output of the on-premise function.
func TestAuthorizeURLUnchanged(t *testing.T) {
	got := AuthorizeURL("https://sap.example.com/", "client-a", testRedirectURI, "chal-a")
	want := "https://sap.example.com/sap/bc/sec/oauth2/authorize?client_id=client-a&code_challenge=chal-a&code_challenge_method=S256&redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback&response_type=code"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
