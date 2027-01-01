// Package pluginruntime 是编译进程序的插件的契约：插件怎么声明触发器、动作和页面查询。
//
// 插件只管怎么做，框架（bridge）管能不能做：授权、CC 边界、发送策略和去重都不在这里。
// 设计见 docs/plugin-system-design.md「插件契约」。
package pluginruntime

import (
	"context"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// Definition 是一个编译进程序的插件。
type Definition struct {
	Manifest []byte // plugin.yaml
	Recipe   string // RECIPE.md
	Order    int    // 在插件列表和导航里的先后，小的在前

	// Triggers 返回清单里每个触发器的来源。返回同一个来源的触发器合成一次检查。
	// 登记插件时也会调用它，这里只创建来源，不要调用 EnvFunc 或访问外部。
	Triggers func(EnvFunc) map[string]TriggerSource
	Actions  map[string]Action
	// Queries 是插件页面用的查询。不写进清单，Stand 调不到。
	Queries map[string]Query

	id string // 注册时从清单里读出
}

// ID 是插件的 id，注册之后才有。
func (d Definition) ID() string { return d.id }

// Env 是一次调用能用的平台账号和能力，由框架选定。平台不支持的能力是 nil。
type Env struct {
	Profile    string // 平台账号；空表示默认账号
	SelfUserID string // 本人在这个账号下的用户 ID；框架还不知道时为空
	Tasks      platformapi.Tasks
	Calendar   platformapi.Calendar
}

// EnvFunc 取当前的 Env。平台配置会变，触发器来源要在每次检查时取，不能存下来。
type EnvFunc func(context.Context) Env

// Action 是插件的一个动作。框架在调用之前已经查过授权和 CC 边界。
type Action struct {
	// Prepare 只在本地检查参数、补全默认值，不访问外部。返回错误表示动作没有执行，说明会给 Stand 看。
	Prepare func(params map[string]any) (Prepared, error)
	// Execute 执行一次，不自己重试。返回 map[string]any 时，各字段直接并入响应；其他值放在响应的 result 里。
	Execute func(ctx context.Context, env Env, prepared Prepared) (any, error)
}

// Prepared 是定下来的内容，执行的就是它。
type Prepared struct {
	Params map[string]any // 能存成 JSON
}

// Query 是一次只读查询，返回值就是页面接口的响应。
type Query func(ctx context.Context, env Env, params map[string]any) (any, error)

// definiteError 表示在未产生外部副作用前已确认失败，满足 platform.MutationOutcome。
type definiteError struct{ err error }

func (e definiteError) Error() string      { return e.err.Error() }
func (e definiteError) Unwrap() error      { return e.err }
func (definiteError) OutcomeUnknown() bool { return false }

// DefiniteFailure 把确认未发生外部写入的错误标为确定失败（不按 unknown 处理）。
func DefiniteFailure(err error) error {
	if err == nil {
		return nil
	}
	return definiteError{err: err}
}
