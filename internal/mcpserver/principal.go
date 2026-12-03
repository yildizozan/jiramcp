package mcpserver

import (
	"context"
	"errors"

	"jiramcp/internal/access"
	"jiramcp/internal/jira"
)

// principal is everything a tool call needs to know about who is calling: the
// Jira client that acts for the call and the projects the call may touch.
// stdio and the shared-token HTTP mode use one principal for every call; the
// per-caller HTTP modes build one per request and put it in the context.
type principal struct {
	client jira.Client
	policy access.Policy
	// self is the caller's own Jira user id (accountId on Cloud, username on
	// Server/DC) when the client acts as the caller, so create can default the
	// reporter to them. It is empty when the client is a shared service
	// account: then create must be told who the reporter is.
	self string
	// onBehalf reports whether the caller may file tickets with another
	// person as reporter. Jira's Modify Reporter permission applies on top.
	onBehalf bool
	// caller identifies who is calling, for the audit log; "" when the server
	// cannot tell callers apart (one shared token).
	caller string
}

type principalKey struct{}

// withPrincipal returns a context carrying p for the tool handlers.
func withPrincipal(ctx context.Context, p *principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// principal returns the principal for this call: the one in the context, or
// the server's default when the transport set none.
func (s *Server) principal(ctx context.Context) *principal {
	if p, ok := ctx.Value(principalKey{}).(*principal); ok {
		return p
	}
	return s.base
}

// auditCaller names the caller in audit log lines.
func (p *principal) auditCaller() string {
	if p.caller == "" {
		return "shared-token"
	}
	return p.caller
}

// fileAs decides whose name a new ticket or request is filed under: the
// person ref names, or the caller when ref is empty. other reports whether
// that is someone other than the caller, which only on-behalf callers may do.
// param names the tool parameter ref came from, for the error messages.
func (s *Server) fileAs(ctx context.Context, p *principal, param, ref string) (id string, other bool, err error) {
	if ref == "" {
		if p.self == "" {
			return "", false, errors.New(param + " is required: this server files tickets as a shared service account, " +
				"so it must be told on whose behalf")
		}
		return p.self, false, nil
	}
	id, err = resolveUserID(ctx, p.client, ref, s.dc())
	if err != nil {
		return "", false, errors.New(param + ": " + err.Error())
	}
	if id != p.self && !p.onBehalf {
		return "", false, errors.New(param + ": you may only file tickets as yourself; " +
			"filing on behalf of someone else needs the on-behalf group (OIDC_ON_BEHALF_GROUP)")
	}
	return id, id != p.self, nil
}
