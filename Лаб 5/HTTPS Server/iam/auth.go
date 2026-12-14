package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/MicahParks/jwkset"
	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

type Claims struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Scope string `json:"scope"`
	jwt.RegisteredClaims
}

type TokenVerifier struct {
	keyfunc  jwt.Keyfunc
	issuer   string
	audience string
}

func NewTokenVerifier(ctx context.Context, jwksURL, issuer, audience string, timeout time.Duration) (*TokenVerifier, error) {
	remote, err := jwkset.NewStorageFromHTTP(jwksURL, jwkset.HTTPClientStorageOptions{
		Client:                    &http.Client{Timeout: timeout},
		Ctx:                       ctx,
		HTTPTimeout:               timeout,
		NoErrorReturnFirstHTTPReq: true,
		RefreshInterval:           time.Hour,
	})
	if err != nil {
		return nil, err
	}

	storage, err := jwkset.NewHTTPClient(jwkset.HTTPClientOptions{
		HTTPURLs:          map[string]jwkset.Storage{jwksURL: remote},
		RefreshUnknownKID: rate.NewLimiter(rate.Every(30*time.Second), 1),
	})
	if err != nil {
		return nil, err
	}

	keys, err := keyfunc.New(keyfunc.Options{
		Ctx:          ctx,
		Storage:      storage,
		UseWhitelist: []jwkset.USE{jwkset.UseSig},
	})
	if err != nil {
		return nil, err
	}

	return &TokenVerifier{
		keyfunc:  keys.Keyfunc,
		issuer:   issuer,
		audience: audience,
	}, nil
}

func (v *TokenVerifier) Verify(raw string) (*Claims, error) {
	var c Claims
	token, err := jwt.ParseWithClaims(raw, &c, v.keyfunc,
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)
	if err != nil || !token.Valid || c.Subject == "" {
		return nil, errors.New("invalid token")
	}
	return &c, nil
}

func HasScope(scopeList, required string) bool {
	for _, scope := range strings.Fields(scopeList) {
		if scope == required {
			return true
		}
	}
	return false
}
