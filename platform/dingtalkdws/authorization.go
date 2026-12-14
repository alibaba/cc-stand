package dingtalkdws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode"
)

const AuthorizationGrantTypePermanent = "permanent"

// Cross-organization data authorization is a separate DWS capability from PAT
// behavior authorization: it decides whether this account may read messages of
// conversations owned by another organization. `timed` expires on its own and is
// the safer default; `permanent` never lapses and dws exposes no command to take
// it back.
const (
	CrossOrgGrantTypeTimed     = "timed"
	CrossOrgGrantTypePermanent = "permanent"

	// CrossOrgTTLMin/Max bound a timed grant. Anything shorter is pointless for
	// background polling, anything longer defeats the purpose of a timed grant.
	CrossOrgTTLMin = time.Hour
	CrossOrgTTLMax = 30 * 24 * time.Hour
)

// CrossOrgAuthorizationResult is the sanitized outcome of one cross-organization
// data-authorization grant. It carries no token, cookie or trace id.
type CrossOrgAuthorizationResult struct {
	Status    string `json:"status"`
	GrantType string `json:"grant_type"`
	TTL       string `json:"ttl,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Message   string `json:"message,omitempty"`
}

var ErrAuthorizationPlanUnavailable = errors.New("DWS 未提供稳定的只读行为授权计划接口")

// ActiveProfile identifies one active DWS organization without changing the
// CLI's global current profile. Selector is the exact value passed to
// --profile; Profile is the stable bridge tag (the primary tag stays blank).
type ActiveProfile struct {
	Selector     string `json:"-"`
	Profile      string `json:"profile"`
	Organization string `json:"organization"`
	Primary      bool   `json:"primary"`
	Current      bool   `json:"current"`
}

// ManagedProfile is the allow-listed profile shape exposed to cc-stand's
// control plane. Selector is the exact DWS account selector returned by
// `profile list`; token, clientId and expiry metadata never leave DWS.
type ManagedProfile struct {
	Selector     string `json:"profile"`
	CorpID       string `json:"corp_id"`
	Organization string `json:"organization"`
	Account      string `json:"account"`
	Status       string `json:"status"`
	Primary      bool   `json:"primary"`
	Current      bool   `json:"current"`
	Exact        bool   `json:"exact"`
	Deletable    bool   `json:"deletable"`
}

type AuthorizationItem struct {
	Scope         string `json:"scope"`
	ProductCode   string `json:"product_code"`
	ProductName   string `json:"product_name"`
	DisplayName   string `json:"display_name"`
	RiskLevel     string `json:"risk_level"`
	CurrentStatus string `json:"current_status"`
	Grantable     bool   `json:"grantable"`
	PlanStatus    string `json:"plan_status"`
	GrantType     string `json:"grant_type"`
}

type AuthorizationPlan struct {
	AllGranted     bool                `json:"all_granted"`
	Items          []AuthorizationItem `json:"items"`
	SelectedScopes []string            `json:"selected_scopes"`
	SkippedScopes  []string            `json:"skipped_scopes"`
	PendingScopes  []string            `json:"pending_scopes"`
}

type AuthorizationGrantResult struct {
	Status           string `json:"status"`
	Code             string `json:"code,omitempty"`
	Message          string `json:"message,omitempty"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
}

// AuthorizationError is the allow-listed, actionable form of DWS' exit=4
// stderr contract. It deliberately does not retain raw JSON, client secrets,
// tokens, cookies, flow IDs, or private payload fields.
type AuthorizationError struct {
	Code             string
	RequiredScopes   []string
	MissingScope     string
	ProductName      string
	DisplayName      string
	RiskLevel        string
	Hint             string
	AuthorizationURL string
}

func (e *AuthorizationError) Error() string {
	if e == nil {
		return "DWS 行为授权不足"
	}
	scopes := append([]string(nil), e.RequiredScopes...)
	if e.MissingScope != "" {
		scopes = append(scopes, e.MissingScope)
	}
	scopeHint := ""
	if len(scopes) > 0 {
		scopeHint = "（" + strings.Join(scopes, "、") + "）"
	}
	switch e.Code {
	case "PAT_ORG_POLICY_DENIED":
		return "组织策略禁止所需的 DWS 行为授权；请联系管理员检查 DWS/PAT 策略"
	case "PAT_SCOPE_AUTH_REQUIRED":
		return "DWS 应用权限不足" + scopeHint + "；请在全局设置「DWS 可用性」中查看处理方式"
	case "AGENT_CODE_NOT_EXISTS":
		return "DWS 应用身份未注册；请检查 DINGTALK_DWS_AGENTCODE，并在全局设置「DWS 可用性」中重新检测"
	case "PAT_BATCH_AUTH_PENDING":
		return "DWS 行为授权等待用户确认；请完成授权页面后重新检测"
	default:
		return "DWS 行为授权不足" + scopeHint + "；请在全局设置「DWS 可用性」中授权后重试"
	}
}

// ActiveProfiles returns stable, explicitly routable active organizations.
// It reuses the adapter's existing discovery and primary-tag rules.
func (a *Adapter) ActiveProfiles(ctx context.Context) ([]ActiveProfile, error) {
	tags, err := a.ActiveProfileTags(ctx)
	if err != nil {
		return nil, err
	}
	primary := ""
	current := ""
	names := make(map[string]string)
	if a.profileCache != nil {
		a.profileCache.mu.Lock()
		primary = a.profileCache.primary
		current = a.profileCache.current
		for corpID, name := range a.profileCache.names {
			names[corpID] = name
		}
		a.profileCache.mu.Unlock()
	}
	result := make([]ActiveProfile, 0, len(tags))
	for _, tag := range tags {
		selector := strings.TrimSpace(tag)
		if selector == "" {
			selector = primary
		}
		organization := strings.TrimSpace(names[selector])
		if organization == "" {
			organization = "组织名称不可用"
		}
		result = append(result, ActiveProfile{
			Selector:     selector,
			Profile:      tag,
			Organization: organization,
			Primary:      selector == primary,
			Current:      selector == current,
		})
	}
	return result, nil
}

// ManagedProfiles reads the account-level profile list without probing PAT
// authorization. DWS may keep multiple accounts in one organization, so
// deletion must use the exact account selector instead of a bare corpId.
func (a *Adapter) ManagedProfiles(ctx context.Context) ([]ManagedProfile, error) {
	out, err := a.run(ctx, "profile", "list", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("读取 DWS profile 失败")
	}
	var response struct {
		Success        bool   `json:"success"`
		PrimaryProfile string `json:"primaryProfile"`
		CurrentProfile string `json:"currentProfile"`
		Profiles       []struct {
			Profile      string `json:"profile"`
			CorpID       string `json:"corpId"`
			CorpName     string `json:"corpName"`
			Name         string `json:"name"`
			UserID       string `json:"userId"`
			UserName     string `json:"userName"`
			Status       string `json:"status"`
			IsPrimary    bool   `json:"isPrimary"`
			IsCurrent    bool   `json:"isCurrent"`
			IsOrgCurrent bool   `json:"isOrgCurrent"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(out, &response); err != nil || !response.Success {
		return nil, fmt.Errorf("DWS profile 列表格式无效")
	}
	primary := strings.TrimSpace(response.PrimaryProfile)
	current := strings.TrimSpace(response.CurrentProfile)
	activeExact := 0
	for _, raw := range response.Profiles {
		corpID := strings.TrimSpace(raw.CorpID)
		userID := strings.TrimSpace(raw.UserID)
		selector := strings.TrimSpace(raw.Profile)
		exact := strings.Contains(selector, ":") || (selector == "" && corpID != "" && userID != "")
		status := strings.TrimSpace(raw.Status)
		if exact && (status == "" || status == "active") {
			activeExact++
		}
	}
	// DWS 1.0.67 may omit primaryProfile while reporting a single active
	// account; mirror discoverProfiles' single-active fallback so the legacy
	// blank primary tag still resolves to that account.
	fallbackPrimary := primary == "" && activeExact == 1
	profiles := make([]ManagedProfile, 0, len(response.Profiles))
	for _, raw := range response.Profiles {
		corpID := strings.TrimSpace(raw.CorpID)
		userID := strings.TrimSpace(raw.UserID)
		selector := strings.TrimSpace(raw.Profile)
		exactSelector := strings.Contains(selector, ":")
		if selector == "" && corpID != "" && userID != "" {
			selector = corpID + ":" + userID
			exactSelector = true
		}
		if selector == "" {
			selector = corpID
		}
		if selector == "" {
			continue
		}
		organization := strings.TrimSpace(raw.CorpName)
		if organization == "" {
			organization = strings.TrimSpace(raw.Name)
		}
		if organization == "" {
			organization = "组织名称不可用"
		}
		account := strings.TrimSpace(raw.UserName)
		if account == "" {
			account = "账号名称不可用"
		}
		status := strings.TrimSpace(raw.Status)
		activeStatus := status == "" || status == "active"
		if status == "" {
			status = "unknown"
		}
		profiles = append(profiles, ManagedProfile{
			Selector:     selector,
			CorpID:       corpID,
			Organization: organization,
			Account:      account,
			Status:       status,
			Primary:      raw.IsPrimary || selector == primary || (fallbackPrimary && exactSelector && activeStatus),
			Current:      raw.IsCurrent || raw.IsOrgCurrent || selector == current,
			Exact:        exactSelector,
			Deletable:    exactSelector,
		})
	}
	return profiles, nil
}

// AuthorizationPlan reads the server-recommended PAT plan. DWS v1.0.55 has
// pat.batch_plan internally but does not expose a stable direct CLI command;
// this compatibility boundary accepts only the documented plan response from
// `pat chmod --recommend --dry-run`. The generic dry-run echo is rejected and
// must never be replaced with an executing --yes request.
func (a *Adapter) AuthorizationPlan(ctx context.Context, profile string) (AuthorizationPlan, error) {
	worker := a.withProfile(profile)
	out, err := worker.run(ctx,
		"pat", "chmod", "--recommend",
		"--grant-type", AuthorizationGrantTypePermanent,
		"--dry-run", "--format", "json",
	)
	if err != nil {
		return AuthorizationPlan{}, err
	}
	return parseAuthorizationPlan(out)
}

func parseAuthorizationPlan(out []byte) (AuthorizationPlan, error) {
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return AuthorizationPlan{}, fmt.Errorf("parse DWS behavior authorization plan: %w", err)
	}
	if dryRun, _ := root["dry_run"].(bool); dryRun {
		return AuthorizationPlan{}, fmt.Errorf("%w: dws pat chmod --dry-run returned only a generic command preview", ErrAuthorizationPlanUnavailable)
	}
	if success, ok := root["success"].(bool); ok && !success {
		if authErr := authorizationErrorFromMap(root); authErr != nil {
			return AuthorizationPlan{}, authErr
		}
	}
	data, _ := root["data"].(map[string]any)
	if data == nil {
		return AuthorizationPlan{}, fmt.Errorf("%w: response is missing data", ErrAuthorizationPlanUnavailable)
	}
	selected := stringList(data["selectedScopes"])
	skipped := stringList(data["skippedScopes"])
	pending := stringList(data["pendingScopes"])
	selectedSet := stringSet(selected)
	skippedSet := stringSet(skipped)
	pendingSet := stringSet(pending)
	items := make([]AuthorizationItem, 0)
	rawItems, _ := data["items"].([]any)
	for _, raw := range rawItems {
		itemMap, _ := raw.(map[string]any)
		if itemMap == nil {
			continue
		}
		scope := mapString(itemMap, "scope")
		if scope == "" {
			continue
		}
		productCode := mapString(itemMap, "productCode")
		if productCode == "" {
			productCode = productCodeFromAuthorizationScope(scope)
		}
		productName := mapString(itemMap, "productName")
		if productName == "" {
			productName = productCode
		}
		displayName := mapString(itemMap, "displayName")
		if displayName == "" {
			displayName = mapString(itemMap, "operationSummary")
		}
		if displayName == "" {
			displayName = scope
		}
		riskLevel := mapString(itemMap, "riskLevel")
		if riskLevel == "" {
			riskLevel = "unknown"
		}
		currentStatus := mapString(itemMap, "currentStatus")
		grantable, grantablePresent := itemMap["grantable"].(bool)
		planStatus := ""
		switch {
		case selectedSet[scope]:
			planStatus = "selected"
		case pendingSet[scope]:
			planStatus = "pending"
		case skippedSet[scope]:
			planStatus = "skipped"
		case strings.EqualFold(currentStatus, "granted"):
			planStatus = "granted"
		default:
			planStatus = "unselected"
		}
		if !grantablePresent {
			grantable = planStatus == "selected"
		}
		items = append(items, AuthorizationItem{
			Scope:         scope,
			ProductCode:   productCode,
			ProductName:   productName,
			DisplayName:   displayName,
			RiskLevel:     riskLevel,
			CurrentStatus: currentStatus,
			Grantable:     grantable,
			PlanStatus:    planStatus,
			GrantType:     AuthorizationGrantTypePermanent,
		})
	}
	// Older plan payloads may omit items for selected scopes. Preserve the
	// scope as a non-grantable diagnostic row because product/risk metadata
	// cannot be silently invented before confirmation.
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.Scope] = true
	}
	for _, scope := range selected {
		if seen[scope] {
			continue
		}
		items = append(items, AuthorizationItem{
			Scope:       scope,
			ProductCode: productCodeFromAuthorizationScope(scope),
			ProductName: productCodeFromAuthorizationScope(scope),
			DisplayName: scope,
			RiskLevel:   "unknown",
			PlanStatus:  "selected",
			GrantType:   AuthorizationGrantTypePermanent,
			Grantable:   false,
		})
	}
	allGranted, _ := data["allGranted"].(bool)
	return AuthorizationPlan{
		AllGranted:     allGranted,
		Items:          items,
		SelectedScopes: selected,
		SkippedScopes:  skipped,
		PendingScopes:  pending,
	}, nil
}

func (a *Adapter) GrantAuthorization(ctx context.Context, profile string, scopes []string) (AuthorizationGrantResult, error) {
	scopes = normalizeAuthorizationScopes(scopes)
	if len(scopes) == 0 {
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权至少需要一个 scope")
	}
	args := []string{"pat", "chmod"}
	args = append(args, scopes...)
	args = append(args,
		"--grant-type", AuthorizationGrantTypePermanent,
		"--yes", "--format", "json",
	)
	out, err := a.withProfile(profile).run(ctx, args...)
	if err != nil {
		var authErr *AuthorizationError
		if errors.As(err, &authErr) && authErr.Code == "PAT_BATCH_AUTH_PENDING" {
			return AuthorizationGrantResult{
				Status:           "pending",
				Code:             authErr.Code,
				Message:          authErr.Error(),
				AuthorizationURL: authErr.AuthorizationURL,
			}, nil
		}
		return AuthorizationGrantResult{}, err
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return AuthorizationGrantResult{}, fmt.Errorf("parse DWS behavior authorization result: %w", err)
	}
	if success, ok := root["success"].(bool); ok && !success {
		if authErr := authorizationErrorFromMap(root); authErr != nil {
			return AuthorizationGrantResult{}, authErr
		}
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权失败")
	}
	return AuthorizationGrantResult{Status: "completed", Message: "DWS 行为授权已提交"}, nil
}

// GrantRecommendedAuthorization explicitly authorizes the current server
// recommendation for one exact profile. It intentionally performs no prior
// plan read: DWS v1.0.56-v1.0.57 cannot return that plan through --dry-run.
// The caller must collect a separate human confirmation before invoking this
// write method.
func (a *Adapter) GrantRecommendedAuthorization(ctx context.Context, profile string) (AuthorizationGrantResult, error) {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权必须指定 profile")
	}
	out, err := a.withProfile(profile).run(ctx,
		"pat", "chmod", "--recommend",
		"--grant-type", AuthorizationGrantTypePermanent,
		"--yes", "--format", "json",
	)
	if err != nil {
		var authErr *AuthorizationError
		if errors.As(err, &authErr) {
			if authErr.Code == "PAT_BATCH_AUTH_PENDING" {
				return AuthorizationGrantResult{
					Status:           "pending",
					Code:             authErr.Code,
					Message:          authErr.Error(),
					AuthorizationURL: authErr.AuthorizationURL,
				}, nil
			}
			return AuthorizationGrantResult{}, authErr
		}
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权执行失败；请检查登录状态和组织策略后重试")
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权响应格式无效")
	}
	if success, ok := root["success"].(bool); ok && !success {
		if authErr := authorizationErrorFromMap(root); authErr != nil {
			return AuthorizationGrantResult{}, authErr
		}
		return AuthorizationGrantResult{}, fmt.Errorf("DWS 行为授权失败")
	}
	return AuthorizationGrantResult{Status: "completed", Message: "DWS 行为授权已提交"}, nil
}

// NormalizeCrossOrgTTL validates a timed-grant TTL and returns the value to pass
// to DWS. The trimmed input spelling is preserved on purpose: `dws` documents
// flags like `--ttl 24h`, and Go's canonical `24h0m0s` form is not a shape the
// CLI is known to accept. The bridge HTTP layer reuses this helper so console
// input and the CLI invocation cannot drift apart.
func NormalizeCrossOrgTTL(ttl string) (string, time.Duration, error) {
	trimmed := strings.TrimSpace(ttl)
	if trimmed == "" {
		return "", 0, fmt.Errorf("跨组织授权的有效期不能为空")
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil {
		return "", 0, fmt.Errorf("跨组织授权有效期格式无效；请使用如 24h、168h 的时长")
	}
	if parsed < CrossOrgTTLMin || parsed > CrossOrgTTLMax {
		return "", 0, fmt.Errorf("跨组织授权有效期需在 %s 与 %s 之间", CrossOrgTTLMin, CrossOrgTTLMax)
	}
	return trimmed, parsed, nil
}

// GrantCrossOrgDataAuth authorizes this account to read conversations owned by
// other organizations. DWS owns the credential and the consent record; cc-stand
// only invokes the official command and reports its classified outcome.
//
// Verified against `dws chat data-auth cross-org --help` and a `--dry-run`
// preview (dws v1.0.52.1):
//
//   - the command resolves to the chat_permission_grant tool with
//     scope=chat.data:cross-org and grantCategory=data, so it grants data reads
//     only. The CLI states data-auth is "不用于发送、撤回、群管理等命令操作";
//   - `--all` expands to grantParams {"targetOrgId":"*"}, i.e. every external
//     organization, not just one conversation. `--target-org-id <id>` can narrow
//     it, but cc-stand cannot derive a peer's organization id from DWS message or
//     conversation payloads today (TODO: narrow the grant once DWS exposes it);
//   - grant-type accepts once|session|timed|permanent. Background polling needs a
//     grant that outlives a single call, and `session` requires a session id, so
//     only timed and permanent are exposed;
//   - DWS still raises its own confirmation inside the host app, and no CLI
//     subcommand lists or revokes an existing grant. A timed grant is therefore
//     the recommended default because expiry is the only self-service rollback.
//
// The grant is account-scoped rather than conversation-scoped, so callers must
// collect an explicit human confirmation before invoking this write method.
func (a *Adapter) GrantCrossOrgDataAuth(ctx context.Context, profile, grantType, ttl string) (CrossOrgAuthorizationResult, error) {
	grantType = strings.TrimSpace(grantType)
	args := []string{"chat", "data-auth", "cross-org", "--all", "--grant-type"}
	normalizedTTL := ""
	switch grantType {
	case CrossOrgGrantTypePermanent:
		args = append(args, CrossOrgGrantTypePermanent)
	case CrossOrgGrantTypeTimed:
		canonical, _, err := NormalizeCrossOrgTTL(ttl)
		if err != nil {
			return CrossOrgAuthorizationResult{}, err
		}
		normalizedTTL = canonical
		args = append(args, CrossOrgGrantTypeTimed, "--ttl", canonical)
	default:
		return CrossOrgAuthorizationResult{}, fmt.Errorf("跨组织授权的 grant_type 只支持 timed 或 permanent")
	}
	// DWS 要求非交互环境显式传 --yes，否则以 exit 3 confirmation_required
	// 拒绝；人工确认由调用方（顶部「刷新连接」弹窗）收集。
	args = append(args, "--yes", "--format", "json")

	out, err := a.withProfile(profile).run(ctx, args...)
	if err != nil {
		var authErr *AuthorizationError
		if errors.As(err, &authErr) {
			return CrossOrgAuthorizationResult{}, authErr
		}
		// The DWS stderr payload can name the denied operation and a trace id.
		return CrossOrgAuthorizationResult{}, fmt.Errorf("DWS 跨组织数据授权执行失败；请确认已登录该组织账号后重试")
	}
	result := CrossOrgAuthorizationResult{
		Status:    "completed",
		GrantType: grantType,
		TTL:       normalizedTTL,
		Message:   "DWS 跨组织数据授权已提交",
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return result, nil
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		return CrossOrgAuthorizationResult{}, fmt.Errorf("DWS 跨组织数据授权响应格式无效")
	}
	if success, ok := root["success"].(bool); ok && !success {
		if authErr := authorizationErrorFromMap(root); authErr != nil {
			return CrossOrgAuthorizationResult{}, authErr
		}
		return CrossOrgAuthorizationResult{}, fmt.Errorf("DWS 跨组织数据授权失败")
	}
	if data, ok := root["data"].(map[string]any); ok {
		for _, key := range []string{"expireTime", "expiredAt", "expires_at", "expireAt"} {
			if value := mapString(data, key); value != "" {
				result.ExpiresAt = value
				break
			}
		}
	}
	return result, nil
}

// DeleteProfile removes one exact local DWS account login. A bare corpId is
// rejected because DWS treats it as all accounts in that organization; an
// omitted profile would log out every account.
func (a *Adapter) DeleteProfile(ctx context.Context, profile string) error {
	profile = strings.TrimSpace(profile)
	if profile == "" || !validManagedProfileSelector(profile) {
		return fmt.Errorf("删除 DWS profile 必须指定精确账号")
	}
	profiles, err := a.ManagedProfiles(ctx)
	if err != nil {
		return err
	}
	exact := false
	for _, candidate := range profiles {
		if candidate.Selector == profile && candidate.Deletable {
			exact = true
			break
		}
	}
	if !exact {
		return fmt.Errorf("DWS profile 已变化；请刷新后重新确认")
	}
	out, err := a.withProfile(profile).run(ctx, "auth", "logout", "--yes", "--format", "json")
	if err != nil {
		return fmt.Errorf("DWS profile 删除失败；请检查登录状态后重试")
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(out, &root) == nil {
		if success, ok := root["success"].(bool); ok && !success {
			return fmt.Errorf("DWS profile 删除失败")
		}
	}
	return nil
}

func validManagedProfileSelector(profile string) bool {
	if profile == "" || len(profile) > 512 || strings.Contains(profile, ",") || strings.HasPrefix(profile, "-") {
		return false
	}
	for _, r := range profile {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func dwsCommandError(args []string, stderr []byte, commandErr error) error {
	var exitErr *exec.ExitError
	if errors.As(commandErr, &exitErr) && exitErr.ExitCode() == 3 && invalidDirectOpenID(stderr) {
		return &InvalidDirectOpenIDError{}
	}
	if errors.As(commandErr, &exitErr) && exitErr.ExitCode() == 4 {
		var body map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(string(stderr))), &body) == nil {
			if authErr := authorizationErrorFromMap(body); authErr != nil {
				return authErr
			}
		}
		return fmt.Errorf("DWS 行为授权响应格式无效；请打开全局设置「DWS 可用性」后重试")
	}
	if len(args) > 0 && args[0] == "auth" {
		return fmt.Errorf("dws auth failed: %w; 请检查登录或授权状态", commandErr)
	}
	message := strings.TrimSpace(string(stderr))
	if message == "" {
		return fmt.Errorf("dws %s failed: %w", strings.Join(args, " "), commandErr)
	}
	return fmt.Errorf("dws %s failed: %s", strings.Join(args, " "), message)
}

func authorizationErrorFromMap(body map[string]any) *AuthorizationError {
	code := mapString(body, "code")
	if code == "" {
		code = mapString(body, "errorCode")
	}
	if code == "" {
		code = mapString(body, "error_code")
	}
	if !isAuthorizationCode(code) {
		return nil
	}
	data, _ := body["data"].(map[string]any)
	result := &AuthorizationError{Code: code}
	if data == nil {
		return result
	}
	result.RequiredScopes = stringList(data["requiredScopes"])
	if scope := mapString(data, "scope"); scope != "" && len(result.RequiredScopes) == 0 {
		result.RequiredScopes = []string{scope}
	}
	result.MissingScope = mapString(data, "missingScope")
	result.ProductName = mapString(data, "productName")
	result.DisplayName = mapString(data, "displayName")
	result.RiskLevel = mapString(data, "riskLevel")
	result.Hint = mapString(data, "hint")
	result.AuthorizationURL = mapString(data, "uri")
	if result.AuthorizationURL == "" {
		result.AuthorizationURL = mapString(data, "authUrl")
	}
	if result.AuthorizationURL == "" {
		result.AuthorizationURL = mapString(data, "authorizationUrl")
	}
	result.AuthorizationURL = safeAuthorizationURL(result.AuthorizationURL)
	return result
}

func isAuthorizationCode(code string) bool {
	switch code {
	case "PAT_NO_PERMISSION",
		"PAT_LOW_RISK_NO_PERMISSION",
		"PAT_MEDIUM_RISK_NO_PERMISSION",
		"PAT_HIGH_RISK_NO_PERMISSION",
		"PAT_SCOPE_AUTH_REQUIRED",
		"PAT_BATCH_AUTH_PENDING",
		"PAT_ORG_POLICY_DENIED",
		"AGENT_CODE_NOT_EXISTS":
		return true
	default:
		return false
	}
}

func mapString(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}

func stringList(raw any) []string {
	values, _ := raw.([]any)
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, rawValue := range values {
		value, _ := rawValue.(string)
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func stringSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func normalizeAuthorizationScopes(scopes []string) []string {
	result := make([]string, 0, len(scopes))
	seen := map[string]bool{}
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if !validAuthorizationScope(scope) || seen[scope] {
			continue
		}
		seen[scope] = true
		result = append(result, scope)
	}
	sort.Strings(result)
	return result
}

func validAuthorizationScope(scope string) bool {
	if scope == "" || len(scope) > 256 || strings.HasPrefix(scope, "-") {
		return false
	}
	for _, r := range scope {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func productCodeFromAuthorizationScope(scope string) string {
	if before, _, ok := strings.Cut(scope, "."); ok {
		return before
	}
	if before, _, ok := strings.Cut(scope, ":"); ok {
		return before
	}
	return scope
}

func safeAuthorizationURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ""
	}
	return parsed.String()
}
