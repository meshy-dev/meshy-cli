package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// UserInfoPath is where a Meshy API origin serves its OpenID Connect
// userinfo endpoint, which is read there when the origin's OAuth metadata
// names none.
const UserInfoPath = "/openapi/oauth/userinfo"

// UserInfoEndpoint is the URL of the userinfo endpoint of baseURL's origin:
// the userinfo_endpoint its OAuth metadata names (on that origin, as
// discovery checks), else UserInfoPath there. The metadata only points the
// way: a site that publishes none, names no such endpoint, or answers it
// with an error or a document discovery refuses is still asked on its own
// origin, where every API request of the run goes anyway. A metadata
// request that got no answer is the error, as is the end of ctx: the
// userinfo request would go to the same origin.
func (r *Resolver) UserInfoEndpoint(ctx context.Context, baseURL string) (string, error) {
	o, err := newOAuth(r.oauthClient(), baseURL, r.Getenv)
	if err != nil {
		return "", err
	}
	ep, err := o.discover(ctx)
	switch e, typed := errors.AsType[*output.Error](err); {
	case err == nil && ep.UserInfo != "":
		return ep.UserInfo, nil
	case err != nil && (!typed || e.Code == output.CodeNetwork):
		return "", err
	case err != nil:
		r.log().Debug("the OAuth metadata names no usable userinfo endpoint; reading it at its usual path", "error", err)
	}
	return o.origin + UserInfoPath, nil
}

// UserInfoAnswer is the userinfo endpoint's answer, read whole.
type UserInfoAnswer struct {
	Status int
	Header http.Header
	Body   []byte
}

// GetUserInfo sends GET endpoint with token, an OAuth access token or an
// API key, as the bearer credential, and returns the answer, whatever its
// status. The request follows no redirect and is bounded by
// UserInfoTimeout. No answer is a network error, saying so when the time
// ran out, or ctx's error when ctx ended.
func (r *Resolver) GetUserInfo(ctx context.Context, endpoint, token string) (*UserInfoAnswer, error) {
	o, err := newOAuth(r.oauthClient(), endpoint, r.Getenv)
	if err != nil {
		return nil, err
	}
	limit := cmp.Or(r.UserInfoTimeout, userInfoTimeout)
	tctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	what := "reading the account at " + endpoint
	resp, err := o.do(tctx, req, what)
	if err != nil {
		if e, ok := errors.AsType[*output.Error](err); ok && ctx.Err() == nil && errors.Is(tctx.Err(), context.DeadlineExceeded) {
			out := *e
			out.Message = fmt.Sprintf("%s: no answer within %s", what, limit)
			return nil, &out
		}
		return nil, err
	}
	return &UserInfoAnswer{Status: resp.status, Header: resp.header, Body: resp.body}, nil
}
