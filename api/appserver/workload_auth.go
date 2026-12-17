package appserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/stefanmcshane/borq/business/server/apps"
	"github.com/stefanmcshane/borq/foundations/oidc"
)

const workloadTokenLifetime = 30 * time.Minute

type workloadRule struct {
	Name         string            `json:"name"`
	Issuer       string            `json:"issuer"`
	Audience     string            `json:"audience"`
	Subject      string            `json:"subject"`
	Claims       map[string]string `json:"claims"`
	Organization string            `json:"organization"`
	Space        string            `json:"space"`
}

type workloadAccess struct {
	grant   apps.WorkloadGrant
	expires time.Time
}

type workloadVerifierKey struct{ issuer, audience string }

type workloadAuth struct {
	rules    map[string]workloadRule
	exchange chan struct{}

	mutex     sync.Mutex
	verifiers map[workloadVerifierKey]oidc.WorkloadVerifier
	tokens    map[[32]byte]workloadAccess
}

func newWorkloadAuth(path string) (*workloadAuth, error) {
	state := &workloadAuth{rules: map[string]workloadRule{}, exchange: make(chan struct{}, 8),
		verifiers: map[workloadVerifierKey]oidc.WorkloadVerifier{}, tokens: map[[32]byte]workloadAccess{}}
	if path == "" {
		return state, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read workload trust file: %w", err)
	}
	defer file.Close()
	const maxTrustFile = 256 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxTrustFile+1))
	if err != nil || len(data) > maxTrustFile {
		return nil, errors.New("cannot read workload trust file or file exceeds size limit")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var rules []workloadRule
	if decoder.Decode(&rules) != nil || rules == nil || decoder.Decode(new(any)) != io.EOF || len(rules) > 256 {
		return nil, errors.New("workload trust file must contain a JSON array of at most 256 rules")
	}
	for index, rule := range rules {
		if strings.TrimSpace(rule.Name) == "" || strings.TrimSpace(rule.Subject) == "" || strings.TrimSpace(rule.Audience) == "" ||
			strings.TrimSpace(rule.Organization) == "" || strings.TrimSpace(rule.Space) == "" || oidc.ValidateURL(rule.Issuer) != nil {
			return nil, fmt.Errorf("workload trust rule %d requires a name, valid issuer, audience, subject, organization and space", index+1)
		}
		if _, exists := state.rules[rule.Name]; exists {
			return nil, fmt.Errorf("workload trust rule %d repeats a name", index+1)
		}
		for name, value := range rule.Claims {
			if name == "" || value == "" {
				return nil, fmt.Errorf("workload trust rule %d has an empty claim name or value", index+1)
			}
		}
		state.rules[rule.Name] = rule
	}
	return state, nil
}

func (state *workloadAuth) verify(ctx context.Context, rule workloadRule, assertion string) error {
	key := workloadVerifierKey{rule.Issuer, rule.Audience}
	state.mutex.Lock()
	verifier, ok := state.verifiers[key]
	state.mutex.Unlock()
	if !ok {
		var err error
		verifier, err = oidc.NewWorkloadVerifier(ctx, rule.Issuer, rule.Audience)
		if err != nil {
			return err
		}
		state.mutex.Lock()
		state.verifiers[key] = verifier
		state.mutex.Unlock()
	}
	return verifier.Match(ctx, assertion, rule.Subject, rule.Claims)
}

func (auth *authentication) exchangeWorkload(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 24<<10)
	var input struct {
		Workload  string `json:"workload"`
		Assertion string `json:"assertion"`
	}
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		len(input.Assertion) > 16384 || strings.Count(input.Assertion, ".") != 2 {
		authProblem(writer, http.StatusBadRequest, "Provide a workload name and a signed OIDC assertion.")
		return
	}
	rule, ok := auth.workloads.rules[input.Workload]
	if !ok {
		authProblem(writer, http.StatusUnauthorized, "Workload assertion rejected.")
		return
	}
	select {
	case auth.workloads.exchange <- struct{}{}:
		defer func() { <-auth.workloads.exchange }()
	default:
		authProblem(writer, http.StatusServiceUnavailable, "Too many workload exchanges. Retry shortly.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 15*time.Second)
	defer cancel()
	if auth.workloads.verify(ctx, rule, input.Assertion) != nil {
		authProblem(writer, http.StatusUnauthorized, "Workload assertion rejected.")
		return
	}
	space, err := auth.manager.GetSpace(ctx, rule.Organization, rule.Space)
	if err != nil {
		authProblem(writer, http.StatusForbidden, "The workload deployment space is unavailable.")
		return
	}
	grant := apps.WorkloadGrant{Name: rule.Name, Organization: space.Organization, Space: space.Name, SpaceID: space.ID}
	value := "borq_workload_" + oidcRandom() + oidcRandom()
	now := time.Now()
	// The upstream JWT proves identity at exchange time. Rollout polling can
	// continue after that assertion expires using the separate space grant.
	expires := now.Add(workloadTokenLifetime)
	state := auth.workloads
	state.mutex.Lock()
	for digest, access := range state.tokens {
		if !now.Before(access.expires) {
			delete(state.tokens, digest)
		}
	}
	if len(state.tokens) >= 1024 {
		state.mutex.Unlock()
		authProblem(writer, http.StatusServiceUnavailable, "Too many active workload sessions. Retry after they expire.")
		return
	}
	state.tokens[sha256.Sum256([]byte(value))] = workloadAccess{grant: grant, expires: expires}
	state.mutex.Unlock()
	slog.InfoContext(ctx, "workload_token_issued", "workload", grant.Name, "organization", grant.Organization, "space", grant.Space)
	oauthJSON(writer, apps.ApiToken{Token: value, ExpiresAt: expires.UTC()})
}

func (auth *authentication) authenticateWorkload(path, token string) (apps.Principal, bool) {
	if path != "/api/auth/session" && !strings.HasPrefix(path, "/api/v1/") ||
		!strings.HasPrefix(token, "borq_workload_") || len(token) > 128 {
		return apps.Principal{}, false
	}
	state := auth.workloads
	state.mutex.Lock()
	access, ok := state.tokens[sha256.Sum256([]byte(token))]
	state.mutex.Unlock()
	if !ok || !time.Now().Before(access.expires) {
		return apps.Principal{}, false
	}
	return apps.Principal{Workload: access.grant}, true
}
