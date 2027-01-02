package console

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// kubePrefix is the path under which the console forwards requests to the
// Kubernetes API server.
const kubePrefix = "/api/k8s"

// maxForwardedBody limits the bodies of forwarded patches and reviews.
const maxForwardedBody = 64 << 10

// A route is a request the console forwards: a method, a path pattern and,
// for requests with a body, the content types it accepts.
type route struct {
	method       string
	path         *regexp.Regexp
	contentTypes []string
}

// name matches a namespace or object name segment; it excludes "." and ".."
// and any character that would need escaping.
const name = `[a-z0-9]([-a-z0-9.]*[a-z0-9])?`

// routes are the requests the console forwards. They cover the console's own
// operations only, so a session cannot be used to read secrets, execute
// commands in pods or change resources other than agents and the decisions of
// approvals. Simulating a policy changes nothing.
var routes = []route{
	{method: http.MethodGet, path: regexp.MustCompile(`^/api/v1/namespaces(/` + name + `)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/api/v1(/namespaces/` + name + `)?/(pods|events)(/` + name + `)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/apis/kap\.dev/v1beta1(/[-a-z0-9./]*)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/apis/records\.kap\.dev/v1beta1(/[-a-z0-9./]*)?$`)},
	{
		method:       http.MethodPatch,
		path:         regexp.MustCompile(`^/apis/kap\.dev/v1beta1/namespaces/` + name + `/agents/` + name + `$`),
		contentTypes: []string{"application/merge-patch+json"},
	},
	{
		method:       http.MethodPut,
		path:         regexp.MustCompile(`^/apis/records\.kap\.dev/v1beta1/namespaces/` + name + `/approvals/` + name + `/approval$`),
		contentTypes: []string{"application/json"},
	},
	{
		method:       http.MethodPost,
		path:         regexp.MustCompile(`^/apis/records\.kap\.dev/v1beta1/namespaces/` + name + `/policysimulations$`),
		contentTypes: []string{"application/json"},
	},
	{
		method:       http.MethodPost,
		path:         regexp.MustCompile(`^/apis/authorization\.k8s\.io/v1/selfsubjectaccessreviews$`),
		contentTypes: []string{"application/json"},
	},
}

// forwarded reports whether the console forwards a request with the method,
// path and content type, and the reason if not.
func forwarded(method, path, contentType string, query url.Values) (bool, string) {
	if strings.Contains(path, "..") || strings.Contains(path, "//") {
		return false, "the path is not forwarded"
	}
	if query.Has("watch") {
		return false, "watch requests are not forwarded"
	}
	for _, rt := range routes {
		if rt.method != method || !rt.path.MatchString(path) {
			continue
		}
		if rt.contentTypes == nil {
			return true, ""
		}
		mediaType, _, _ := strings.Cut(contentType, ";")
		for _, ct := range rt.contentTypes {
			if strings.EqualFold(strings.TrimSpace(mediaType), ct) {
				return true, ""
			}
		}
		return false, "the content type " + contentType + " is not accepted"
	}
	return false, method + " " + path + " is not forwarded by the console"
}

type tokenKey struct{}

// newKubeProxy returns a reverse proxy to the API server that authenticates
// each request with the token in its context.
// newKubeProxy returns the proxy of forwarded requests. ended, if not nil, is
// set on responses that reject the user's credential.
func newKubeProxy(apiServer *url.URL, transport http.RoundTripper, ended *http.Cookie) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(apiServer)
			pr.Out.URL.Path = strings.TrimSuffix(apiServer.Path, "/") + strings.TrimPrefix(pr.In.URL.Path, kubePrefix)
			pr.Out.URL.RawPath = ""
			h := pr.Out.Header
			for key := range h {
				lower := strings.ToLower(key)
				if strings.HasPrefix(lower, "impersonate-") || strings.HasPrefix(lower, "x-remote-") {
					h.Del(key)
				}
			}
			h.Del("Cookie")
			h.Del("Proxy-Authorization")
			h.Del(csrfHeader)
			h.Set("Authorization", "Bearer "+pr.In.Context().Value(tokenKey{}).(string))
		},
		Transport: transport,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Set("Cache-Control", "no-store")
			// The token may expire before the session; ending the session then
			// asks the user to sign in again.
			if resp.StatusCode == http.StatusUnauthorized && ended != nil {
				resp.Header.Add("Set-Cookie", ended.String())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeStatus(w, http.StatusBadGateway, metav1.StatusReasonServiceUnavailable, "the Kubernetes API server could not be reached")
		},
	}
}

func withToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, tokenKey{}, token)
}
