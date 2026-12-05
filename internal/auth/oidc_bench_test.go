package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/auth/authtest"
)

// BenchmarkVerifyToken is the check at the start of every call that carries a token: parse it,
// verify its signature with the cached key and check its claims. The keys come from a local
// provider and are fetched once before the timer starts. It lives apart from
// auth_bench_test.go because v0.2.4 has no OIDC, and that file also runs on the old tag.
func BenchmarkVerifyToken(b *testing.B) {
	ctx := context.Background()
	p := authtest.NewIDP(b)
	ec := p.NewKey("ec-1")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		b.Fatal(err)
	}
	p.Publish("rsa-1", &rsaKey.PublicKey, "RS256")
	o, err := auth.NewOIDC(auth.OIDCConfig{
		Issuer:      p.Issuer(),
		Audience:    authtest.Audience,
		TeamsClaim:  "groups",
		RolesClaim:  "roles",
		RoleMapping: map[string]auth.Role{"tp-admins": auth.RoleAdmin, "tp-auditors": auth.RoleViewer},
		Client:      p.Client(),
		// The provider's clock stands still, so the token never expires and the keys are
		// never due for a refresh during the run.
		Now: p.Clock.Now,
	})
	if err != nil {
		b.Fatal(err)
	}
	tokens := []struct {
		alg   string
		token string
	}{
		{"RS256", authtest.Sign(b, jose.RS256, rsaKey, "rsa-1", p.Claims())},
		{"ES256", authtest.Sign(b, jose.ES256, ec, "ec-1", p.Claims())},
	}
	for _, tc := range tokens {
		if _, err := o.Verify(ctx, tc.token); err != nil {
			b.Fatalf("%s: %v", tc.alg, err)
		}
	}
	fetches := p.FetchCount()

	for _, tc := range tokens {
		b.Run(tc.alg, func(b *testing.B) {
			b.Run("serial", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := o.Verify(ctx, tc.token); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("parallel", func(b *testing.B) {
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if _, err := o.Verify(ctx, tc.token); err != nil {
							b.Error(err)
							return
						}
					}
				})
			})
		})
	}
	if got := p.FetchCount(); got != fetches {
		b.Fatalf("the keys were fetched %d more times during the run", got-fetches)
	}
}
