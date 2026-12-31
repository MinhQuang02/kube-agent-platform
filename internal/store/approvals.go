package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// MaxApprovalArguments bounds the size of the tool call arguments recorded
// with an approval request.
const MaxApprovalArguments = 64 << 10

// approvalLockClass is the first key of the advisory locks that serialize
// requests for the same tool call. Two-key locks do not conflict with the
// single-key locks of migrations and maintenance.
const approvalLockClass = 0x6b6170

var (
	// ErrApprovalNotFound is returned for approvals that are not recorded.
	ErrApprovalNotFound = errors.New("approval not found")
	// ErrApprovalNotPending is returned when deciding an approval that is
	// already decided, expired or canceled.
	ErrApprovalNotPending = errors.New("approval is not pending")
	// ErrApprovalNotUsable is returned when using an approval that is not
	// approved, already used or expired.
	ErrApprovalNotUsable = errors.New("approval cannot be used")
)

// Approval is a tool call held for the decision of a reviewer.
type Approval struct {
	Namespace string
	ID        string
	Agent     string
	Run       string
	// User is the user that the run acts for, if it has one.
	User *event.User
	Pod  string
	// ServiceAccount is the service account of the pod, which may not decide
	// the approval.
	ServiceAccount   string
	ToolServer       string
	Tool             string
	Arguments        json.RawMessage
	ArgumentsOmitted bool
	Rules            []recordsv1alpha1.ApprovalRule
	Timeout          time.Duration

	State     recordsv1alpha1.ApprovalState
	CreatedAt time.Time
	ExpiresAt time.Time
	DecidedAt *time.Time
	Reviewer  string
	Reason    string
	UsedAt    *time.Time
}

// ApprovalRequest asks for the approval of a tool call.
type ApprovalRequest struct {
	Namespace      string
	Agent          string
	Run            string
	User           *event.User
	Pod            string
	ServiceAccount string
	ToolServer     string
	Tool           string
	// Arguments is the JSON object of the call's arguments, or empty.
	Arguments json.RawMessage
	Rules     []recordsv1alpha1.ApprovalRule
	Timeout   time.Duration
}

// ApprovalQuery selects approvals, most recently requested first.
type ApprovalQuery struct {
	// Namespace and Agent restrict the approvals if set.
	Namespace string
	Agent     string
	// State restricts the approvals to one state if set.
	State recordsv1alpha1.ApprovalState
	// Limit is the maximum number of approvals; it defaults to 100.
	Limit  int
	Cursor string
}

// ApprovalPage is a page of approvals. Next is the cursor of the following
// page, empty on the last page.
type ApprovalPage struct {
	Approvals []Approval
	Next      string
}

// ApprovalCount is the number of pending approvals of an agent.
type ApprovalCount struct {
	Namespace string
	Agent     string
	Pending   int64
}

const approvalColumns = `namespace, id, agent, run_id, pod, service_account, tool_server, tool, arguments,
	arguments_omitted, rules, timeout_ms, state, created_at, expires_at, decided_at, reviewer, reason, used_at, run_user`

// RequestApproval records a request for the approval of a tool call, or
// returns the request of the same call that is still in effect: pending,
// approved and not yet used, or denied, until it expires. created reports
// whether a new request was recorded.
func (s *Store) RequestApproval(ctx context.Context, req ApprovalRequest) (a *Approval, created bool, err error) {
	args, err := canonicalArguments(req.Arguments)
	if err != nil {
		return nil, false, err
	}
	if req.Timeout <= 0 {
		return nil, false, errors.New("the approval timeout must be positive")
	}
	key := approvalKey(&req, args)
	stored, omitted := args, false
	if len(stored) > MaxApprovalArguments {
		stored, omitted = nil, true
	}
	rules, err := json.Marshal(req.Rules)
	if err != nil {
		return nil, false, err
	}
	now := s.now()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`,
			int32(approvalLockClass), int32(binary.BigEndian.Uint32(key[:4]))); err != nil {
			return err
		}
		// An overdue pending approval is left to ExpireApprovals, whose
		// caller reports the expiry.
		rows, err := tx.Query(ctx, `SELECT `+approvalColumns+` FROM kap_approvals
			WHERE request_key = $1 AND used_at IS NULL AND expires_at > $2 AND state IN ('Pending', 'Approved', 'Denied')
			ORDER BY created_at DESC LIMIT 1`, key[:], now)
		if err != nil {
			return err
		}
		existing, err := pgx.CollectRows(rows, scanApproval)
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			a = &existing[0]
			return nil
		}
		for range 3 {
			rows, err = tx.Query(ctx, `INSERT INTO kap_approvals (namespace, id, agent, run_id, pod, service_account,
				tool_server, tool, arguments, arguments_omitted, rules, request_key, timeout_ms, state, created_at, expires_at, run_user)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 'Pending', $14, $15, $16)
				ON CONFLICT (namespace, id) DO NOTHING
				RETURNING `+approvalColumns,
				req.Namespace, newApprovalID(), req.Agent, req.Run, req.Pod, req.ServiceAccount, req.ToolServer, req.Tool,
				nullJSON(stored), omitted, rules, key[:], req.Timeout.Milliseconds(), now, now.Add(req.Timeout), req.User)
			if err != nil {
				return err
			}
			inserted, err := pgx.CollectRows(rows, scanApproval)
			if err != nil {
				return err
			}
			if len(inserted) > 0 {
				a, created = &inserted[0], true
				return nil
			}
		}
		return errors.New("no unique approval ID could be generated")
	})
	if err != nil {
		return nil, false, err
	}
	return a, created, nil
}

// GetApproval returns an approval.
func (s *Store) GetApproval(ctx context.Context, namespace, id string) (*Approval, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM kap_approvals WHERE namespace = $1 AND id = $2`, namespace, id)
	if err != nil {
		return nil, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanApproval)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrApprovalNotFound
	}
	if err != nil {
		return nil, err
	}
	s.settle(&a)
	return &a, nil
}

// ListApprovals returns approvals, most recently requested first.
func (s *Store) ListApprovals(ctx context.Context, q ApprovalQuery) (ApprovalPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, MaxPageSize)
	now := s.now()
	where := []string{"true"}
	var args []any
	add := func(cond string, v ...any) {
		args = append(args, v...)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if q.Namespace != "" {
		add("namespace = $%d", q.Namespace)
	}
	if q.Agent != "" {
		add("agent = $%d", q.Agent)
	}
	switch q.State {
	case "":
	case recordsv1alpha1.ApprovalPending:
		add("state = 'Pending' AND expires_at > $%d", now)
	case recordsv1alpha1.ApprovalExpired:
		add("(state = 'Expired' OR (state = 'Pending' AND expires_at <= $%d))", now)
	default:
		add("state = $%d", string(q.State))
	}
	if q.Cursor != "" {
		var c approvalCursor
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" {
			return ApprovalPage{}, ErrInvalidCursor
		}
		args = append(args, c.CreatedAt, c.Namespace, c.ID)
		n := len(args)
		where = append(where, fmt.Sprintf("(created_at, namespace, id) < ($%d, $%d, $%d)", n-2, n-1, n))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT %s FROM kap_approvals WHERE %s
		ORDER BY created_at DESC, namespace DESC, id DESC LIMIT $%d`, approvalColumns, strings.Join(where, " AND "), len(args)), args...)
	if err != nil {
		return ApprovalPage{}, err
	}
	approvals, err := pgx.CollectRows(rows, scanApproval)
	if err != nil {
		return ApprovalPage{}, err
	}
	page := ApprovalPage{Approvals: approvals}
	if len(approvals) > limit {
		page.Approvals = approvals[:limit]
		last := page.Approvals[limit-1]
		raw, _ := json.Marshal(approvalCursor{CreatedAt: last.CreatedAt, Namespace: last.Namespace, ID: last.ID})
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	for i := range page.Approvals {
		s.settle(&page.Approvals[i])
	}
	if page.Approvals == nil {
		page.Approvals = []Approval{}
	}
	return page, nil
}

type approvalCursor struct {
	CreatedAt time.Time `json:"t"`
	Namespace string    `json:"n"`
	ID        string    `json:"i"`
}

// DecideApproval approves or denies a pending approval. An approved call may
// be executed within the approval's timeout from the decision. It returns
// ErrApprovalNotPending, with the approval, if the approval is no longer
// pending.
func (s *Store) DecideApproval(ctx context.Context, namespace, id string, approve bool, reviewer, reason string) (*Approval, error) {
	state := recordsv1alpha1.ApprovalDenied
	if approve {
		state = recordsv1alpha1.ApprovalApproved
	}
	now := s.now()
	rows, err := s.pool.Query(ctx, `UPDATE kap_approvals SET state = $3, reviewer = $4, reason = $5, decided_at = $6,
			expires_at = CASE WHEN $3 = 'Approved' THEN $6 + timeout_ms * interval '1 millisecond' ELSE expires_at END
		WHERE namespace = $1 AND id = $2 AND state = 'Pending' AND expires_at > $6
		RETURNING `+approvalColumns, namespace, id, string(state), reviewer, reason, now)
	if err != nil {
		return nil, err
	}
	return s.changed(ctx, rows, namespace, id, ErrApprovalNotPending)
}

// UseApproval marks an approved call as executed. An approval can be used
// once, before it expires; otherwise it returns ErrApprovalNotUsable with the
// approval.
func (s *Store) UseApproval(ctx context.Context, namespace, id string) (*Approval, error) {
	rows, err := s.pool.Query(ctx, `UPDATE kap_approvals SET used_at = $3
		WHERE namespace = $1 AND id = $2 AND state = 'Approved' AND used_at IS NULL AND expires_at > $3
		RETURNING `+approvalColumns, namespace, id, s.now())
	if err != nil {
		return nil, err
	}
	return s.changed(ctx, rows, namespace, id, ErrApprovalNotUsable)
}

// CancelApproval cancels a pending approval. It returns ErrApprovalNotPending,
// with the approval, if the approval is no longer pending.
func (s *Store) CancelApproval(ctx context.Context, namespace, id, reason string) (*Approval, error) {
	now := s.now()
	rows, err := s.pool.Query(ctx, `UPDATE kap_approvals SET state = 'Canceled', decided_at = $3, reason = $4
		WHERE namespace = $1 AND id = $2 AND state = 'Pending' AND expires_at > $3
		RETURNING `+approvalColumns, namespace, id, now, reason)
	if err != nil {
		return nil, err
	}
	return s.changed(ctx, rows, namespace, id, ErrApprovalNotPending)
}

// RunEnd reports that a run ended in a pod.
type RunEnd struct {
	Namespace string
	Agent     string
	Run       string
	Pod       string
	Time      time.Time
}

// CancelApprovalsOfRuns cancels the pending approvals that the pods requested
// for the runs before they ended, and returns them. Each approval is returned
// by one call only.
func (s *Store) CancelApprovalsOfRuns(ctx context.Context, ended []RunEnd, reason string) ([]Approval, error) {
	if len(ended) == 0 {
		return nil, nil
	}
	n := len(ended)
	namespaces, agents, runs, pods, times := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]time.Time, n)
	for i, e := range ended {
		namespaces[i], agents[i], runs[i], pods[i], times[i] = e.Namespace, e.Agent, e.Run, e.Pod, e.Time
	}
	rows, err := s.pool.Query(ctx, `UPDATE kap_approvals SET state = 'Canceled', decided_at = $1, reason = $2
		WHERE state = 'Pending' AND expires_at > $1 AND run_id <> '' AND EXISTS (
		    SELECT FROM unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]) AS e (namespace, agent, run_id, pod, time)
		    WHERE e.namespace = kap_approvals.namespace AND e.agent = kap_approvals.agent AND e.run_id = kap_approvals.run_id
		        AND e.pod = kap_approvals.pod AND e.time >= kap_approvals.created_at)
		RETURNING `+approvalColumns, s.now(), reason, namespaces, agents, runs, pods, times)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApproval)
}

// changed returns the approval that an update returned, or the current
// approval with errUnchanged if the update matched no row.
func (s *Store) changed(ctx context.Context, rows pgx.Rows, namespace, id string, errUnchanged error) (*Approval, error) {
	updated, err := pgx.CollectRows(rows, scanApproval)
	if err != nil {
		return nil, err
	}
	if len(updated) == 1 {
		return &updated[0], nil
	}
	a, err := s.GetApproval(ctx, namespace, id)
	if err != nil {
		return nil, err
	}
	return a, errUnchanged
}

// ExpireApprovals marks the pending approvals whose timeout passed as
// expired, and returns them. Each approval is returned by one call only, even
// if several replicas call it concurrently.
func (s *Store) ExpireApprovals(ctx context.Context) ([]Approval, error) {
	rows, err := s.pool.Query(ctx, `UPDATE kap_approvals SET state = 'Expired', decided_at = expires_at
		WHERE state = 'Pending' AND expires_at <= $1 RETURNING `+approvalColumns, s.now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApproval)
}

// ApprovalRef identifies an approval.
type ApprovalRef struct {
	Namespace string
	ID        string
}

// Approvals returns the recorded approvals among refs.
func (s *Store) Approvals(ctx context.Context, refs []ApprovalRef) ([]Approval, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	namespaces, ids := make([]string, len(refs)), make([]string, len(refs))
	for i, r := range refs {
		namespaces[i], ids[i] = r.Namespace, r.ID
	}
	rows, err := s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM kap_approvals
		WHERE (namespace, id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`, namespaces, ids)
	if err != nil {
		return nil, err
	}
	approvals, err := pgx.CollectRows(rows, scanApproval)
	for i := range approvals {
		s.settle(&approvals[i])
	}
	return approvals, err
}

// PendingApprovals counts the pending approvals of every agent that has any.
func (s *Store) PendingApprovals(ctx context.Context) ([]ApprovalCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT namespace, agent, count(*) FROM kap_approvals
		WHERE state = 'Pending' AND expires_at > $1 GROUP BY namespace, agent`, s.now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ApprovalCount])
}

// settle reports a pending approval whose timeout passed as expired, before
// ExpireApprovals records it.
func (s *Store) settle(a *Approval) {
	if a.State == recordsv1alpha1.ApprovalPending && !s.now().Before(a.ExpiresAt) {
		a.State = recordsv1alpha1.ApprovalExpired
		at := a.ExpiresAt
		a.DecidedAt = &at
	}
}

func scanApproval(row pgx.CollectableRow) (Approval, error) {
	var a Approval
	var args, rules []byte
	var timeoutMS int64
	var state string
	err := row.Scan(&a.Namespace, &a.ID, &a.Agent, &a.Run, &a.Pod, &a.ServiceAccount, &a.ToolServer, &a.Tool, &args,
		&a.ArgumentsOmitted, &rules, &timeoutMS, &state, &a.CreatedAt, &a.ExpiresAt, &a.DecidedAt, &a.Reviewer, &a.Reason, &a.UsedAt, &a.User)
	if err != nil {
		return a, err
	}
	if len(args) > 0 {
		a.Arguments = args
	}
	a.Timeout = time.Duration(timeoutMS) * time.Millisecond
	a.State = recordsv1alpha1.ApprovalState(state)
	return a, json.Unmarshal(rules, &a.Rules)
}

// canonicalArguments returns the arguments with object keys sorted, so that
// equal arguments have equal bytes. Numbers keep their literal form.
func canonicalArguments(raw json.RawMessage) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("invalid tool call arguments: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid tool call arguments: trailing data")
	}
	return json.Marshal(v)
}

// approvalKey identifies a tool call of an agent's run with its arguments.
func approvalKey(req *ApprovalRequest, args []byte) [sha256.Size]byte {
	h := sha256.New()
	for _, part := range []string{req.Namespace, req.Agent, req.Run, req.ToolServer, req.Tool} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	h.Write(args)
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))
	return key
}

func newApprovalID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func nullJSON(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}
