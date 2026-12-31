package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// HeaderUser tells an agent the subject of the user that a request comes from.
const HeaderUser = "X-Kap-User"

// UserTokens verifies the tokens of the agent's users and exchanges them for
// tokens with which the agent acts for a user.
type UserTokens interface {
	// Verify returns a token with its user if the provider issued it for one of
	// the audiences. The error wraps oidc.ErrUnavailable if the token was not
	// checked.
	Verify(ctx context.Context, p *oidc.Provider, audiences []string, raw string) (*oidc.Token, error)
	// Exchange returns a token for the target. The error is an
	// oidc.RefusedError or oidc.ErrExpired if the agent may not act for the user
	// there.
	Exchange(ctx context.Context, p *oidc.Provider, t *oidc.Token, target oidc.Target) (string, error)
}

// authenticateUser returns the verified token of an inbound request's user, or
// nil if the request carries none and the agent accepts such requests. It
// removes the token from the request unless the agent receives it.
func (p *Proxy) authenticateUser(r *http.Request, s *config.Snapshot) (*oidc.Token, *rejection) {
	u := s.Users
	if u == nil {
		return nil, nil
	}
	raw, err := userToken(r.Header, u.Header)
	switch {
	case err != nil:
		return nil, invalidUser(err)
	case raw == "" && u.Required:
		return nil, &rejection{status: http.StatusUnauthorized, code: codeUnauthenticated, challenge: "Bearer",
			message: "the agent accepts requests of authenticated users only"}
	case raw == "":
		return nil, nil
	}
	unavailable := &rejection{status: http.StatusServiceUnavailable, code: codeIdentityUnavailable,
		message: "the identity of the user cannot be verified"}
	if p.users == nil || u.Provider == nil {
		p.log.Warn("the identity of a user cannot be verified: the identity provider of the agent's users does not exist")
		return nil, unavailable
	}
	token, err := p.users.Verify(r.Context(), u.Provider, u.Audiences, raw)
	switch {
	case errors.Is(err, oidc.ErrUnavailable):
		p.log.Warn("the identity of a user cannot be verified", "error", err)
		return nil, unavailable
	case err != nil:
		p.log.Info("rejected a request with an invalid token of a user", "error", err)
		return nil, invalidUser(err)
	}
	if !u.ForwardToken {
		dropHeaders(r.Header, headerSet(u.Header))
	}
	return token, nil
}

func invalidUser(err error) *rejection {
	return &rejection{status: http.StatusUnauthorized, code: codeUnauthenticated, challenge: `Bearer error="invalid_token"`,
		message: "the identity of the user is not valid: " + err.Error()}
}

// userToken returns the bearer token in a header, or an empty string without
// one. Credentials of another scheme in the Authorization header are the
// agent's own matter.
func userToken(h http.Header, name string) (string, error) {
	var values []string
	for k, vs := range h {
		if sameHeader(k, name) {
			values = append(values, vs...)
		}
	}
	switch {
	case len(values) == 0:
		return "", nil
	case len(values) > 1:
		// The agent could read another one than the sidecar.
		return "", fmt.Errorf("the request has several %s headers", name)
	}
	value := strings.TrimSpace(values[0])
	scheme, token, found := strings.Cut(value, " ")
	switch {
	case found && strings.EqualFold(scheme, "Bearer"):
		return strings.TrimSpace(token), nil
	case strings.EqualFold(name, "Authorization"):
		return "", nil
	}
	return value, nil
}

// userDenial denies a call that a tool server receives on behalf of a user if
// the agent has no user to act for: the call must name a run in progress that a
// request of a user started. Calls that do not name their run are not
// attributed, because the work of one user's run could then proceed with the
// identity of another user.
func (p *Proxy) userDenial(s *config.Snapshot, srv *config.ToolServer, ref runRef) (*oidc.Token, *event.Decision) {
	deny := func(format string, args ...any) (*oidc.Token, *event.Decision) {
		return nil, &event.Decision{Source: policy.SourceUser,
			Reason: fmt.Sprintf("tool server %q is called on behalf of users, and ", srv.Name) + fmt.Sprintf(format, args...)}
	}
	switch {
	case s.Users == nil:
		return deny("the agent does not authenticate users")
	case s.Users.Provider == nil:
		return deny("the identity provider of the agent's users does not exist")
	case s.Users.Provider.Exchange == nil:
		return deny("the identity provider of the agent's users does not exchange tokens")
	case !ref.named:
		return deny("the call does not name its run: propagate the %s header or the %s baggage member of the request that the agent serves",
			HeaderRunID, BaggageRunID)
	}
	token := p.inbound.userToken(ref.id)
	if token == nil {
		return deny("run %s has no user or is no longer in progress", ref.id)
	}
	return token, nil
}

// exchangeUser returns a token with which the agent acts for a user at a
// target. A denial means that it may not, and an error that the platform could
// not find out.
func (p *Proxy) exchangeUser(ctx context.Context, s *config.Snapshot, token *oidc.Token, target oidc.Target, recipient string) (string, *event.Decision, error) {
	if p.users == nil {
		return "", nil, errors.New("tokens of users are not available")
	}
	exchanged, err := p.users.Exchange(ctx, s.Users.Provider, token, target)
	var refused *oidc.RefusedError
	switch {
	case errors.As(err, &refused):
		p.log.Warn("the identity provider refused a token of a user", "recipient", recipient, "error", refused.Code, "description", refused.Description)
		return "", &event.Decision{Source: policy.SourceUser,
			Reason: fmt.Sprintf("the identity provider does not permit the agent to act for the user at %s: %s", recipient, refused.Code)}, nil
	case errors.Is(err, oidc.ErrExpired):
		return "", &event.Decision{Source: policy.SourceUser,
			Reason: fmt.Sprintf("the agent can no longer act for the user at %s: %s", recipient, err)}, nil
	case err != nil:
		p.log.Warn("no token of a user", "recipient", recipient, "error", err)
		return "", nil, err
	}
	return exchanged, nil, nil
}

// sessionUserToken returns the token for a request to a tool server that is not
// a tool call, such as one that opens a session or lists tools. Agents send
// them outside of runs too, so that they carry a token only if they name the
// run of a user.
func (p *Proxy) sessionUserToken(r *http.Request, s *config.Snapshot, srv *config.ToolServer) (string, *event.Decision, error) {
	if srv.User == nil {
		return "", nil, nil
	}
	token, denial := p.userDenial(s, srv, p.resolveRun(r.Header, s))
	if denial != nil {
		return "", nil, nil
	}
	return p.exchangeUser(r.Context(), s, token, srv.User.Target, "tool server "+srv.Name)
}

// peerUserToken returns the token with which a call to another agent continues
// on behalf of the run's user. It is empty if the run has no user, or if the
// other agent does not authenticate users with the same identity provider.
func (p *Proxy) peerUserToken(ctx context.Context, s *config.Snapshot, peer *config.Peer, ref runRef) (string, *event.Decision, error) {
	if peer.Users == nil || s.Users == nil || s.Users.Provider == nil || s.Users.Provider.Exchange == nil ||
		s.Users.Provider.Issuer != peer.Users.Issuer || !ref.named {
		return "", nil, nil
	}
	token := p.inbound.userToken(ref.id)
	if token == nil {
		return "", nil, nil
	}
	return p.exchangeUser(ctx, s, token, oidc.Target{Audience: peer.Users.Audience}, "agent "+peer.Ref.String())
}

// setToken sets a header to a token: with the Bearer scheme in the
// Authorization header, and bare in others. It replaces the agent's own value,
// which must not pass for a token of the platform.
func setToken(h http.Header, name, token string) {
	dropHeaders(h, headerSet(name))
	if token == "" {
		return
	}
	if strings.EqualFold(name, "Authorization") {
		token = "Bearer " + token
	}
	h.Set(name, token)
}

// policyUser converts the user of a run for policy evaluation.
func policyUser(u *oidc.User) policy.User {
	if u == nil {
		return policy.User{}
	}
	return policy.User{Issuer: u.Issuer, ID: u.Subject, Name: u.Name, Groups: u.Groups}
}

// eventUser converts the user of a run for recording. Groups are not recorded.
func eventUser(u *oidc.User) *event.User {
	if u == nil {
		return nil
	}
	return &event.User{Issuer: u.Issuer, Subject: u.Subject, Name: u.Name}
}
