package console

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/audit"
)

var objectName = regexp.MustCompile(`^` + name + `$`)

// verifyAudit verifies an agent's audit chain, read with the user's
// credential, against the published public keys.
func (s *Server) verifyAudit(w http.ResponseWriter, r *http.Request) {
	ns, agent := r.URL.Query().Get("namespace"), r.URL.Query().Get("agent")
	if !objectName.MatchString(ns) || !objectName.MatchString(agent) {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "namespace and agent are required")
		return
	}
	token, ok := s.token(w, r)
	if !ok {
		return
	}
	if s.o.AuditKeys == nil {
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "audit verification is not configured")
		return
	}
	var chain *recordsv1alpha1.AuditChain
	query := url.Values{}
	for {
		var page recordsv1alpha1.AuditChain
		p := "/apis/" + recordsv1alpha1.GroupVersion.String() + "/namespaces/" + ns + "/agents/" + agent + "/audit"
		if len(query) > 0 {
			p += "?" + query.Encode()
		}
		if _, err := s.kube(r.Context(), token, http.MethodGet, p, nil, &page); err != nil {
			s.kubeFailed(w, err)
			return
		}
		if chain == nil {
			chain = &page
		} else {
			chain.Records = append(chain.Records, page.Records...)
		}
		if len(chain.Records) > s.o.MaxAuditRecords {
			writeStatus(w, http.StatusRequestEntityTooLarge, metav1.StatusReasonRequestEntityTooLarge,
				fmt.Sprintf("the chain has more than %d records; verify it with kubectl kap audit verify", s.o.MaxAuditRecords))
			return
		}
		if page.Next == 0 {
			break
		}
		query.Set("from", strconv.FormatInt(page.Next, 10))
	}
	keys, err := s.o.AuditKeys(r.Context())
	if err != nil {
		s.o.Logger.Error("reading the audit public keys failed", "error", err)
		writeStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the published audit keys could not be read")
		return
	}
	report := audit.Verify(chain.Records, chain.Checkpoints, audit.VerifyOptions{
		Namespace: ns, Agent: agent, Keys: keys, RetainedSince: chain.RetainedSince,
	})
	writeJSON(w, http.StatusOK, report)
}

// kubeFailed writes the error of a request to the API server, passing its
// status through.
func (s *Server) kubeFailed(w http.ResponseWriter, err error) {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.status.Code >= 400 && apiErr.status.Code < 600 {
		st := apiErr.status
		if st.Code == http.StatusUnauthorized && s.o.Auth == AuthToken {
			http.SetCookie(w, clearedSessionCookie(!s.o.InsecureCookies))
		}
		writeStatus(w, int(st.Code), st.Reason, st.Message)
		return
	}
	s.o.Logger.Error("a request to the API server failed", "error", err)
	writeStatus(w, http.StatusBadGateway, metav1.StatusReasonServiceUnavailable, "the Kubernetes API server could not be reached")
}
