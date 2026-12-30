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
//   - 根下的 conversations/ 是保留目录：每个对话自己的 Stand 起名之前放在这里，根目录的列表和
//     「最近改过」不显示它；用户不能建、改名或移动出一个叫这个名字的根目录项，也不能往里移东西。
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

// ConversationsDir 是根下的保留目录名：对话自己的 Stand 起名之前放在 conversations/<目录名>。
const ConversationsDir = "conversations"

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

	ModifiedAt *time.Time `json:"modified_at,omitempty"` // 只有文件有，UTC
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
	// 来自 .stand/stand.yaml：这个 Stand 是为哪个对话建的（订阅 id）；起名之后也一直保留。
	ConversationID string `json:"conversation_id,omitempty"`
	// 来自 .stand/stand.yaml：对话自己的 Stand 还没起名。
	Placeholder bool `json:"placeholder,omitempty"`
}

// ConversationRef 指一个对话：订阅 id 和显示名。
type ConversationRef struct {
	ID   string
	Name string
}

// StandPatch 是对 Stand 的一次修改；nil 表示不改，空串表示清掉（用默认）。
type StandPatch struct {
	ProxyAgent     *string
	ExecutionAgent *string
	Character      *string
	// Name 改名字（目录名），不能为空。还没起名的对话 Stand 起名后从 conversations/ 移到根下并转正；
	// 其余 Stand 原地改名；根不能改名。
	Name *string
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

// View 是某一刻整棵树里 Stand 的快照。成批解析 CC 时用它查 Stand、算工作目录、读 AGENTS.md，
// 不用每查一次扫一遍树。只在拿到它的那一刻准确，用完即弃，不要留着跨请求用。
type View interface {
	// Stand、AgentsChain、Abs 和 Workspace 上的同名方法同义，只是 Stand 的位置取自快照。
	Stand(id string) (Stand, error)
	AgentsChain(standID string) ([]Doc, error)
	Abs(standID, rel string) (string, error)
}

// Workspace 是对 workspace/ 的操作入口，并发安全。
type Workspace interface {
	// List 列一层：子目录（标出是不是 Stand）和 .md 文件；跳过 .stand/ 等隐藏项。
	List(path string) ([]Entry, error)
	// ReadFile 读一个 .md 文件，返回内容和 ETag。
	ReadFile(path string) (data []byte, etag string, err error)
	// WriteFile 写一个 .md 文件；ifMatch 为空表示不检查（新建或覆盖），否则不符返回 ErrConflict。
	WriteFile(path string, data []byte, ifMatch string) (etag string, err error)
	// WriteNewFile 原子新建并写入一份 .md 文件；目标已存在（含并发或外部刚创建的）返回 ErrExists，绝不覆盖。
	WriteNewFile(path string, data []byte) (etag string, err error)
	// CreateFolder 在 parentPath 下建普通目录。
	CreateFolder(parentPath, name string) (Entry, error)
	// CreateFile 在 parentPath 下建一份空的 .md 文件；同名的已经有了返回 ErrExists。
	CreateFile(parentPath, name string) (Entry, error)
	// Remove 把一份文档或一个文件夹移到 <data_dir>/trash/，返回撤销用的 id。
	// Stand、运行时文件（记忆、工作指南、技能、CC 工作子目录）和含有它们的文件夹不能删。
	Remove(path string) (trashID string, err error)
	// SetTrashAnchor 记录该 trashID 删除前对应的 Git 版本锚点，供撤销删除时精确接回历史。
	SetTrashAnchor(trashID, commit string) error
	// Unremove 把 Remove 移走的东西放回原处，并返回删除时保存的版本锚点（没有则为空）；原处又有了同名的返回 ErrExists。
	Unremove(trashID string) (entry Entry, anchor string, err error)
	// LocalPath 返回一份文档或一个目录在磁盘上的绝对路径，给本机的程序打开用。
	LocalPath(path string) (abs string, dir bool, err error)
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
	// UpdateStand 改 Stand 的配置（写 .stand/stand.yaml）和名字：用的 Agent、形象、名字；id 不变。
	UpdateStand(standID string, patch StandPatch) (Stand, error)
	// Knowledge 列出本人指定给一个 Stand 查的文档和文件夹，相对 workspace/；它自己目录底下的不在里面。
	// 应用内改名、移动时跟着改；在外面移走的仍列着，查的时候算找不到。
	Knowledge(standID string) ([]string, error)
	// SetKnowledge 整个换掉这份名单。新加的必须存在，不能是运行时文件。
	SetKnowledge(standID string, paths []string) ([]string, error)
	// SharedKnowledge 列出所有对话可用的文档和文件夹：每个 Stand 都能查，包括以后新建的和没起名的。
	// 应用内删除时一并取消，撤销删除时恢复。
	SharedKnowledge() ([]string, error)
	// SetSharedKnowledge 整个换掉这份名单，规则和 SetKnowledge 一样。
	SetSharedKnowledge(paths []string) ([]string, error)
	// EnsureConversationStand 找这个对话自己的 Stand（conversation_id 相同），没有就在 conversations/ 下
	// 建一个还没起名的；name 是对话的显示名，用来取目录名和写 AGENTS.md 初稿。created 表示这次新建。
	EnsureConversationStand(conversationID, name string) (stand Stand, created bool, err error)
	// EnsureConversationStands 是成批的 EnsureConversationStand，整棵树只扫一遍；
	// 返回的 Stand 和 created 与入参一一对应。
	EnsureConversationStands(conversations []ConversationRef) (stands []Stand, created []bool, err error)
	// RenameConversation 把 conversation_id 为 oldID 的 Stand 改记成 newID（订阅 id 迁移后），返回改了几个。
	RenameConversation(oldID, newID string) (int, error)
	// RemovePlaceholderStand 删掉一个还没起名的对话 Stand 的整个目录；已经起名或不在 conversations/ 下的拒绝。
	RemovePlaceholderStand(standID string) error
	// AgentsChain 按从根到这个 Stand 的顺序，返回沿途每个 Stand 的 AGENTS.md（没有的跳过）。
	AgentsChain(standID string) ([]Doc, error)
	// Abs 把一个 Stand 底下的相对目录换成绝对路径（给 Agent 当工作目录用），会校验不越出该 Stand。
	Abs(standID, rel string) (string, error)
	// View 扫一遍树，返回这一刻的 Stand 快照。
	View() (View, error)
}
