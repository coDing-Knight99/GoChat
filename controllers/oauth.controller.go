package controllers

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"

	"golang.org/x/oauth2"
)

type OauthController struct {
	googleOAuthConfig *oauth2.Config
}

func generateRandomState() string {
	state := make([]byte, 32)
	if _, err := rand.Read(state); err != nil {
		panic("failed to generate OAuth state: " + err.Error())
	}

	return base64.RawURLEncoding.EncodeToString(state)
}

func NewOauthController(googleOAuthConfig *oauth2.Config) *OauthController {
	return &OauthController{
		googleOAuthConfig: googleOAuthConfig,
	}
}

func (oc *OauthController) GoogleLogin(w http.ResponseWriter, r *http.Request) {
	state := generateRandomState()

	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		Path:     "/",
		MaxAge:   300,
		HttpOnly: true,
		Secure:   false, // true in production
		SameSite: http.SameSiteLaxMode,
	})

	url := oc.googleOAuthConfig.AuthCodeURL(
		state,
		oauth2.AccessTypeOnline,
	)

	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

func (oc *OauthController) GoogleCallback(w http.ResponseWriter, r *http.Request) {

    state := r.URL.Query().Get("state")

    cookie, err := r.Cookie("oauth_state")
    if err != nil || cookie.Value != state {
        http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
        return
    }

    // Clear state cookie after validation
    http.SetCookie(w, &http.Cookie{
        Name:     "oauth_state",
        Value:    "",
        Path:     "/",
        MaxAge:   -1,
        HttpOnly: true,
        Secure:   false, // true in production
        SameSite: http.SameSiteLaxMode,
    })

    code := r.URL.Query().Get("code")

    if code == "" {
        http.Error(w, "Authorization code missing", http.StatusBadRequest)
        return
    }

    token, err := oc.googleOAuthConfig.Exchange(
        r.Context(),
        code,
    )

    if err != nil {
        http.Error(w, "OAuth exchange failed", http.StatusBadRequest)
        return
    }

    // Next:
    // 1. Validate ID token using Google's OIDC verifier.
    // 2. Extract verified email, name and Google subject.
    // 3. Find or create user in MongoDB.
    // 4. Generate your existing JWT.
    // 5. Set JWT as HttpOnly cookie.
    // 6. Redirect to frontend.

    _ = token
}