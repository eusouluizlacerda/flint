package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func fixedBigIntBytes(v *big.Int, size int) []byte {
	out := make([]byte, size)
	b := v.Bytes()
	copy(out[size-len(b):], b)
	return out
}

func signRSAJWT(t *testing.T, alg, kid string, priv *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	hdrJSON, err := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	signingInput := b64url(hdrJSON) + "." + b64url(payJSON)

	var hashAlg crypto.Hash
	switch alg[len(alg)-3:] {
	case "256":
		hashAlg = crypto.SHA256
	case "384":
		hashAlg = crypto.SHA384
	case "512":
		hashAlg = crypto.SHA512
	default:
		t.Fatalf("unsupported alg %s", alg)
	}
	digest, err := digestForHash(hashAlg, []byte(signingInput))
	if err != nil {
		t.Fatalf("digest: %v", err)
	}

	var sig []byte
	if alg[:2] == "PS" {
		sig, err = rsa.SignPSS(rand.Reader, priv, hashAlg, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	} else {
		sig, err = rsa.SignPKCS1v15(rand.Reader, priv, hashAlg, digest)
	}
	if err != nil {
		t.Fatalf("sign %s: %v", alg, err)
	}
	return signingInput + "." + b64url(sig)
}

func signECDSAJWT(t *testing.T, alg, kid string, priv *ecdsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	hdrJSON, err := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	signingInput := b64url(hdrJSON) + "." + b64url(payJSON)

	var (
		digest   []byte
		coordLen int
	)
	switch alg {
	case "ES256":
		h := sha256.Sum256([]byte(signingInput))
		digest, coordLen = h[:], 32
	case "ES384":
		h := sha512.Sum384([]byte(signingInput))
		digest, coordLen = h[:], 48
	case "ES512":
		h := sha512.Sum512([]byte(signingInput))
		digest, coordLen = h[:], 66
	default:
		t.Fatalf("unsupported ec alg %s", alg)
	}

	r, s, err := ecdsa.Sign(rand.Reader, priv, digest)
	if err != nil {
		t.Fatalf("ecdsa sign %s: %v", alg, err)
	}
	sig := append(fixedBigIntBytes(r, coordLen), fixedBigIntBytes(s, coordLen)...)
	return signingInput + "." + b64url(sig)
}

func rsaPublicJWK(kid string, pub *rsa.PublicKey) JWK {
	return JWK{
		Kty: "RSA",
		Kid: kid,
		Use: "sig",
		N:   b64url(pub.N.Bytes()),
		E:   b64url(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func ecPublicJWK(kid, crv string, coordLen int, pub *ecdsa.PublicKey) JWK {
	raw, _ := pub.Bytes()
	// Uncompressed ANSI X9.62 format: 0x04 || X(coordLen) || Y(coordLen)
	return JWK{
		Kty: "EC",
		Kid: kid,
		Use: "sig",
		Crv: crv,
		X:   b64url(raw[1 : 1+coordLen]),
		Y:   b64url(raw[1+coordLen : 1+2*coordLen]),
	}
}

func TestJWTSignatureAllAlgorithms(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	ec256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p256: %v", err)
	}
	ec384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p384: %v", err)
	}
	ec521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p521: %v", err)
	}

	jwks := JWKSet{
		Keys: []JWK{
			rsaPublicJWK("rsa1", &rsaKey.PublicKey),
			ecPublicJWK("ec256", "P-256", 32, &ec256.PublicKey),
			ecPublicJWK("ec384", "P-384", 48, &ec384.PublicKey),
			ecPublicJWK("ec521", "P-521", 66, &ec521.PublicKey),
		},
	}

	now := time.Now()
	baseClaims := map[string]any{
		"iss": "https://idp.azra.example",
		"sub": "user-123",
		"aud": "flint-fhir",
		"exp": now.Add(5 * time.Minute).Unix(),
		"iat": now.Unix(),
	}

	validator, err := NewOIDCValidator(OIDCConfig{
		Issuer:            "https://idp.azra.example",
		Audience:          "flint-fhir",
		StaticJWKS:        &jwks,
		SigningAlgorithms: []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512"},
	})
	if err != nil {
		t.Fatalf("NewOIDCValidator: %v", err)
	}

	for _, alg := range []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512"} {
		tok := signRSAJWT(t, alg, "rsa1", rsaKey, baseClaims)
		sc, err := validator.ValidateToken(context.Background(), tok)
		if err != nil {
			t.Fatalf("ValidateToken(%s) failed: %v", alg, err)
		}
		if sc.GetIssuer() != "https://idp.azra.example" || sc.GetSubject() != "user-123" {
			t.Fatalf("unexpected SecurityContext for %s: %+v", alg, sc)
		}
	}

	ecCases := []struct {
		alg string
		kid string
		key *ecdsa.PrivateKey
	}{
		{"ES256", "ec256", ec256},
		{"ES384", "ec384", ec384},
		{"ES512", "ec521", ec521},
	}
	for _, tc := range ecCases {
		tok := signECDSAJWT(t, tc.alg, tc.kid, tc.key, baseClaims)
		sc, err := validator.ValidateToken(context.Background(), tok)
		if err != nil {
			t.Fatalf("ValidateToken(%s) failed: %v", tc.alg, err)
		}
		if sc.GetSubject() != "user-123" {
			t.Fatalf("unexpected subject for %s: %q", tc.alg, sc.GetSubject())
		}
	}

	// Ensure default OIDCConfig rejects RS512 unless configured
	defaultVal, err := NewOIDCValidator(OIDCConfig{
		Issuer:     "https://idp.azra.example",
		Audience:   "flint-fhir",
		StaticJWKS: &jwks,
	})
	if err != nil {
		t.Fatalf("default validator: %v", err)
	}
	if _, err := defaultVal.ValidateToken(context.Background(), signRSAJWT(t, "RS512", "rsa1", rsaKey, baseClaims)); !errors.Is(err, ErrUnsupportedAlg) {
		t.Fatalf("expected ErrUnsupportedAlg for unconfigured RS512, got %v", err)
	}
}

func TestZitadelPerTenantRoleIsolation(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	jwks := JWKSet{Keys: []JWK{rsaPublicJWK("z1", &rsaKey.PublicKey)}}

	val, err := NewZitadelValidator(ZitadelConfig{
		OIDCConfig: OIDCConfig{
			Issuer:     "https://auth.azra.example",
			Audience:   "flint",
			StaticJWKS: &jwks,
		},
		TenantFromOrgDomain: true,
		RoleToScopes: map[string]string{
			"viewer": "user/Patient.rs",
			"admin":  "system/*.*",
		},
	})
	if err != nil {
		t.Fatalf("NewZitadelValidator: %v", err)
	}

	now := time.Now()
	// Alice is viewer in hospital-a (org_a), admin ONLY in hospital-b (org_b)
	claims := map[string]any{
		"iss":                 "https://auth.azra.example",
		"sub":                 "alice",
		"aud":                 "flint",
		"exp":                 now.Add(10 * time.Minute).Unix(),
		ZitadelClaimOrgID:     "org_a",
		ZitadelClaimOrgDomain: "hospital-a.azra.dev",
		ZitadelClaimRoles: map[string]any{
			"viewer": map[string]any{"org_a": "hospital-a.azra.dev"},
			"admin":  map[string]any{"org_b": "hospital-b.azra.dev"},
		},
	}
	tok := signRSAJWT(t, "RS256", "z1", rsaKey, claims)

	sc, err := val.ValidateToken(context.Background(), tok)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if sc.GetTenantId() != "hospital_a" {
		t.Fatalf("expected active tenant hospital_a, got %q", sc.GetTenantId())
	}
	if !Allows(sc, "Patient", ActionRead) {
		t.Fatalf("expected reader scope in hospital_a")
	}
	if Allows(sc, "Patient", ActionDelete) {
		t.Fatalf("SECURITY BUG: admin role from org_b leaked into hospital_a scopes!")
	}

	// Switching via ResolveTenantContext to hospital_b grants ONLY hospital_b's admin role
	scB, err := ResolveTenantContext(sc, "hospital_b")
	if err != nil {
		t.Fatalf("ResolveTenantContext(hospital_b): %v", err)
	}
	if !Allows(scB, "Patient", ActionDelete) {
		t.Fatalf("expected admin delete permission inside hospital_b")
	}
	if scB.GetOperatorCrossTenant() {
		t.Fatalf("direct tenant grant should keep OperatorCrossTenant=false")
	}

	// Unlisted tenant must fail closed
	if _, err := ResolveTenantContext(sc, "hospital_c"); !errors.Is(err, ErrTenantForbidden) {
		t.Fatalf("expected ErrTenantForbidden for hospital_c, got %v", err)
	}
}

func TestTrustDocValidatorMultiIssuerShapesAndSecurity(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ec key: %v", err)
	}
	workloadKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("workload rsa key: %v", err)
	}

	// Serve EC issuer JWKS dynamically over HTTPS test server (AllowPlaintextHTTPJWKS=true for httptest)
	jwksCalls := 0
	rotatedKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	serveRotated := false
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwksCalls++
		keys := []JWK{ecPublicJWK("ec-1", "P-256", 32, &ecKey.PublicKey)}
		if serveRotated {
			keys = append(keys, rsaPublicJWK("rot-2", &rotatedKey.PublicKey))
		}
		_ = json.NewEncoder(w).Encode(JWKSet{Keys: keys})
	}))
	defer jwksSrv.Close()

	inlineRSAJWKS, _ := json.Marshal(JWKSet{Keys: []JWK{rsaPublicJWK("z-1", &rsaKey.PublicKey)}})
	inlineWorkloadJWKS, _ := json.Marshal(JWKSet{Keys: []JWK{rsaPublicJWK("w-1", &workloadKey.PublicKey)}})

	rawDoc := map[string]any{
		"issuers": []any{
			map[string]any{
				"issuer":            "https://zitadel.azra.example",
				"audiences":         []string{"azra-fhir", "flint"},
				"jwks":              json.RawMessage(inlineRSAJWKS),
				"signingAlgorithms": []string{"RS256", "PS256"},
				"claims": map[string]any{
					"shape":             "grantMap",
					"grantsClaim":       "urn:zitadel:iam:org:project:roles",
					"homeTenantClaim":   "home_tenant",
					"activeTenantClaim": "active_tenant",
					"operatorRole":      "azra-operator",
					"platformTenant":    "azra-platform",
					"actorClaim":        "act",
				},
			},
			map[string]any{
				"issuer":            "https://keycloak.azra.example/realms/main",
				"audiences":         []string{"azra-fhir"},
				"jwksUrl":           jwksSrv.URL,
				"signingAlgorithms": []string{"ES256", "RS256"},
				"claims": map[string]any{
					"shape":                 "list",
					"tenantsClaim":          "tenants",
					"rolesClaim":            "roles",
					"activeTenantClaim":     "active_tenant",
					"activeTenantSlugClaim": "active_tenant_slug",
				},
			},
			map[string]any{
				"issuer":            "https://workload.azra.internal",
				"audiences":         []string{"azra-fhir"},
				"jwks":              json.RawMessage(inlineWorkloadJWKS),
				"signingAlgorithms": []string{"RS256"},
				"claims": map[string]any{
					"shape":      "none",
					"actorClaim": "act",
				},
			},
		},
	}
	docBytes, _ := json.Marshal(rawDoc)
	doc, err := ParseTrustDoc(docBytes)
	if err != nil {
		t.Fatalf("ParseTrustDoc: %v", err)
	}

	val, err := NewTrustDocValidator(TrustDocConfig{
		Document: doc,
		Principals: []TrustPrincipal{
			{
				ID:               "ingest-worker",
				Issuer:           "https://workload.azra.internal",
				Subject:          "spiffe://azra/ingest",
				Roles:            []string{"ingest"},
				Scopes:           "system/Patient.crus system/Observation.crus",
				AllowCrossTenant: true,
			},
		},
		RoleToScopes: map[string]string{
			"clinician":     "user/Patient.rs user/Observation.rs",
			"tenant-admin":  "system/*.*",
			"azra-operator": "system/Patient.rs system/AuditEvent.rs",
		},
		MinRefreshInterval:     -1,
		AllowPlaintextHTTPJWKS: true,
	})
	if err != nil {
		t.Fatalf("NewTrustDocValidator: %v", err)
	}

	now := time.Now()

	// 1. GrantMap issuer with PS256 + RFC 8693 act + multi-tenant grants
	grantTok := signRSAJWT(t, "PS256", "z-1", rsaKey, map[string]any{
		"iss": "https://zitadel.azra.example",
		"sub": "svc-gateway",
		"aud": []string{"azra-fhir"},
		"exp": now.Add(5 * time.Minute).Unix(),
		"act": map[string]any{
			"sub": "dr-jane",
			"iss": "https://zitadel.azra.example",
		},
		"active_tenant": "tenant-alpha",
		"urn:zitadel:iam:org:project:roles": map[string]any{
			"clinician":    map[string]any{"tenant-alpha": true},
			"tenant-admin": map[string]any{"tenant-beta": true},
		},
	})
	sc, err := val.ValidateToken(context.Background(), grantTok)
	if err != nil {
		t.Fatalf("ValidateToken(grantMap): %v", err)
	}
	if sc.GetTenantId() != "tenant-alpha" || sc.GetActorSubject() != "dr-jane" || sc.GetActorIssuer() != "https://zitadel.azra.example" {
		t.Fatalf("unexpected SecurityContext: %+v", sc)
	}
	if !Allows(sc, "Patient", ActionRead) || Allows(sc, "Patient", ActionDelete) {
		t.Fatalf("tenant-alpha should allow Read only, not Delete from tenant-beta")
	}

	// Switch context via ResolveTenantContext to tenant-beta vs denied tenant-gamma
	scBeta, err := ResolveTenantContext(sc, "tenant-beta")
	if err != nil {
		t.Fatalf("ResolveTenantContext(tenant-beta): %v", err)
	}
	if !Allows(scBeta, "Patient", ActionDelete) {
		t.Fatalf("expected tenant-admin delete in tenant-beta")
	}
	if _, err := ResolveTenantContext(sc, "tenant-gamma"); !errors.Is(err, ErrTenantForbidden) {
		t.Fatalf("expected ErrTenantForbidden for tenant-gamma, got %v", err)
	}

	// 2. Operator role in platform tenant permits cross-tenant resolution using operator scopes ONLY
	opTok := signRSAJWT(t, "RS256", "z-1", rsaKey, map[string]any{
		"iss":           "https://zitadel.azra.example",
		"sub":           "op-bob",
		"aud":           "flint",
		"exp":           now.Add(5 * time.Minute).Unix(),
		"active_tenant": "tenant-alpha",
		"urn:zitadel:iam:org:project:roles": map[string]any{
			"clinician":     map[string]any{"tenant-alpha": true},
			"azra-operator": map[string]any{"azra-platform": true},
		},
	})
	scOp, err := val.ValidateToken(context.Background(), opTok)
	if err != nil {
		t.Fatalf("ValidateToken(operator): %v", err)
	}
	if !scOp.GetOperatorCrossTenant() {
		t.Fatalf("expected OperatorCrossTenant=true")
	}
	scCross, err := ResolveTenantContext(scOp, "tenant-gamma")
	if err != nil {
		t.Fatalf("expected cross-tenant resolution for operator, got %v", err)
	}
	if !Allows(scCross, "AuditEvent", ActionRead) || Allows(scCross, "Observation", ActionRead) {
		t.Fatalf("cross-tenant operator should use azra-platform operator scopes, not tenant-alpha clinician scopes")
	}

	// 3. List shape issuer via dynamic ES256 JWKS + active_tenant_slug
	listTok := signECDSAJWT(t, "ES256", "ec-1", ecKey, map[string]any{
		"iss":                "https://keycloak.azra.example/realms/main",
		"sub":                "dr-sara",
		"aud":                "azra-fhir",
		"exp":                now.Add(5 * time.Minute).Unix(),
		"tenants":            []string{"t-uuid-1", "t-uuid-2"},
		"roles":              []string{"clinician"},
		"active_tenant":      "t-uuid-1",
		"active_tenant_slug": "mercy-general",
	})
	scList, err := val.ValidateToken(context.Background(), listTok)
	if err != nil {
		t.Fatalf("ValidateToken(list): %v", err)
	}
	if scList.GetTenantId() != "mercy-general" || !Allows(scList, "Observation", ActionSearch) {
		t.Fatalf("unexpected list claim context: tenant=%q allows=%v", scList.GetTenantId(), Allows(scList, "Observation", ActionSearch))
	}

	// Verify JWKS rotation refresh on new kid
	serveRotated = true
	rotTok := signRSAJWT(t, "RS256", "rot-2", rotatedKey, map[string]any{
		"iss":                "https://keycloak.azra.example/realms/main",
		"sub":                "dr-sara",
		"aud":                "azra-fhir",
		"exp":                now.Add(5 * time.Minute).Unix(),
		"tenants":            []string{"t-uuid-1"},
		"active_tenant":      "t-uuid-1",
		"active_tenant_slug": "mercy-general",
	})
	if _, err := val.ValidateToken(context.Background(), rotTok); err != nil {
		t.Fatalf("expected rotated JWKS key validation to succeed: %v", err)
	}
	if jwksCalls < 2 {
		t.Fatalf("expected JWKS endpoint refresh on kid miss, got %d calls", jwksCalls)
	}

	// 4. Shape none + workload Principal allowlist + RFC 8693 actor claim
	allowedWorkloadTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss": "https://workload.azra.internal",
		"sub": "spiffe://azra/ingest",
		"aud": "azra-fhir",
		"exp": now.Add(5 * time.Minute).Unix(),
		"act": map[string]any{"sub": "human-alice", "iss": "https://zitadel.azra.example"},
	})
	scWork, err := val.ValidateToken(context.Background(), allowedWorkloadTok)
	if err != nil {
		t.Fatalf("ValidateToken(workload allowed): %v", err)
	}
	if scWork.GetPrincipalId() != "ingest-worker" || !scWork.GetOperatorCrossTenant() || scWork.GetActorSubject() != "human-alice" {
		t.Fatalf("unexpected workload SecurityContext: %+v", scWork)
	}
	if !Allows(scWork, "Observation", ActionCreate) {
		t.Fatalf("expected workload principal scopes to grant Observation.create")
	}

	// Unlisted workload caller MUST be rejected
	rogueWorkloadTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss": "https://workload.azra.internal",
		"sub": "spiffe://azra/rogue-pod",
		"aud": "azra-fhir",
		"exp": now.Add(5 * time.Minute).Unix(),
	})
	if _, err := val.ValidateToken(context.Background(), rogueWorkloadTok); !errors.Is(err, ErrPrincipalNotAllowed) {
		t.Fatalf("expected ErrPrincipalNotAllowed for unlisted workload, got %v", err)
	}

	// Malformed actor claim must fail closed
	badActTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss": "https://workload.azra.internal",
		"sub": "spiffe://azra/ingest",
		"aud": "azra-fhir",
		"exp": now.Add(5 * time.Minute).Unix(),
		"act": "not-an-object",
	})
	if _, err := val.ValidateToken(context.Background(), badActTok); !errors.Is(err, ErrClaimsShape) {
		t.Fatalf("expected ErrClaimsShape for malformed act claim, got %v", err)
	}

	// Unknown issuer must fail closed
	unknownIssTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss": "https://evil.attacker.example",
		"sub": "spiffe://azra/ingest",
		"aud": "azra-fhir",
		"exp": now.Add(5 * time.Minute).Unix(),
	})
	if _, err := val.ValidateToken(context.Background(), unknownIssTok); !errors.Is(err, ErrInvalidIssuer) {
		t.Fatalf("expected ErrInvalidIssuer for unknown issuer, got %v", err)
	}
}

func TestTrustDocValidationSecurityControls(t *testing.T) {
	// Reject private key parameter in inline JWKS
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	privJWK := map[string]any{
		"keys": []any{
			map[string]any{
				"kty": "RSA",
				"kid": "k1",
				"n":   b64url(rsaKey.N.Bytes()),
				"e":   b64url(big.NewInt(int64(rsaKey.E)).Bytes()),
				"d":   b64url(rsaKey.D.Bytes()),
			},
		},
	}
	privBytes, _ := json.Marshal(privJWK)
	if _, err := NewTrustDocValidator(TrustDocConfig{
		Document: TrustDocument{
			Issuers: []TrustIssuer{{
				Issuer:    "https://idp.example",
				Audiences: []string{"aud"},
				JWKS:      privBytes,
				Claims:    TrustClaims{Shape: TrustClaimShapeNone},
			}},
		},
	}); !errors.Is(err, ErrTrustDocInvalid) {
		t.Fatalf("expected private JWK rejection, got %v", err)
	}

	// Reject plaintext HTTP jwksUrl when AllowPlaintextHTTPJWKS=false
	if _, err := NewTrustDocValidator(TrustDocConfig{
		Document: TrustDocument{
			Issuers: []TrustIssuer{{
				Issuer:    "https://idp.example",
				Audiences: []string{"aud"},
				JWKSURL:   "http://idp.example/.well-known/jwks.json",
				Claims:    TrustClaims{Shape: TrustClaimShapeNone},
			}},
		},
	}); !errors.Is(err, ErrTrustDocInvalid) {
		t.Fatalf("expected plaintext http jwksUrl rejection, got %v", err)
	}

	// ParseRoleToScopesMap coverage
	m, err := ParseRoleToScopesMap(`clinician=user/Patient.rs user/Observation.rs;admin=system/*.*`)
	if err != nil {
		t.Fatalf("ParseRoleToScopesMap: %v", err)
	}
	if m["clinician"] != "user/Patient.rs user/Observation.rs" || m["admin"] != "system/*.*" {
		t.Fatalf("unexpected parsed map: %+v", m)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTrustDocValidatorSubjectClaimAndCACertFile(t *testing.T) {
	workloadKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("workload rsa key: %v", err)
	}
	jwksCalls := 0
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwksCalls++
		_ = json.NewEncoder(w).Encode(JWKSet{Keys: []JWK{rsaPublicJWK("w-1", &workloadKey.PublicKey)}})
	}))
	defer tlsSrv.Close()

	tmpDir := t.TempDir()
	caPath := filepath.Join(tmpDir, "openbao-ca.crt")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatalf("write ca cert: %v", err)
	}

	openbaoIssuer := "https://openbao.openbao-system:8200/v1/identity/oidc"
	val, err := NewTrustDocValidator(TrustDocConfig{
		Document: TrustDocument{
			Issuers: []TrustIssuer{
				{
					Issuer:            openbaoIssuer,
					Audiences:         []string{"azra-fhir"},
					JWKSURL:           tlsSrv.URL,
					CACertFile:        caPath,
					SigningAlgorithms: []string{"RS256"},
					Claims: TrustClaims{
						Shape:        TrustClaimShapeNone,
						SubjectClaim: "workload",
					},
					Principals: []TrustPrincipal{
						{
							ID:               "fhir-ingest-worker",
							Subject:          "fhir-ingest-worker",
							Scopes:           "system/*.*",
							AllowCrossTenant: true,
						},
						{
							Subject:          "first-fhir-worker",
							Scopes:           "system/*.*",
							AllowCrossTenant: true,
						},
					},
				},
			},
		},
		MinRefreshInterval: -1,
	})
	if err != nil {
		t.Fatalf("NewTrustDocValidator: %v", err)
	}

	now := time.Now()
	entityUUID := "00000000-1111-2222-3333-444444444444"
	validTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss":         openbaoIssuer,
		"sub":         entityUUID,
		"workload":    "fhir-ingest-worker",
		"permissions": []string{"automation:write"},
		"aud":         "azra-fhir",
		"exp":         now.Add(5 * time.Minute).Unix(),
	})
	sc, err := val.ValidateToken(context.Background(), validTok)
	if err != nil {
		t.Fatalf("ValidateToken(valid OpenBao workload): %v", err)
	}
	if jwksCalls == 0 {
		t.Fatalf("expected TLS JWKS server to be queried using caCertFile")
	}
	if sc.GetSubject() != entityUUID {
		t.Fatalf("expected Subject %q, got %q", entityUUID, sc.GetSubject())
	}
	if sc.GetPrincipalId() != "fhir-ingest-worker" || !sc.GetOperatorCrossTenant() || sc.GetTenantId() != "" {
		t.Fatalf("unexpected SecurityContext: %+v", sc)
	}
	if !Allows(sc, "Patient", ActionCreate) {
		t.Fatalf("expected system/*.* scopes to permit Patient.create")
	}

	// Principal without explicit ID falls back to extracted subjectClaim value
	fallbackIDTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss":      openbaoIssuer,
		"sub":      entityUUID,
		"workload": "first-fhir-worker",
		"aud":      "azra-fhir",
		"exp":      now.Add(5 * time.Minute).Unix(),
	})
	scFallback, err := val.ValidateToken(context.Background(), fallbackIDTok)
	if err != nil {
		t.Fatalf("ValidateToken(first-fhir-worker): %v", err)
	}
	if scFallback.GetPrincipalId() != "first-fhir-worker" {
		t.Fatalf("expected PrincipalId first-fhir-worker, got %q", scFallback.GetPrincipalId())
	}

	// Missing, non-string, or blank subjectClaim must fail closed with ErrClaimsShape
	for _, tc := range []struct {
		name   string
		claims map[string]any
	}{
		{
			name: "missing",
			claims: map[string]any{
				"iss": openbaoIssuer,
				"sub": entityUUID,
				"aud": "azra-fhir",
				"exp": now.Add(5 * time.Minute).Unix(),
			},
		},
		{
			name: "non-string",
			claims: map[string]any{
				"iss":      openbaoIssuer,
				"sub":      entityUUID,
				"workload": 42,
				"aud":      "azra-fhir",
				"exp":      now.Add(5 * time.Minute).Unix(),
			},
		},
		{
			name: "blank",
			claims: map[string]any{
				"iss":      openbaoIssuer,
				"sub":      entityUUID,
				"workload": "   ",
				"aud":      "azra-fhir",
				"exp":      now.Add(5 * time.Minute).Unix(),
			},
		},
	} {
		tok := signRSAJWT(t, "RS256", "w-1", workloadKey, tc.claims)
		if _, err := val.ValidateToken(context.Background(), tok); !errors.Is(err, ErrClaimsShape) {
			t.Fatalf("%s workload claim: expected ErrClaimsShape, got %v", tc.name, err)
		}
	}

	// Unlisted workload caller must be rejected even with valid signature and audience
	unlistedTok := signRSAJWT(t, "RS256", "w-1", workloadKey, map[string]any{
		"iss":      openbaoIssuer,
		"sub":      entityUUID,
		"workload": "other-worker",
		"aud":      "azra-fhir",
		"exp":      now.Add(5 * time.Minute).Unix(),
	})
	if _, err := val.ValidateToken(context.Background(), unlistedTok); !errors.Is(err, ErrPrincipalNotAllowed) {
		t.Fatalf("expected ErrPrincipalNotAllowed for unlisted workload, got %v", err)
	}

	// Without caCertFile, the same self-signed TLS JWKS server fails certificate verification
	noCAVal, err := NewTrustDocValidator(TrustDocConfig{
		Document: TrustDocument{
			Issuers: []TrustIssuer{{
				Issuer:            openbaoIssuer,
				Audiences:         []string{"azra-fhir"},
				JWKSURL:           tlsSrv.URL,
				SigningAlgorithms: []string{"RS256"},
				Claims:            TrustClaims{Shape: TrustClaimShapeNone, SubjectClaim: "workload"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("NewTrustDocValidator(no CA): %v", err)
	}
	if _, err := noCAVal.ValidateToken(context.Background(), validTok); err == nil {
		t.Fatalf("expected TLS verification failure when caCertFile is omitted for private CA")
	}

	// Configuration errors fail closed with ErrTrustDocInvalid
	badPEMPath := filepath.Join(tmpDir, "invalid.pem")
	if err := os.WriteFile(badPEMPath, []byte("not a pem cert"), 0o600); err != nil {
		t.Fatalf("write invalid pem: %v", err)
	}
	inlineJWKS, _ := json.Marshal(JWKSet{Keys: []JWK{rsaPublicJWK("w-1", &workloadKey.PublicKey)}})
	invalidConfigs := []struct {
		name string
		cfg  TrustDocConfig
	}{
		{
			name: "missing caCertFile",
			cfg: TrustDocConfig{Document: TrustDocument{Issuers: []TrustIssuer{{
				Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKSURL: tlsSrv.URL,
				CACertFile: filepath.Join(tmpDir, "missing.crt"),
				Claims:     TrustClaims{Shape: TrustClaimShapeNone},
			}}}},
		},
		{
			name: "invalid PEM caCertFile",
			cfg: TrustDocConfig{Document: TrustDocument{Issuers: []TrustIssuer{{
				Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKSURL: tlsSrv.URL,
				CACertFile: badPEMPath,
				Claims:     TrustClaims{Shape: TrustClaimShapeNone},
			}}}},
		},
		{
			name: "whitespace caCertFile",
			cfg: TrustDocConfig{Document: TrustDocument{Issuers: []TrustIssuer{{
				Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKSURL: tlsSrv.URL,
				CACertFile: "   ",
				Claims:     TrustClaims{Shape: TrustClaimShapeNone},
			}}}},
		},
		{
			name: "caCertFile with inline jwks",
			cfg: TrustDocConfig{Document: TrustDocument{Issuers: []TrustIssuer{{
				Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKS: inlineJWKS,
				CACertFile: caPath,
				Claims:     TrustClaims{Shape: TrustClaimShapeNone},
			}}}},
		},
		{
			name: "caCertFile with http jwksUrl",
			cfg: TrustDocConfig{
				AllowPlaintextHTTPJWKS: true,
				Document: TrustDocument{Issuers: []TrustIssuer{{
					Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKSURL: "http://openbao.local/keys",
					CACertFile: caPath,
					Claims:     TrustClaims{Shape: TrustClaimShapeNone},
				}}},
			},
		},
		{
			name: "whitespace subjectClaim",
			cfg: TrustDocConfig{Document: TrustDocument{Issuers: []TrustIssuer{{
				Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKS: inlineJWKS,
				Claims: TrustClaims{Shape: TrustClaimShapeNone, SubjectClaim: "   "},
			}}}},
		},
		{
			name: "non-*http.Transport with caCertFile",
			cfg: TrustDocConfig{
				HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, nil })},
				Document: TrustDocument{Issuers: []TrustIssuer{{
					Issuer: openbaoIssuer, Audiences: []string{"azra-fhir"}, JWKSURL: tlsSrv.URL,
					CACertFile: caPath,
					Claims:     TrustClaims{Shape: TrustClaimShapeNone},
				}}},
			},
		},
	}
	for _, tc := range invalidConfigs {
		if _, err := NewTrustDocValidator(tc.cfg); !errors.Is(err, ErrTrustDocInvalid) {
			t.Fatalf("%s: expected ErrTrustDocInvalid, got %v", tc.name, err)
		}
	}
}

func TestTrustDocValidatorPerIssuerRoleToScopesIsolation(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	jwksJSON, err := json.Marshal(JWKSet{Keys: []JWK{rsaPublicJWK("k-iso", &priv.PublicKey)}})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	rawDoc, err := json.Marshal(map[string]any{
		"roleToScopes": map[string]string{
			"doc-role": "system/Observation.rs",
		},
		"issuers": []map[string]any{
			{
				"issuer":            "https://openbao.example",
				"audiences":         []string{"azra-fhir"},
				"jwks":              json.RawMessage(jwksJSON),
				"signingAlgorithms": []string{"RS256"},
				"claims": map[string]any{
					"shape":        "list",
					"subjectClaim": "workload",
					"tenantsClaim": "tenants",
					"rolesClaim":   "permissions",
				},
				"roleToScopes": map[string]string{
					"fhir:write": "system/*.cruds",
				},
			},
			{
				"issuer":            "https://optout.example",
				"audiences":         []string{"azra-fhir"},
				"jwks":              json.RawMessage(jwksJSON),
				"signingAlgorithms": []string{"RS256"},
				"claims": map[string]any{
					"shape":        "list",
					"tenantsClaim": "tenants",
					"rolesClaim":   "roles",
				},
				"roleToScopes": map[string]string{},
			},
			{
				"issuer":            "https://human-omitted.example",
				"audiences":         []string{"flint"},
				"jwks":              json.RawMessage(jwksJSON),
				"signingAlgorithms": []string{"RS256"},
				"claims": map[string]any{
					"shape":        "list",
					"tenantsClaim": "tenants",
					"rolesClaim":   "roles",
				},
			},
			{
				"issuer":            "https://human-null.example",
				"audiences":         []string{"flint"},
				"jwks":              json.RawMessage(jwksJSON),
				"signingAlgorithms": []string{"RS256"},
				"claims": map[string]any{
					"shape":        "list",
					"tenantsClaim": "tenants",
					"rolesClaim":   "roles",
				},
				"roleToScopes": nil,
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal doc: %v", err)
	}

	doc, err := ParseTrustDoc(rawDoc)
	if err != nil {
		t.Fatalf("ParseTrustDoc: %v", err)
	}

	val, err := NewTrustDocValidator(TrustDocConfig{
		Document: doc,
		RoleToScopes: map[string]string{
			"admin":     "system/*.*",
			"clinician": "user/Patient.rs",
		},
		MinRefreshInterval: -1,
	})
	if err != nil {
		t.Fatalf("NewTrustDocValidator: %v", err)
	}

	now := time.Now()

	// Issuer A (explicit non-empty map): fhir:write works, global admin and document doc-role do not leak
	baoWrite := signRSAJWT(t, "RS256", "k-iso", priv, map[string]any{
		"iss":         "https://openbao.example",
		"sub":         "entity-1",
		"workload":    "first-fhir-worker",
		"tenants":     []string{"dev"},
		"permissions": []string{"fhir:write"},
		"aud":         "azra-fhir",
		"exp":         now.Add(5 * time.Minute).Unix(),
	})
	scBaoWrite, err := val.ValidateToken(context.Background(), baoWrite)
	if err != nil {
		t.Fatalf("ValidateToken(baoWrite): %v", err)
	}
	if !Allows(scBaoWrite, "Patient", ActionCreate) {
		t.Fatalf("expected fhir:write -> system/*.cruds to allow Patient.create")
	}

	baoLeak := signRSAJWT(t, "RS256", "k-iso", priv, map[string]any{
		"iss":         "https://openbao.example",
		"sub":         "entity-1",
		"workload":    "first-fhir-worker",
		"tenants":     []string{"dev"},
		"permissions": []string{"admin", "doc-role"},
		"aud":         "azra-fhir",
		"exp":         now.Add(5 * time.Minute).Unix(),
	})
	scBaoLeak, err := val.ValidateToken(context.Background(), baoLeak)
	if err != nil {
		t.Fatalf("ValidateToken(baoLeak): %v", err)
	}
	if len(scBaoLeak.GetScopes()) != 0 || Allows(scBaoLeak, "Patient", ActionRead) {
		t.Fatalf("expected isolated OpenBao issuer to receive 0 scopes for admin/doc-role, got %+v", scBaoLeak.GetScopes())
	}

	// Issuer B (explicit empty {} map): opts out of all global/document mappings
	optOut := signRSAJWT(t, "RS256", "k-iso", priv, map[string]any{
		"iss":     "https://optout.example",
		"sub":     "svc-optout",
		"tenants": []string{"dev"},
		"roles":   []string{"admin", "doc-role"},
		"aud":     "azra-fhir",
		"exp":     now.Add(5 * time.Minute).Unix(),
	})
	scOptOut, err := val.ValidateToken(context.Background(), optOut)
	if err != nil {
		t.Fatalf("ValidateToken(optOut): %v", err)
	}
	if len(scOptOut.GetScopes()) != 0 || Allows(scOptOut, "Observation", ActionRead) {
		t.Fatalf("expected explicit empty roleToScopes={} to yield 0 scopes, got %+v", scOptOut.GetScopes())
	}

	// Issuers C & D (omitted / null): inherit both global and document role mappings
	for _, iss := range []string{"https://human-omitted.example", "https://human-null.example"} {
		tok := signRSAJWT(t, "RS256", "k-iso", priv, map[string]any{
			"iss":     iss,
			"sub":     "user-1",
			"tenants": []string{"dev"},
			"roles":   []string{"admin", "doc-role"},
			"aud":     "flint",
			"exp":     now.Add(5 * time.Minute).Unix(),
		})
		sc, err := val.ValidateToken(context.Background(), tok)
		if err != nil {
			t.Fatalf("ValidateToken(%s): %v", iss, err)
		}
		if !Allows(sc, "Patient", ActionDelete) || !Allows(sc, "Observation", ActionRead) {
			t.Fatalf("expected %s to inherit global admin + document doc-role, got scopes=%+v", iss, sc.GetScopes())
		}
	}
}
