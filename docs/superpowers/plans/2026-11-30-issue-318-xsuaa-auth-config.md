# Configurable OAuth2 server for BTP (XSUAA) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The `auth` package can run the authorization-code flow against an OAuth2 server whose endpoints are not derived from the SAP host and which needs a client secret (SAP BTP XSUAA), while the existing on-premise functions behave as before.

**Architecture:** A new value type `auth.Config` holds the authorize endpoint, the token endpoint, the client ID, an optional client secret and the TLS switch. Its methods `AuthorizeURL`, `ExchangeCode` and `RefreshToken` do the work; PKCE is sent only when a challenge/verifier is passed. `OnPremiseConfig` builds today's `{host}/sap/bc/sec/oauth2/*` endpoints, and the existing package-level functions become one-line wrappers around it, so their signatures (called by aibap.mcp's `login` command) do not change.

**Tech Stack:** Go 1.26+ (Go 1.27 installed locally via winget; in Git Bash prepend `/c/Program Files/Go/bin` to `PATH`), standard library only (`net/http`, `net/url`, `net/http/httptest`).

**Spec:** GitHub issue Hochfrequenz/adtler#318, section "XSUAA logon", tasks 1, 2 and 4 (the `auth` tasks and their unit tests).

## Scope

In scope: the two `auth` tasks of #318 and their unit tests.

Out of scope, and why:

- `adt/builder.go` refresh wiring: the endpoints and the secret come from new `SAPSystem` fields in sap-mcp-config, which do not exist yet (latest release v2.0.0 has none). The builder keeps calling `auth.RefreshToken(host, …)`, which is unchanged in behaviour.
- Cloud-aware errors and the BTP integration test: both need a BTP instance, which the maintainers do not have.
- #302 / #303: own PRs (#309, #311).
- No `eachSystem` integration test and no `needs:integration-test` label: no integration test uses OAuth2, the authorization-code flow needs a browser, and the on-premise path is unchanged by construction (the old functions are wrappers, pinned by unit tests). The PR description says so.

The PR therefore links the issue as `Part of #318`, never with a closing keyword, and the consumer issue as `Related: Hochfrequenz/aibap.mcp#638`.

## Global Constraints

- Do not change the signatures of `AuthorizeURL`, `ExchangeCode` and `RefreshToken`.
- On-premise default endpoints stay `{host}/sap/bc/sec/oauth2/authorize` and `{host}/sap/bc/sec/oauth2/token`, with trailing slashes on `host` trimmed as today.
- PKCE default unchanged: the old functions keep sending `code_challenge` + `code_challenge_method=S256` and `code_verifier`.
- No new dependencies.
- The client secret never appears in a request body, a URL, or an error message.
- Unit-test fixture strings are placeholders (`client-a`, `secret-a`, …); no real XSUAA host names. Hoist strings used more than twice into a `const` block (goconst lint).
- Behaviour against XSUAA is *unverified* (no BTP instance). Doc comments say so where they describe XSUAA.

## Decisions (the implementer must not reopen these)

1. **Client authentication with a secret:** HTTP Basic via `req.SetBasicAuth(clientID, clientSecret)` — raw values, not the RFC 6749 §2.3.1 form-encoding. XSUAA client IDs look like `sb-abc!b1|abap-def!b2`; SAP's own open-ux-tools sends them raw. When a secret is set, `client_id` is **not** sent in the form body (RFC 6749 §2.3: one client-auth method per request). Without a secret, `client_id` stays in the body and no `Authorization` header is sent — exactly today's request.
2. **PKCE switch:** an empty `codeChallenge` in `Config.AuthorizeURL` omits both `code_challenge` and `code_challenge_method`; an empty `codeVerifier` in `Config.ExchangeCode` omits `code_verifier`. No separate boolean. The old package functions pass their arguments through, so a caller that passed `""` before (which never produced a valid request) now gets no PKCE parameters instead of empty ones.
3. **AuthURL with a query string:** `Config.AuthorizeURL` appends `"&"` instead of `"?"` when `AuthURL` already contains `?`. No `url.Parse`; for a URL without a query the result is byte-identical to today's by construction.
4. **Overlap with PR #309** (keeps the refresh token when a refresh response has none): that PR edits the body of `RefreshToken`. Whichever PR merges second rebases; the "keep the given refresh token" logic then belongs in `Config.RefreshToken`, the shared path. Do not pre-empt #309 in this PR; state this in the PR description.
5. **TLSSkipVerify with a secret:** allowed (caller's choice), but the `ClientSecret` doc comment warns that it then travels over an unverified connection.

## Review Focus

- XSUAA-shaped client ID (`!`, `|` characters) with a secret: the Basic header carries it unencoded. Pinned by `TestConfigExchangeCodeWithSecret`.
- Secret configured: Basic header on code exchange **and** refresh, no `client_id` and no secret in the form body; a failing token endpoint's error text does not contain the secret. Pinned by `TestConfigExchangeCodeWithSecret` and `TestConfigRefreshTokenWithSecret`.
- No secret configured: no `Authorization` header is sent at all (default request unchanged). Pinned by `TestConfigRefreshTokenWithoutSecret`.
- `AuthURL` that already has a query string, or a trailing slash on the host for the on-premise defaults. Pinned by `TestConfigAuthorizeURLKeepsExistingQuery` and `TestOnPremiseConfigEndpoints`.
- A redirect from the token endpoint must still not be followed. Guaranteed by the shared `httpClient`, whose `CheckRedirect` does not look at headers; pinned by the existing `TestTokenRequestDoesNotFollowRedirect` (no secret), which must keep passing unchanged.

---

### Task 1: `auth.Config` with token requests (code exchange, refresh)

**Files:**
- Modify: `auth/oauth2.go` (add `Config`, `OnPremiseConfig`, methods `ExchangeCode`, `RefreshToken`; rework `postToken`; turn package-level `ExchangeCode` / `RefreshToken` into wrappers)
- Test: `auth/oauth2_test.go`

**Interfaces:**
- Consumes: `TokenData` (auth/token.go), `httpClient(tlsSkipVerify bool) *http.Client`, `tokenResponse` (auth/oauth2.go).
- Produces:
  ```go
  // Config describes one OAuth2 authorization server and the client registered with it.
  type Config struct {
      AuthURL       string // authorization endpoint
      TokenURL      string // token endpoint
      ClientID      string
      ClientSecret  string // optional; when set, sent as HTTP Basic on token requests
      TLSSkipVerify bool
  }
  func OnPremiseConfig(host, clientID string, tlsSkipVerify bool) Config
  func (c Config) ExchangeCode(code, codeVerifier, redirectURI string) (TokenData, error)
  func (c Config) RefreshToken(refreshToken string) (TokenData, error)
  func postToken(c Config, form url.Values) (TokenData, error) // unexported, replaces postToken(host, form, tls)
  ```

- [ ] **Step 1: Write the failing tests** in `auth/oauth2_test.go`. In the `httptest` handlers, report mismatches with `t.Errorf` or by answering 400 as the existing tests do (never `t.Fatalf`, it runs on another goroutine); read the body with `io.ReadAll` + `url.ParseQuery`, so "no key in the body" checks the body only.
  - `TestOnPremiseConfigEndpoints`: `OnPremiseConfig("https://sap.example.com/", "client-a", true)` returns `AuthURL == "https://sap.example.com/sap/bc/sec/oauth2/authorize"`, `TokenURL == "https://sap.example.com/sap/bc/sec/oauth2/token"`, `ClientID == "client-a"`, `ClientSecret == ""`, `TLSSkipVerify == true`.
  - `TestConfigExchangeCodeWithSecret`: httptest server; `Config{TokenURL: srv.URL + "/oauth/token", ClientID: "sb-abc!b1|abap-def!b2", ClientSecret: "secret-a"}`; call `ExchangeCode("code-a", "", "http://localhost:1234/callback")`. Server asserts: `r.URL.Path == "/oauth/token"`; `r.BasicAuth()` returns `("sb-abc!b1|abap-def!b2", "secret-a", true)`; form has `grant_type=authorization_code`, `code=code-a`, `redirect_uri=…`; form has **no** `client_id`, **no** `code_verifier`, **no** `client_secret` key. Returns a token JSON; test asserts the returned `AccessToken`.
  - `TestConfigRefreshTokenWithoutSecret`: `Config{TokenURL: srv.URL + "/custom/token", ClientID: "client-a"}`; `RefreshToken("refresh-a")`. Server asserts path `/custom/token`, `r.Header.Get("Authorization") == ""`, form `grant_type=refresh_token`, `refresh_token=refresh-a`, `client_id=client-a`.
  - `TestConfigRefreshTokenWithSecret`: `Config{TokenURL: srv.URL + "/oauth/token", ClientID: "sb-abc!b1|abap-def!b2", ClientSecret: "secret-a"}.RefreshToken("refresh-a")`. Server checks `r.BasicAuth()` as above, form `grant_type=refresh_token`, `refresh_token=refresh-a`, no `client_id`, no `client_secret`; then answers 401. Test asserts an error is returned and its text does not contain `"secret-a"`; it must also fail if the handler recorded a mismatch.

- [ ] **Step 2: Run them to verify they fail**

  Run: `go test ./auth/ -run 'TestOnPremiseConfig|TestConfig' -v`
  Expected: build failure, `undefined: OnPremiseConfig` / `undefined: Config`.

- [ ] **Step 3: Implement** in `auth/oauth2.go`:
  - `Config`, `OnPremiseConfig` as in Interfaces (endpoints built from `strings.TrimRight(host, "/")`).
  - `postToken(c Config, form url.Values)`: if `c.ClientSecret == ""` set `form["client_id"]`; build the request with `http.NewRequest(http.MethodPost, c.TokenURL, …)`, `Content-Type: application/x-www-form-urlencoded`, and `SetBasicAuth(c.ClientID, c.ClientSecret)` only when the secret is set; send with `httpClient(c.TLSSkipVerify).Do`. Status and decode handling unchanged.
  - `Config.ExchangeCode`: form `grant_type`, `code`, `redirect_uri`, plus `code_verifier` only when non-empty.
  - `Config.RefreshToken`: form `grant_type`, `refresh_token`.
  - Package-level `ExchangeCode(host, clientID, code, codeVerifier, redirectURI, tls)` → `OnPremiseConfig(host, clientID, tls).ExchangeCode(code, codeVerifier, redirectURI)`; same for `RefreshToken`. Update their doc comments to point at `Config`.
  - Doc comment on `Config` names the BTP use (XSUAA `uaa.url` + `/oauth/authorize` and `/oauth/token`, `uaa.clientid`, `uaa.clientsecret`) and marks it *unverified against a BTP system*; doc comment on the Basic-auth branch states decision 1.

- [ ] **Step 4: Run the package tests**

  Run: `go test ./auth/ -v`
  Expected: all PASS, including the unchanged `TestExchangeCode`, `TestRefreshToken`, `TestRefreshTokenServerError`, `TestTokenRequestDoesNotFollowRedirect`.

- [ ] **Step 5: See the secret test guard the logic.** Temporarily send `client_id` in the body even when a secret is set; `TestConfigExchangeCodeWithSecret` must FAIL. Revert.

- [ ] **Step 6: Commit**

  ```bash
  git add auth/oauth2.go auth/oauth2_test.go
  git commit -m "feat(#318): configurable OAuth2 token endpoint and client secret"
  ```

### Task 2: `Config.AuthorizeURL` with optional PKCE, README

**Files:**
- Modify: `auth/oauth2.go` (method `AuthorizeURL`; package-level `AuthorizeURL` becomes a wrapper)
- Modify: `README.md:64` (the `auth/` row of the package table)
- Test: `auth/oauth2_test.go`

**Interfaces:**
- Consumes: `Config`, `OnPremiseConfig` from Task 1.
- Produces: `func (c Config) AuthorizeURL(redirectURI, codeChallenge string) string`

- [ ] **Step 1: Write the failing tests**:
  - `TestConfigAuthorizeURLWithoutPKCE`: `Config{AuthURL: "https://uaa.example.com/oauth/authorize", ClientID: "client-a"}.AuthorizeURL("http://localhost:1234/callback", "")` parses to path `/oauth/authorize`, query `response_type=code`, `client_id=client-a`, `redirect_uri=…`, and has neither `code_challenge` nor `code_challenge_method` (`q.Has`).
  - `TestConfigAuthorizeURLKeepsExistingQuery`: `AuthURL: "https://uaa.example.com/oauth/authorize?tenant=t1"`, challenge `"chal-a"`; result query has `tenant=t1`, `code_challenge=chal-a`, `code_challenge_method=S256`, and the URL contains exactly one `?`.
  - `TestAuthorizeURLUnchanged`: the package-level `AuthorizeURL("https://sap.example.com/", "client-a", "http://localhost:1234/callback", "chal-a")` equals the literal string `https://sap.example.com/sap/bc/sec/oauth2/authorize?client_id=client-a&code_challenge=chal-a&code_challenge_method=S256&redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback&response_type=code` (today's output; check it against `main` before the change).

- [ ] **Step 2: Run them to verify the new ones fail**

  Run: `go test ./auth/ -run 'AuthorizeURL' -v`
  Expected: build failure `c.AuthorizeURL undefined` (type Config has no field or method AuthorizeURL).

- [ ] **Step 3: Implement** `Config.AuthorizeURL`: fresh `url.Values` with `response_type`, `client_id`, `redirect_uri`, and the two PKCE keys only when `codeChallenge != ""`; separator `"&"` if `strings.Contains(c.AuthURL, "?")`, else `"?"`; return `c.AuthURL + sep + q.Encode()`. Package-level `AuthorizeURL` → `OnPremiseConfig(host, clientID, false).AuthorizeURL(redirectURI, codeChallenge)`.

  README `auth/` row: `OAuth2 authorization-code flow (on-premise PKCE, or a configurable server with client secret such as BTP XSUAA) and on-disk token storage`.

- [ ] **Step 4: See the PKCE switch guarded.** Temporarily set `code_challenge` unconditionally; `TestConfigAuthorizeURLWithoutPKCE` must FAIL. Revert.

- [ ] **Step 5: Run the full gate**

  Run: `go test ./...`, `go vet ./...`, `go build -tags integration ./adt/...`, `go vet -tags='integration transport' ./...`, `golangci-lint run --enable dupl,goconst,gocyclo ./...` (if installed), `git ls-files -z | xargs -0 go run ./tools/datacheck`
  Expected: all PASS / no findings.

- [ ] **Step 6: Commit**

  ```bash
  git add auth/oauth2.go auth/oauth2_test.go README.md
  git commit -m "feat(#318): configurable authorize endpoint with optional PKCE"
  ```
