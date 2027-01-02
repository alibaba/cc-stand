package tree

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Stand 提的修改建议。一条建议就是一个只改一份文档的提交，不在任何分支上，批准之前不影响正文。
// 它现在是什么状态，看它的引用在哪：refs/cc-stand/proposals/{pending,applied,rejected}/<id>。
// 不另存一份状态，引用的移动是原子的，中途退出也不会出现「写了一半」的建议。
//
// 父提交必须是 Stand 读到的那一版。换成提建议时最新的一版，本人在这期间的修改就会被当成
// 「建议要删掉的内容」，合并时悄悄没了。

const (
	proposalRefs     = "refs/cc-stand/proposals/"
	proposalTrailer  = "CC-Stand-Proposal"
	maxProposalBytes = 1 << 20
	maxProposals     = 200
)

// ErrProposalConflict 表示建议和本人后来的修改对不上，正文没有动。
var ErrProposalConflict = errors.New("和你后来的修改有冲突")

// ProposalStatus 是一条建议的状态。
type ProposalStatus string

const (
	ProposalPending  ProposalStatus = "pending"
	ProposalApplied  ProposalStatus = "applied"
	ProposalRejected ProposalStatus = "rejected"
)

// Proposal 是一条修改建议。
type Proposal struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Create  bool   `json:"create,omitempty"` // 新建文档
	Reason  string `json:"reason"`
	StandID string `json:"stand_id"`
	ItemID  string `json:"item_id,omitempty"` // 哪一轮提的
	// 出处：当时的 Stand 名字和对话。Stand 改名、对话删掉之后仍然说得清。
	StandName      string         `json:"stand_name,omitempty"`
	Conversation   string         `json:"conversation,omitempty"` // 对话名；和 Stand 直接说话时为空
	SubscriptionID string         `json:"subscription_id,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	Status         ProposalStatus `json:"status"`
	commit         string
}

// ProposalInput 是提一条建议要给的东西。
type ProposalInput struct {
	Path    string
	Content string // 改完之后的全文
	Base    string // Stand 读到的那一版；为空表示新建
	Reason  string
	StandID string
	ItemID  string

	StandName, Conversation, SubscriptionID string
}

var proposalIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// Propose 记下一条修改建议。同一轮对同一份文档又提了一条时，前一条作废。
func (v *Versions) Propose(in ProposalInput) (Proposal, error) {
	if v == nil {
		return Proposal{}, ErrVersions
	}
	rel, err := v.docPath(in.Path)
	if err != nil {
		return Proposal{}, err
	}
	if v.excluded(rel, false) {
		return Proposal{}, fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, in.Path)
	}
	if len(in.Content) > maxProposalBytes || strings.TrimSpace(in.Content) == "" {
		return Proposal{}, fmt.Errorf("%w: 正文不能为空，也不能超过 1 MB", ErrInvalidPath)
	}
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return Proposal{}, fmt.Errorf("tree: propose: %w", err)
	}
	now := time.Now()
	p := Proposal{
		ID: now.Format("20060102-150405") + "-" + hex.EncodeToString(random), Path: rel, Create: in.Base == "",
		Reason: sanitizeProposalReason(in.Reason), StandID: in.StandID, ItemID: in.ItemID, CreatedAt: now, Status: ProposalPending,
		StandName: in.StandName, Conversation: in.Conversation, SubscriptionID: in.SubscriptionID,
	}
	s := &gitSession{v: v}
	defer s.close()
	parent := in.Base
	if p.Create {
		if _, err := os.Lstat(filepath.Join(v.root, filepath.FromSlash(rel))); err == nil {
			return Proposal{}, fmt.Errorf("%w: %s", ErrExists, rel)
		}
		parent = strings.TrimSpace(string(s.git(nil, "rev-parse", "HEAD")))
	} else {
		if !commitPattern.MatchString(in.Base) {
			return Proposal{}, fmt.Errorf("%w: base version", ErrInvalidPath)
		}
		if old := s.git(nil, "cat-file", "blob", in.Base+":"+rel); s.err == nil && string(old) == in.Content {
			return Proposal{}, fmt.Errorf("%w: 内容和原来一样", ErrInvalidPath)
		}
	}
	meta, err := json.Marshal(p)
	if err != nil {
		return Proposal{}, fmt.Errorf("tree: propose: %w", err)
	}
	// 用单独的索引拼出这一版，不动正式的索引和工作树。
	index := filepath.Join(v.gitDir, "proposal-"+p.ID+".index")
	defer func() { _ = os.Remove(index) }()
	blob := strings.TrimSpace(string(s.git([]byte(in.Content), "hash-object", "-w", "--stdin")))
	s.index = index
	s.git(nil, "read-tree", parent)
	s.git([]byte("100644 "+blob+"\t"+rel+"\x00"), "update-index", "--add", "--replace", "-z", "--index-info")
	treeID := strings.TrimSpace(string(s.git(nil, "write-tree")))
	s.index = ""
	p.commit = strings.TrimSpace(string(s.git(append([]byte("修改建议\n\n"), meta...), "commit-tree", treeID, "-p", parent, "-F", "-")))
	update := "create " + proposalRefs + "pending/" + p.ID + " " + p.commit + "\n"
	for _, old := range s.proposals(ProposalPending) {
		if in.ItemID != "" && old.ItemID == in.ItemID && old.Path == rel {
			update += moveProposal(old, ProposalRejected)
		}
	}
	s.git([]byte(update), "update-ref", "--stdin")
	return p, s.err
}

// moveProposal 是把一条建议换到另一个状态的 update-ref 指令。
func moveProposal(p Proposal, to ProposalStatus) string {
	return "create " + proposalRefs + string(to) + "/" + p.ID + " " + p.commit + "\n" +
		"delete " + proposalRefs + string(p.Status) + "/" + p.ID + " " + p.commit + "\n"
}

// proposals 列出某个状态的建议；status 为空时列全部。
func (s *gitSession) proposals(status ProposalStatus) []Proposal {
	raw := s.git(nil, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(contents:body)%00", proposalRefs+string(status))
	fields := strings.Split(string(raw), "\x00")
	var out []Proposal
	for i := 0; i+2 < len(fields); i += 3 {
		state, id, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(fields[i]), proposalRefs), "/")
		var p Proposal
		if json.Unmarshal([]byte(fields[i+2]), &p) != nil || p.ID != id {
			continue
		}
		p.Status, p.commit = ProposalStatus(state), fields[i+1]
		out = append(out, p)
	}
	return out
}

func (s *gitSession) proposal(id string) (Proposal, error) {
	if !proposalIDPattern.MatchString(id) {
		return Proposal{}, fmt.Errorf("%w: proposal %q", ErrInvalidPath, id)
	}
	for _, p := range s.proposals("") {
		if p.ID == id {
			return p, nil
		}
	}
	if s.err != nil {
		return Proposal{}, s.err
	}
	return Proposal{}, fmt.Errorf("%w: proposal %s", ErrNotFound, id)
}

// Proposals 列出建议，新的在前。itemID 不为空时只列那一轮提的（各种状态都有），否则只列待批准的。
func (v *Versions) Proposals(itemID string) ([]Proposal, error) {
	if v == nil {
		return nil, ErrVersions
	}
	if !v.exists() {
		return nil, nil
	}
	s := &gitSession{v: v}
	defer s.close()
	status := ProposalPending
	if itemID != "" {
		status = ""
	}
	var out []Proposal
	for _, p := range s.proposals(status) {
		if itemID == "" || p.ItemID == itemID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out[:min(len(out), maxProposals)], s.err
}

// Proposal 取一条建议，和它相对 Stand 读到的那一版改了什么。
func (v *Versions) Proposal(id string) (p Proposal, content, diff string, err error) {
	if v == nil {
		return Proposal{}, "", "", ErrVersions
	}
	s := &gitSession{v: v}
	defer s.close()
	if p, err = s.proposal(id); err != nil {
		return Proposal{}, "", "", err
	}
	content = string(s.git(nil, "cat-file", "blob", p.commit+":"+p.Path))
	diff = string(s.git(nil, "show", "--format=", "--no-renames", "--no-color", "--no-ext-diff", p.commit, "--", p.Path))
	return p, content, diff, s.err
}

// Approve 批准一条建议：和正文现在的内容合并，写进去，记成一版。合不上时返回 ErrProposalConflict，什么都不改。
// 已经处理过的建议原样返回。write 写盘并核对 ifMatch。
func (v *Versions) Approve(id string, write func(path string, data []byte, ifMatch string) error) (Proposal, *Record, error) {
	if v == nil {
		return Proposal{}, nil, ErrVersions
	}
	s := &gitSession{v: v}
	defer s.close()
	p, err := s.proposal(id)
	if err != nil || p.Status != ProposalPending {
		return p, nil, err
	}
	current, readErr := os.ReadFile(filepath.Join(v.root, filepath.FromSlash(p.Path)))
	exists := readErr == nil
	switch {
	case readErr != nil && !errors.Is(readErr, os.ErrNotExist):
		return p, nil, fmt.Errorf("tree: %s: %w", p.Path, readErr)
	case !exists && !p.Create:
		return p, nil, fmt.Errorf("%w：文档已经改名、移走或删除", ErrProposalConflict)
	case exists && p.Create:
		proposed := s.git(nil, "cat-file", "blob", p.commit+":"+p.Path)
		if s.err == nil && !bytes.Equal(current, proposed) {
			return p, nil, fmt.Errorf("%w：这个位置已经有一份同名的文档", ErrProposalConflict)
		}
	}
	// 合并前先把正文现在的内容记下来；没记成就不往下走，免得盖掉。
	s.snapshot(v.docs(p.Path))
	if !s.open() {
		return p, nil, s.err
	}
	merged, err := s.run(nil, "-c", "merge.renames=false", "merge-tree", "--write-tree", "HEAD", p.commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return p, nil, ErrProposalConflict
	} else if err != nil {
		s.fail(fmt.Errorf("git merge-tree: %w", err))
		return p, nil, s.err
	}
	treeID, _, _ := strings.Cut(string(merged), "\n")
	data := s.git(nil, "cat-file", "blob", treeID+":"+p.Path)
	if s.err != nil {
		return p, nil, s.err
	}
	if !exists || !bytes.Equal(current, data) {
		ifMatch := ""
		if exists {
			ifMatch = contentETag(current)
		}
		if err := write(p.Path, data, ifMatch); err != nil {
			return p, nil, err
		}
	}
	summary := "采纳建议"
	if reason := sanitizeCommitSubject(p.Reason); reason != "" {
		summary += "：" + clip(reason, 60)
	}
	commit := s.commit(ActorStand, summary+"\n\n"+proposalTrailer+": "+p.ID, []string{p.Path})
	record := s.record(commit)
	// 正文已经写进去了。即便记版本失败，也要独立更新建议引用；只有 update-ref 真正成功时才标记为 applied。
	refCtx, refCancel := context.WithTimeout(context.Background(), v.timeout)
	defer refCancel()
	if _, err := v.runGit(refCtx, []byte(moveProposal(p, ProposalApplied)), "update-ref", "--stdin"); err != nil {
		return p, record, fmt.Errorf("%w: git update-ref: %w", ErrVersions, err)
	}
	p.Status = ProposalApplied
	return p, record, nil
}

// sanitizeProposalReason 保留换行与制表符，去除其余控制字符（如 \x1e/\x1f/\x00）。
func sanitizeProposalReason(reason string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, reason)
	return strings.TrimSpace(cleaned)
}

// sanitizeCommitSubject 把所有控制字符替换为空格并折叠空白，保证单行提交主题不会破坏 git log 解析。
func sanitizeCommitSubject(text string) string {
	mapped := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	return strings.Join(strings.Fields(mapped), " ")
}

// Reject 拒绝一条建议。已经处理过的原样返回。
func (v *Versions) Reject(id string) (Proposal, error) {
	if v == nil {
		return Proposal{}, ErrVersions
	}
	s := &gitSession{v: v}
	defer s.close()
	p, err := s.proposal(id)
	if err != nil || p.Status != ProposalPending {
		return p, err
	}
	s.git([]byte(moveProposal(p, ProposalRejected)), "update-ref", "--stdin")
	if s.err == nil {
		p.Status = ProposalRejected
	}
	return p, s.err
}
