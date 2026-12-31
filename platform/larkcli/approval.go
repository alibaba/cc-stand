package larkcli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

type FeishuApprovalEngine struct{ *Adapter }

var yuan = regexp.MustCompile(`^(CNY|RMB|¥|￥)?\s*([0-9]{1,3}(?:,[0-9]{3}){1,3}|[0-9]{1,10})(?:\.([0-9]{1,2}))?\s*(元|CNY|RMB)?$`)
var expense = regexp.MustCompile(`(?i)报销|expense|reimbursement`)
var amountLabel = regexp.MustCompile(`(?i)金额|合计|总计|总额|汇总|款项|费用|实报|税额|借款|amount|total|sum|fee|cost`)

type formField struct {
	Name, Type, Currency string
	Value, Ext, Option   json.RawMessage
}

// Only an unambiguous scalar amount with explicit RMB units can authorize a write.
func cents(v string, f formField) int64 {
	parts := yuan.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(v)))
	if parts == nil {
		return 0
	}
	explicit := parts[1] != "" || parts[4] != ""
	units := []string{f.Currency}
	for _, meta := range []json.RawMessage{f.Ext, f.Option} {
		if len(meta) == 0 {
			continue
		}
		var encoded string
		if json.Unmarshal(meta, &encoded) == nil && encoded != "" {
			meta = []byte(encoded)
		}
		var opts map[string]string
		if json.Unmarshal(meta, &opts) != nil {
			return 0
		}
		for key, currency := range opts {
			if !strings.EqualFold(key, "currency") {
				return 0
			}
			units = append(units, currency)
		}
	}
	for _, unit := range units {
		switch strings.ToUpper(strings.TrimSpace(unit)) {
		case "":
		case "CNY", "RMB", "元", "¥", "￥":
			explicit = true
		default:
			return 0
		}
	}
	if !explicit {
		return 0
	}
	whole, err := strconv.ParseInt(strings.ReplaceAll(parts[2], ",", ""), 10, 64)
	if err != nil {
		return 0
	}
	fraction, _ := strconv.Atoi((parts[3] + "00")[:2])
	return whole*100 + int64(fraction)
}
func readForm(a *p.Approval, raw json.RawMessage) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = []byte(text)
	}
	a.FormDigest = fmt.Sprintf("%x", sha256.Sum256(raw))
	a.Amount, a.Reason, a.Cents = "", "", 0
	var fields []formField
	var shapes []map[string]json.RawMessage
	if json.Unmarshal(raw, &shapes) != nil || json.Unmarshal(raw, &fields) != nil {
		return
	}
	ambiguous := false
	var amounts []string
	for index, f := range fields {
		typ := strings.ToLower(strings.TrimSpace(f.Type))
		isAmount := amountLabel.MatchString(f.Name) || typ == "amount"
		// The only structured exception is amount currency metadata, which
		// cents checks against a strict schema, including JSON-encoded values.
		if shapes[index] == nil {
			ambiguous = true
		}
		for key, value := range shapes[index] {
			if isAmount && (strings.EqualFold(key, "ext") || strings.EqualFold(key, "option")) {
				continue
			}
			var encoded string
			if len(value) > 0 && value[0] == '"' && json.Unmarshal(value, &encoded) == nil {
				value = []byte(strings.TrimSpace(encoded))
			}
			if len(value) > 0 && (value[0] == '{' || value[0] == '[') {
				ambiguous = true
			}
		}
		var v string
		if json.Unmarshal(f.Value, &v) != nil {
			v = string(f.Value)
		}
		v = strings.TrimSpace(v)
		nested := strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{")
		if nested || typ == "fieldlist" || typ == "formula" {
			ambiguous = true
		}
		if isAmount {
			if nested || v == "" {
				v = "需核对明细"
			}
			n := cents(v, f)
			if n > 0 && !strings.ContainsAny(v, "¥￥元") && !strings.Contains(strings.ToUpper(v), "CNY") && !strings.Contains(strings.ToUpper(v), "RMB") {
				v += " CNY"
			} else if n == 0 && f.Currency != "" {
				v += " " + f.Currency
			}
			amounts = append(amounts, v)
			a.Cents = n
		} else if strings.Contains(f.Name, "事由") || strings.Contains(f.Name, "原因") || strings.Contains(f.Name, "说明") || strings.EqualFold(f.Name, "reason") {
			a.Reason = v
		}
	}
	a.Amount = strings.Join(amounts, " / ")
	if ambiguous || len(amounts) != 1 {
		a.Cents = 0
	}
}

// The task list uses both numeric codes and names, depending on CLI version.
type status string

func (s *status) UnmarshalJSON(raw []byte) error {
	var str string
	if json.Unmarshal(raw, &str) != nil {
		var n json.Number
		if err := json.Unmarshal(raw, &n); err != nil {
			return err
		}
		str = n.String()
	}
	*s = status(strings.ToUpper(strings.TrimSpace(str)))
	return nil
}
func (s status) pending() bool { return s == "PENDING" || s == "TODO" || s == "1" }
func (e FeishuApprovalEngine) Pending(ctx context.Context) ([]p.Approval, error) {
	e.mu.Lock()
	profile, ready := e.active, e.oa
	self := e.self[profile]
	e.mu.Unlock()
	if !ready || profile == "" || self == "" {
		return nil, nil
	}
	var out []p.Approval
	err := pages(func(token string) (pagination, error) {
		params := object{"topic": "1", "user_id_type": "open_id", "page_size": 50}
		if token != "" {
			params["page_token"] = token
		}
		var page struct {
			pagination
			Tasks []struct {
				ID               string `json:"task_id"`
				Code             string `json:"instance_code"`
				Title, Initiator string
				Name             string `json:"initiator_name"`
				Definition       string `json:"definition_name"`
				Owner            string `json:"user_id"`
				Supported        *bool  `json:"support_api_operate"`
				Status           status
			}
		}
		if err := e.call(ctx, profile, "", &page, "approval", "tasks", "query", "--as", "user", "--params", cli.JSON(params)); err != nil {
			return pagination{}, err
		}
		for _, t := range page.Tasks {
			if t.ID == "" || t.Code == "" || t.Owner != "" && t.Owner != self || t.Status != "" && !t.Status.pending() {
				continue
			}
			inst, err := e.instance(ctx, profile, t.Code)
			if err != nil {
				return pagination{}, err
			}
			if !inst.pending(t.Code) {
				continue
			}
			title := firstNonEmpty(t.Definition, inst.DefinitionName, inst.Name, t.Title, "飞书审批")
			a := p.Approval{Profile: profile, Self: self, Instance: t.Code, Task: t.ID, Title: title, ApplicantID: firstNonEmpty(t.Initiator, inst.applicant()), Applicant: firstNonEmpty(t.Name, t.Initiator, inst.applicant()), Expense: expense.MatchString(title), ReadOnly: t.Supported != nil && !*t.Supported}
			if !inst.assigned(a) || !openID.MatchString(inst.applicant()) || inst.applicant() != a.ApplicantID {
				a.ReadOnly = true
			}
			readForm(&a, inst.Form)
			out = append(out, a)
		}
		return page.pagination, nil
	})
	return out, err
}

type instanceData struct {
	Form           json.RawMessage
	Status         status
	Code           string `json:"instance_code"`
	DefinitionName string `json:"definition_name"`
	UserID         string `json:"user_id"`
	Tasks          []struct {
		ID     string `json:"id"`
		TaskID string `json:"task_id"`
		UserID string `json:"user_id"`
		Status status
	}
	Name string `json:"approval_name"`
	ID   string `json:"open_id"`
}

func (i instanceData) pending(code string) bool {
	return (i.Code == "" || i.Code == code) && i.Status.pending()
}
func (i instanceData) applicant() string { return firstNonEmpty(i.UserID, i.ID) }
func (i instanceData) assigned(a p.Approval) bool {
	matches := 0
	for _, t := range i.Tasks {
		if firstNonEmpty(t.ID, t.TaskID) != a.Task {
			continue
		}
		if t.Status != "PENDING" || t.UserID != a.Self || a.Self == "" {
			return false
		}
		matches++
	}
	return matches == 1
}
func terminal(v status) string {
	switch v {
	case "APPROVED", "PASS":
		return "approved"
	case "REJECTED", "REJECT":
		return "rejected"
	case "CANCELED", "CANCELLED", "WITHDRAWN", "REVOKED", "DELETED", "TERMINATED":
		return "canceled"
	case "TRANSFERRED":
		return "transferred"
	case "DONE", "COMPLETED", "FINISHED":
		return "done"
	}
	return ""
}
func (e FeishuApprovalEngine) ActiveAccount() (string, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.oa {
		return "", ""
	}
	return e.active, e.self[e.active]
}

// Absence from a page is never proof of a decision.
func (e FeishuApprovalEngine) Resolve(ctx context.Context, a p.Approval) (string, error) {
	profile, self := e.ActiveAccount()
	if profile == "" || profile != a.Profile || self != a.Self {
		return "", nil
	}
	i, err := e.instance(ctx, profile, a.Instance)
	if err != nil {
		return "", err
	}
	if i.Code != "" && i.Code != a.Instance {
		return "", cli.Reject()
	}
	for _, t := range i.Tasks {
		if firstNonEmpty(t.ID, t.TaskID) != a.Task {
			continue
		}
		if state := terminal(t.Status); state != "" {
			return state, nil
		}
		if t.Status.pending() && t.UserID != "" && t.UserID != self {
			return "transferred", nil
		}
	}
	switch i.Status {
	case "2":
		return "approved", nil
	case "3":
		return "rejected", nil
	case "4", "5":
		return "canceled", nil
	}
	return terminal(i.Status), nil
}
func (e FeishuApprovalEngine) instance(ctx context.Context, profile, code string) (instanceData, error) {
	var data instanceData
	err := e.call(ctx, profile, "", &data, "approval", "instances", "get", "--as", "user", "--params", cli.JSON(object{"instance_code": code, "user_id_type": "open_id"}))
	return data, err
}
func (e FeishuApprovalEngine) Decide(ctx context.Context, id, decision, commandID string) error {
	var a p.Approval
	if json.Unmarshal([]byte(id), &a) != nil || a.Instance == "" || a.Task == "" || commandID == "" || a.ReadOnly {
		return cli.Reject()
	}
	method := map[string]string{"approved": "approve", "rejected": "reject"}[decision]
	who, err := e.Identity(ctx, a.Profile)
	if method == "" || err != nil || who == nil || who.OpenID != a.Self {
		return cli.Reject()
	}
	// Policy and manual review apply only to the form that was presented.
	current, err := e.instance(ctx, a.Profile, a.Instance)
	if err != nil || !current.pending(a.Instance) || !current.assigned(a) || current.applicant() == "" || current.applicant() != a.ApplicantID {
		return cli.Reject()
	}
	var check p.Approval
	readForm(&check, current.Form)
	if check.FormDigest != a.FormDigest || check.Cents != a.Cents || check.Amount != a.Amount || check.Reason != a.Reason {
		return cli.Reject()
	}
	return e.call(ctx, a.Profile, "", nil, "approval", "tasks", method, "--as", "user", "--yes", "--data", cli.JSON(object{"task_id": a.Task, "instance_code": a.Instance}))
}
