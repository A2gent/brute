package antigravitycli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultQuotaSummaryURL = "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary"
	quotaSummaryTimeout    = 15 * time.Second
	quotaSummaryUserAgent  = "antigravity"
	accessTokenEnv         = "AAGENT_ANTIGRAVITY_ACCESS_TOKEN"
	macOSKeychainService   = "gemini"
	macOSKeychainAccount   = "antigravity"
	keyringBase64Prefix    = "go-keyring-base64:"
	defaultOAuthTokenURL   = "https://oauth2.googleapis.com/token"
	// Public installed-app OAuth client embedded in the agy binary; refresh tokens from agy login are bound to it.
	oauthClientID     = ""
	oauthClientSecret = ""
	tokenExpiryMargin = time.Minute
)

type QuotaSummary struct {
	Groups []QuotaGroup `json:"groups"`
}

type QuotaGroup struct {
	DisplayName string        `json:"displayName"`
	Buckets     []QuotaBucket `json:"buckets"`
}

type QuotaBucket struct {
	BucketID          string  `json:"bucketId"`
	DisplayName       string  `json:"displayName"`
	Window            string  `json:"window"`
	ResetTime         string  `json:"resetTime"`
	RemainingFraction float64 `json:"remainingFraction"`
}

type keyringToken struct {
	Token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Expiry       string `json:"expiry"`
	} `json:"token"`
}

type cachedToken struct {
	accessToken string
	expiresAt   time.Time
}

var (
	refreshedTokenMu sync.Mutex
	refreshedToken   cachedToken
)

// ResolveAccessToken returns a valid Antigravity OAuth access token.
// WHY: agy refreshes the keychain token only while it runs, so the stored one is often expired;
// we refresh it ourselves and keep the result in memory instead of writing to agy's keychain entry.
func ResolveAccessToken(ctx context.Context) (string, error) {
	if token := strings.TrimSpace(os.Getenv(accessTokenEnv)); token != "" {
		return token, nil
	}
	stored, err := readKeychainToken()
	if err != nil {
		return "", err
	}
	return resolveStoredToken(ctx, nil, defaultOAuthTokenURL, stored, time.Now())
}

func resolveStoredToken(ctx context.Context, client *http.Client, tokenURL string, stored keyringToken, now time.Time) (string, error) {
	accessToken := strings.TrimSpace(stored.Token.AccessToken)
	if expiry, err := time.Parse(time.RFC3339Nano, stored.Token.Expiry); err == nil && accessToken != "" && now.Add(tokenExpiryMargin).Before(expiry) {
		return accessToken, nil
	}
	refreshToken := strings.TrimSpace(stored.Token.RefreshToken)
	if refreshToken == "" {
		if accessToken == "" {
			return "", fmt.Errorf("Antigravity keychain entry does not contain an access token")
		}
		return accessToken, nil
	}

	refreshedTokenMu.Lock()
	defer refreshedTokenMu.Unlock()
	if refreshedToken.accessToken != "" && now.Add(tokenExpiryMargin).Before(refreshedToken.expiresAt) {
		return refreshedToken.accessToken, nil
	}
	token, err := refreshAccessToken(ctx, client, tokenURL, refreshToken, now)
	if err != nil {
		return "", err
	}
	refreshedToken = token
	return token.accessToken, nil
}

func refreshAccessToken(ctx context.Context, client *http.Client, tokenURL, refreshToken string, now time.Time) (cachedToken, error) {
	if client == nil {
		client = http.DefaultClient
	}
	requestCtx, cancel := context.WithTimeout(ctx, quotaSummaryTimeout)
	defer cancel()
	form := url.Values{
		"client_id":     {oauthClientID},
		"client_secret": {oauthClientSecret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return cachedToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return cachedToken{}, fmt.Errorf("failed to refresh Antigravity token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return cachedToken{}, fmt.Errorf("failed to read Antigravity token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return cachedToken{}, fmt.Errorf("Antigravity token refresh failed (%d); run `agy` and sign in again", resp.StatusCode)
	}
	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || strings.TrimSpace(payload.AccessToken) == "" {
		return cachedToken{}, fmt.Errorf("Antigravity token refresh returned no access token")
	}
	return cachedToken{
		accessToken: payload.AccessToken,
		expiresAt:   now.Add(time.Duration(payload.ExpiresIn) * time.Second),
	}, nil
}

func readKeychainToken() (keyringToken, error) {
	if runtime.GOOS != "darwin" {
		return keyringToken{}, fmt.Errorf("Antigravity access token is only read from the macOS keychain; set %s", accessTokenEnv)
	}
	out, err := exec.Command("security", "find-generic-password", "-s", macOSKeychainService, "-a", macOSKeychainAccount, "-w").Output()
	if err != nil {
		return keyringToken{}, fmt.Errorf("Antigravity login not found in keychain; run `agy` and sign in")
	}
	raw := strings.TrimSpace(string(out))
	if !strings.HasPrefix(raw, keyringBase64Prefix) {
		return keyringToken{}, fmt.Errorf("unexpected Antigravity keychain entry format")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, keyringBase64Prefix))
	if err != nil {
		return keyringToken{}, fmt.Errorf("failed to decode Antigravity keychain entry: %w", err)
	}
	var payload keyringToken
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return keyringToken{}, fmt.Errorf("failed to parse Antigravity keychain entry: %w", err)
	}
	return payload, nil
}

// FetchQuotaSummary loads weekly and 5-hour quota buckets from the Antigravity backend.
// WHY: the endpoint rejects requests without the agy User-Agent with 403.
func FetchQuotaSummary(ctx context.Context, client *http.Client, url, accessToken string) (QuotaSummary, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if strings.TrimSpace(url) == "" {
		url = defaultQuotaSummaryURL
	}
	requestCtx, cancel := context.WithTimeout(ctx, quotaSummaryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		return QuotaSummary{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", quotaSummaryUserAgent)
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := client.Do(req)
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("failed to fetch Antigravity quota: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("failed to read Antigravity quota response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return QuotaSummary{}, fmt.Errorf("Antigravity quota unavailable (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var summary QuotaSummary
	if err := json.Unmarshal(body, &summary); err != nil {
		return QuotaSummary{}, fmt.Errorf("failed to parse Antigravity quota response: %w", err)
	}
	return summary, nil
}
