// Package tree 管 <data_dir>/workspace/：Stand 和资料的一棵目录树，也是知识库。
//
// 规则：
//   - 目录里有 .stand/ 就是 Stand（.stand/stand.yaml 存稳定 id），没有就是普通目录；名字就是目录名。
//   - 根 workspace/ 本身是根 Stand。
//   - id 和路径分开：改名、移动都不改 id，CC 和处理记录引用 id。
//   - 根下的 USER.md 读写都落到 <data_dir>/self.md（关于你），不复制。
//   - 所有路径都是相对 workspace/ 的，清洗后拒绝 ..、绝对路径、越出 workspace/ 的符号链接。
//   - 文件写入是原子写，带内容 hash 作 ETag；If-Match 不符返回 ErrConflict。
//   - 目录操作（建、改名、移动）串行。
package tree

import (
	"errors"
	"time"
)

var (
	ErrNotFound    = errors.New("tree: not found")
	ErrExists      = errors.New("tree: already exists")
	ErrInvalidPath = errors.New("tree: invalid path")
	ErrConflict    = errors.New("tree: content changed (etag mismatch)")
	ErrNotStand    = errors.New("tree: not a stand")
)

// RootID 是根 Stand 的 id，固定不变。
const RootID = "root"

// Kind 是树里一项的类型。
type Kind string

const (
	KindStand  Kind = "stand"  // 有 .stand/ 的目录（含根）
	KindFolder Kind = "folder" // 普通目录
	KindFile   Kind = "file"   // 文件（只列 .md）
)

// Entry 是 List 返回的一项。
type Entry struct {
	Kind Kind   `json:"kind"`
	Name string `json:"name"`
	Path string `json:"path"`         // 相对 workspace/，根为 ""
	ID   string `json:"id,omitempty"` // 只有 Stand 有
}

// Stand 是一个 Stand 节点。
type Stand struct {
	ID       string `json:"id"`
	Name     string `json:"name"`      // 目录名；根为 "root"
	Path     string `json:"path"`      // 相对 workspace/，根为 ""
	ParentID string `json:"parent_id"` // 最近的祖先 Stand；根为 ""

	// 来自 .stand/stand.yaml，空表示用默认 Agent。
	ProxyAgent     string `json:"proxy_agent,omitempty"`
	ExecutionAgent string `json:"execution_agent,omitempty"`
	// 来自 .stand/stand.yaml，Stand 的形象（头像）标识；空表示没选。
	Character string `json:"character,omitempty"`
}

// StandPatch 是对 .stand/stand.yaml 里配置的一次修改；nil 表示不改，空串表示清掉（用默认）。
type StandPatch struct {
	ProxyAgent     *string
	ExecutionAgent *string
	Character      *string
}

// RecentFile 是 Recent 返回的一项。
type RecentFile struct {
	Path       string    `json:"path"` // 相对 workspace/
	Name       string    `json:"name"`
	ModifiedAt time.Time `json:"modified_at"` // UTC
}

// Doc 是读出来的一份文件。
type Doc struct {
	Path    string `json:"path"` // 相对 workspace/
	Content string `json:"content"`
}

// Workspace 是对 workspace/ 的操作入口，并发安全。
type Workspace interface {
	// List 列一层：子目录（标出是不是 Stand）和 .md 文件；跳过 .stand/ 等隐藏项。
	List(path string) ([]Entry, error)
	// ReadFile 读一个 .md 文件，返回内容和 ETag。
	ReadFile(path string) (data []byte, etag string, err error)
	// WriteFile 写一个 .md 文件；ifMatch 为空表示不检查（新建或覆盖），否则不符返回 ErrConflict。
	WriteFile(path string, data []byte, ifMatch string) (etag string, err error)
	// CreateFolder 在 parentPath 下建普通目录。
	CreateFolder(parentPath, name string) (Entry, error)
	// CreateStand 在 parentPath 下建 Stand：目录、.stand/stand.yaml（新 id）、AGENTS.md 初稿（agents 为空时用默认初稿）。
	CreateStand(parentPath, name, agents string) (Stand, error)
	// Rename 改名（id 或路径都行）；id 不变。
	Rename(path, newName string) (Entry, error)
	// Move 把一项移到另一个目录下；Stand 的 id 不变；不能移进自己的子目录。
	Move(path, newParentPath string) (Entry, error)
	// Recent 列整棵树里最近改过的 .md 文件，新的在前，最多 limit 个（limit <= 0 不限）；
	// 可见范围和 List 一致，不跟符号链接，不含落在 self.md 的 USER.md。
	Recent(limit int) ([]RecentFile, error)
	// Stands 列全部 Stand（含根），按路径排序。
	Stands() ([]Stand, error)
	// Stand 按 id 查；不存在返回 ErrNotFound。
	Stand(id string) (Stand, error)
	// UpdateStand 改 Stand 的配置（写 .stand/stand.yaml）：用的 Agent、形象。
	UpdateStand(standID string, patch StandPatch) (Stand, error)
	// AgentsChain 按从根到这个 Stand 的顺序，返回沿途每个 Stand 的 AGENTS.md（没有的跳过）。
	AgentsChain(standID string) ([]Doc, error)
	// Abs 把一个 Stand 底下的相对目录换成绝对路径（给 Agent 当工作目录用），会校验不越出该 Stand。
	Abs(standID, rel string) (string, error)
}
